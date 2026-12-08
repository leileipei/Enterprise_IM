# 开发增量 P6-10 验收记录（管理员授权管理 API：角色授予/回收）

2026-12-08 · 分支 `codex/p6-10-admin-grants-20261208`（base `1477edb`，即 main 当前头；
P6-01～P6-09 已分别并入 main，本增量直接以 main 为基）·
**产品代码增量（一个新文件 + 一处接口/路由扩展 + 测试），无迁移**。承接「方案 B：本地身份提供方」
第十增量，对应用户与权限管理中心设计方案的 **§8.3「管理员授权管理 API」** 与 **P-A4「角色授予/回收」**
阶段，使管理员能在系统内授予与回收内置管理员角色。

## 0 授权与范围说明

授权链：用户选定方案 B 并逐增量推进；P6-09（用户状态流转 API）合并后用户指示「继续」，即确认推进
P6-10。P6-08 交付「建用户 + 凭据操作」、P6-09 补全「冻结/恢复/离职」，至此用户生命周期完备，但
**仍无法在系统内管理「谁是管理员」**——既有 `admin_grants` 只能靠迁移/人工 SQL 播种。本增量补上
角色授予/回收，使「管理员授权」成为一等管理操作。

范围（本增量已定）：

- **新增 `internal/access/admin_grant.go`**：`Service.GrantAdminRole`（在授权范围内给目标会员授予
  `group_admin` 或 `organization_admin`）与 `Service.RevokeAdminRole`（回收一条 active 授权），
  状态变更与审计同事务。
- **扩展 `internal/httpserver/admin.go`**：`AdminService` 接口新增 `GrantAdminRole`/`RevokeAdminRole`；
  新增 `POST /api/v1/admin/grants`（建授权，请求体 `{"membership_id","role","scope_organization_id"}`）
  与 `POST /api/v1/admin/grants/{id}:revoke`（回收，仿 `:end` 风格，空体）。

关键架构核实（决定本增量边界与实现）：

- **仅 `group_admin` 可管理授权（设计方案 §5.1）**：`organization_admin` 与零授权身份调用授予/回收
  一律 `ErrNotFound`（404 隐藏能力，不泄露「你没有权限」以外的信息）。实现以 `resolve` 后的 `g.all`
  判定（`g.all` 当且仅当持有全局 `group_admin` 授权时为真）。
- **防重复（应用层把关）**：`admin_grants` 表对 `(membership_id, role)` **无唯一约束**，故同会员同角色
  已有 active 授权时 `GrantAdminRole` 返回 `ErrConflict`（409），避免静默堆叠重复授权。
- **防锁死**：回收租户内**最后一个 active `group_admin`** 授权 → `ErrConflict`（`count<=1` 拒绝），
  防止管理面把自己锁死；回收 `organization_admin` 授权**无此下限**。
- **目标会员校验**：目标 membership 必须存在、`status='active'`、且落在当前时间窗
  `[effective_from, effective_to)` 内，否则 `ErrNotFound`/`ErrConflict`；`organization_admin` 授权额外
  要求 scope 组织存在、active、属本租户。
- **身份只来自已验证令牌**：`TrustedIdentity` 由 `authenticateAdmin` 从 Bearer 令牌 + `X-Acting-
  Membership-ID` 头组成，绝不取自请求体；请求体只携带 `membership_id`/`role`/`scope_organization_id`。
- **审计与业务同事务（不变式 1）**：授权 INSERT / 回收 UPDATE 与 `audit_events` 同一事务；审计失败即
  `errors.Join(ErrAuditUnavailable, err)` 整体回滚。拒绝路径也先提交 `deny` 审计再返回错误。审计
  action 为 `admin_grant`/`admin_revoke`，resource_type `admin_grant`。
- **错误映射全部复用既有类型（不新造）**：身份失效→403 `ErrInvalidIdentity`；非 group_admin/资源不可见
  →404 `ErrNotFound`；重复授权/锁死保护/目标非活动→409 `ErrConflict`；请求形状错→400
  `ErrInvalidRequest`。
- **零 go.mod 外依赖**：仅标准库与既有依赖（`pgx/v5`）。

遵循的不变式：

- **审计与业务同事务（不变式 1）**、**lock-then-recheck（不变式 2，`resolve` 后以新时间戳 recheck）**、
  **数据库层独立设防（不变式 3，未改迁移/约束）**、**fail-closed（不变式 4）**、**错误语义固定（不变式
  5）**：401 未认证；403 身份失效；404 隐藏无权资源；409 状态/重复/锁死冲突；400 无效请求；503
  服务/审计不可用。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/access/admin_grant.go` | `29b3a14b240bea2607006d190aac5d5c4868c0b813819cf9d3791a273efd9b40` | `RoleGroupAdmin`/`RoleOrganizationAdmin` 常量 + `GrantAdminRoleRequest` + `Service.GrantAdminRole`（校验形状→Begin→resolve+recheck→`g.all` 检查→目标会员 active+时间窗→org_admin 校验 scope 组织 active→查重→INSERT `gen_random_uuid()`→audit→Commit）+ `Service.RevokeAdminRole`（`g.all`→锁行查 role/status→last-admin 保护→UPDATE `status='revoked'`→audit）+ 辅助 `currentWindow`；返回新授权 UUID |
| `internal/access/admin_grant_test.go` | `6b390f9841c028a1fe4089666be2e13c75efbb83f5a94997e3a16a28eba38e45` | **集成测试（真实 PG，12 例）**：建 org_admin/group_admin 授权 + 审计；org_admin 拒（404）；零授权 sees-nothing；外来会员 ErrInvalidIdentity；4 种请求形状拒（坏 role/group_admin 带 scope/org_admin 缺 scope/空 membership）；缺会员/scope 组织拒；重复 active 授权拒（409）；回收成功 + 审计；回收最后一个 group_admin 拒（409）；org_admin 回收无下限；缺/已回收授权拒；非 group_admin 回收拒（404） |
| `internal/httpserver/admin.go` | `eca5f4fe3dde10361d7197ea8351d6dcee7cfe81d8e20800f7b30aa9ab9d016e` | `AdminService` 接口加 `GrantAdminRole`/`RevokeAdminRole`；路由 `POST /api/v1/admin/grants`（建，201+`{"id"}`）+ `POST /api/v1/admin/grants/{id}:revoke`（回收，204）；处理器 `grantAdminRole`/`revokeAdminGrant`（校验 `:revoke` 后缀 + UUID + 空体） |
| `internal/httpserver/admin_test.go` | `67436ffaed5d43c2d7b3202d1af481fa911bffaa012b9f798ffa9d1f1c5c2ae3` | `adminStub` 补 `grantRole`/`revokeRole` 字段+方法 + `testAdmin` 默认实现；新增 grants 路由测试：建授权 201 且身份/请求正确、坏体 400、服务错误映射、回收 204、坏路径/方法拒绝 |

数据流：管理员携本地/OIDC 令牌 + `X-Acting-Membership-ID` → `POST /api/v1/admin/grants`
`{"membership_id":"...","role":"group_admin|organization_admin","scope_organization_id":"..."}` →
`authenticateAdmin` 组 `TrustedIdentity` → `access.Service.GrantAdminRole` 授权 + 查重 + 落库 + 审计 →
201 `{"id":"<新授权 UUID>"}`。回收走 `POST /api/v1/admin/grants/{id}:revoke`（空体）→
`access.Service.RevokeAdminRole` → 204。被回收授权随即不再赋权（`resolve` 只认 active 授权）。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-10-admin-grants-20261208/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`。
Go 1.27.1 darwin/arm64；集成测试连一次性 PostgreSQL 16（`postgres:16-alpine`，127.0.0.1:55439，
独立容器 `im-p610-test`，未触碰机器上其它在跑的 compose 项目），测后已销毁。

- `gofmt -l`（四个交付文件）→ 无差异；`go build -mod=readonly ./...` → EXIT=0；
  `go vet -mod=readonly ./...` → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -run 'TestGrantAdminRole|TestRevokeAdminRole' ./internal/access/ -p 1 -v` → 12 例全
  PASS；`go test -count=1 -run TestAdmin ./internal/httpserver/ -v` → 全 PASS（含 5 个新增 grants 路由
  测试）；两者合计 38 例 PASS、0 FAIL（`02-unit-integration.log`）。
- `go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` →
  三包均 ok，EXIT=0；`go test -count=1 ./internal/compositeauth/... ./internal/localauth/...
  ./internal/localauthconfig/... ./internal/localauthhttp/... ./internal/localauthtoken/...` →
  五包均 ok，EXIT=0（`03-regression.log`），确认未波及既有凭据/权限/审计/本地认证包。
- `go build -mod=readonly ./...`（复跑）→ EXIT=0（`04-full-build.log`），全量构建无回归。

**httpserver 全量套件说明（非回归、非本增量门禁）**：按 AGENTS.md，依赖 Docker 夹具（Redis/S3/
ClamAV）的用例属集成门禁，裸 `go test ./...` 的历史基线失败不计回归；本增量对 `httpserver` 的改动
是**扩展**既有 `admin.go`（接口加两方法 + grants 路由）与对应测试，已用 `go build`/`go vet` +
隔离的 `-run TestAdmin` 全量验证 admin 路由，未改动任何其它 httpserver 路由，故不纳入串行回归的
具名门禁集。

夹具说明（非回归）：回归以 `-p 1` 串行跑，规避多包并发对同一库执行
`000001_group_foundation.up.sql` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）产生的目录
竞态（P6-04 已界定为历史基线，与本增量无关）。

## 3 不证明什么

- **不证明授权列表/查询面**：本增量只写 `admin_grants`（授予/回收），**不**提供「列出某会员/某组织的
  授权」的查询 API；当前授权状态只能经数据库观察。列表查询面属后续增量。
- **不证明引导/初始 group_admin 的 CLI 或迁移播种**：系统首个 `group_admin` 仍需既有迁移/人工播种；
  本增量只在「已存在 group_admin」之后提供授予/回收，并以防锁死保护最后一个。
- **不证明姓名/资料编辑**：不在本增量（P6-09 已界定）。
- **不证明审计查询/告警/留存**：`admin_grant`/`admin_revoke` 审计仍只**写入** `audit_events`。
- **不证明管理台 UI 与客户端对接**：本增量只有 HTTP API。
- **不证明 organization_admin 的细粒度能力边界**：本增量只授予/回收角色，`organization_admin` 在其它
  管理操作中的具体可见范围由既有 `resolve`/`managed` 逻辑决定，未在本增量扩展。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- **增量 11（候选）**：授权列表/查询 API（按会员/组织/角色列出 active 授权，分页）或任职/部门分配 API
  （设计方案 P-A2）或姓名/资料编辑 API。次序由用户决定。
- **后续加固**：审计查询/告警/留存；授权回收的级联影响提示（被回收者若为某操作唯一负责人）。
- 本增量 draft PR base=main `1477edb`；合并顺序由用户决定。