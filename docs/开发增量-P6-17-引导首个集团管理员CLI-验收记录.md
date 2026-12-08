# 开发增量 P6-17 — 引导首个集团管理员 CLI

- 分支：`codex/p6-17-bootstrap-admin-cli-20261209`
- 基线：`70e643a`（P6-16 部门重新启用 API，PR #138）
- 日期：2026-12-09
- 设计方案对应范围：`docs/企业IM-用户与权限管理中心-设计方案-v0.1.md` §11 的 **P-A4 管理员授权引导**

## 1. 授权与范围说明

用户在本会话中的诉求是「我希望通过管理员在系统中进行新建用户、管理用户信息」以及
「继续直到全部完成」。P6-08～P6-16 已交付用户与部门的管理 API，但整条链路存在一个
**引导缺口**：`internal/access` 的每一个写操作都要求传入 `TrustedIdentity`，而
`TrustedIdentity` 必须由一个已有的管理员经 `resolve()` 校验通过。一个全新租户里
没有任何管理员，因此**第一个管理员无法通过 API 产生**，只能手写 SQL 插入。

本增量补上这一缺口：一个本地命令行程序 + 一个不带 `TrustedIdentity` 的服务方法。
不做管理台 UI（设计方案 §9 明确其为独立立项），不发放凭据，不创建租户或组织。

## 2. 缺口与目的

| 缺口 | 后果 | 本增量的处理 |
|---|---|---|
| 首个管理员只能手写 SQL | 引导过程脱离审计、脱离约束校验、不可重复执行 | `Service.BootstrapGroupAdmin` 在一个事务内建用户、主职任职、`group_admin` 授权与审计 |
| 无本地特权入口 | 引导需要「此刻尚不存在」的身份 | `cmd/im-bootstrap-admin`，默认关闭，需 `IM_BOOTSTRAP_ADMIN_ENABLED=true` 显式开启 |
| 引导可能被执行多次 | 第二次引导会造出第二个信任根 | `admin_grants` 存在任意一行即拒绝（`ErrBootstrapAlreadyDone`），租户行 `SELECT ... FOR UPDATE` 串行化并发 |

## 3. 关键架构核实（读码确认，非假设）

- `internal/access/service.go:74` 的 `resolve()` 要求 `t.status/u.status/m.status/o.status/l.status`
  全为 `'active'` 且 `m.effective_from <= at < m.effective_to`。因此引导建出的任职
  必须 `effective_from = at`、`effective_to IS NULL`、`is_primary = true`、`status='active'`，
  新管理员才能立即通过 `resolve()`。**用例 `TestBootstrapGroupAdminCreatedAdminCanAct`
  直接对建出的身份调用 `GetManagedPerson` 与 `GrantAdminRole` 来证明这一点**，而不是只查表。
- `db/migrations/000001_group_foundation.up.sql:35` 的 CHECK 规定
  `org_type='virtual_group'` 时 `legal_entity_id IS NULL`，反之必须非 NULL。而 `resolve()`
  对 `legal_entities` 用 INNER JOIN。故**虚拟集团不能承载管理员**：引导 SQL 同样用
  INNER JOIN，虚拟集团在 `organizations` 里存在也返回 `ErrNotFound`（隐藏），
  法人被停用返回 `ErrConflict`。
- `db/migrations/000002_admin_access.up.sql:15` 的 CHECK 规定 `group_admin` 必须
  `scope_organization_id IS NULL`。引导只建 `group_admin`，与该约束一致；
  `membership_organization_id` 满足复合外键 `(tenant_id, membership_id, membership_organization_id)
  REFERENCES user_organizations(tenant_id, id, organization_id)`，故必须写 `orgA` 而非 NULL。
- `audit_events.actor_user_id` 与 `acting_membership_id` **没有外键**（只有 `tenant_id` 有），
  所以用「本次新建者」填写审计主体是合法的。这也是本增量唯一的审计主体选择：
  操作发生前不存在任何主体。
- `Service.DB` 是 `Beginner` 接口（`internal/access/service.go:31`），`*pgx.Conn` 满足，
  故 CLI 可直接 `access.Service{DB: conn}`，无需新增抽象。
- `db/migrations/000001_group_foundation.up.sql:9` 的 `tenants.status` 取值是
  `('active','suspended')`，**不是** `disabled`。服务层判断 `!= "active"` 因此覆盖两种非活跃态。

## 4. 设计取舍

1. **服务方法不接收 `TrustedIdentity`，也不读配置。** 特权判定放在 CLI 的环境变量门禁，
   服务层保持纯粹、可被未来其它本地特权入口复用。代价是服务层单独调用时无门禁——
   这一点在方法的文档注释里显式写明「its caller must gate it explicitly」。
2. **一次性守卫取「任意 grant 行」而非「任意 active grant」。** 被吊销的 grant 仍然证明
   该租户引导过；若只看 active，管理员把唯一的 group_admin 吊销后再跑一次引导，
   就会静默造出第二个信任根。`TestBootstrapGroupAdminRefusesAfterGrantRevoked` 固定这一点。
3. **锁租户行而不是唯一索引。** `SELECT ... FOR UPDATE` 让两个并发引导串行，
   第二个必然看见第一个提交的 grant。比依赖 `admin_grants` 上的部分唯一索引更直白，
   且不需要新增迁移（不变式 3：非必要不加迁移）。
4. **虚拟集团/法人停用按 `ErrNotFound` / `ErrConflict` 区分。** 与部门侧一致：
   结构上不存在（无法人）按隐藏处理，存在但状态不对按冲突处理。
5. **CLI 输出只打 5 个 UUID。** `display_name` 与 `global_employee_no` 是人员数据，
   不得进入终端历史（安全红线）。DB 打开失败时也绝不回显 URL，因为 URL 可能带口令。
   两条都有显式断言护栏：`TestRunSuccessPathPrintsIdentifiersOnly`、
   `TestRunNeverEchoesTheDatabaseURL`。
6. **`parseArgs` 的必填检查按 flag 顺序而非 map 顺序。** 初版用 map 遍历，
   导致同一组参数每次报的「缺哪个」不确定（见 §7 失败尝试）。

## 5. 交付物

| 文件 | 说明 |
|---|---|
| `internal/access/bootstrap_admin.go` | 新增。`ErrBootstrapAlreadyDone`、`BootstrapAdminRequest/Result`、`Service.BootstrapGroupAdmin` |
| `internal/access/bootstrap_admin_test.go` | 新增。14 例集成门禁 |
| `cmd/im-bootstrap-admin/main.go` | 新增。`configFromEnv`、`parseArgs`、`openConn`、`run`、`commandMain` |
| `cmd/im-bootstrap-admin/main_test.go` | 新增。7 例（含 3 例需真实 PostgreSQL） |

无迁移变更，无既有文件改动，无新增依赖。

## 6. 运行时证据

环境：macOS（darwin/arm64），Go 1.27.1，PostgreSQL 16-alpine
容器 `im-p617-test`（127.0.0.1:55443，本增量独占，验收后销毁）。
`IM_TEST_DATABASE_URL=postgres://im:***@127.0.0.1:55443/im?sslmode=disable`。
所有回归一律 `-p 1` 串行（多包并发对同库跑 `CREATE EXTENSION btree_gist` 会有目录竞态，
P6-04 已界定为历史基线）。

| # | 命令 | 结果 | 退出码 |
|---|---|---|---|
| 1 | `go test -count=1 -run 'TestBootstrap' ./internal/access/ -p 1 -v` | 14/14 PASS | 0 |
| 2 | `go test -count=1 ./cmd/im-bootstrap-admin/ -v` | 7/7 PASS | 0 |
| 3 | 批 1：`go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` | 3 包 ok（access 57.054s / credential 1.056s / authaudit 1.388s） | 0 |
| 4 | 批 2：`go test -count=1 -p 1 ./internal/compositeauth/... ./internal/localauth/... ./internal/localauthconfig/... ./internal/localauthhttp/... ./internal/localauthtoken/...` | 5 包 ok | 0 |
| 5 | 批 3：`go test -count=1 -p 1 ./internal/httpserver/...` | ok 238.151s | 0 |
| 6 | `go build -mod=readonly ./...` | 无输出 | 0 |
| 7 | `go vet -mod=readonly ./...` | 无输出 | 0 |

门禁 21 例（`grep -c '^--- PASS' gates.log` = 21）。

### 具名门禁用例

访问层（`internal/access/bootstrap_admin_test.go`）：

1. `TestBootstrapGroupAdminProvisionsUserMembershipAndGrant` — 建出且仅建 3 行；用户
   `status='active'`、工号与姓名正确；任职 `is_primary=true`、`status='active'`、
   `effective_from=fixedTime`、`effective_to IS NULL`；grant `role='group_admin'`、
   `scope_organization_id IS NULL`、`status='active'`、`membership_organization_id` 指向该组织；
   审计 1 行 `action='bootstrap_admin' resource_type='admin_grant' outcome='allow'
   reason='bootstrap'`，主体是新建者
2. `TestBootstrapGroupAdminCreatedAdminCanAct` — **端到端**：用建出的身份调
   `GetManagedPerson` 与 `GrantAdminRole` 均成功
3. `TestBootstrapGroupAdminRefusesSecondBootstrap` — 已有 group_admin → `ErrBootstrapAlreadyDone`，零行写入
4. `TestBootstrapGroupAdminRefusesAfterGrantRevoked` — grant 被 revoke 后仍拒绝
5. `TestBootstrapGroupAdminRefusesUnknownAndSuspendedTenant` — 未知 code → `ErrNotFound`；`status='suspended'` → `ErrConflict`
6. `TestBootstrapGroupAdminRefusesUnknownAndInactiveOrganization` — 未知 code → `ErrNotFound`；他租户同名组织 → `ErrNotFound`；`status='disabled'` → `ErrConflict`
7. `TestBootstrapGroupAdminRefusesVirtualGroupAndRetiredLegalEntity` — 虚拟集团 → `ErrNotFound`；法人停用 → `ErrConflict`
8. `TestBootstrapGroupAdminRefusesTakenEmployeeNo` — 工号占用 → `ErrEmployeeNoTaken`；同一工号在他租户可用
9. `TestBootstrapGroupAdminRejectsMalformedRequests` — 13 个坏形状（四字段各为 空/纯空白/超长/含 NUL）全部 `ErrInvalidRequest`，零行写入
10. `TestBootstrapGroupAdminTrimsSurroundingWhitespace` — 前后空白被裁掉后入库
11. `TestBootstrapGroupAdminRequiresDatabase` — `DB == nil` → `ErrInvalidIdentity`
12. `TestBootstrapGroupAdminRollsBackWhenAuditFails` — 用测试私有 schema 内的
    `ALTER TABLE audit_events ADD CONSTRAINT reject_bootstrap_audit CHECK (action <> 'bootstrap_admin') NOT VALID`
    让审计写入失败，断言 `ErrAuditUnavailable` **且零行提交**（不变式 1）
13. `TestBootstrapGroupAdminCreatesNoCredential` — 应用 000027 迁移后 `user_credentials` 为 0 行
14. `TestBootstrapGroupAdminScopesEverythingToTenantB` — 全部行落在 tenantB，tenantA 行数不变，tenantA 仍可引导

命令行（`cmd/im-bootstrap-admin/main_test.go`）：

1. `TestConfigFromEnvRequiresExplicitEnablement` — 14 组不安全配置全部被拒（含 `"TRUE"`、`"True"`、`"1"`、`"yes"`、`" true "`、缺失、`http://`、`redis://`、空 host、非法 URL）；只认精确 `"true"`；URL 前后空白被裁掉
2. `TestParseArgsRequiresAllFourFlags` — 9 组参数被拒且**错误信息确定性**地指名缺哪个 flag；完整参数正确解析
3. `TestRunRefusesWithoutExplicitEnablement` — 未开门禁 → `exitRefused`，**且从未调用 open**
4. `TestRunRejectsMalformedArguments` — 3 组坏参数 → `exitOperator`，stderr 指名原因，stdout 为空
5. `TestRunNeverEchoesTheDatabaseURL` — 连接失败时 stderr 不含 URL、host 或口令片段
6. `TestRunSuccessPathPrintsIdentifiersOnly` — 真实 PostgreSQL 上 `exitOK`，stdout 含 5 个 `*_id=`，**不含姓名与工号**；再跑一次 → `exitRefused`
7. `TestRunRefusesUnknownTenantAndOrganization` — 未知租户/组织 → `exitRefused`，stdout 为空

### 归档

目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-17-bootstrap-admin-cli-20261209/`
（目录 0700，文件 0600，含 `SHA256SUMS.txt`）

| 文件 | 内容 |
|---|---|
| `gates.log` | 门禁 1、2 的 `-v` 全量输出与退出码 |
| `batch1-access.log` | 批 1 串行回归 |
| `batch2-auth.log` | 批 2 串行回归 |
| `batch3-httpserver.log` | 批 3 串行回归（238.151s） |
| `build-vet.log` | 全量 `go build -mod=readonly` 与 `go vet -mod=readonly` |

归档内**无**连接串、无口令、无人员数据。

## 7. 失败尝试（保留，不覆盖）

1. **测试夹具里的 UUID 拼接**。初版用 `bootLegalOffID+"0"` 造第二个 UUID，
   得到 37 字符的非法 UUID。改为独立常量 `bootLegalOffID` / `bootLegalOffOrgID`。
2. **`t.Fatalf` 在 map 循环里遮蔽了后续失败**。`TestBootstrapGroupAdminRejectsMalformedRequests`
   用 map 承载 13 个坏形状，`t.Fatalf` 会 `runtime.Goexit`，于是只有 map 迭代顺序里的
   **第一个**失败被报出。第一轮运行只报了「employee number over long」，
   而实际上「tenant over long」也是坏的（字面量恰好 64 字符，未超过 `> 64` 的门限）。
   改为 `t.Errorf` 后 13 例全部独立判定。
3. **超长字面量长度算错**。`bootLongCode` 初版 64 字符（门限是 `> 64`，不触发），
   `bootLongEmployeeNo` 初版 90 字符（门限 128，不触发）。用 `python3 -c` 量长度后
   改成 65 与 `strings.Repeat("1",129)`。
4. **行数期望值算错**。`seedAccess` 在 tenantA 造 5 行、tenantB 造 2 行，
   初版硬编码期望 3 / 0，导致 3 例失败。改为在断言前采样 `beforeA` / `beforeB` 再比较增量。
5. **CLI 测试的 schema 串接混乱**。初版把 `bootstrapSchema` 的返回值与 `openSchema`
   分开传，最后留下一个用 `openFailed` 却断言 `exitRefused` 的自相矛盾用例。
   重写为单一 `bootstrapFixture` 返回 `(dsn, open, tenantCode, orgCode)`，
   `open` 闭包内既断言 DSN 原样透传、又把会话 `SET search_path` 到私有 schema。
6. **删掉一个不成立的用例**。曾写 `TestRunRefusesMalformedValuesWithoutTouchingTheDatabase`
   断言「形状校验发生在开连接之前」。但 `run()` 先开连接、再由服务层校验形状，
   该断言必然失败。要在 CLI 侧重复限幅检查会与 `create_user.go` 的常量重复，是真正的坏味道，
   故**删除该用例**，形状校验的覆盖留在访问层。
7. **`parseArgs` 用 map 遍历导致报错不确定**。第一轮 CLI 测试报
   `stderr does not carry usage: "-employee-no is required\n"`——同一组参数每次指名不同。
   改为按 flag 顺序的切片遍历，并在测试里加确定性断言。修完后又暴露出测试自身
   的偏移算错（`testArgs[2:]` 仍缺 `-tenant`，按新规则应报 `-tenant is required`），
   一并修正。
8. **`testDB` 的 `strings.Repeat` 不能进 `const` 块**。`bootLongDisplayName` 初版放在
   `const` 里，`go vet` 报 `not constant`。移到 `var` 块。

## 8. 不证明什么

- **不证明租户、法人、组织的创建**。引导要求租户与组织**已存在**；它们仍靠迁移或运维 SQL。
- **不证明凭据发放**。本增量不写 `user_credentials`（用例 13 只证明「不写」）。
  **新引导出的管理员目前无法登录**——认证形态（本地口令 / OIDC / 邀请链接）是另一个未决决定。
  在这件事定下来之前，本增量**不打通「装完就能用」的第一公里**。
- **不证明「用后即失效」的自动机制**。一次性靠 `admin_grants EXISTS` 守卫 + CLI 环境变量门禁；
  **没有**「引导成功后自动删除 `IM_BOOTSTRAP_ADMIN_ENABLED`」的能力，
  环境变量若常驻，门禁就一直开着（守卫会挡住实际写入，但门本身仍开）。
- **不证明并发引导的真实争用行为**。租户行 `FOR UPDATE` 的串行化是设计推理，
  测试是串行的；未做多进程并发压测。
- **不证明 `IM_BOOTSTRAP_ADMIN_ENABLED` 在真实配置管理中的落地**（K8s Secret、
  systemd `EnvironmentFile`、密钥轮换等均不在范围内）。
- **不证明审计的留存、归档与告警**。只证明这一条审计与业务同事务。
- **不证明 HTTP 面可用**。本增量**未**接 `internal/httpserver`，没有新路由；
  引导是本地 CLI 操作，这是有意的（管理 API 上没有「无管理员」的可用入口）。
- **既有 gofmt 偏差不修**：`internal/access/credential.go`、`credential_test.go`、
  `internal/httpserver/metrics.go`、`metrics_test.go` 在 main 上即为未格式化状态，
  本增量未触碰（`git diff` 为空），不纳入本次格式化以免污染交付 diff。
- **不构成生产放行**。本仓库任何证据都不构成客户环境放行。

## 9. 移交

- **P-A3 `external_identities` 绑定管理 API**：让联邦 OIDC 用户登录后能落到本地身份上。
  这是下一个最有价值的缺口——它决定「管理员建好之后，用户怎么进来」。
- **管理员的认证形态**：本增量留下的最大空白。需要在「本地口令 / OIDC 首登 / 一次性邀请令牌」
  之间做决定；决定前引导出的账号是「有权限但进不去」的状态。
- 部门改名 API（需先定 `PATCH` 还是 `:rename`；价值最低）、按部门反查人员的只读查询面、
  **P-A5 通信策略规则管理/发布 API**（设计方案标为「大」，需先拆子增量）、
  主职设定 API（主职全局 EXCLUDE，最险）、任职改期/延长 API、组织 CRUD、审计查询/告警/留存。