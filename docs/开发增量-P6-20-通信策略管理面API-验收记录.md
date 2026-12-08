# 开发增量 P6-20 — 通信策略规则管理面 API

- 分支：`codex/p6-20-policy-management-api-20261209`
- 基线：`14fda809cc82fa41bf17b80201f18c78f141e79c`（P6-19 合并提交）
- 日期：2026-12-09
- 对应设计方案：`docs/企业IM-用户与权限管理中心-设计方案-v0.1.md` §11 P-A5「通信策略规则管理/发布 API」

## 1. 授权与范围说明

本增量在用户授权「我希望通过管理员在系统中进行新建用户、管理用户信息」「需要继续推进到可以部署到生产环境」
的范围内，补齐设计方案 §8.4 标注的管理面缺口。不引入新子系统、不引入新迁移、不引入新环境变量开关，
**不修改任何数据库设防**（红线 3），不触碰策略评估引擎 `internal/policy`。

## 2. 缺口核实（读码确认，非假设）

1. `internal/policystore/publish.go:148` 的 `Service.Publish` 是 `policy_rules` / `policy_versions` /
   `policy_current` 三张表的**唯一写入路径**。
2. `grep -rn "\.Publish(" --include=*.go .` 在非测试代码中只命中
   `internal/outbox/worker.go:78`、`internal/receiptoutbox/worker.go:78`（均为 outbox 的 `Publisher`，
   与策略无关）与本增量新增的 `internal/httpserver/admin_policy.go:168`。
   即在本增量之前，**策略发布能力在服务层完整存在，但没有任何 HTTP 调用方**，
   也没有任何读投影 —— 管理员既写不进、也读不出策略规则。
3. `internal/policystore/admin_query.go` 在本增量之前不存在；`policystore` 包只有发布、消息限流、
   文件可见性三类能力，没有面向管理面的查询。
4. 设计方案第 20 行「通信策略规则：版本化存 DB，无 HTTP 管理面 → 无规则管理/发布 API」的判断准确。
5. `db/migrations/000003_policy_store.up.sql` 的三条设防决定了 API 形状（见 §3.1）：
   - `guard_policy_current` 要求 `NEW.current_version = OLD.current_version + 1`；
   - `guard_policy_rule` 只允许向 draft 状态的版本 INSERT 规则；
   - `guard_policy_version` 禁止 DELETE 版本行。
6. `policy_versions.version` 有 `CHECK (version > 0)`。

## 3. 设计取舍

### 3.1 不做增量草稿流，只暴露既有单事务全量发布

设计方案 §8.4 列的第一条是 `POST /api/v1/admin/policy/rules`（新建/编辑规则，生成新版本草稿）。
本增量**不实现它**，理由是 §2.5 的三条设防：

`guard_policy_rule` 把规则 INSERT 限定在 draft 版本上，而 `guard_policy_current` 又要求版本号严格 +1、
`guard_policy_version` 禁止删除版本。三者叠加的结果是：一旦「多请求编辑草稿、稍后再发布」，
任何被放弃的草稿版本都**永久占据版本序列**，其后所有版本的 `+1` 断言都会失败。
按红线 3，不为通过应用层测试而放宽这些触发器，因此本增量只把既有的一次事务内「写入完整快照 →
校验 → 原子切换 current_version」暴露为 API，这也正是 §5.3「编辑生成新版本 → 校验 → 原子切换」的原意。
真正的增量草稿流需要先解决 `policy_current` 的 +1 约束，属于改数据库设防，已列入 §9。

### 3.2 读端点改为路径版本号，不用 query 参数

设计方案 §8.4 写的是 `GET /api/v1/admin/policy/rules?version=`。本增量改为
`GET /api/v1/admin/policy/versions/{n}/rules`，并且两个读端点**严格拒绝 query string 与请求体**
（`rejectAdminPolicyExtras`，返回 400 `invalid_query` / `unexpected_body`）。
理由：这两个端点除路径外没有参数，若接受 query 或 body，调用方会误以为某个过滤器生效了而实际没有。
宁可让「不支持」表现为显式 400，也不要静默忽略。

### 3.3 读端点与所暴露的数据同事务写审计

`auditPolicyRead` 在事务内写 `audit_events`（`resource_type='policy_version'`、`outcome='allow'`、
`action` 为 `policy_current_read` 或 `policy_version_read`），审计写失败即返回
`ErrAuditUnavailable`（HTTP 503）而**不返回数据**。依据是既有先例：
`access.ListExternalIdentities`（`identity_binding.go:168`）与 `access.ListLegalHolds`
（`legal_hold_list.go:128`）都给列表读写了审计。口径差异（§6.2）如实记录。

### 3.4 读路径付与写路径同样的共享锁与 lock-then-recheck

`authorizePolicyAdmin` 复用 `authorizedPublisher` 的判定并在时间推进后重新检查一次（红线 2）。
代价是纯读操作也拿共享锁；换来的是「整条管理面只有一个授权规则」，
以及请求等待期间发生的 membership / grant / organization 变更会在**新时间戳**上被观察到，
而不是从等待前的快照里被端出去。

### 3.5 非正版本号与未发布版本号同样报 not found

`PolicyVersionRules` 对 `version < 1` 在开事务之前就返回 `ErrPolicyVersionNotFound`，
与「版本存在但该租户没发布」走同一个 404 `not_found`。
依据 §2.6 的 `CHECK (version > 0)`，非正参数永远匹配不到行；统一口径后
调用方无法用这个端点探测其他租户的版本编号。副作用是这类探测**不写审计行**（见 §6.2）。

### 3.6 请求体没有 tenant 字段

租户永远来自已验证身份（`policyRuleBody.toRule(id.TenantID)`）。
`decodeReceiptJSON` 要求顶层键集合精确匹配 `{expected_version, reason, rules}`，
因此请求体里出现 `tenant_id` 会被当作 malformed 拒掉（400 `invalid_request`），
而不是被静默忽略。`TestAdminPolicyPublishHasNoTenantField` 固化这一点。

### 3.7 允许发布空快照

`rules: []` 是合法的完整快照（表示「本租户当前无规则」）。
读投影的 `Rules` 恒非 nil（`emptyPolicyVersion`），使 JSON 渲染为 `[]` 而非 `null`，
客户端无需区分两者。是有意设计还是脚枪，未有产品层裁决，列入 §6.3。

### 3.8 路由只认领三条路径，未知兄弟路由保持自己的 404

`isAdminPolicyPath` 只匹配 `:publish` 精确路径、`/current` 精确路径与 `/versions/` 前缀；
其余 `/api/v1/admin/policy/**` 交给被包装的 handler。
`HandlerWithAdminPolicy` 必须在 `HandlerWithAdmin` **之后**装配才能坐在它外层（`cmd/im-api/main.go` 的装配顺序）。

## 4. 交付的接口

### 服务层（`internal/policystore/admin_query.go`，新增）

- `AdminRule` — 一条 `policy_rules` 行的完整管理投影（含全部可空列，SQL 内 coalesce，不按指针扫描）
- `AdminPolicyVersion` — 一个版本头 + 其规则；`Version 0` 且无规则 = 该租户尚未发布任何策略，是结果不是错误
- `ErrPolicyVersionNotFound` — 该租户既未发布也未草拟此版本号
- `emptyPolicyVersion(version)` — `Rules` 恒非 nil
- `Service.CurrentPolicyRules(ctx, id)` — `policy_current` 指向的版本及其规则
- `Service.PolicyVersionRules(ctx, id, version)` — 指定版本的规则

### HTTP 层（`internal/httpserver/admin_policy.go`，新增）

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/v1/admin/policy:publish` | 一次性提交完整快照，原子推进 current_version |
| GET | `/api/v1/admin/policy/current` | 当前生效版本 + 规则 |
| GET | `/api/v1/admin/policy/versions/{n}/rules` | 指定版本的规则 |

- `AdminPolicyService` — 发布 + 两个读方法，服务层与 HTTP 层之间的唯一契约
- `HandlerWithAdminPolicy(next, authenticator, service)` — 洋葱式装配，参数缺失即返回错误
- 限幅：`maxPolicySnapshotBytes = 65536`、`maxPolicyRules = 200`、`maxPolicyVersion = 1e12`
- `parsePolicyVersion` 只接受规范十进制（无符号、无前导零、无指数、无空格）
- 错误映射：`ErrForbidden`→403 `forbidden`；`ErrInvalidRules`→400 `invalid_rules`；
  `ErrVersionConflict`→409 `version_conflict`（附 `current_version` 供操作员重读后重试）；
  `ErrPolicyVersionNotFound`→404 `not_found`；`access.ErrInvalidIdentity`→403 `invalid_identity`；
  其余（含 `ErrAuditUnavailable` 与一切驱动错误）→503 `unavailable`
- 方法不符时返回 405 并带 `Allow` 头

### 装配（`cmd/im-api/main.go`）

`httpserver.HandlerWithAdminPolicy(handler, authenticator, policystore.Service{DB: pool})`
安装在 `HandlerWithAdmin` 之后；装配失败即启动失败（红线 4/6，不静默降级）。

## 5. 验证

环境：`export PATH="/Users/leo.cui/.cache/codex-runtimes/codex-primary-runtime/dependencies/go/bin:$PATH"`，
测试库容器 `im-p620-test`（`postgres:16-alpine`，仅绑定 `127.0.0.1`），
`IM_TEST_DATABASE_URL` 指向该容器，所有回归 `-p 1` 串行（红线：多包并发对同库
`CREATE EXTENSION btree_gist` 有目录竞态，P6-04 已界定为历史基线）。

### 5.1 静态检查（全量）

```
go build -mod=readonly ./...   → build exit=0
go vet   -mod=readonly ./...   → vet exit=0
gofmt -l internal/policystore/admin_query.go internal/policystore/admin_query_test.go \
          internal/httpserver/admin_policy.go internal/httpserver/admin_policy_test.go \
          cmd/im-api/main.go
                               → 无输出（gofmt exit=0）
```

`gofmt -l` 在本仓库整体仍会列出 10 个历史基线偏差文件（`internal/access/credential.go`、
`credential_test.go`、`internal/credential/password.go`、`password_test.go`、
`internal/httpserver/metrics.go`、`metrics_test.go`、`internal/localauth/authenticate.go`、
`authenticate_test.go`、`login_test.go`、`internal/policystore/file_visibility_state_gate_test.go`）。
已用 `git diff --quiet main -- <file>` 逐个证明本增量未改动它们（全部 UNCHANGED），未顺手格式化。

### 5.2 回归（`regression-b.log`，`-p 1` 串行）

```
ok  internal/httpserver        237.803s
ok  cmd/im-api                   3.389s
ok  internal/access             60.389s
ok  internal/credential         1.105s
ok  internal/localauth          4.701s
ok  internal/localauthhttp      3.348s
exit=0
```

### 5.3 新增用例：服务层（`internal/policystore/admin_query_test.go`，7 例，真机集成）

| 用例 | 断言要点 |
|---|---|
| `TestCurrentPolicyRulesBeforeAnyPublication` | 未发布时 `Version=0`、`Rules` 为空且**非 nil**（保证线上渲染 `[]`）；版本头四个字段全为零值（不虚构 status/reason/发布人/发布时间）；恰写 1 条 `policy_current_read` 审计 |
| `TestCurrentPolicyRulesReturnsLiveSnapshot` | 版本头 `version=1`/`status='published'`/`reason`/`published_by_user_id`/`published_at` 逐项对上；2 条规则按 `rule_id` 排序（与发布顺序无关）；isolate 规则的 effect/action/组织对、reason、`effective_from` 逐列一致，`effective_to` 为 nil；6 个未设置的标识符列全部为空串/false；exception 规则的任职对与 `override_rule_id` 一致 |
| `TestPolicyVersionRulesReadsEachVersion` | 版本 1 读回 `reason='首版发布'`、1 条规则；版本 2 读回 `reason='增补例外'`、2 条规则且顺序为 `exception-2`、`isolate-1`；两次历史快照互不覆盖；恰写 2 条 `policy_version_read` 审计 |
| `TestPolicyVersionRulesRefusesUnknownAndNonPositiveVersions` | 未发布的高版本号与非正版本号均返回 `ErrPolicyVersionNotFound`；**审计行为 0 条**（探测不留痕，§3.5） |
| `TestPolicyManagementReadsRequireGroupAdmin` | 无 grant、仅有 `organization_admin`、grant 已被撤销、以及**无 DB 的 Service** 四种情形下，两个读端点均返回 `ErrForbidden`；被拒时审计行为 0 条 |
| `TestPolicyManagementReadsDoNotLeakAcrossTenants` | 租户 B 的管理员读自己的 current 得到 `Version=0` 空快照（看不到 A 的已发布策略）；读 A 的版本 1 得到 `ErrPolicyVersionNotFound`；随后 A 读回自己的策略仍是 1 条规则（未被 B 的请求影响） |
| `TestPolicyManagementReadsDoNotMutatePolicyState` | 发布后取 `current_version` + 版本数 + 规则数的指纹，连续 3 轮读之后指纹完全相同（读不写业务状态） |

### 5.4 新增用例：HTTP 层（`internal/httpserver/admin_policy_test.go`，12 例，无 DB）

| 用例 | 断言要点 |
|---|---|
| `TestAdminPolicyRouteRequiresDependencies` | `next`/`authenticator`/`service` 任一为 nil 即返回错误；且**未安装本层时**三条路径都仍是 404（证明路由确由本层认领） |
| `TestAdminPolicyRoutesRequireVerifiedIdentityAndActingMembership` | 无 `Authorization` → 401；`Bearer wrong-token` → 401；缺 `X-Acting-Membership-ID` → 400 `invalid_acting_membership`；该头不是 UUID → 400。三条路径逐一覆盖，发布路径的匿名请求也 401 |
| `TestAdminPolicyPublishStampsVerifiedTenant` | 服务层收到的 `TrustedIdentity` 与已验证身份完全相等；`expected_version`/`reason` 原样透传；规则各字段（租户、rule_id、effect、action、组织对、reason）逐列一致；`effective_to` 缺席时保持**零值**、 supplied 时作为真实时刻到达服务层；响应含 `version`/`rule_count`/`reason` 且**不泄露租户标识** |
| `TestAdminPolicyPublishHasNoTenantField` | 请求体带 `tenant_id` 被当作 malformed 拒掉（400 `invalid_request`） |
| `TestAdminPolicyPublishRejectsMalformedBodies` | 16 个 malformed 用例逐一 400：空 body、缺 `rules`、缺 `reason`、重复键、null 值、未知键、`expected_version` 为小数/字符串/非数字/负数、数组 body、尾部垃圾、超限 reason 字节、超规则数、`effective_from` 非时间、reason 非法 UTF-8；另加「JSON 正确但 Content-Type 不对」也 400 |
| `TestAdminPolicyPublishMapsServiceErrors` | 6 例映射：`ErrForbidden`→403 `forbidden`、`ErrInvalidRules`→400 `invalid_rules`、`ErrInvalidIdentity`→403 `invalid_identity`、`ErrAuditUnavailable`→503、任意驱动错误→503 `unavailable`、`Join(审计失败, 禁止)`→403（`errors.Is` 优先级正确）；`ErrVersionConflict`→409 且响应含 `"current_version":7` |
| `TestAdminPolicyCurrentReturnsVersionProjection` | 版本头与规则 DTO 逐字段出现在响应中；`effective_to` 有值时渲染真实时刻、无值时渲染 `null`；响应中**不出现 `0001-01-01`**（零时间不外泄），且 `effective_to:null` 恰出现 1 次 |
| `TestAdminPolicyCurrentRendersEmptySnapshotAsArray` | 零值版本渲染为 `"version":0` 且 `"rules":[]`（不是 `null`）；`status`/`reason`/`published_by_user_id` 三个键因 `omitempty` 不出现；`published_at` 为 `null` |
| `TestAdminPolicyVersionRouteParsesAndForwards` | 版本号 1 / 200 / 1000000000000（上限边界）均解析成功并按序原样转发给服务层 |
| `TestAdminPolicyVersionRouteRejectsBadSegments` | 10 个非法版本段全部 400 `invalid_version`：`0`、`-1`、`01`、`1x`、`+1`、`1e3`、`%201`（解码后的空格）、20 位溢出、`1000000000001`（超上限 1）、空段 `//`；另 2 个缺 `rules` 后缀的路径 404 `not_found` |
| `TestAdminPolicyVersionRouteMapsErrors` | `ErrPolicyVersionNotFound`→404 `not_found`；`ErrForbidden`→403 `forbidden` |
| `TestAdminPolicyMethodNotAllowedAndExtrasRejected` | `:publish` 用 DELETE → 405 + `Allow: POST`；两个读路径用 POST/DELETE/PUT → 405 + `Allow: GET`；`?version=1`、裸 `?`、`?limit=10` → 400 `invalid_query`；两个读路径带 body → 400 `unexpected_body`；未被认领的兄弟路径 `/api/v1/admin/policy` 与 `/policy/bogus` 仍由被包装 handler 给 404 |

### 5.5 既有 policystore 门禁无回归（5 例）

`TestPolicySchemaTenantAndImmutability`、`TestPublishCompleteSnapshotAndAudit`、
`TestPublishRejectsMissingAdminGrantAndInvalidException`、`TestPublishExpectedVersionAndTenantBoundaries`、
`TestPublishFileDownloadAction` —— 全部继续通过，未改动其名称、断言语义或容器登记方式（红线）。

### 5.6 具名门禁汇总

`new-cases.log` 中 `--- PASS` 计 **24** 行 = 服务层新增 7 + 既有 policystore 5 + HTTP 层新增 12，
`--- FAIL` 计 **0** 行，`batchA exit=0`、`batchA2 exit=0`。

未跑 `internal/policystore` 整包（含大量真机/浏览器集成测试）；按 AGENTS.md，
裸 `go test ./...` 的依赖夹具失败属历史基线，不是回归，门禁判定以本节具名测试为准。

## 6. 移交与观察项（如实记录，不在本增量处理）

1. **新增的两个审计动作名没有统一登记表**。`audit_events.action` 是自由文本、无 CHECK，
   `policy_current_read` / `policy_version_read` 因此没有约束保护，拼写分叉不会被数据库拒绝。
2. **读操作与探测尝试的审计口径不一致**：成功的读（含 not found 的正常查询）写审计，
   而 `version < 1` 的探测在开事务前就被拒、不写审计。这是 §3.5 的有意结果，
   但没有一份文档化的策略说明哪些读必须留痕。
3. **空快照允许发布**（§3.7）是有意为之还是脚枪，未有产品层裁决。
   若裁决为「禁止」，需要一个发布前的显式确认字段。
4. **真正的增量草稿流未做**：需先解决 `policy_current` 只能 +1 的触发器约束，
   即改数据库设防，与红线 3 冲突，必须单独立项并由用户拍板。
5. **发布并发未做压力验证**：触发器保证单跳，但没有并发发布下的行为证据（见 §8）。
6. **`AGENTS.md` 第 7 条「当前至 000026」已过期**（实际最新 000027_user_credentials、000028_auth_events）。
7. **管理台 UI（P-C1）** 仍是设计方案 §9 标注的独立立项，未做。
8. **`cmd/im-api` 的装配顺序没有门禁覆盖**（见 §8）：没有任何测试引用这三条路由，
   洋葱层次装错位置不会被抓到。补一个装配级用例（起 handler 打一次三条路径）是后续项。
9. P6-19 §6 的 5 项移交观察项依然有效（口令文件销毁靠操作员自觉 / 无强制首次改密 /
   纯 OIDC 租户仍登不进去 / 迁移编号已过期 / 管理台 UI 独立立项）。

## 7. 修正记录（失败与返工，如实保留）

1. **产品缺陷：`auditPolicyRead` 少绑一个参数，导致全部读端点 100% 失败。**
   初版 INSERT 有 8 个目标列却只有 5 个占位符 + 2 个字面量，`occurred_at` 完全没绑，
   数据库报 `ERROR: INSERT has more target columns than expressions (SQLSTATE 42601)`，
   被包装成 `ErrAuditUnavailable`，于是每个读请求都返回 503。
   已修为 `VALUES ($1,$2,$3,$4,'policy_version','allow',$5,$6)`。
   两点值得记下：其一，这正好印证红线 1 生效 —— 审计写不进去就不返回数据，
   而不是「数据读出来了但审计缺失」；其二，**`go build` 与 `go vet` 全部通过，这个 bug 只有集成测试抓得到**。
2. **测试用例违反「发布即完整快照」的 override 约束（测试缺陷，已修）。**
   `publish.go:98` 要求 `override_rule_id` 指向**同一快照内**的规则
   （`covered, ok := byID[r.OverrideRuleID]`）。测试给 v2 只发了 exception 规则、
   却 override 了 v1 的 isolate 规则，得到 `ErrInvalidRules`。
   修正为 v2 同时携带 `isolationRule()` 与 exception-2。该约束本身是对的，是测试期望错了。
3. **`TestAdminPolicyPublishStampsVerifiedTenant` 的 `EffectiveTo.IsZero()` 断言写反（测试缺陷，已修）。**
   语义应是「字段缺席时保持零值」，初版写成「非零才通过」。
4. **空快照测试用错桩（测试缺陷，已修）。** 用了 `testPolicy()`，它返回 `Version 4` 而非 0；
   改为返回零值 `AdminPolicyVersion{}` 的专用桩。
5. **裸空格路径让 `httptest.NewRequest` panic（测试缺陷，已修）。**
   `/api/v1/admin/policy/versions/ 1/rules` 触发
   `invalid NewRequest arguments; malformed HTTP version "1/rules HTTP/1.0"`。
   改用 `%201`，解码后仍是含空格的路径段，同样被拒。
6. **`/versions//rules` 的期望写错（测试期望修正，非产品缺陷）。**
   初版期望 404，产品实际返回 400 `invalid_version`。
   产品的行为更合理 —— 空版本号是非法版本号，不是缺路由；把期望挪到 invalid 列表。
7. **服务层测试初稿用了不存在的标识符**（`policyRuleSnapshot`、`policyEffectIsolate`、`*pgxConn` 等），
   重写后才编译通过。初稿输出未保留副本，此处如实记述。

## 8. 不证明什么

- 不证明该增量可用于生产。本记录只覆盖本机 PostgreSQL 容器上的单元与集成门禁（红线：不得声称生产可用）。
- **不证明策略评估正确**。`internal/policy` 的 `Evaluate` 一行未改，那由更早的验收记录负责；
  本增量只证明管理员能把自己写的规则原样存下、原样读回。
- 不证明规则内容本身有业务合理性 —— 只证明往返一致。
- 不证明并发发布的正确性。`guard_policy_current` 保证版本号单跳，但没做并发压力验证（§6.5）。
- 不证明真实 OIDC 登录链路。HTTP 层测试用 `authFunc(verified)` 桩提供已验证身份。
- **不证明 `cmd/im-api` 的装配顺序在真实启动下生效**。已确认 `grep -rn "admin/policy\|HandlerWithAdminPolicy" cmd/im-api/*_test.go`
  无任何命中，即 `cmd/im-api` 的测试**完全不覆盖**这三条路由；本增量对该装配只验证了
  编译通过、`cmd/im-api` 包测试 3.389s 通过（exit=0）、`internal/httpserver` 整包回归 exit=0，
  **没有实际起过服务、没有发过一次真实 HTTP 请求**。装配顺序写错（例如装到 `HandlerWithAdmin` 之前）
  不会被任何门禁抓到。已列入 §6.9。
- 不证明 Flutter 客户端侧有任何变化；本增量不含客户端代码。

## 9. 剩余待办（按优先级）

1. 按部门反查人员的只读查询面（`internal/access/search.go` 目前只按人搜）。
2. 主职部门/主职任职设定 API（主职全局 EXCLUDE，风险最高）。
3. 任职改期/延长 API、组织 CRUD、审计查询/告警/留存。
4. 部门改名 API（价值最低）。
5. P-A5 的真正增量草稿流（需改数据库设防，须用户拍板）。
6. `cmd/im-api` 的装配级门禁用例（§6.8）。
7. §6 的 9 项移交观察项。

## 10. 证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-20-policy-management-api-20261209/`（目录 0700、文件 0600）

| 文件 | 内容 |
|---|---|
| `static-checks.log` | §5.1 的三段命令与退出码 |
| `regression-b.log` | §5.2 六个包的完整输出与 `exit=0` |
| `new-cases.log` | §5.3～§5.5 具名门禁的 `-v` 输出与两个批次的退出码 |
| `baseline-sha.txt` | 基线提交 `14fda809cc82fa41bf17b80201f18c78f141e79c` |
| `diff-stat.txt` | 本增量相对基线的改动统计 |
| `git-status.txt` | 提交后的 `git status --short` |
| `SHA256SUMS.txt` | 上述文件的校验和 |

归档生成后按四类模式扫描，无命中：测试库口令字面量、带口令的连接串、私钥块头、JWT 头前缀。
扫描模式本身按红线不写入本文档与归档。