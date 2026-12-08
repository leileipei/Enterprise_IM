# 开发增量 P6-11 验收记录（任职分配 API：`POST /api/v1/admin/memberships`）

2026-12-08 · 分支 `codex/p6-11-membership-assignment-20261208`（base `2ec1af1`，即 main 当前头；
P6-01～P6-10 已分别并入 main，本增量直接以 main 为基）·
**产品代码增量（一个新文件 + 一处接口/路由扩展 + 测试），无迁移**。承接「方案 B：本地身份提供方」
第十一增量，对应用户与权限管理中心设计方案的 **§8.2「任职/部门」** 与 **P-A2「任职/部门分配 API」**
中的**组织任职分配**部分：给已有用户新增一条（非主职）组织任职，补全任职 CRUD——`:end`（终止任职）
既有，本增量补「创建任职」。

## 0 授权与范围说明

授权链：用户选定方案 B 并逐增量推进；P6-10（管理员授权管理 API）合并后用户指示「继续」，即确认推进
P6-11。P6-08 建用户时只会建**一条主职任职**（`CreateUser` 内嵌 `is_primary=true`），P6-09 补状态流转，
P6-10 补管理员授权；至此**仍无法给已有用户追加任职**——用户要么只有入职时那一条主职，要么只能靠终止
再重建。本增量补上「分配任职」，使管理员能在系统内为用户新增组织任职（兼职/调岗的基础）。

范围（本增量已定）：

- **新增 `internal/access/assign_membership.go`**：`Service.AssignMembership` —— 在授权范围内给目标
  用户新增一条**非主职**组织任职，状态变更与审计同事务。
- **扩展 `internal/httpserver/admin.go`**：`AdminService` 接口新增 `AssignMembership`；新增
  `POST /api/v1/admin/memberships`（请求体 `{"user_id","organization_id","title","effective_to"}`）。

缺口与目的：P6-08 建的用户只有一条主职任职，**无法追加任职**。本增量补上分配，使「一人多组织任职」
成为一等管理操作，也是设计方案 P-A2 的核心（`:end` 已有，补齐创建侧）。

关键架构核实（决定本增量边界与实现）：

- **严格对齐既有 GIST 约束（不变式 3，未改任何迁移）**：`user_organizations` 有两条 EXCLUDE——
  同组织区间不重叠 `(tenant,user,org,tstzrange)`、主职全局不重叠 `WHERE is_primary`。本增量
  **只建非主职**（`is_primary=false`），从根本上避开主职 EXCLUDE；同组织重叠由应用层预检
  （`duplicate_membership` → `ErrConflict`）+ 数据库 EXCLUDE 兜底（SQLSTATE `23P01` 映射 `ErrConflict`）。
- **虚拟组织拒绝（已核实触发器）**：`user_organizations_no_virtual` 触发器在 INSERT 前拒绝
  `org_type='virtual_group'` 的任职。本增量在应用层预检 `org_type <> 'virtual_group'`，不可分配目标
  → `ErrNotFound`，避免落到触发器异常。
- **业务写与审计同事务（不变式 1）**：任职 INSERT 与 `audit_events`（`action=membership_assign`）同一
  事务；审计失败即 `errors.Join(ErrAuditUnavailable, err)` 整体回滚。拒绝路径（`deny`）也先提交
  `deny` 审计再返回错误。
- **授权沿用既有模板**：与 `CreateUser`/`EndMembership` 同构——`resolve` 解析 `admin_grants` +
  lock-then-recheck + 目标组织须在授权范围（`g.allows`）内。**与 P6-10 授予不同**：分配任职不要求
  `group_admin`（`g.all`），`organization_admin` 在其 scope 内即可分配（已核实 `g.allows` 语义）。
  目标组织不可见/不存在 → `ErrNotFound`；行动会员无效 → `ErrInvalidIdentity`；零授权会员看到空范围
  → `ErrNotFound`（fail-closed 隐藏资源）。
- **目标用户校验**：用户须存在（租户内）且 `status='active'`；不存在 → `ErrNotFound`，非活动 →
  `ErrConflict`。租户隔离由 `WHERE tenant_id=$1` 保证（外租户用户/组织一律 `ErrNotFound`）。
- **有效期**：`effective_from` 固定为操作时刻 `at`（不支持未来起始，避免区间交叠复杂度）；
  `effective_to` 可选，若给出须晚于 `at`，否则 `ErrInvalidRequest`。
- **身份只来自已验证令牌**：`TrustedIdentity` 由 `authenticateAdmin` 从 Bearer 令牌 + `X-Acting-
  Membership-ID` 头组成，绝不取自请求体；请求体只携带 `user_id`/`organization_id`/`title`/`effective_to`。
- **零 go.mod 外依赖**：仅标准库与既有依赖（`pgx/v5`）。

遵循的不变式：

- **审计与业务同事务（不变式 1）**、**lock-then-recheck（不变式 2，`resolve` 后以新时间戳 recheck）**、
  **数据库层独立设防（不变式 3，未改迁移/约束，GIST EXCLUDE 为兜底）**、**fail-closed（不变式 4）**、
  **错误语义固定（不变式 5）**：401 未认证；403 身份失效；404 隐藏无权资源；409 状态/重叠冲突；400
  无效请求；503 服务/审计不可用。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/access/assign_membership.go` | `c6699fd10582040124841c8fa6bf255c5e0d2e0228d598d5f339dc0c98186386` | `AssignMembershipRequest` + `Service.AssignMembership`（校验形状→Begin→resolve+recheck→`effective_to` 校验→`g.empty()` 检查→目标组织 active/非虚拟/在范围→目标用户存在且 active→同组织重叠预检→INSERT 非主职任职→audit→Commit）+ 辅助 `isExclusionViolation`（`23P01`→`ErrConflict` 兜底）；返回新任职 UUID |
| `internal/access/assign_membership_test.go` | `d786c8a9c869428a817365af9dee43fbcdee51505635fa94eb26a7e1266bd634` | **集成测试（真实 PG，11 例）**：建非主职任职 + 审计；`effective_to` 落库；org_admin 范围内可分配；org_admin 范围外拒（404）+ deny 审计；零授权 sees-nothing；外来会员 ErrInvalidIdentity；4 种请求形状拒；外租户/虚拟组织拒（404）；未知用户拒（404）；非活动用户拒（409）；同组织重叠（主职/次职）拒（409） |
| `internal/httpserver/admin.go` | `bc38db9b7086620052077cff162914a221ec5f3f7ecd2d7fc02578a0e0cc90ab` | `AdminService` 接口加 `AssignMembership`；路由 `POST /api/v1/admin/memberships`（建，201+`{"id"}`，置于 `:end` 前缀路由前的精确匹配分支）；处理器 `assignAdminMembership` + `assignAdminMembershipRequest`（`effective_to` 为可选 RFC3339） |
| `internal/httpserver/admin_test.go` | `22175a94d974858ae3d70df814ca74ee42a1880801f58e3b58ab06e632c6261e` | `adminStub` 补 `assign` 字段+方法 + `testAdmin` 默认实现 + 常量 `assignedMemID`；新增 4 个路由测试：建任职 201 且身份/请求正确、坏体 400、服务错误映射（403/404/400/409）、非 POST 方法拒（405） |

数据流：管理员携本地/OIDC 令牌 + `X-Acting-Membership-ID` → `POST /api/v1/admin/memberships`
`{"user_id":"...","organization_id":"...","title":"...","effective_to":"..."}` → `authenticateAdmin`
组 `TrustedIdentity` → `access.Service.AssignMembership` 授权 + 组织/用户/重叠校验 + 落库 + 审计 →
201 `{"id":"<新任职 UUID>"}`。新任职为非主职、`effective_from=now`、`status='active'`。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-11-membership-assignment-20261208/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`。
Go 1.27.1 darwin/arm64；集成测试连一次性 PostgreSQL 16（`postgres:16-alpine`，127.0.0.1:55440，
独立容器 `im-p611-test`，未触碰机器上其它在跑的 compose 项目），测后已销毁。

- `gofmt -l`（四个交付文件）→ 无差异；`go build -mod=readonly ./...` → EXIT=0；
  `go vet -mod=readonly ./...` → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -run TestAssignMembership ./internal/access/ -p 1 -v` → 11 例全 PASS；
  `go test -count=1 -run TestAdmin ./internal/httpserver/ -v` → 全 PASS（含 4 个新增 memberships 路由
  测试）；两者合计 41 例 PASS、0 FAIL（`02-unit-integration.log`）。
- `go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` →
  三包均 ok，EXIT=0；`go test -count=1 ./internal/compositeauth/... ./internal/localauth/...
  ./internal/localauthconfig/... ./internal/localauthhttp/... ./internal/localauthtoken/...` →
  五包均 ok，EXIT=0（`03-regression.log`），确认未波及既有凭据/权限/审计/本地认证包。
- `go build -mod=readonly ./...`（复跑）→ EXIT=0（`04-full-build.log`），全量构建无回归。

**httpserver 全量套件说明（非回归、非本增量门禁）**：按 AGENTS.md，依赖 Docker 夹具（Redis/S3/
ClamAV）的用例属集成门禁，裸 `go test ./...` 的历史基线失败不计回归；本增量对 `httpserver` 的改动
是**扩展**既有 `admin.go`（接口加一方法 + memberships 精确匹配路由）与对应测试，已用 `go build`/
`go vet` + 隔离的 `-run TestAdmin` 全量验证 admin 路由，未改动任何其它 httpserver 路由，故不纳入
串行回归的具名门禁集。既有 `TestAdminRejectsInvalidTargetsAndBody` 中
`POST /api/v1/admin/memberships/{id}`（无 `:end`）仍 404，未被新精确匹配路由误伤。

夹具说明（非回归）：回归以 `-p 1` 串行跑，规避多包并发对同一库执行
`000001_group_foundation.up.sql` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）产生的目录
竞态（P6-04 已界定为历史基线，与本增量无关）。

## 3 不证明什么

- **不证明主职转移/设定主职**：本增量只建**非主职**任职。把某条任职升为主职、或转移主职，须先终止
  既有主职（主职 EXCLUDE 禁止两条重叠主职），属独立增量谨慎处理。
- **不证明部门分配**：`user_departments` 的分配/终止不在本增量（其有独立的区间包含触发器
  `user_departments_interval_contained` 与主职 EXCLUDE），属 P-A2 的后续部分。
- **不证明未来起始任职**：`effective_from` 固定为操作时刻，不支持未来日期起始（避免区间交叠复杂度）。
- **不证明任职编辑/改期**：本增量只创建；修改既有任职的有效期/职称不在本增量。
- **不证明用户/组织/授权的查询面**：分配所依赖的用户、组织、授权可见性沿用既有 `resolve`/`GetManagedPerson`，
  本增量未新增查询 API。
- **不证明管理台 UI 与客户端对接**：本增量只有 HTTP API。
- **不证明审计查询/告警/留存**：`membership_assign` 审计仍只**写入** `audit_events`。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- **增量 12（候选）**：部门分配 API（`user_departments`，需处理区间包含触发器与主职 EXCLUDE）或
  主职转移 API（先终止既有主职再设新主职）或任职/授权列表查询面。次序由用户决定。
- **后续加固**：任职编辑/改期 API；姓名/资料编辑 API；审计查询/告警/留存；P-A4 引导 CLI（首个
  group_admin 的受控一次性引导）。
- 本增量 draft PR base=main `2ec1af1`；合并顺序由用户决定。