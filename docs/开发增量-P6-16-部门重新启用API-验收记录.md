# 开发增量 P6-16 验收记录（部门重新启用 API：`POST /api/v1/admin/departments/{uuid}:enable`）

2026-12-09 · 分支 `codex/p6-16-department-enable-20261209`（base `54b0567`，即 main 当前头；
P6-01～P6-15 已分别并入 main，本增量直接以 main 为基）·
**产品代码增量（一个新文件 + 一处接口/路由扩展 + 测试），无迁移**。承接「方案 B：本地身份提供方」
第十六增量，对应用户与权限管理中心设计方案的 **§8.2「任职/部门」** 与 **P-A2「任职/部门分配 API」**
中的**部门生命周期可逆性**部分：P6-15 补了「部门停用」，但**停用是不可逆的** —— 本增量补「重新启用」，
把 P6-15 留下的缺口闭合，使 `active ↔ disabled` 成为可往返的状态机。

## 0 授权与范围说明

授权链：用户选定方案 B 并逐增量推进；P6-15（部门停用 API）合并后用户指示「继续直到全部完成」，
即确认按既定次序推进。**本增量是主动偿还 P6-15 留下的技术债**：P6-15 的验收记录 §3 已明确写了
「停用目前不可逆（无 `:enable`）」，把不可逆操作留在 main 上是真实缺陷，不应跨多个增量存在。

范围（本增量已定）：

- **新增 `internal/access/enable_department.go`**：`Service.EnableDepartment` —— 把 `disabled` 部门
  置回 `status='active'`，落库与审计同事务；**父部门未启用时拒绝（ErrConflict），不级联启用祖先**。
- **扩展 `internal/httpserver/admin.go`**：`AdminService` 接口新增 `EnableDepartment`；
  `adminDepartmentAction` 动作分派器新增 `:enable` 分支（沿用 P6-15 已建立的
  「无请求体 + 路径取 id」骨架），成功返回 204。`Allow: POST` 保持不变。

缺口与目的：P6-15 之后，部门一旦停用就永远无法通过 API 恢复。客户环境里「误停用」将不可逆，
只能改库。本增量补上恢复路径。

关键架构核实（决定本增量边界与实现）：

- **不改任何迁移（不变式 3）**：`departments.status` 的 CHECK 只有 `active`/`disabled`，本增量只是
  **写入方**。启用不触碰 `parent_id`，因此不触发 `reject_organization_cycle` 防环触发器；
  `departments` 上也没有任何 EXCLUDE 约束，启用无区间冲突可言。
- **父部门停用则拒绝，不级联启用祖先**（本增量最重要的语义决定）：若部门的 `parent_id` 指向一个
  非 `active` 的父部门，返回 `ErrConflict`（deny 原因 `parent_not_active`）。理由：
  1. **与创建侧对称**：`CreateDepartment`（P6-14）已经拒绝把新部门挂在非 active 父部门下。
     若启用侧放行，就会出现「活跃部门坐在已退役的分支下并继续接受分配」这一创建侧明令禁止的状态。
  2. 级联启用祖先等于让「启用一个部门」顺带改动它父/祖部门的 `status`，把两个语义混进一次调用，
     并静默复活调用方并未点名的部门 —— 与 P6-15 拒绝级联终止分配的理由完全一致。
  管理员的正确顺序是**自上而下**逐层启用（父 → 子），每一步都可审计；测试固定了这条顺序
  （父被拒绝 → 先启用父 → 子启用成功）。
- **只检查直接父部门，不递归**：祖部门退役的情形由「自上而下」的顺序要求自然覆盖 ——
  启用子部门要求父 active，启用父又要求祖父 active。因此不存在「绕过退役祖先」的路径，
  但**递归深度未被显式检查**，这一点在 §3 如实界定。
- **父部门缺失按冲突而非隐藏处理**：`parent_not_found` 返回 `ErrConflict`（409）而不是 404。
  与 P6-14 创建侧的 `parent_not_found → ErrNotFound`（404）**刻意不同**：创建时父部门是**调用方
  指定的新输入**，隐藏它可防止探测；而启用时的父部门是**已存在行上的既有引用**，调用方已经看得见
  这个部门，且父缺失属于数据不一致（复合外键本应保证不出现），属状态冲突而非可见性问题。
- **不复活历史分配**：`ended` 的 `user_departments` 行保持 `ended` 与 `effective_to` 不变。
  停用期间不可能产生新分配（`AssignDepartment` 只接受 active 部门），因此启用后该部门回到
  「可被重新分配」的干净状态，无需处理任何悬挂引用。
- **锁序刻意安排，不引入死锁环**：与 P6-15 同构 —— `SELECT … FOR UPDATE OF d` **只锁 `departments`**，
  用 `JOIN organizations` 在同一语句读组织状态但**不锁 `organizations`**；随后的父部门查询是普通
  `SELECT`（不加锁），因此本方法不会与任何持有 `organizations`/`users`/`user_organizations` 锁的
  写操作构成等待环。
- **lock-then-recheck（不变式 2）**：`resolve` 后若 `s.currentTime()` 推进则**重取 `at` 并重新
  resolve**；随后 `FOR UPDATE OF d` 在该锁下重读部门与组织状态，UPDATE 再带 `status='disabled'`
  谓词并要求 `RowsAffected() == 1`，因此并发启用不会双写审计。
- **业务写与审计同事务（不变式 1）**：UPDATE 与 `audit_events`
  （`action=department_enable`、`resource_type=department`、`resource_id=部门 UUID`）同一事务；
  审计失败即 `errors.Join(ErrAuditUnavailable, err)` 整体回滚。所有拒绝路径也先落 `deny` 审计再返回。
- **可见性 404 先于状态 409**：先判 `g.allows(organizationID)`，范围外一律 `ErrNotFound`；
  **之后**才判部门/组织/父部门状态。未知部门与外租户部门同为 404。
- **非幂等：对已 active 的部门启用返回 409**：deny 原因 `not_active`，与 P6-15 停用侧、
  `SetUserStatus` 拒绝 no-op 的同款语义。
- **组织停用则部门不可启用**：409 `org_not_active`，与 P6-14/P6-15 对称。
- **不接受请求体**：与 `:end`/`:disable` 一致 —— 读 1 字节，非空即 400 `unexpected_body`。
- **身份只来自已验证令牌**；租户取 `id.TenantID`，绝不取自路径或请求体。
- **不要求 `group_admin`**：`organization_admin` 在其 scope 覆盖该部门所属组织时即可启用。
- **零 go.mod 外依赖**：仅标准库与既有依赖（`pgx/v5`）。复用同包 `resolve`/`audit`/`deny`。

遵循的不变式：

- **审计与业务同事务（不变式 1）**、**lock-then-recheck（不变式 2）**、
  **数据库层独立设防（不变式 3，未改迁移/CHECK/EXCLUDE/触发器）**、**fail-closed（不变式 4）**、
  **错误语义固定（不变式 5）**：401 未认证；403 身份失效；404 隐藏无权资源；409 状态冲突；
  400 无效请求；503 服务/审计不可用。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/access/enable_department.go` | `b07faccb033f43e682f5b8cebf3b2e4038cfa5379be8b5519e10fef3fbb5956c` | `Service.EnableDepartment`（校验身份与目标非空→Begin→取 `at`→resolve+recheck→`g.empty()` 404→`FOR UPDATE OF d` 联表读部门与组织状态→NoRows 404→`g.allows` 404 `org_not_visible`→部门非 `disabled` 409 `not_active`→组织非 active 409 `org_not_active`→`requireActiveParent`（直接父缺失 409 `parent_not_found`／非 active 409 `parent_not_active`）→带 `status='disabled'` 谓词 UPDATE→`RowsAffected!=1` 409→audit `department_enable`→Commit）。新增同文件私有辅助 `requireActiveParent`，父部门查询带 `tenant_id + organization_id + id` 三重谓词 |
| `internal/access/enable_department_test.go` | `9f8e6ca65fc5d3cb07c229bfefb600a1152004138007d9edc0b6d158a909d0e2` | **集成测试（真实 PG，11 例）**：停用部门恢复为 active 且落 1 allow + 0 deny，并**往返一次**（停用→启用后仍 active）；对已 active 部门启用 409 `not_active` 且无 allow 审计；**父部门退役 → 409 `parent_not_active`、子部门状态未变，随后「先启用父再启用子」成功**；组织停用 → 409 `org_not_active`；**`ended` 分配不被复活**（`status` 与 `effective_to` 逐字节不变）；**停用期间 `AssignDepartment` 被 404 拒、启用后同一分配成功**（本增量的产品价值）；org_admin 范围内可启用；org_admin 范围外 404 + 无 allow 审计；零授权 sees-nothing；6 种坏身份/坏目标 → `ErrInvalidIdentity` 且无 allow 审计；未知与外租户部门均 404 |
| `internal/httpserver/admin.go` | `eda384ed7f69297f0575b050238f4c6d43accf44339237ef8ec1a0073349ca99` | `AdminService` 接口加 `EnableDepartment`；`adminDepartmentAction` 新增 `:enable` 分支（与 `:end`/`:disable` 共用无请求体骨架 + 非 UUID → 400 `invalid_id` + 有请求体 → 400 `unexpected_body`），**`Allow: POST` 保持不变**，既有 405 门禁断言未被触碰 |
| `internal/httpserver/admin_test.go` | `209c32dd65b5cd93da1b936dc96023e86a6cdc24ea844e9da5fbc8916f5a61f6` | `adminStub` 补 `enableDepartment` 字段 + 方法 + `testAdmin` 默认实现；新增 4 个路由测试：`TestAdminEnableDepartmentUsesVerifiedIdentity`（204 + 空体 + 身份/目标逐项核对）、`...RejectsInvalidTargetsAndBody`（5 例：非 UUID → 400、无后缀 → 404、`:restore` → 404、`:enable/extra` → 404、带体 → 400）、`...MapsServiceErrors`（403/404/409/503 且不泄漏内部消息）、`...RejectsBadMethods`（GET/PUT/DELETE/PATCH → 405 + `Allow: POST`） |

数据流：管理员携本地/OIDC 令牌 + `X-Acting-Membership-ID` →
`POST /api/v1/admin/departments/{departments-uuid}:enable`（无请求体）→ `authenticateAdmin`
组 `TrustedIdentity` → `access.Service.EnableDepartment` 锁行 + 授权 + 组织/父部门状态校验 +
UPDATE + 审计 → 204 空响应。被启用的部门 `status='active'`；其 `parent_id`/`code`/`name`、
组织行、以及**任何 `user_departments` 行（含 `ended` 的历史行）逐字节不变**（已在测试中固定）。

至此部门状态机为：`CreateDepartment` → `active`；`DisableDepartment` → `disabled`；
`EnableDepartment` → `active`。两个方向都有对应的 409 拒绝条件，且都可审计。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-16-department-enable-20261209/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`。
Go 1.27.1 darwin/arm64；集成测试连一次性 PostgreSQL 16.14（`postgres:16-alpine`，127.0.0.1:55443，
独立容器 `im-p616-test`，`btree_gist 1.7`；建容器前确认端口未被占用），测后已销毁。

- `gofmt -l`（四个交付文件）→ 无差异；`go build -mod=readonly ./internal/access/ ./internal/httpserver/` →
  EXIT=0；`go vet -mod=readonly` 同两包 → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -run 'TestEnableDepartment' ./internal/access/ -p 1 -v` → **11 例全 PASS**；
  `go test -count=1 -run TestAdmin ./internal/httpserver/ -v` → **52 例全 PASS**（48 既有 + 4 新增）；
  合计 **63 例 PASS、0 FAIL**（`02-unit-integration.log`）。
- `go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` →
  三包均 ok，EXIT=0（`03-regression.log` 批 1）；复合/本地认证链五包 → 五包均 ok，EXIT=0（批 2）；
  `go test -count=1 -p 1 ./internal/httpserver/...` → 整包 ok，EXIT=0（批 3）。
- `go build -mod=readonly ./...` + `go vet -mod=readonly ./...`（全量复跑）→ 均 EXIT=0
  （`04-full-build.log`）。

**既有 gofmt 偏差说明（非本增量引入）**：`internal/access/credential.go`、
`internal/access/credential_test.go`、`internal/httpserver/metrics.go`、
`internal/httpserver/metrics_test.go` 在 main 上即为未格式化状态，本增量未触碰，
故不在本增量内格式化，仅如实记录（P6-15 已同样记录）。

夹具说明（非回归）：回归以 `-p 1` 串行跑，规避多包并发对同一库执行
`000001_group_foundation.up.sql` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）产生的目录
竞态（P6-04 已界定为历史基线，与本增量无关）。本增量新增门禁全部落在
`-run 'TestEnableDepartment'` 与 `-run TestAdmin` 两个具名集合内，未改动任何既有门禁测试的名称、
断言语义或容器登记方式。

失败尝试记录（不覆盖，如实记述）：

- **首轮 2 例失败**：`TestEnableDepartmentRefusesWhenOrganizationDisabled` 与
  `TestEnableDepartmentHidesUnknownAndForeignTenant` 均报
  `violates foreign key constraint "departments_tenant_id_organization_id_parent_id_fkey"`。
  根因是测试侧种子缺步：`seedDepartmentEnable` 会插入一个以 `depDisabledID` 为父的孙部门，
  而这两个测试只调了 `seedDepartmentEnable`、没调 `seedDepartmentTargets`，
  `depDisabledID` 在该库中根本不存在，复合外键因此不成立。
  修法：在这两个测试里补 `seedDepartmentTargets(t, conn)`（其余测试本就同时调用两者，故未改成
  让 `seedDepartmentEnable` 内部调用，避免重复插入）。修正后 11 例全 PASS。
- **一次实现期自查修正（未产生失败提交）**：`requireActiveParent` 使用 `time.Time` 参数时
  首次写入漏了 `time` 导入，`gofmt`/`go build` 在提交前即拦住，补导入后通过。
- 上述中间日志未逐一单独归档，此处如实记述失败次数与原因；最终归档的
  `02-unit-integration.log` 只含修正后的通过运行。

## 3 不证明什么

- **不证明部门的改名**：`name`/`code` 的修改仍不在本增量（P6-15 §4 已列为候选，需先定
  `PATCH` 还是 `:rename` 的路由形态，因为 `PATCH` 会牵动既有 405 门禁的 `Allow` 断言）。
- **不证明父部门变更（重新挂树）**：启用/停用都不改 `parent_id`，把部门移到别处仍不支持。
- **不证明祖部门的递归校验**：`requireActiveParent` **只检查直接父部门**。祖部门退役时，
  「自上而下逐层启用」的顺序要求会阻止你跳过中间层，但**不存在对整条祖先链的显式递归检查**；
  若祖先链中某层被直接改库改动，本增量不会发现。
- **不证明停用的递归性**：P6-15 已固定「停用父部门不递归停用子部门」。因此可能出现
  「父 `disabled` 而子仍 `active`」的状态 —— 本增量只阻止**把这种子部门启用回来**，
  **不清理**这种既有不一致状态，也不提供查询它的手段。
- **不证明 `parent_not_found` 在真实数据中出现**：复合外键
  `(tenant_id, organization_id, parent_id) → departments(tenant_id, organization_id, id)`
  保证父部门引用不会悬空，因此 409 `parent_not_found` 是一条**防御性分支**，
  正常数据下不可达；该分支的存在性由代码路径保证，其不可达性由外键保证，二者均未被运行时证据覆盖。
- **不证明并发竞态路径**：11 例是单连接串行测试，**未构造两个管理员同时启用同一部门**去真实触发
  `RowsAffected() != 1` 分支，也未构造「启用与停用交错」的真实竞态。`FOR UPDATE OF d` 的锁序论证
  来自代码审查与既有约束的同构实现。
- **不证明跨租户可写性**：外租户部门一律 `ErrNotFound`（隐藏）。
- **不证明管理台 UI 与客户端对接**：本增量只有 HTTP API。
- **不证明审计查询/告警/留存**：`department_enable` 审计仍只**写入** `audit_events`。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- **增量 17（候选，按价值排序）**：
  1. **P-A4 引导 CLI（首个 `group_admin` 的受控一次性引导）** —— **新环境部署的硬缺口**：
     今天首个租户与首个管理员只能靠 DB 种子，没有它系统无法在客户环境起步。设计方案 §10 已给出
     约束（受控、强审计、仅本地/受控环境、用后即失效）。
  2. **P-A3 `external_identities` 绑定管理 API** —— 让联邦 OIDC 用户的登录可用（设计方案 P-A3）。
  3. **部门改名 API** —— 需先定路由形态；风险最低但价值也最低。
  4. **按部门反查人员列表查询面** —— 纯读路径。
- **后续加固**：主职部门/主职任职设定 API（主职全局 EXCLUDE，最险）；任职/分配改期与延长 API；
  组织 CRUD；P-A5 通信策略规则管理/发布 API（设计方案标注为「大」）；审计查询/告警/留存。