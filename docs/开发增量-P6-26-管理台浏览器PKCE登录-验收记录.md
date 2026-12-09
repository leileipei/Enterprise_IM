# 开发增量 P6-26 — 管理台浏览器 PKCE 登录 · 验收记录

- 分支：`codex/p6-26-web-console-pkce-login-20261209`
- 基线：`96dfdf1`（main，P6-25 合并提交）
- 本增量提交（代码部分）：`c85df4c1043ae6c2410d6d0500bf09a09f108b54`
  （本验收记录紧随其后单独成一次提交，故此处只能引用代码提交的 SHA）
- 归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-26-web-console-pkce-login-20261209/`（目录 0700、文件 0600）

## 1. 这个增量解决什么

P6-25 的验收记录 §5 点名留下一条缺口：**不证明管理台能登录**，并把 P6-26 定为
"IdP 侧目前仍只登记 4 个原生客户端，管理台的浏览器 PKCE 登录路径未打通"。
本增量关掉这条缺口。

### 缺口到底在哪：流程本来就有，缺的是 IdP 登记

先读代码确认事实，而不是照 P6-25 的措辞去补一整套登录流程：

- **前端 PKCE 早已存在**。`internal/webclient/assets/app.js:517-518` 生成
  `code_challenge` 与 `code_challenge_method=S256`；`app.js:542` 把
  `{code, code_verifier}` POST 到 `/web/oauth/token`；`internal/webclient/handler.go`
  的 `exchangeToken` 负责换取令牌；`/web/config` 发布
  `issuer` / `authorization_url` / `client_id` / `redirect_url` / `scope`。
- **反向代理与客户端接入也早已存在**。`scripts/integration/local_env.py:204`
  **无条件**执行 `with_web_client(native_environment(...))` + `web_environment(origin)`，
  把 `enterprise-im-web` 追加进 `IM_OIDC_ALLOWED_CLIENT_IDS` 并设好 `IM_WEB_*`。
- **但 IdP 侧从不登记这个客户端**。`cmd/im-local-test-idp/main.go:139-148`
  只登记 4 个原生客户端；`internal/testfixtures/localoidc/provider.go` 的 `New()`
  硬性 `len(cfg.Clients) > 4` 报错、非原生 id 报错。

于是两侧配置**互相矛盾**：API 侧放行 `enterprise-im-web`，IdP 侧根本不认识它。
P6-24 验证到的"本机管理台能打开"只到页面为止——`console_ready()`
（`local_env.py:217-222`）只检查 `/web/` 返回 200 HTML，**登录一步都没走过**。

另一个容易误读的点：`internal/testfixtures/localoidc/provider_test.go:154` 的
`TestBrowserCodePKCENonceAndRotatingRefresh` 名字里的 "Browser" 指的只是**授权端点是
浏览器形态的选择页**，它用的客户端仍是 `im-android`（自定义 scheme 回调）。
**此前没有任何测试登记过 HTTPS 重定向的浏览器客户端。**

### 关键设计判断

`localoidc` 的 `redirect()` 对 `Loopback=false` 的客户端本就是**精确字符串匹配**，
所以浏览器客户端**不需要改 `redirect()`** —— 只要把 `RedirectURI` 设成
`origin + "/web/"`。这使改动面远小于预期：无需新增授权路径、无需改令牌签发、
无需改前端一行 JS。

## 2. 改动

`git diff --stat 96dfdf1..c85df4c`：

```
 cmd/im-local-test-idp/main.go                      |  10 +-
 cmd/im-local-test-idp/web_client_test.go           |  110 ++++++++++
 internal/testfixtures/localoidc/provider.go        |   28 ++-
 internal/testfixtures/localoidc/web_client_test.go |  232 ++++++++++++++++++++
 scripts/integration/local_env.py                   |    2 +-
 5 files changed, 378 insertions(+), 4 deletions(-)
```

**产品代码零改动**：改的 3 个非测试文件全部在 `cmd/im-local-test-idp/`
（本机测试身份源）与 `scripts/integration/`（本机联调装配）下，
`internal/webclient/`、`internal/httpserver/`、`internal/access/`、`internal/oidcauth/`
一行未动。

### 五处改动

1. **`internal/testfixtures/localoidc/provider.go`**
   - 新增 `const WebClientID = "enterprise-im-web"`（注释说明它是**本机测试合成主体**，
     不是生产登记）。
   - 新增 `validWebRedirect(value string) bool`：只接受
     `https://127.0.0.1:<1024-65535>/web/`，且要求 `u.String() == value`
     —— 因此带 query、带 fragment、多一段路径、少一段路径、plain http 全部拒绝。
   - `New()`：客户端上限 `> 4` 改为 `> 5`；新增 `web := id == WebClientID` 分支，
     要求 `!c.Loopback && validWebRedirect(c.RedirectURI)`。
   - `callbackCSP()`：新增分支，`validWebRedirect(redirect)` 成立时把 `form-action`
     目标从带路径的完整 URL 改为 origin（`u.Scheme + "://" + u.Host`），
     因为 CSP `form-action` **不接受路径**。
     **原生客户端取值未变** —— 既有 `TestBrowserCSPAllowsOnlyValidatedCallbackDestination`
     仍锁住 `http://127.0.0.1:49152/oauth/callback` 原样，且本次跑绿。

2. **`cmd/im-local-test-idp/main.go`**
   - `RuntimeConfig` 新增 `WebClient bool \`json:"web_client"\``。
   - `uniqueConfigKeys` 的 `allowed` map 加入 `"web_client": true`。
   - `run()` 在 4 个原生客户端循环之后：
     `if cfg.WebClient { clients[localoidc.WebClientID] = localoidc.Client{ID: ..., RedirectURI: origin + "/web/"} }`
     （`origin` 在此之前已由 `listener.Addr()` 算出）。

   `web_client` 做成**必填**键而非可选键，理由有二：
   `uniqueConfigKeys` 要求 `len(seen) == len(allowed)`（所有键必须出现），
   且 `json.Marshal(RuntimeConfig)` 会自动带出 `"web_client":false`，
   因此既有 `configFixture` **无需改动**即仍通过，同时保持 fail-closed。

3. **`scripts/integration/local_env.py:190`** — IdP 配置字典加 `'web_client': True`，
   与第 204 行早已无条件启用 web 客户端的行为对齐。这是本增量唯一的**装配面**改动。

4. **新文件 `internal/testfixtures/localoidc/web_client_test.go`** — 5 个测试。

5. **新文件 `cmd/im-local-test-idp/web_client_test.go`** — `TestWebClientConfigDecidesConsoleLogin`。

### 新增的 6 条测试断言

| # | 测试 | 断言 |
| --- | --- | --- |
| 1 | `TestWebClientCompletesConsoleLogin` | authorize → 选择 → 302 → 换令牌全链跑通；access/id_token 的 `client_id` 与 `nonce` 均绑定到浏览器客户端；code 重放被拒 |
| 2 | `TestWebClientRejectsEveryOtherCallback` | external / other-path / root / native-scheme / query / fragment / loopback-http **七种**回调目标全部 400 |
| 3 | `TestWebClientRegistrationIsShapeBound` | 合法 1 例通过；loopback-flag / missing-path / extra-segment / trailing-slash / wrong-host / plain-http / id-mismatch / sixth-client **八例**全部拒 |
| 4 | `TestWebClientCallbackCSPIsOriginBound` | 浏览器客户端的 `form-action` 收敛到 origin；原生客户端 CSP 取值不变 |
| 5 | `TestWebClientDoesNotLeakIntoNativeClients` | 登记浏览器客户端不改变 4 个原生客户端的任何校验行为 |
| 6 | `TestWebClientConfigDecidesConsoleLogin` | 真起 `run()`：`web_client:false` 时控制台 authorize 返回 **400**，`true` 时返回 **200** |

## 3. 精确命令与退出码

工具链 `go1.27.1 darwin/arm64`（`/opt/homebrew/bin/go`），Python 3.9.6，Docker 29.8.2。

| 命令 | 退出码 | 结果 |
| --- | --- | --- |
| `go vet -mod=readonly ./internal/testfixtures/localoidc/ ./cmd/im-local-test-idp/` | **0** | 无输出 |
| `go build -mod=readonly ./...` | **0** | 无输出 |
| `go test -count=1 -v ./internal/testfixtures/localoidc/` | **0** | `ok ... 1.564s`，既有 7 个 + 新增 5 个全 PASS |
| `go test -count=1 -v ./cmd/im-local-test-idp/` | **0** | `ok ... 2.987s`，既有 4 个 + 新增 1 个全 PASS |
| `cd scripts/tests && python3 -m unittest -v test_local_env` | **0** | `Ran 19 tests in 1.472s` / `OK` |

**无回归**：`internal/testfixtures/localoidc` 既有 12 个测试与
`cmd/im-local-test-idp` 既有 4 个测试全部仍 PASS，
其中包括锁住原生客户端 CSP 与回调校验语义的那几个。

### 一处既有门禁失败（非本增量回归，未修）

`go test ./internal/testfixtures/`（父包）中 `TestIntegrationFixtureIAM` **失败**，
报 `integration fixture missing: IM_TEST_DATABASE_URL`。
该文件头注释写明这是**故意**的门禁 —— "This gate deliberately fails on missing
fixtures; a skipped matrix is not evidence"。该文件本增量未改动，
与本增量无关；按 AGENTS.md「裸 `go test ./...` 会出现依赖夹具的用例失败，
这些不是回归」的既有基线记录在案。

## 4. 真栈验证：管理台登录端到端跑通

这是本增量最关键的证据。起完整本地栈（真实 API + 真实 PostgreSQL + 真实 IdP + 真实反代）：

```
cd scripts && python3 run-local-native-env.py start \
  --state-dir /private/tmp/im-p626-live --go /opt/homebrew/bin/go --lease-seconds 1800
```

`phase=ready`，`origin=https://127.0.0.1:52388`，`api_port=52387`，
schema `im_local_766f0429ffc5109fa5fa3426b2718602`，owner `766f0429ffc5109fa5fa3426b2718602`，
4 个进程（`im-local-test-idp` / `im-outbox-worker` / `im-receipt-worker` / `im-api`）。
IdP 配置确认 `web_client: True`。

验证脚本用 Python 驱动**真实的** authorize / 选择 / 回调 / 换令牌 / 调真实 API，
最终日志 **10/10 通过**：

```
[OK] 0  console page served at /web/: status=200 content_type=text/html; charset=utf-8
[OK] 0b /web/config publishes the browser client: client_id=enterprise-im-web redirect_url=https://127.0.0.1:52388/web/
[OK] 1  authorize reaches identity selector: status=200 selector_fields=2
[OK] 2  selection redirects to /web/ with a code: status=302 target=https://127.0.0.1:52388/web/ code_present=True
[OK] 3  code exchanged for console-bound tokens: status=200 access_token_present=True token_type=Bearer
[OK] 4  /api/v1/me resolves the console identity: status=200 user_id=…0231 employee_no=LOCAL-ALICE memberships=1
[OK] 5  management search authorized: status=200 people=2 has_more=False
[OK] 6  administrator creates a person: status=201 body_keys=['id']
[OK] 7  created person is searchable: status=200 matched=True
[OK] 8  duplicate employee number rejected: status=409 error_code=employee_no_taken

10/10 steps passed
```

**步骤 6 是本项目的业务目标首次被端到端证明**：管理员通过浏览器 PKCE 登录拿到令牌后，
真的在真实 PostgreSQL 里建出了一个人（201 + id），并且步骤 7 立刻能搜到、
步骤 8 的工号 UNIQUE 约束正确返回 409 `employee_no_taken`。
用户最初提的"管理员在系统中新建用户、管理用户信息"到这一步才第一次跑通全链。

栈已干净停止：`{"status": "stopped", "private_runtime_root_removed": true}`。

### 一次性环境数据的诚实说明

`testdata/local-native-env/seed.sql` 含 tenant `…0201`、users `…0231`(alice/LOCAL-ALICE)
`…0232`(bob) 与 `external_identities` 映射，但**没有 admin_grants**。
因此验证时用 `docker exec psql`（postgres 超级用户，不经密码）**临时**插入了一条
group_admin 授权（id `00000000-0000-4000-8000-000000000261`，tenant `…0201`，
membership `…0241`，`effective_from = now() - interval '1 day'`）。

**这条 INSERT 没有进 `seed.sql`，也没有进仓库**。它是当次一次性环境的验证手段。
后果见 §6 第三条。

## 5. 证据文件 SHA256

```
9a7ec222df842f10425a7734daca729ff4c0eb5caee5083007102736d9b6ad80  environment.txt
0c8bdb3481a8d9a1650355bf2481759eab07f15a0079c81b9cee1eb81a4533ec  static-checks.log
6d92aad12c09028cb1ac7491e09449e3cdab20a2148f5cfae519ca9664dbcb4c  live-console-login-run1.log
0b2aab0df46d2542691d0905a8923755e6f1903e0dd157635dc63b8c181d6d9e  live-console-login-run2.log
f0af41043054b8eaccf2b47a5182dc78758b5fe4b1e3e6a7ddca4da92017b088  live-console-login-verify.py
ba2e39762fddb62afb025188772880c84a6628e5e6d387454a85c1a7f1421f86  runtime-summary.json
ed01d44c66e54c78dd09857263d3f307204cb2a79008c638be55e10f9011c4a2  im-local-test-idp.log
6c4277667da0d1967710efea9e2af85a674a61010883de75b4aff8abd2d663a2  im-api.log
1d02a28bf5f3c6e3d34e3b4e9262b7b20f4e24082b5e812cded4c96744b4f97b  state-final.json
246244ea3a50b691c0cbb8d91fdfb832ba43e1f91309f4d79863950f1dc18146  stop.json
```

脱敏与扫描：

- `live-console-login-verify.py` 是**脱敏副本**，建档用的初始口令字面量已替换为
  `<redacted-fixture-password>`（虚构用户的夹具口令，按 AGENTS.md 安全红线不落盘）。
  除此之外与实跑脚本一致。
- 脚本本身从不打印令牌、cookie 值或 verifier；两次运行的日志里也没有。
- 落盘后全目录扫描 `P626-Verify-Only`、`BEGIN * PRIVATE KEY`、`postgres://` 非脱敏形式、
  `eyJhbGciOi`（JWT 前缀），命中数为 **0**。
- `state-final.json` / `runtime-summary.json` 里出现的 `password`、`token` 字样
  全部是**源文件路径的 SHA256 表**（如 `internal/credential/password.go`），不是凭据。

## 6. 不证明什么

- **不证明浏览器 UI 走过**。本地 CA 是自签的，内置浏览器不会信任，会撞证书错误。
  本增量验证的是**协议级端到端**：用 Python（等价于 `--cacert` 显式信任）驱动真实的
  authorize / 身份选择 / 回调 / 换令牌 / 调用真实 API / 写真实 PostgreSQL。
  控制台前端 JS 本身由既有资产测试覆盖
  （`internal/webclient/admin_console_asset_test.go`），本增量未新增 UI 层验证。
  **不要把这条读成"管理台界面已在浏览器里人工点通"。**
- **不证明开箱即用**。步骤 4-8 依赖 §4 那条**临时插入**的 group_admin 授权。
  `run-local-native-env.py` 起完栈后 alice **不是管理员**，
  直接打管理面接口仍会 404 `not_found`。这是**环境数据问题，不是登录问题**：
  登录链（步骤 0-3）在任何起栈后都成立。
- **`web_client:false` → 400 的负控只在单元/二进制层证明**
  （`TestWebClientConfigDecidesConsoleLogin` 真起了 `run()`），
  未在真栈上再跑一次"关掉开关就登不进去"。
- **不证明生产 IdP 可用**。`enterprise-im-web` 是**本机测试合成主体**，
  由 `im-local-test-idp` 登记。真实客户 IdP 仍须自行登记该客户端与其
  `https://<host>/web/` 重定向目标；本增量不产生任何生产登记配置。
- **不证明授权模型正确**。步骤 5-8 只覆盖 group_admin 的一条正常路径，
  未覆盖 scope 边界、跨租户越权、grant 撤销后的即时生效。
- **不覆盖并发**。code 单次使用有单元测试（`TestConcurrentCodeSingleUse`），
  但真栈只跑了一条串行登录链。
- **不构成生产可用**。本记录只是本机一次登录链的运行证据，
  不是客户环境放行。

## 7. 作废与保留：两次失败的验证尝试

**保留，不覆盖。** 两次都是**验证脚本的 bug，不是产品缺陷**，日志原样归档。

### 第一次运行：4/7（`live-console-login-run1.log`）

三处脚本 bug：

| 现象 | 真实成因 | 修法 |
| --- | --- | --- |
| 步骤 2 返回 200 而非 302 | `urllib` 默认**跟随重定向**，落到了 `/web/` 页面。**重定向其实一直是成功的** | 加 `NoRedirect(urllib.request.HTTPRedirectHandler)`，`redirect_request` 返回 `None`（等价于 Go 测试里的 `CheckRedirect = ErrUseLastResponse`） |
| 步骤 4 `/api/v1/me` 返回 400 | 脚本多发了 `X-Acting-Membership-ID`，而 `/api/v1/me` 按契约**明确拒绝**该头（P6-25 已知） | 该请求只发 `Authorization` |
| 步骤 6 返回 400 | 脚本发了 form-urlencoded，而 handler 要 JSON | `Content-Type: application/json` + `json.dumps` |

`im-api.log` 里那两条 `WARN protected request rejected ... error_code=invalid_request`
就是这一轮的痕迹，正是契约在拒绝错误请求，保留作为证据。

### 第二次运行：8/9

步骤 6 变成 **409 `employee_no_taken`** —— 上一轮已建过同号，
是 UNIQUE 约束**正确生效**造成的重跑假象。
修法：工号改为每轮随机 `P626-<sha256[:10].upper()>`，
并把"重号被拒"从假象**固化成断言 8**，于是最终 10/10。

### 其他

- 本增量未修改任何既有门禁测试的名称、断言语义或容器登记方式。
- 既有缺口（非本增量回归，未修）：`internal/testfixtures` 父包的
  `TestIntegrationFixtureIAM` 需要 `IM_TEST_DATABASE_URL`，见 §3。
- `.git/info/exclude` 中新增的一行排除项是**本地**配置，未进任何提交，
  后续增量起真栈仍需要（真栈 harness 的 `validate_start` 要求工作区完全干净）。

## 8. 对后续增量的移交

1. **管理面接口的开箱可用性**。登录已通，但 `seed.sql` 不含 admin_grants，
   所以起栈后没人能直接管。若要"起栈即可管理"，需要一个**引导授权**路径
   （P6-17 的 CLI 是候选），或把合成 group_admin 写进 seed.sql —— 这是产品决策，
   不是测试补丁，本增量刻意没做。
2. **P6-25 的 12 条真库断言可以升级为"登录后带真实令牌"的版本**。
   现在令牌链已通，`internal/httpserver/admin_realdb_test.go` 里那个
   夹具常量 bearer 有机会换成真实 PKCE 令牌。
3. **生产 IdP 登记文档缺失**。`docs/企业IM-生产部署运行手册.md` 尚未写明
   客户 IdP 必须登记 `enterprise-im-web`（或客户自定义 client_id）与
   `https://<host>/web/` 精确重定向目标，以及 CSP `form-action` 只能到 origin 这一约束。
4. **浏览器人工验证仍缺**。需要一个被信任的本地 CA（或 hosts + mkcert 类方案）
   才能在真浏览器里点通管理台；本增量的自签 CA 做不到这一点。