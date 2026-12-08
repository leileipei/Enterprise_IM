# 开发增量 P6-13 验收记录（部门分配终止 API：`POST /api/v1/admin/departments/{uuid}:end`）

2026-12-08 · 分支 `codex/p6-13-department-assignment-end-20261208`（base `ca9ad1f`，即 main 当前头；
P6-01～P6-12 已分别并入 main，本增量直接以 main 为基）·
**产品代码增量（一个新文件 + 一处接口/路由扩展 + 测试），无迁移**。承接「方案 B：本地身份提供方」
第十三增量，对应用户与权限管理中心设计方案的 **§8.2「任职/部门」** 与 **P-A2「任职/部门分配 API」**
中的**部门分配终止**部分：P6-12 补了「部门分配创建」，本增量补「部门分配终止」，使管理员能把某人
从某个部门移出，而**不必**连带终止其组织任职。

## 0 授权与范围说明

授权链：用户选定方案 B 并逐增量推进；P6-12（部门分配 API）合并后用户指示「继续」，即确认推进
P6-13。至此管理员可以建用户（P6-08）、改状态（P6-09）、授管理员角色（P6-10）、追加组织任职（P6-11）、
分配部门（P6-12），但**没有任何路径能把人从部门里移出去**——`user_departments` 的行只能被
`EndMembership` 顺带关闭，无法单独终止。本增量补上部门分配的终止操作，补全 P-A2 的部门侧关闭操作，
使「离职/调岗只换部门、不换组织」成为可表达的一等管理操作。

范围（本增量已定）：

- **新增 `internal/access/end_department_assignment.go`**：`Service.EndDepartmentAssignment` —— 关闭
  恰好一条部门分配（`effective_to=操作时刻`、`status='ended'`），落库与审计同事务；**不动父任职、
  不动同任职下的其它分配**。
- **扩展 `internal/httpserver/admin.go`**：`AdminService` 接口新增 `EndDepartmentAssignment`；新增
  `POST /api/v1/admin/departments/{uuid}:end`（**不接受请求体**），成功返回 204。

缺口与目的：组织任职有 `:end`（P6-06 起），部门分配却没有。没有它，「调岗到同组织另一部门」只能
靠先终止整条任职再重建，会连带清空该人的全部部门归属与历史区间；人员归属在系统内因此只有「加」
没有「减」，不可逆。

关键架构核实（决定本增量边界与实现）：

- **严格对齐既有约束与触发器（不变式 3，未改任何迁移）**：`user_departments` 的
  `CHECK (effective_to > effective_from)` 与 `user_departments_interval_contained` 触发器
  （`BEFORE INSERT OR UPDATE OF tenant_id,user_organization_id,organization_id,effective_from,
  effective_to`，要求部门区间 ⊆ 父任职区间）都在 `db/migrations/` 中，本增量**只改
  `effective_to` 与 `status`**，且新区间 `[effective_from, at]` 必然 ⊆ 原区间 ⊆ 父任职区间，
  因此不触碰任何约束语义，也无需放宽任何 CHECK/EXCLUDE/触发器。
- **同刻关闭不可表达 → 409 而非臆造时间戳**：`CHECK (effective_to > effective_from)` 意味着当
  `at == effective_from` 时无法把 `effective_to` 写成 `at`。本增量选择返回 `ErrConflict`（409）并
  在文档注释中固定该语义，而**不是**把 `effective_to` 写成 `effective_from + 1µs` 之类臆造值。
  该「同刻规则」与 `EndMembership` 对任职的既有规则（`!at.After(from)` → 409）一致，
  `EndMembership` 还有对应的 `future_department` 前置守卫（`effective_from >= at` → 409）。
  未开始的分配同样 409（`currentWindow(from, nil, at)` 在 `at.Before(from)` 时为假）。
- **锁序刻意安排，不引入死锁环**：本方法**只锁 `user_departments`，从不锁 `user_organizations`**。
  并发的 `EndMembership` 先锁父任职、再锁其下的分配行（`ORDER BY id`）；本方法的 UPDATE 带
  `status='active' AND effective_from < at AND (effective_to IS NULL OR effective_to > at)` 谓词，
  靠 EPQ 重读 WHERE，在父任职已被终止后自然匹配 0 行 → `ErrConflict`。二者不会互相等待。
- **业务写与审计同事务（不变式 1）**：UPDATE 与 `audit_events`
  （`action=department_end`、`resource_type=department`、`resource_id=分配 UUID`）同一事务；审计失败
  即 `errors.Join(ErrAuditUnavailable, err)` 整体回滚。拒绝路径（`deny`）也先提交 `deny` 审计再返回错误。
- **授权沿用既有模板**：与 `EndMembership` 同构——先 `SELECT ... FOR UPDATE` 锁目标行，再取操作时刻
  `at` 并 `resolve` 解析 `admin_grants`；锁等待后若 `s.currentTime()` 推进则**重取 `at` 并重新
  resolve**（lock-then-recheck，不变式 2）。分配所属组织须在授权范围（`g.allows`）内。部门分配终止
  不要求 `group_admin`，`organization_admin` 在其 scope 内即可。
- **错误顺序刻意安排**：身份（含空 `assignmentID` → `ErrInvalidIdentity`）→ Begin →
  `FOR UPDATE` 锁目标行 → 取 `at` → resolve → `ErrInvalidIdentity` 分支（记 deny 审计）→ recheck →
  读 `organization_id/status/effective_from/effective_to` → `pgx.ErrNoRows` → 404 `not_visible` →
  `!g.allows(org)` → 404 `not_visible`（**先于**状态检查，避免用状态码泄漏范围外资源的存在）→
  非 active / 不在窗口 / `!at.After(from)` → 409 `not_active` → UPDATE（带同样的 active+窗口谓词）→
  `RowsAffected != 1` → 409 `not_active` → audit → Commit。
  可见性（404）**先于**状态（409），与 `EndMembership` 一致，避免范围外资源的存在性被状态码区分。
- **允许关闭主职分配**：主职 EXCLUDE 只约束「同时存在两条重叠主职」，把一条主职改为 `ended`
  不会与任何行冲突，因此本增量不设主职限制（关闭是安全操作）。
- **不接受请求体**：与 `endAdminMembership` 完全一致——读 1 字节，非空即 400 `unexpected_body`。
  关闭操作的唯一参数是路径里的分配 UUID 与已验证身份，任何请求体字段都可能被误读为授权输入。
- **身份只来自已验证令牌**：`TrustedIdentity` 由 `authenticateAdmin` 从 Bearer 令牌 +
  `X-Acting-Membership-ID` 头组成，绝不取自路径或请求体。
- **零 go.mod 外依赖**：仅标准库与既有依赖（`pgx/v5`）。复用同包既有辅助
  `currentWindow`（`admin_grant.go`）与 `audit`/`deny`（`service.go`），未新增重复实现。

遵循的不变式：

- **审计与业务同事务（不变式 1）**、**lock-then-recheck（不变式 2，`resolve` 后以新时间戳 recheck）**、
  **数据库层独立设防（不变式 3，未改迁移/CHECK/EXCLUDE/触发器）**、
  **fail-closed（不变式 4）**、**错误语义固定（不变式 5）**：401 未认证；403 身份失效；
  404 隐藏无权资源；409 状态/区间冲突；400 无效请求；503 服务/审计不可用。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/access/end_department_assignment.go` | `543b21e242d7adf059aa0196fefe308f740876e282d3cd13df6414b579f8dc08` | `Service.EndDepartmentAssignment`（校验身份与目标非空→Begin→`FOR UPDATE` 锁分配行→取 `at`→resolve+recheck→读组织/状态/区间→可见性 404→`g.allows` 404→active+窗口+非同刻 409→带同谓词 UPDATE→`RowsAffected!=1` 409→audit→Commit）；**不写父任职、不写其它分配** |
| `internal/access/end_department_assignment_test.go` | `076ac86d6e1d8b60332a42994479684f98ce68e0c43fe4502396e434b30ab4f8` | **集成测试（真实 PG，13 例）**：关闭开放式分配（`status='ended'`、`effective_to=at`、父任职仍 active 且无 `effective_to`、1 条 allow 审计且 0 条 deny）；有界分配的 `effective_to` 被改写为操作时刻；org_admin 范围内可关；org_admin 范围外 404 + deny 审计且无 allow 审计；零授权 sees-nothing；行动会员无效 → `ErrInvalidIdentity`（记 1 条 deny）且空目标不额外记审计；未知/外租户分配 404（2 条 deny）；重复关闭 409（1 allow + 1 deny）；已 `ended` 的分配 409；未开始的分配 409；**恰在 `effective_from` 同刻关闭 409 且行未被修改**；关闭一条不影响同任职下另一条（该条仍 `active` 且无 `effective_to`，任职下仍 2 行）；交叉验证 `EndMembership` 仍会连带关闭其下分配而不影响无关任职的分配 |
| `internal/httpserver/admin.go` | `03835b6f0463ef985f729e14882bf153d322efa59af9a66a7408f7e8230dd5ad` | `AdminService` 接口加 `EndDepartmentAssignment`；路由 `strings.HasPrefix("/api/v1/admin/departments/")` 分支置于 `/api/v1/admin/departments` 精确匹配之后（非 POST → `Allow: POST` + 405）；处理器 `endAdminDepartment`（含 `/` → 404、无 `:end` 后缀 → 404、非 UUID → 400 `invalid_id`、有请求体 → 400 `unexpected_body`），成功 204 + `Cache-Control: no-store` |
| `internal/httpserver/admin_test.go` | `d1b33dd33490ffd22aeff9a35f119c2f6b43bc202c628f93156b4f895ffb3ca4` | `adminStub` 补 `endDepartment` 字段+方法 + `testAdmin` 默认实现；新增 4 个路由测试 `TestAdminEndDepartmentAssignment*`：204 且身份/目标正确、坏目标与坏体（非 UUID→400、无 `:end`→404、带体→400、含子路径→404）、服务错误映射（403/404/409/503 且不泄漏内部消息）、非 POST 方法拒（405） |

数据流：管理员携本地/OIDC 令牌 + `X-Acting-Membership-ID` →
`POST /api/v1/admin/departments/{user_departments-uuid}:end`（无请求体）→ `authenticateAdmin`
组 `TrustedIdentity` → `access.Service.EndDepartmentAssignment` 锁行 + 授权 + 状态/区间校验 +
UPDATE + 审计 → 204 空响应。被关闭的分配 `status='ended'`、`effective_to=操作时刻`；其父
`user_organizations` 行与同任职下其它 `user_departments` 行**逐字节不变**。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-13-department-assignment-end-20261208/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`。
Go 1.27.1 darwin/arm64；集成测试连一次性 PostgreSQL 16（`postgres:16-alpine`，127.0.0.1:55442，
独立容器 `im-p613-test`，未触碰机器上其它在跑的 compose 项目），测后已销毁。

- `gofmt -l`（四个交付文件）→ 无差异；`go build -mod=readonly ./...` → EXIT=0；
  `go vet -mod=readonly ./...` → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -run 'TestEndDepartmentAssignment|TestEndMembershipEndsDepartmentAssignments'
  ./internal/access/ -p 1 -v` → 13 例全 PASS；`go test -count=1 -run TestAdmin
  ./internal/httpserver/ -v` → 全 PASS（含 4 个新增 departments `:end` 路由测试）；
  两者合计 **51 例 PASS、0 FAIL**（`02-unit-integration.log`）。
- `go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` →
  三包均 ok，EXIT=0；`go test -count=1 -p 1 ./internal/compositeauth/... ./internal/localauth/...
  ./internal/localauthconfig/... ./internal/localauthhttp/... ./internal/localauthtoken/...` →
  五包均 ok，EXIT=0（`03-regression.log`），确认未波及既有凭据/权限/审计/本地认证包。
- `go build -mod=readonly ./...` + `go vet -mod=readonly ./...`（交付物复跑）→ 均 EXIT=0
  （`04-full-build.log`），全量构建与静态检查无回归。

**httpserver 全量套件说明（非回归、非本增量门禁）**：按 AGENTS.md，依赖 Docker 夹具（Redis/S3/
ClamAV）的用例属集成门禁，裸 `go test ./...` 的历史基线失败不计回归；本增量对 `httpserver` 的改动
是**扩展**既有 `admin.go`（接口加一方法 + `/api/v1/admin/departments/` 前缀路由）与对应测试，
已用 `go build`/`go vet` + 隔离的 `-run TestAdmin` 全量（38 例）验证 admin 路由，未改动任何其它
httpserver 路由，故不纳入串行回归的具名门禁集。既有 `TestAdminRejectsInvalidTargetsAndBody`
（含 `POST /api/v1/admin/memberships/{id}` 无 `:end` → 404 的断言）与 memberships/departments
创建系列路由测试在加新前缀路由后仍全 PASS，`/api/v1/admin/memberships*` 与
`POST /api/v1/admin/departments`（创建）未被误伤——前缀分支置于精确匹配分支之后，GET/PUT/DELETE/PATCH
落到新分支的 405，创建路径不受影响。

夹具说明（非回归）：回归以 `-p 1` 串行跑，规避多包并发对同一库执行
`000001_group_foundation.up.sql` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）产生的目录
竞态（P6-04 已界定为历史基线，与本增量无关）。

失败尝试记录（不覆盖，如实记述）：

- **首轮集成测试 13 例中 8 例失败**。两类原因，均非产品代码缺陷但改变了测试设计：
  1. `membership state conflict`（6 例）——测试在同一固定时钟 `fixedTime` 下「先分配、立刻终止」，
     而 `AssignDepartment` 把 `effective_from` 写成操作时刻，于是 `at == effective_from`，撞上
     `CHECK (effective_to > effective_from)` 对应的应用层 409。修法是引入 `endService(conn)`
     （时钟推进到 `fixedTime+1h`）执行终止调用，并**额外新增一例**
     `TestEndDepartmentAssignmentRefusesCloseAtStartInstant` 把同刻关闭的 409 语义固定下来
     （断言行未被修改、无 allow 审计）。同刻 409 是刻意保留的产品语义，不是被绕过的缺陷。
  2. `resource not found`（2 例）——测试设计错误：范围外用例试图用 `organization_admin`（scope=orgA）
     去 `AssignDepartment` 一条 orgA2 的分配，而创建本身就被 404 挡掉（P6-12 的既有语义），因此
     改为直接用种子 SQL 插入 orgA2 分配再终止；「兄弟分配」用例试图分配停用部门
     `depDisabledID` 作为第二条，同样被创建侧 404 挡掉，改为在种子里新增一个 orgA 的**启用**部门。
- **第二轮 2 例失败**：`TestEndDepartmentAssignmentLeavesSiblingsIntact` 断言
  `count(*) WHERE tenant_id=tenantA` 得 4 而非 2——种子辅助已为同一租户插入了未来起始分配与
  orgA2 分配，计数范围过宽；改为按 `user_organization_id=personM` 计数。
  `TestEndMembershipEndsDepartmentAssignments` 的 `AssignDepartment` 报
  `membership state conflict`——`deptBoundedMemberID` 的父任职在 `fixedTime+48h` 结束，开放式部门
  分配不被父区间包含（P6-12 已固定的语义）；改为给出 `effective_to=fixedTime+24h` 的有界分配。
  修正后 13 例全 PASS。
- 上述三轮的中间日志未逐一单独归档，此处如实记述失败次数与原因；最终归档的
  `02-unit-integration.log` 只含修正后的通过运行。

## 3 不证明什么

- **不证明部门分配的重启或改期**：本增量只关闭。被关闭的分配无法「重开」；重新分配同一部门需要
  一段与原区间不重叠的新区间（受 EXCLUDE 约束），属独立增量谨慎处理。
- **不证明 `effective_to` 的事前改期或区间收窄/延长**：本增量把 `effective_to` 固定写成操作时刻，
  不接受调用方指定；延长已关闭的区间也不被支持。
- **不证明暂停语义**：`user_departments.status` 的 `'suspended'` 不在本增量（且该列的 CHECK 当前
  只允许 `active`/`ended`，引入暂停需要迁移，超出本增量）。
- **不证明主职部门设定/转移**：本增量可以关闭一条主职分配，但**不能**把某条分配升为主职、或转移
  主职部门（须先终止既有主职，主职 EXCLUDE 禁止两条重叠主职），属独立增量。
- **不证明级联到父任职的反向影响**：关闭部门**不**终止父任职（已在测试中固定：父任职仍 `active`
  且 `effective_to IS NULL`）；反向的「终止任职连带关闭其下分配」是 `EndMembership` 的既有行为，
  本增量只作交叉验证，不重新定义它。
- **不证明并发竞态路径**：本增量的 13 例是单连接串行测试，**未构造真实并发写入**去触发
  EPQ 重读匹配 0 行的分支，也未构造两个管理员同时关闭同一条分配的竞态；锁序论证（本方法不锁
  `user_organizations`，故与 `EndMembership` 无死锁环）来自代码审查与既有 EXCLUDE/触发器的同构
  实现，数据库层设防本身由 000001 迁移测试覆盖。
- **不证明部门本身的 CRUD**：`departments` 的新建/改名/停用/父子层级维护不在本增量，测试中的部门
  由种子 SQL 直接插入。
- **不证明按部门反查人员的查询面**：本增量只有写入侧；`GetManagedPerson` 已返回 `Departments`，
  但无「某部门下的在职人员列表」端点。
- **不证明跨组织/跨租户的可写性**：外租户分配一律 `ErrNotFound`（隐藏），本增量不提供任何跨租户
  关闭能力。
- **不证明管理台 UI 与客户端对接**：本增量只有 HTTP API。
- **不证明审计查询/告警/留存**：`department_end` 审计仍只**写入** `audit_events`。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- **增量 14（候选）**：主职部门/主职任职设定 API（须先终止既有主职，涉及主职 EXCLUDE 的谨慎处理）
  或部门 CRUD API（`departments` 的创建/改名/停用）或按部门反查人员列表查询面。次序由用户决定。
- **后续加固**：任职/分配编辑改期 API（含 `effective_to` 的事前指定与延长）；姓名/资料编辑 API；
  审计查询/告警/留存；P-A4 引导 CLI（首个 group_admin 的受控一次性引导）。