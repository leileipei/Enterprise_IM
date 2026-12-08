# 开发增量 P6-15 验收记录（部门停用 API：`POST /api/v1/admin/departments/{uuid}:disable`）

2026-12-09 · 分支 `codex/p6-15-department-disable-20261209`（base `d26b40c`，即 main 当前头；
P6-01～P6-14 已分别并入 main，本增量直接以 main 为基）·
**产品代码增量（一个新文件 + 一处接口/路由扩展 + 测试），无迁移**。承接「方案 B：本地身份提供方」
第十五增量，对应用户与权限管理中心设计方案的 **§8.2「任职/部门」** 与 **P-A2「任职/部门分配 API」**
中的**部门生命周期收敛**部分：P6-14 补了「部门创建」，本增量补「部门停用」，使部门可以被退役 ——
退役后的部门不能再被 `AssignDepartment` 指名。

## 0 授权与范围说明

授权链：用户选定方案 B 并逐增量推进；P6-14（部门创建 API）合并后用户指示「继续直到全部完成」，
即确认按既定次序推进。至此管理员可以建部门（P6-14）、往部门里放人（P6-12）、把人移出部门（P6-13），
但**部门一旦建出就只能永久 active**：没有任何路径能把它退役，撤销一个部门只能靠直接改库。
本增量补上停用操作。

> **次序调整说明（如实记述）**：本增量原计划做「部门改名 API」。实现前核实路由时发现，
> 改名走 RESTful 的 `PATCH /api/v1/admin/departments/{uuid}` 会改动
> `/api/v1/admin/departments/` 前缀分支的 `Allow` 头（当前固定 `POST`），而该头已被既有门禁
> `TestAdminEndDepartmentAssignmentRejectsBadMethods` 断言为 `"POST"`；按 AGENTS.md「不得修改既有
> 门禁测试的名称、断言语义」，改 `Allow` 会牵动既有断言。因此**先做完全贴合既有动作后缀约定
> （`:end`/`:revoke`）、零路由冲突的停用**，改名留待后续单独决策 `PATCH` 还是 `:rename`。
> 分支名随之从 `…department-rename…` 改为 `…department-disable…`，未推送过旧名分支。

范围（本增量已定）：

- **新增 `internal/access/disable_department.go`**：`Service.DisableDepartment` —— 把部门置为
  `status='disabled'`，落库与审计同事务；**部门仍有未关闭的分配时拒绝（ErrConflict），不级联**。
- **扩展 `internal/httpserver/admin.go`**：`AdminService` 接口新增 `DisableDepartment`；新增
  `POST /api/v1/admin/departments/{uuid}:disable`（**不接受请求体**），成功返回 204。
  原 `endAdminDepartment` 重构为动作分派器 `adminDepartmentAction`，`:end` 与 `:disable` 共用
  「无请求体 + 路径取 id」的校验骨架，各自调用对应服务方法。

缺口与目的：没有停用，组织树只会长不会收；部门误建或团队撤销后无法在系统内表达，管理员只能
把人不一个个移出（且移出后部门仍挂着，仍可被继续分配）。

关键架构核实（决定本增量边界与实现）：

- **不改任何迁移（不变式 3）**：`departments.status` 的 `CHECK (status IN ('active','disabled'))`
  与 `user_departments` 的外键/EXCLUDE 全部已在 `db/migrations/` 中，本增量只是**写入方**。
  停用不触碰 `parent_id`，因此不会触发 `reject_organization_cycle` 防环触发器，也不涉及任何区间约束。
- **有未关闭分配时拒绝，而非级联**（本增量最重要的语义决定）：只要存在
  `status <> 'ended'` 且区间尚未闭合（`effective_to IS NULL OR effective_to > at`）的
  `user_departments` 行，就返回 `ErrConflict`（409，deny 原因 `open_assignments`）。理由有两条：
  1. 级联会去改写 `user_departments`，等于把「退役部门」和「终止分配」两个语义塞进一次调用；
     P6-13 已经固定了「终止分配不动组织」的单向边界，反向级联会破坏它。
  2. 级联会**静默改动在职人员的归属历史**，而调用方只表示「我要停用这个部门」。
     管理员的正确顺序是先 `EndDepartmentAssignment` 逐条关闭，再停用部门 —— 两步都可审计。
  「未关闭」覆盖三种情况，均有测试固定：**当前生效的分配**、**未来才开始的分配**
  （停用会把它搁死）、以及 **`suspended` 行**（`status` 的 CHECK 允许 `suspended`，它虽已惰性化
  但仍未 `ended`，仍在引用该部门；只有 `ended` 才算历史上已关闭）。
- **锁序刻意安排，不引入死锁环**：本方法 `SELECT … FOR UPDATE OF d` **只锁 `departments`**，
  用 `JOIN organizations` 在同一语句里读组织状态，但 `FOR UPDATE OF d` 限定锁只落在 `d` 上，
  **不锁 `organizations`**。其它管理写（`SetUserStatus` 锁 `users`、`EndMembership` 锁
  `user_organizations`、`AssignDepartment` 不锁行）都不以「先 `departments` 后别的」的顺序取锁，
  因此不存在互相等待的环。
- **lock-then-recheck（不变式 2）**：`resolve` 之后若 `s.currentTime()` 推进则**重取 `at` 并重新
  resolve**；随后 `FOR UPDATE OF d` 在该锁下重读部门与组织的当前状态，UPDATE 再带
  `status='active'` 谓词并要求 `RowsAffected() == 1`，因此并发停用不会双写审计。
- **业务写与审计同事务（不变式 1）**：UPDATE 与 `audit_events`
  （`action=department_disable`、`resource_type=department`、`resource_id=部门 UUID`）同一事务；
  审计失败即 `errors.Join(ErrAuditUnavailable, err)` 整体回滚。所有拒绝路径也先落 `deny` 审计
  再返回错误，因此每次被拒的停用都留下可查的痕迹。
- **可见性 404 先于状态 409**：先判 `g.allows(organizationID)`，范围外一律 `ErrNotFound`
  （404 `org_not_visible`），**之后**才判部门/组织状态；因此状态码不会泄漏范围外部门是否存在。
  未知部门与外租户部门同为 404（查询带 `tenant_id` 谓词，外租户天然 NoRows）。
- **非幂等：重复停用 409**：部门已是 `disabled` 时返回 `ErrConflict`（deny 原因 `not_active`），
  与 `SetUserStatus` 拒绝「迁到当前状态」的同款语义 —— 调用方必须是有意的，no-op 不算成功。
- **组织停用则部门不可停**：组织 `status <> 'active'` 时返回 409 `org_not_active`，与 P6-14
  创建侧「组织必须 active」对称，避免在系统视为停用的组织里继续改动其部门。
- **不接受请求体**：与 `:end` 完全一致 —— 读 1 字节，非空即 400 `unexpected_body`。停用的唯一
  参数是路径里的部门 UUID 与已验证身份。
- **身份只来自已验证令牌**：`TrustedIdentity` 由 `authenticateAdmin` 从 Bearer 令牌 +
  `X-Acting-Membership-ID` 头组成，绝不取自路径或请求体；租户取 `id.TenantID`。
- **不要求 `group_admin`**：`organization_admin` 在其 scope 覆盖该部门所属组织时即可停用。
- **零 go.mod 外依赖**：仅标准库与既有依赖（`pgx/v5`）。复用同包既有 `resolve`/`audit`/`deny`。

遵循的不变式：

- **审计与业务同事务（不变式 1）**、**lock-then-recheck（不变式 2）**、
  **数据库层独立设防（不变式 3，未改迁移/CHECK/EXCLUDE/触发器）**、**fail-closed（不变式 4）**、
  **错误语义固定（不变式 5）**：401 未认证；403 身份失效；404 隐藏无权资源；409 状态冲突；
  400 无效请求；503 服务/审计不可用。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/access/disable_department.go` | `86da4c68a985da1d682ade91962ea09fb0708f6db57204f6a523117ebc95571f` | `Service.DisableDepartment`（校验身份与目标非空→Begin→取 `at`→resolve+recheck→`g.empty()` 404→`FOR UPDATE OF d` 联表读部门与组织状态→NoRows 404→`g.allows` 404 `org_not_visible`→部门非 active 409 `not_active`→组织非 active 409 `org_not_active`→存在未关闭分配 409 `open_assignments`→带 `status='active'` 谓词 UPDATE→`RowsAffected!=1` 409→audit `department_disable`→Commit） |
| `internal/access/disable_department_test.go` | `37e759337778db230e3c021afbf7bf59ffa91e2993bb983d1d636d9e5ca88eb4` | **集成测试（真实 PG，14 例）**：停用无分配的部门（`status='disabled'`、组织行不变、不凭空长出父部门、1 allow + 0 deny）；**当前生效分配 → 409 且分配行逐字节未被改写**；**未来起始的分配 → 409**；**`suspended` 分配 → 409**；`ended` 分配不阻塞停用；**停用不改子部门的 `parent_id` 也不改其状态**；**停用后 `AssignDepartment` 指向该部门被 404 拒**（停用的产品价值）；org_admin 范围内可停；org_admin 范围外 404 + 无 allow 审计且状态未变；零授权 sees-nothing；6 种坏身份/坏目标 → `ErrInvalidIdentity` 且无 allow 审计；未知与外租户部门均 404；已停用部门重复停用 409（含「连停两次」）且只有 1 条 allow；停用组织下的部门 409 `org_not_active` |
| `internal/httpserver/admin.go` | `ddb4c5a6dc2020079b153053a408c895c830c073ace206618ca2a576f6dc4e2d` | `AdminService` 接口加 `DisableDepartment`；`endAdminDepartment` 重构为 `adminDepartmentAction` 动作分派器（含 `/` → 404；`:end`/`:disable` → 取 id，非 UUID → 400 `invalid_id`，有请求体 → 400 `unexpected_body`；其它后缀 → 404；成功 204 + `Cache-Control: no-store`）；路由分支改为调用分派器，**`Allow: POST` 保持不变**，故既有 405 门禁断言未被触碰 |
| `internal/httpserver/admin_test.go` | `b12accb4a897324ad54a2338204c22cdd5d4a3e2f4cdd9f2713f4fd52aae712e` | `adminStub` 补 `disableDepartment` 字段 + 方法 + `testAdmin` 默认实现；新增 4 个路由测试：`TestAdminDisableDepartmentUsesVerifiedIdentity`（204 + 空响应体 + `no-store` + 身份/目标逐项核对）、`...RejectsInvalidTargetsAndBody`（6 例：非 UUID → 400、无后缀 → 404、`:retire` → 404、`:disable:extra` → 404、`:disable/extra` → 404、带体 → 400）、`...MapsServiceErrors`（403/404/409/503 且不泄漏内部消息）、`...RejectsBadMethods`（GET/PUT/DELETE/PATCH → 405 + `Allow: POST`） |

数据流：管理员携本地/OIDC 令牌 + `X-Acting-Membership-ID` →
`POST /api/v1/admin/departments/{departments-uuid}:disable`（无请求体）→ `authenticateAdmin`
组 `TrustedIdentity` → `access.Service.DisableDepartment` 锁行 + 授权 + 状态/未关闭分配校验 +
UPDATE + 审计 → 204 空响应。被停用的部门 `status='disabled'`；其 `parent_id`/`code`/`name`、
组织行、以及任何 `user_organizations`/`user_departments` 行**逐字节不变**（已在测试中固定）。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-15-department-disable-20261209/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`。
Go 1.27.1 darwin/arm64；集成测试连一次性 PostgreSQL 16.14（`postgres:16-alpine`，127.0.0.1:55443，
独立容器 `im-p615-test`，`btree_gist 1.7`；建容器前确认端口未被占用），测后已销毁。

- `gofmt -l`（四个交付文件）→ 无差异；`go build -mod=readonly ./internal/access/ ./internal/httpserver/` →
  EXIT=0；`go vet -mod=readonly` 同两包 → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -run 'TestDisableDepartment' ./internal/access/ -p 1 -v` → **14 例全 PASS**；
  `go test -count=1 -run TestAdmin ./internal/httpserver/ -v` → **48 例全 PASS**（44 既有 + 4 新增）；
  合计 **62 例 PASS、0 FAIL**（`02-unit-integration.log`）。
- `go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` →
  三包均 ok，EXIT=0（`03-regression.log` 批 1）；复合/本地认证链五包 → 五包均 ok，EXIT=0（批 2）；
  `go test -count=1 -p 1 ./internal/httpserver/...` → 整包 ok，EXIT=0（批 3）。
- `go build -mod=readonly ./...` + `go vet -mod=readonly ./...`（全量复跑）→ 均 EXIT=0
  （`04-full-build.log`）。

**既有 gofmt 偏差说明（非本增量引入）**：`gofmt -l ./internal/access/ ./internal/httpserver/` 另列出
`internal/access/credential.go`、`internal/access/credential_test.go`、`internal/httpserver/metrics.go`、
`internal/httpserver/metrics_test.go` 四个文件。`git diff --name-only HEAD` 对其中两个产品文件为空，
即它们在 main 上就是未格式化状态，本增量未触碰，故**不在本增量内格式化**（避免把无关改动混进
交付 diff），仅在此如实记录。

夹具说明（非回归）：回归以 `-p 1` 串行跑，规避多包并发对同一库执行
`000001_group_foundation.up.sql` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）产生的目录
竞态（P6-04 已界定为历史基线，与本增量无关）。本增量新增门禁全部落在
`-run 'TestDisableDepartment'` 与 `-run TestAdmin` 两个具名集合内，未改动任何既有门禁测试的名称、
断言语义或容器登记方式。

失败尝试记录（不覆盖，如实记述）：

- **首轮 5 例失败，全为测试种子写错，产品代码无缺陷**：
  1. `invalid input syntax for type timestamp with time zone: "NULL"`（3 例）——
     `seedDepartmentAssignment` 把 `to` 当**原始 SQL 片段**传（`"'2026-09-01'"`、`"NULL"`），
     但它实际是 `$7` 的**绑定参数**，于是字符串 `"NULL"` 被送去转 timestamptz。
     修法：签名改为 `seedDepartmentAssignment(t, conn, status, from string, to *string)`，
     两个边界都作为 timestamptz 参数绑定，`nil` 表示开放式区间，并加 `tsPtr` 辅助装箱。
  2. `VALUES lists must all be the same length`（3 例，与上重叠）——
     `seedDepartmentDisable` 的多行 INSERT 中，第 2、3 行漏了 `parent_id` 列值（6 列只有 5 值）。
     补 `NULL` 后仍报 `mismatched param and argument count`，因为第 2 行与第 3 行的
     `tenant_id` 不同（tenantB vs tenantA）却复用了同一个 `$6`。
     最终修法：**拆成三条独立 INSERT**，每条各自的参数列表，不再复用占位符。
- 上述两轮中间日志未逐一单独归档，此处如实记述失败次数与原因；最终归档的
  `02-unit-integration.log` 只含修正后的通过运行。
- **一次次序返工**：分支最初建为 `codex/p6-15-department-rename-20261209`（计划做改名），
  实现前发现 `PATCH` 会牵动既有 405 门禁的 `Allow` 断言，改为停用并重命名分支。
  该分支**未推送过**，远端无残留。

## 3 不证明什么

- **不证明部门的改名与重新启用**：`departments.status` 只有 `active → disabled` 一条路径。
  **没有**启用/恢复接口，一旦被停用，本增量之后无法通过 API 把它改回 `active`；
  改名（`name`/`code`）同样不在本增量。
- **不证明级联或自动清理**：停用**不**终止分配、**不**改子部门的 `parent_id`、**不**动组织与任职。
  有未关闭分配时是直接拒绝，不存在「顺手帮你收尾」的路径。
- **不证明停用后的分配查询面收敛**：本增量只挡住**新的**分配。已存在的分配被关闭后，
  「某部门当前/历史成员列表」这类查询面仍未建设，因此停用对读路径的影响未被验证。
- **不证明父子层级的递归语义**：停用父部门**不**递归停用子部门（已在测试中固定：子部门仍
  `active` 且 `parent_id` 不变）。子部门在父部门停用后能否继续被分配，本增量未定义也未测试。
- **不证明并发竞态路径**：14 例是单连接串行测试，**未构造两个管理员同时停用同一部门**去真实
  触发 `RowsAffected() != 1` 分支，也未构造「停用在读、分配写在写」的真实交错。
  `FOR UPDATE OF d` 的锁序论证来自代码审查与既有 EXCLUDE/触发器的同构实现。
- **不证明 `suspended` 分配的实际来源**：该状态由测试种子直接插入；产品代码中无任何路径产生
  `suspended`（`AssignDepartment` 只写 `'active'`，`EndDepartmentAssignment` 只写 `'ended'`）。
- **不证明组织本身的停用**：组织 `status='disabled'` 只由种子 SQL 产生；本增量只**读**组织状态。
- **不证明跨租户可写性**：外租户部门一律 `ErrNotFound`（隐藏）。
- **不证明管理台 UI 与客户端对接**：本增量只有 HTTP API。
- **不证明审计查询/告警/留存**：`department_disable` 审计仍只**写入** `audit_events`。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- **增量 16（候选）**：
  1. **部门改名 API** —— 需先定路由形态：`PATCH /api/v1/admin/departments/{uuid}`（RESTful，
     但要改 `Allow` 头，牵动既有 405 门禁断言）或 `POST …:rename`（贴合既有约定、零冲突）；
  2. **部门重新启用 API** `…:enable` —— 本增量停用了却无法恢复，二者应成对交付，
     否则停用是**不可逆**操作（见 §3）；
  3. **按部门反查人员列表查询面** —— 纯读路径，能同时补上「停用后影响」的可观测性。
- **后续加固**：主职部门/主职任职设定 API（主职全局 EXCLUDE，最险）；任职/分配改期与延长 API；
  组织 CRUD；**P-A4 引导 CLI（首个 group_admin 的受控一次性引导 —— 这是新环境部署的硬缺口）**；
  P-A3 `external_identities` 绑定管理 API；审计查询/告警/留存。