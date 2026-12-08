# 开发增量 P6-12 验收记录（部门分配 API：`POST /api/v1/admin/departments`）

2026-12-08 · 分支 `codex/p6-12-department-assignment-20261208`（base `4f4efc1`，即 main 当前头；
P6-01～P6-11 已分别并入 main，本增量直接以 main 为基）·
**产品代码增量（一个新文件 + 一处接口/路由扩展 + 测试），无迁移**。承接「方案 B：本地身份提供方」
第十二增量，对应用户与权限管理中心设计方案的 **§8.2「任职/部门」** 与 **P-A2「任职/部门分配 API」**
中的**部门分配**部分：P6-11 补了「组织任职分配」，本增量补「部门分配」，使管理员能把部门挂到某条
既有任职上，补全 P-A2 的部门侧创建操作。

## 0 授权与范围说明

授权链：用户选定方案 B 并逐增量推进；P6-11（任职分配 API）合并后用户指示「继续」，即确认推进
P6-12。至此系统可建用户（P6-08）、改状态（P6-09）、授管理员角色（P6-10）、追加组织任职（P6-11），
但**用户始终无法被分配到任何部门**——`user_departments` 表自 000001 起就存在且有完整约束与触发器，
却没有任何产品写入路径。本增量补上部门分配，使「人员在某组织的某部门任职」成为一等管理操作。

范围（本增量已定）：

- **新增 `internal/access/assign_department.go`**：`Service.AssignDepartment` —— 在授权范围内给一条
  既有组织任职追加一个**非主职**部门分配，落库与审计同事务。
- **扩展 `internal/httpserver/admin.go`**：`AdminService` 接口新增 `AssignDepartment`；新增
  `POST /api/v1/admin/departments`（请求体 `{"membership_id","department_id","effective_to"}`）。

缺口与目的：任职（`user_organizations`）与部门（`departments`）之间缺写入桥。没有它，管理员可以建
组织、建部门、给人挂任职，却无法表达「此人属于该组织的该部门」，人员归属信息在系统内不可用。

关键架构核实（决定本增量边界与实现）：

- **严格对齐既有约束与触发器（不变式 3，未改任何迁移）**：`user_departments` 有三道数据库层设防——
  同任职同部门区间不重叠 EXCLUDE `(tenant,user_organization_id,department_id,tstzrange)`、主职不重叠
  EXCLUDE `WHERE is_primary`、以及 `user_departments_interval_contained` 触发器（要求部门区间被父任职
  区间包含，违例 ERRCODE `23514`）。另有复合外键 `FK(tenant,user_organization_id,organization_id)`
  与 `FK(tenant,organization_id,department_id)`，**在数据库层强制部门与任职同组织**。本增量
  **只建非主职**（`is_primary=false`），从根本上避开主职 EXCLUDE；同部门重叠由应用层预检
  （`duplicate_department` → `ErrConflict`）+ EXCLUDE 兜底（SQLSTATE `23P01` → `ErrConflict`）；
  区间包含由应用层预检（`interval_not_contained` → `ErrConflict`）**先于**触发器拦下，使 `23514`
  不作为面向客户端的错误码出现（与「错误语义固定」一致：冲突是 409，不是 500）。
- **组织一致性由复合外键保证**：INSERT 时 `organization_id` 直接取自父任职行，而非请求体，因此
  「部门必须与任职同组织」既在应用层预检（不同组织 → `ErrNotFound` 隐藏），也在数据库层由外键拒绝。
- **业务写与审计同事务（不变式 1）**：部门分配 INSERT 与 `audit_events`
  （`action=department_assign`、`resource_type=department`）同一事务；审计失败即
  `errors.Join(ErrAuditUnavailable, err)` 整体回滚。拒绝路径（`deny`）也先提交 `deny` 审计再返回错误。
- **授权沿用既有模板**：与 `AssignMembership`/`EndMembership` 同构——`resolve` 解析 `admin_grants` +
  lock-then-recheck + 父任职所属组织须在授权范围（`g.allows`）内。部门分配不要求 `group_admin`，
  `organization_admin` 在其 scope 内即可。父任职不可见/不存在 → `ErrNotFound`；行动会员无效 →
  `ErrInvalidIdentity`；零授权会员看到空范围 → `ErrNotFound`（fail-closed 隐藏资源）。
- **错误顺序刻意安排**：身份 → 请求形状 → Begin → resolve+recheck → `effective_to` 形状 →
  `g.empty()` → 父任职存在（404）→ `g.allows`（404，**先于**状态检查，避免用状态码泄漏范围外资源
  的存在）→ 父任职 active（409）→ 部门存在（404）→ 部门 active 且同组织（404）→ 区间包含（409）→
  同部门重叠（409）→ INSERT（`23P01` 兜底 409）→ audit + Commit。
- **有效期**：`effective_from` 固定为操作时刻 `at`（与 P6-11 一致，避免未来起始的区间交叠复杂度）；
  `effective_to` 可选，若给出须晚于 `at`（否则 `ErrInvalidRequest`），且不得晚于父任职的
  `effective_to`（否则 `ErrConflict`）。父任职为开放式时，部门分配也必须是开放式。
- **身份只来自已验证令牌**：`TrustedIdentity` 由 `authenticateAdmin` 从 Bearer 令牌 +
  `X-Acting-Membership-ID` 头组成，绝不取自请求体；请求体只携带
  `membership_id`/`department_id`/`effective_to`。
- **零 go.mod 外依赖**：仅标准库与既有依赖（`pgx/v5`）。复用同包既有辅助
  `currentWindow`（`admin_grant.go`）与 `isExclusionViolation`（`assign_membership.go`），未新增重复实现。

遵循的不变式：

- **审计与业务同事务（不变式 1）**、**lock-then-recheck（不变式 2，`resolve` 后以新时间戳 recheck）**、
  **数据库层独立设防（不变式 3，未改迁移/约束/触发器，EXCLUDE 与包含触发器均为兜底）**、
  **fail-closed（不变式 4）**、**错误语义固定（不变式 5）**：401 未认证；403 身份失效；
  404 隐藏无权资源；409 状态/区间/重叠冲突；400 无效请求；503 服务/审计不可用。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/access/assign_department.go` | `7ea241c132428091f40def85e5c45f352bfcf445787529807358de5b2ad54080` | `AssignDepartmentRequest` + `Service.AssignDepartment`（校验形状→Begin→resolve+recheck→`effective_to` 校验→`g.empty()` 检查→父任职存在且在范围且 active→部门存在且 active 且同组织→区间包含预检→同部门重叠预检→INSERT 非主职分配→audit→Commit）；返回新 `user_departments` UUID |
| `internal/access/assign_department_test.go` | `a70ac32438c3f4af6119e3a892334e69ae38c4dd29ceebbec673662ad5ecbefc` | **集成测试（真实 PG，12 例）**：建非主职分配 + 审计；`effective_to` 落库；org_admin 范围内可分配；org_admin 范围外拒（404）+ deny 审计且无 allow 审计；零授权 sees-nothing；外来会员 `ErrInvalidIdentity`；3 种请求形状拒（且不产生 deny 审计）；未知/外租户任职拒（404）；未知/跨组织/停用部门拒（404）；已终止任职拒（409）；区间包含（开放式与超出均 409、被包含则成功）；同部门重复拒（409，库中仅 1 行） |
| `internal/httpserver/admin.go` | `84f449b45de0cb552c4cc6c2e7a040d5c4375306979355fe33930fd89cf24b7c` | `AdminService` 接口加 `AssignDepartment`；路由 `POST /api/v1/admin/departments`（精确匹配，非 POST → `Allow: POST` + 405）；处理器 `assignAdminDepartment` + `assignAdminDepartmentRequest`（`effective_to` 为可选 RFC3339），201 返回 `{"id"}` |
| `internal/httpserver/admin_test.go` | `2711ab02c3c1c88a7343abeb53ef816a9686cb2e80d94df9e0a71bdf33d8d925` | `adminStub` 补 `assignDepartment` 字段+方法 + `testAdmin` 默认实现 + 常量 `assignedDeptID`；新增 4 个路由测试：建部门分配 201 且身份/请求正确、坏体 400、服务错误映射（403/404/400/409）、非 POST 方法拒（405） |

数据流：管理员携本地/OIDC 令牌 + `X-Acting-Membership-ID` → `POST /api/v1/admin/departments`
`{"membership_id":"...","department_id":"...","effective_to":"..."}` → `authenticateAdmin`
组 `TrustedIdentity` → `access.Service.AssignDepartment` 授权 + 任职/部门/区间校验 + 落库 + 审计 →
201 `{"id":"<新 user_departments UUID>"}`。新分配为非主职、`effective_from=now`、`status='active'`，
`organization_id` 取自父任职行。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-12-department-assignment-20261208/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`。
Go 1.27.1 darwin/arm64；集成测试连一次性 PostgreSQL 16（`postgres:16-alpine`，127.0.0.1:55441，
独立容器 `im-p612-test`，未触碰机器上其它在跑的 compose 项目），测后已销毁。

- `gofmt -l`（四个交付文件）→ 无差异；`go build -mod=readonly ./...` → EXIT=0；
  `go vet -mod=readonly ./...` → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -run TestAssignDepartment ./internal/access/ -p 1 -v` → 12 例全 PASS；
  `go test -count=1 -run TestAdmin ./internal/httpserver/ -v` → 全 PASS（含 4 个新增 departments
  路由测试）；两者合计 **46 例 PASS、0 FAIL**（`02-unit-integration.log`）。
- `go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` →
  三包均 ok，EXIT=0；`go test -count=1 -p 1 ./internal/compositeauth/... ./internal/localauth/...
  ./internal/localauthconfig/... ./internal/localauthhttp/... ./internal/localauthtoken/...` →
  五包均 ok，EXIT=0（`03-regression.log`），确认未波及既有凭据/权限/审计/本地认证包。
- `go build -mod=readonly ./...`（复跑）→ EXIT=0（`04-full-build.log`），全量构建无回归。

**httpserver 全量套件说明（非回归、非本增量门禁）**：按 AGENTS.md，依赖 Docker 夹具（Redis/S3/
ClamAV）的用例属集成门禁，裸 `go test ./...` 的历史基线失败不计回归；本增量对 `httpserver` 的改动
是**扩展**既有 `admin.go`（接口加一方法 + `/api/v1/admin/departments` 精确匹配路由）与对应测试，
已用 `go build`/`go vet` + 隔离的 `-run TestAdmin` 全量验证 admin 路由，未改动任何其它 httpserver
路由，故不纳入串行回归的具名门禁集。既有 `TestAdminRejectsInvalidTargetsAndBody` 与 memberships
系列路由测试在加新路由后仍全 PASS，`/api/v1/admin/memberships*` 未被误伤。

夹具说明（非回归）：回归以 `-p 1` 串行跑，规避多包并发对同一库执行
`000001_group_foundation.up.sql` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）产生的目录
竞态（P6-04 已界定为历史基线，与本增量无关）。

失败尝试记录（不覆盖）：首轮集成测试 12 例全部失败于种子 SQL
`mismatched param and argument count`（`seedDepartmentTargets` 的两条多行 INSERT 参数个数与占位符
不匹配，多余的 `tenantA` 实参），修正实参后 12 例全 PASS。首轮日志未单独归档，此处如实记述。

## 3 不证明什么

- **不证明主职部门设定/转移**：本增量只建**非主职**部门分配。把某条分配升为主职、或转移主职部门，
  须先终止既有主职（主职 EXCLUDE 禁止两条重叠主职），属独立增量谨慎处理。
- **不证明部门分配的终止/改期**：本增量只创建；`user_departments` 的 `:end`（终止）、区间修改、
  暂停（`status='suspended'`）不在本增量。
- **不证明部门本身的 CRUD**：`departments` 的新建/改名/停用/父子层级维护不在本增量，测试中的部门
  由种子 SQL 直接插入。
- **不证明并发竞态下的 EXCLUDE 兜底路径**：`23P01 → ErrConflict` 分支由代码审查与既有
  `user_organizations` EXCLUDE 的同构实现支撑，但本增量的 12 例是单连接串行测试，**未构造真实
  并发写入**去触发该分支；数据库层设防本身由 000001 迁移测试覆盖。
- **不证明未来起始分配**：`effective_from` 固定为操作时刻，不支持未来日期起始。
- **不证明跨组织/跨租户的可写性**：跨组织部门与外租户任职一律 `ErrNotFound`（隐藏），本增量不提供
  任何跨组织分配能力。
- **不证明组织树/部门树的派生可见性**：`departments` 的祖先递归（组织树查询）未被本增量使用，
  分配不校验部门在树中的位置。
- **不证明管理台 UI 与客户端对接**：本增量只有 HTTP API。
- **不证明审计查询/告警/留存**：`department_assign` 审计仍只**写入** `audit_events`。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- **增量 13（候选）**：部门分配终止 API（`POST /api/v1/admin/departments/{id}:end`，与
  `user_organizations:end` 同构）或主职部门/主职任职设定 API（须先终止既有主职）或
  任职/部门分配列表查询面（`GetManagedPerson` 已返回 `Departments`，但无按部门反查人员）。
  次序由用户决定。
- **后续加固**：任职/分配编辑改期 API；部门 CRUD API；姓名/资料编辑 API；审计查询/告警/留存；
  P-A4 引导 CLI（首个 group_admin 的受控一次性引导）。
- 本增量 draft PR base=main `4f4efc1`；合并顺序由用户决定。