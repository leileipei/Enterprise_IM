# 开发增量 P6-09 验收记录（用户状态流转 API）

2026-12-08 · 分支 `codex/p6-09-user-status-20261208`（base `b210ba5`，即 main 当前头；
P6-01～P6-08 已分别并入 main，本增量直接以 main 为基）·
**产品代码增量（一个新文件 + 一处接口/路由扩展 + 测试），无迁移**。承接「方案 B：本地身份提供方」
第九增量，对应用户与权限管理中心设计方案的 **P-A1「用户生命周期管理 API（创建/改/停用）」** 中
P6-08 未覆盖的「改/停用」部分。

## 0 授权与范围说明

授权链：用户选定方案 B 并逐增量推进；P6-08（用户与权限管理 API：建用户 + 凭据操作）合并后用户
指示「合并，继续」，即确认推进 P6-09。P6-08 已交付「创建用户 + 设置/禁用口令」，本增量补全用户
生命周期的「**冻结 / 恢复 / 离职**」状态流转，使管理员能在系统内停用与恢复用户——这是「管理用户
信息」诉求中此前缺失的一环。

范围（本增量已定）：

- **新增 `internal/access/set_user_status.go`**：`Service.SetUserStatus` —— 在授权范围内把目标用户
  在生命周期状态间迁移（`active ↔ frozen`、`{active,frozen} → departed`），状态变更与审计同事务。
- **扩展 `internal/httpserver/admin.go`**：`AdminService` 接口新增 `SetUserStatus`；users 子路径新增
  `PATCH /api/v1/admin/users/{id}`（请求体 `{"status": "..."}`）；`Allow` 头与路由分发相应更新。

缺口与目的：P6-08 能建用户、管口令，但**无法停用/冻结/恢复用户**——建出来的用户要么一直 active，
要么只能靠禁用凭据间接阻断，缺乏明确的账号生命周期语义。本增量补上状态机，使「停用/恢复/冻结」
成为一等管理操作。

关键架构核实（决定本增量边界与实现）：

- **状态机与既有 schema 对齐**：`users.status` 的 CHECK 已含 `active/frozen/departed`（迁移 000001），
  本增量**未改任何迁移**。允许迁移：`active→frozen`、`frozen→active`、`active→departed`、
  `frozen→departed`；`departed` 为终态（任何迁出拒绝）；同状态迁移（如 `active→active`）也拒绝，
  迫使调用方有意识地操作而非静默成功。非法迁移返回 `ErrConflict`。
- **停用即刻阻断登录（已核实，非假设）**：本地认证 `internal/localauth/authenticate.go` 的 `evaluate`
  在口令校验前先判 `userStatus != "active"` 即拒绝。因此把用户置为 `frozen`/`departed` 后，其本地
  登录**立即**失败，无需依赖任职终止。这是本增量敢于「只改状态、不联动终止任职」的安全依据。
- **业务写与审计同事务（不变式 1）**：状态 UPDATE 与 `audit_events`（`action=user_update`）同一事务；
  审计失败即 `errors.Join(ErrAuditUnavailable, err)` 整体回滚。拒绝路径（`deny`）也先提交 `deny`
  审计再返回错误。
- **授权沿用既有模板**：与 `writeCredential`/`CreateUser` 同构——`resolve` 解析 `admin_grants` +
  lock-then-recheck + `g.empty()` 检查 + 锁目标用户行（`FOR UPDATE`）+ 「目标在授权组织范围内」
  （`managed`）判定。目标用户不可见/不存在 → `ErrNotFound`；行动会员无效 → `ErrInvalidIdentity`；
  零授权会员看到空范围 → `ErrNotFound`（fail-closed 隐藏资源）。
- **目标状态前置**：仅当目标当前为 `active` 或 `frozen` 时才允许迁移；`departed` 终态拒绝。与凭据
  操作「目标必须 active」不同，这里放宽到 `frozen` 以支持「恢复」。
- **身份只来自已验证令牌**：`TrustedIdentity` 由 `authenticateAdmin` 从 Bearer 令牌 + `X-Acting-
  Membership-ID` 头组成，绝不取自请求体；PATCH 体只携带 `status`。
- **零 go.mod 外依赖**：仅标准库与既有依赖（`pgx/v5`）。

遵循的不变式：

- **审计与业务同事务（不变式 1）**、**lock-then-recheck（不变式 2）**、**数据库层独立设防（不变式 3，
  未改迁移/约束）**、**fail-closed（不变式 4）**、**错误语义固定（不变式 5）**：401 未认证；403 身份
  失效；404 隐藏无权资源；409 状态/迁移冲突；400 无效状态值；503 服务/审计不可用。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/access/set_user_status.go` | `2c50e8069e33b7e61999b3d96ae9566db4d087d90734a01c60cfc457ca0532bc` | `UserStatus*` 常量 + 状态机 `userStatusTransitions`/`validUserStatus`/`userStatusTransitionAllowed` + `Service.SetUserStatus`（校验→Begin→resolve+recheck→empty 检查→锁目标行→managed 判定→迁移合法性→UPDATE→audit→Commit）；非法状态 `ErrInvalidRequest`、非法/终态迁移 `ErrConflict` |
| `internal/access/set_user_status_test.go` | `dace8ecdab36b1634cd9c2329c7303fa1319e027e20ebe191e6802b52334c644` | **集成测试（真实 PG，7 例）**：冻结→恢复→离职全链 + 3 条 allow 审计；非法迁移（同态/终态迁出）拒 + 2 条 deny 审计；未知状态值拒；scoped 管理员范围内可冻/范围外拒且目标不变；零授权 sees-nothing；外来会员 ErrInvalidIdentity；未知目标 ErrNotFound |
| `internal/httpserver/admin.go` | `a8b05fa7998ba4273c4720ada18ffd51c2dce59d88e4c5ac6ca85e6621b39214` | `AdminService` 接口加 `SetUserStatus`；users 子路径分发重构为 GET/PATCH/POST（PATCH 仅作用于 `/users/{id}`，子路径 404）；新增 `patchAdminUser`；`Allow` 头更新为 `GET, PATCH, POST` |
| `internal/httpserver/admin_test.go` | `bc7f38ef714c06a3e88fae80a2a30c47176fd36be50c858dad59bf5e6c43ef47` | `adminStub` 补 `SetUserStatus` + `testAdmin` 默认实现；新增路由测试：PATCH 设状态 204 且身份/目标/状态正确、无效请求（坏 UUID/空体/非 JSON/子路径）拒绝、服务错误映射（403/404/400/409）；同步一处既有 `Allow` 断言（新增 PATCH 后为 `GET, PATCH, POST`） |

数据流：管理员携本地/OIDC 令牌 + `X-Acting-Membership-ID` → `PATCH /api/v1/admin/users/{id}`
`{"status":"frozen"|"active"|"departed"}` → `authenticateAdmin` 组 `TrustedIdentity` →
`access.Service.SetUserStatus` 授权 + 状态机校验 + 落库 + 审计 → 204。被冻结/离职的用户随即无法
通过本地登录（认证侧按 `users.status` 拦截）。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-09-user-status-20261208/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`。
Go 1.27.1 darwin/arm64；集成测试连一次性 PostgreSQL 16（`postgres:16-alpine`，127.0.0.1:55438，
独立容器，未触碰机器上其它在跑的 compose 项目），测后已销毁。

- `gofmt -l`（四个交付文件）→ 无差异；`go build -mod=readonly ./...` → EXIT=0；
  `go vet -mod=readonly ./internal/access/... ./internal/httpserver/...` → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -run TestSetUserStatus ./internal/access/ -p 1 -v` → 7 例全 PASS；
  `go test -count=1 -run TestAdmin ./internal/httpserver/ -v` → 全 PASS（`02-unit-integration.log`）。
- `go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` →
  三包均 ok，EXIT=0；`go test -count=1 ./internal/compositeauth/... ./internal/localauth/...
  ./internal/localauthconfig/... ./internal/localauthhttp/... ./internal/localauthtoken/...` →
  五包均 ok，EXIT=0（`03-regression.log`），确认未波及既有凭据/权限/审计/本地认证包。
- `go build -mod=readonly ./...` + `go vet -mod=readonly ./...`（复跑）→ 均 EXIT=0
  （`04-full-build.log`），全量构建无回归。

**httpserver 全量套件说明（非回归、非本增量门禁）**：按 AGENTS.md，依赖 Docker 夹具（Redis/S3/
ClamAV）的用例属集成门禁，裸 `go test ./...` 的历史基线失败不计回归；本增量对 `httpserver` 的改动
是**扩展**既有 `admin.go`（接口加方法 + users 子路径分发）与对应测试，已用 `go build`/`go vet` +
隔离的 `-run TestAdmin` 全量验证 admin 路由，未改动任何其它 httpserver 路由，故不纳入串行回归的
具名门禁集。

夹具说明（非回归）：回归以 `-p 1` 串行跑，规避多包并发对同一库执行
`000001_group_foundation.up.sql` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）产生的目录
竞态（P6-04 已界定为历史基线，与本增量无关）。

## 3 不证明什么

- **不证明离职自动终止任职**：本增量只改 `users.status`，**不**联动终止目标用户的组织任职
  （`user_organizations`）。离职用户保留其任职行，但因状态非 active 而无法登录/操作（认证侧拦截）。
  「批量终止任职」涉及 `user_organizations` 的两个 EXCLUDE 约束（同组织不重叠、每用户唯一主职区间）
  与 `user_organizations_preserve_departments`/`user_departments_interval_contained` 触发器，属独立
  增量谨慎处理（对应设计方案 P-A2 任职/部门分配的延伸），不在本增量。
- **不证明姓名/资料编辑**：`PATCH` 仅接受 `status`；改 `display_name`/职称等字段不在本增量。
- **不证明多任职/部门分配/角色授予 API**：同 P6-08 边界，属后续增量。
- **不证明 OIDC 侧的停用联动**：本地登录已按状态拦截；外部 OIDC 提供方各自的账号停用属 IdP 侧职责，
  本系统不代为在 IdP 停用账号。
- **不证明管理台 UI 与客户端对接**：本增量只有 HTTP API。
- **不证明审计查询/告警/留存**：`user_update` 审计仍只**写入** `audit_events`。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- **增量 10（候选）**：批量终止任职（depart 联动结束全部任职/部门，需处理 EXCLUDE/触发器）或
  `admin_grants` 角色授予/回收 API（设计方案 P-A4）或任职/部门分配 API（P-A2）。次序由用户决定。
- **后续加固**：姓名/资料编辑 API；用户列表/详情的分页查询面增强；审计查询/告警/留存。
- 本增量 draft PR base=main `b210ba5`；合并顺序由用户决定。