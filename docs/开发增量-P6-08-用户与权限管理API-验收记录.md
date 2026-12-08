# 开发增量 P6-08 验收记录（用户与权限管理 API）

2026-12-08 · 分支 `codex/p6-08-user-admin-api-20261208`（base `5e8f887`，即 main 当前头；
P6-01～P6-07 已分别并入 main，本增量直接以 main 为基）·
**产品代码增量（一个新文件 + 一处接口/路由扩展 + 测试），无迁移**。承接「方案 B：本地身份提供方」
第八增量。

## 0 授权与范围说明

授权链：用户选定方案 B 并逐增量推进；P6-07（本地身份提供方接线）合并后用户指示「继续」，
即确认推进 P6-08 = **用户与权限管理 API**：把已存在的 `access.Service` 凭据操作暴露成 HTTP，
并新增「管理员在系统中新建用户」的能力，使**管理员能在系统内建用户、管理用户信息、用户用本地
口令登录**，且不依赖外部 OIDC。

范围（本增量已定）：

- **新增 `internal/access/create_user.go`**：`Service.CreateUser` —— 管理员在指定组织下新建一个
  用户（含唯一主任职、可选初始口令凭据），授权解析 + 业务写 + 审计同事务。
- **扩展 `internal/httpserver/admin.go`**：`AdminService` 接口新增 `CreateUser` / `SetUserPassword` /
  `DisableUserCredential`；users 路径支持 `GET`（搜索）+ `POST`（新建），新增子路径
  `POST /api/v1/admin/users/{id}/password`（设置/重置口令）与
  `POST /api/v1/admin/users/{id}/credential:disable`（禁用凭据）；`writeServiceError` 新增错误映射。

缺口与目的：P6-01～P6-07 已能存凭据、判认证、跑锁定状态机、签发/校验本地令牌、写登录审计、提供
登录端点并完成接线，凭据的 `SetUserPassword`/`DisableUserCredential` 也已在 `access.Service` 落地，
但**新建用户没有任何 HTTP 入口，凭据操作也未暴露成 HTTP**——管理员无法在系统内建用户。本增量补上
「用户与权限管理 API」这一环，是让用户与权限「在系统内自治」的关键一步。

关键架构核实（决定本增量边界与实现）：

- **复用既有授权模型，不新造**：`CreateUser` 沿用 `internal/access` 的 `resolve()`（解析
  `admin_grants`：`group_admin`=all、`organization_admin`=scoped）与 `g.allows(orgID)` 范围判定，
  以及 `end_membership.go` 的「Begin→resolve→lock-then-recheck→检查→audit→Commit」模板。新代码与
  既有管理写同构，不引入第二套授权语义。
- **业务写与审计同事务（不变式 1）**：`users` 插入、`user_organizations` 插入、可选
  `user_credentials` 插入、`audit_events` 记录在同一事务；审计失败即 `errors.Join(ErrAuditUnavailable,
  err)` 整体回滚，不存在「用户建成但审计缺失」的路径。
- **密码哈希在事务外**：`credential.HashPassword`（PBKDF2）在 `Begin` 之前完成，避免耗时哈希持有行锁；
  事务内只做插入。口令长度下限 `MinPasswordLength=10` 复用 P6-01 常量，过短返回 `ErrPasswordTooShort`。
- **fail-closed 与资源隐藏（不变式 4/5）**：目标组织必须 `status='active'` 且落在行动者授权范围内，
  否则 `deny(...)` 提交一条 `outcome=deny` 审计后返回 `ErrNotFound`（隐藏无权资源，不泄露存在性）。
  行动会员本身无效（冻结用户/外来会员）→ `ErrInvalidIdentity`；有效但**零授权**会员看到空范围，
  任何组织都不可见 → 同样 `ErrNotFound`。工号在租户内重复 → `ErrEmployeeNoTaken`（先查后插，唯一约束
  `UNIQUE(tenant_id, global_employee_no)` 作并发兜底，23505 亦映射为同错误）。
- **身份只来自已验证令牌**：HTTP 层的 `TrustedIdentity` 由 `authenticateAdmin` 从 Bearer 令牌取
  TenantID/UserID + `X-Acting-Membership-ID` 头组成（`internal/httpserver/admin.go` 既有逻辑），
  **绝不**取自请求体；`createAdminUserRequest` 只携带组织/工号/姓名/职称/初始口令，租户与行动者身份
  始终来自验证侧。新路由搭在已接线的 `HandlerWithAdmin` 上，`cmd/im-api/main.go` 无需改动。
- **零 go.mod 外依赖**：仅用标准库与既有依赖（`pgx/v5` 的 `pgconn.PgError` 判 23505、
  `internal/credential` 哈希）。未新增迁移，未触任何 CHECK/EXCLUDE/触发器。
- **数据不出境**：测试身份全部虚构；本记录与归档不含任何真实口令、令牌或人员数据。

遵循的不变式：

- **审计与业务同事务（不变式 1）**：`CreateUser` 的审计失败即整体回滚；拒绝路径（`deny`）也先提交
  审计再返回错误。
- **lock-then-recheck（不变式 2）**：`resolve` 可能等待并发授权更新，之后用新时间戳重新 `resolve`
  再检查，与既有管理写一致。
- **数据库层独立设防（不变式 3）**：本增量**未改任何迁移**；唯一约束与状态 CHECK 均为既有。
- **fail-closed（不变式 4）**：管理路由仅在 `HandlerWithAdmin` 提供真实认证器与服务时挂载；未新增
  「默认开启」的路径。
- **错误语义固定（不变式 5）**：401 未认证；403 身份失效；404 隐藏无权资源/未知路径；409 工号冲突；
  400 无效请求/口令过短；503 服务/审计不可用。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/access/create_user.go` | `95effc9ca4624bf1e2afda42a515818b0dd8cdf7b027a162603a73b0a9f03836` | `CreateUserRequest` + `Service.CreateUser`（校验→事务外哈希→Begin→resolve+recheck→组织 active+范围校验→工号占用校验→`users`/`user_organizations`/可选 `user_credentials` 插入→audit→Commit）；新错误 `ErrInvalidRequest`/`ErrEmployeeNoTaken`；`isUniqueViolation`（pgconn 23505） |
| `internal/access/create_user_test.go` | `4d13033e3755cbb1ec7162b4c5c03d4714eba9697d74dd1940405af7f939f22f` | **集成测试（真实 PG，8 例）**：建用户落 users+主任职+可验证口令凭据+1 条 allow 审计；无口令则不建凭据；scoped 管理员范围内可建/范围外拒；零授权会员 sees-nothing（ErrNotFound）；外来会员 ErrInvalidIdentity；工号冲突 ErrEmployeeNoTaken；未知组织 ErrNotFound；口令过短/缺字段拒绝 |
| `internal/httpserver/admin.go` | `99dec652210defc34dc634a0c21d0c1b392cf034194d4307bdecf9d1fcf22d6b` | `AdminService` 接口加 `CreateUser`/`SetUserPassword`/`DisableUserCredential`；users 路径 GET+POST 分发；`createAdminUser`/`dispatchAdminUserAction`（`password`、`credential:disable`）/`setAdminPassword`/`disableAdminCredential`/`readJSONBody`；`writeServiceError` 加 `ErrInvalidRequest`→400、`ErrPasswordTooShort`→400、`ErrEmployeeNoTaken`→409 |
| `internal/httpserver/admin_test.go` | `2e5015c4fc18b0c09cd552c0368b71e5eff4b7f1446e479b9d67b15fa747209c` | `adminStub` 补三个新方法 + `testAdmin` 默认实现；新增路由测试：建用户 201 且身份/请求正确、无效请求体 400、服务错误映射（403/404/400/400/409）、设置口令 204、禁用凭据 204、动作路由坏路径/错方法拒绝；同步既有两处方法断言（POST 现为合法建用户路由） |

数据流：管理员携本地/OIDC 令牌 + `X-Acting-Membership-ID` → `POST /api/v1/admin/users`
`{organization_id, employee_no, display_name, title, initial_password}` → `authenticateAdmin` 组
`TrustedIdentity` → `access.Service.CreateUser` 授权 + 落库 + 审计 → 201 `{id}`。随后管理员可用
`POST /api/v1/admin/users/{id}/password` 设置/重置口令、`POST /api/v1/admin/users/{id}/credential:disable`
禁用凭据；新用户即可用本地口令走 P6-06/P6-07 的登录链路。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-08-user-admin-api-20261208/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`。
Go 1.27.1 darwin/arm64；集成测试连一次性 PostgreSQL 16（`postgres:16-alpine`，127.0.0.1:55437，
独立容器，未触碰机器上其它在跑的 compose 项目），测后已销毁。

- `gofmt -l`（四个交付文件）→ 无差异；`go build -mod=readonly ./...` → EXIT=0；
  `go vet -mod=readonly ./internal/access/... ./internal/httpserver/...` → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -run TestCreateUser ./internal/access/ -p 1 -v` → 8 例全 PASS；
  `go test -count=1 -run TestAdmin ./internal/httpserver/ -v` → 全 PASS
  （`02-unit-integration.log`）。
- `go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` →
  三包均 ok，EXIT=0；`go test -count=1 ./internal/compositeauth/... ./internal/localauth/...
  ./internal/localauthconfig/... ./internal/localauthhttp/... ./internal/localauthtoken/...` →
  五包均 ok，EXIT=0（`03-regression.log`），确认未波及既有凭据/权限/审计/本地认证包。
- `go build -mod=readonly ./...` + `go vet -mod=readonly ./...`（复跑）→ 均 EXIT=0
  （`04-full-build.log`），全量构建无回归。

**httpserver 全量套件说明（非回归、非本增量门禁）**：按 AGENTS.md，依赖 Docker 夹具（Redis/S3/
ClamAV）的用例属集成门禁，裸 `go test ./...` 的历史基线失败不计回归；本增量对 `httpserver` 的改动
是**扩展**既有 `admin.go`（接口加方法 + 路由分发）与对应测试，已用 `go build`/`go vet` + 隔离的
`-run TestAdmin` 全量验证 admin 路由，未改动任何其它 httpserver 路由，故不纳入串行回归的具名门禁集。

夹具说明（非回归）：回归以 `-p 1` 串行跑，规避多包并发对同一库执行
`000001_group_foundation.up.sql` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）产生的目录
竞态（P6-04 已界定为历史基线，与本增量无关）。

## 3 不证明什么

- **不证明多任职/部门分配/角色分配 API**：`CreateUser` 只建**单个**主任职；同一用户加入多组织、
  部门（departments）分配、`admin_grants` 角色授予/回收的 HTTP API **不在本增量**（后续）。
- **不证明组织/法人创建**：目标组织（organizations）与法人（legal_entities）须预先存在；组织创建/
  停用的 API 不在本增量。
- **不证明用户停用/删除与信息查询面**：本增量提供「建用户 + 设置/禁用口令」；用户状态流转
  （suspend/depart）、用户列表/详情的**写**操作、按条件分页的管理查询面未在本增量扩展。
- **不证明口令策略**：仅长度下限（`MinPasswordLength=10`）；复杂度、过期轮换、历史口令、强制改密
  属后续。
- **不证明管理台 UI**：本增量只有 HTTP API；管理台界面不在本增量。
- **不证明审计查询/告警/留存**：`user_create` 与凭据操作审计仍只**写入** `audit_events`；查询面/
  告警/留存未实现。
- **不证明四平台客户端已对接**：客户端改造与端到端真机验证不在本增量。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- **增量 9（候选）**：多任职与部门分配 API、`admin_grants` 角色授予/回收 API、组织创建/停用 API、
  用户状态流转（停用/离职）与分页查询面；或转入管理台 UI 与客户端对接。具体次序由用户决定。
- **后续加固**：口令复杂度/轮换/历史；per-IP 管理操作限流；审计查询/告警/留存；公钥环分发与密钥
  轮换（承 P6-07）。
- 本增量 draft PR base=main `5e8f887`；合并顺序由用户决定。