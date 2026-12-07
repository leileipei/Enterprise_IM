# 开发增量 P6-04 验收记录（本地 JWT 令牌）

2026-12-07 · 分支 `codex/p6-04-local-jwt-token-20261207`（base `589cb9d`，即 main 当前头；
P6-01/P6-02/P6-03 已分别并入 main，本增量**不再叠加**，直接以 main 为基）·
**产品代码增量（纯加法、无在线行为变化）+ 测试**。承接「方案 B：本地身份提供方」第四增量。

## 0 授权与范围说明

授权链：用户选定方案 B 并确认按增量推进；P6-03 合并后用户指示「按照你的建议继续推进」，
即采纳本记录先前汇报中给出的默认设计（RS256 + 密钥环境注入）推进 P6-04。本增量交付
**本地访问令牌的签发与校验**这一层：`Signer.Issue` 从一次成功的本地认证
（`localauth.AuthenticatedIdentity`）铸造 RS256 JWT；`Authenticator` 校验此类令牌并映射为
受保护路由中间件所消费的 `httpserver.VerifiedIdentity`。

缺口：P6-01～P6-03 已能存储凭据、判定认证、执行锁定状态机，但**没有任何令牌层**——即使
`Login` 成功也没有可发放给客户端的会话凭证。本增量补上「令牌签发/校验」这一环，为下一增量
的登录端点与认证器组入奠基。

关键架构核实（决定本增量边界与实现）：

- **`httpserver.Authenticator` 接口**为 `Authenticate(ctx, token string)
  (VerifiedIdentity, error)`（`internal/httpserver/admin.go:37`）；Bearer 中间件
  `bearerIdentity`（`admin.go:201`）从 `Authorization: Bearer` 提取令牌调用之，
  `ErrAuthUnavailable`→503、其它错误→401，并要求 `TenantID`/`UserID` 为合法 UUID。本增量的
  `Authenticator` 实现该接口，可被组入；但**本增量不接线**（见下）。
- **本地与 OIDC 令牌以 issuer 区分**：OIDC 认证器（`internal/oidcauth`）强制其配置的 issuer
  并校验 RS256+JWKS。本地令牌采用**不同的 issuer**（运维注入），且本 `Authenticator` 强制
  自身 issuer，故一个提供方的令牌会被另一个拒绝，互不串认。
- **RS256 + kid 密钥环**：按先前汇报的建议默认采用 RS256（私钥签/公钥验，利于多服务分发与
  轮换）。`Signer` 持单把私钥 + 非空 kid；`Authenticator` 持按 kid 索引的公钥环，kid 不在环中
  即拒绝，从而支持密钥轮换（轮换期临时同信两把钥匙）。
- **fail-closed（不变式 4）**：本增量**不新增任何路由或开关**，`cmd/im-api/main.go` 未改动；
  `localauthtoken` 是新包且**当前无任何在线调用方**，生产默认不签发也不接受本地令牌。登录端点
  调用 `Login`+`Issue`、本地与 OIDC 认证器组入 `httpserver.Authenticator`、边缘限流、登录审计
  设计均属下一增量。
- **零 go.mod 外依赖**：RS256 签发/校验复用 go.mod 已有的 `github.com/golang-jwt/jwt/v5
  v5.3.1`；RSA 密钥与随机 jti 用标准库 `crypto/rsa`、`crypto/rand`。未引入新依赖。
- **凭据不出境**：测试身份全部虚构；令牌与归档不含任何真实口令/私钥；`Issue` 绝不清真口令或
  摘要入令牌，`VerifiedIdentity` 仅含身份解析所需字段。

遵循的不变式：

- **错误语义（不变式 5）**：本地令牌校验失败一律 `ErrInvalidToken`（Bearer 中间件渲染为 401）；
  无外部依赖故无 503 路径；构造期配置/密钥非法即返回错误（fail-closed，非运行期降级）。
- **数据库层不放宽（不变式 3）**：未改任何迁移。
- **令牌时间精度**：JWT 时间 claim 为秒级（NumericDate），`Issue` 将签发时刻截断到秒，使返回的
  过期时刻与令牌实际编码值严格一致（避免登录端点回报的 `expires_in` 与令牌不符）。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/localauthtoken/token.go` | `71401b8b5166301032967dd25f217bde4a4cf8b51bbddc36ff315143e48ebeb3` | `Config`（Issuer/Audience/TTL/Now，校验非空与 TTL>0）；`Signer.Issue` 铸 RS256 JWT（sub=用户、tenant_id 自定义 claim、随机 jti、iat/exp 秒级）；`Authenticator.Authenticate` 实现 `httpserver.Authenticator`：仅 RS256、强制 issuer/audience、必需 exp/iat、kid 命中公钥环、sub 非空，映射 `VerifiedIdentity` |
| `internal/localauthtoken/token_test.go` | `f03168d935d4632a9f7403fdf5f580f2118476a5924b97cf1680cdfd1266fc2d` | 纯 crypto 集成测试（15 例）：签发→校验往返/空身份拒绝/篡改签名/过期/错误 issuer/错误 audience/错误签名密钥/未知 kid/缺失 kid/**HS256 alg-confusion 攻击**/空 subject/畸形令牌/密钥轮换接受当前并拒绝已退役/Signer 配置校验/空密钥环拒绝 |

`Issue` → `Authenticate` 数据流：`localauth.AuthenticatedIdentity{TenantID,UserID,...}` →
`Signer.Issue`（sub=UserID、tenant_id=TenantID、iss/aud=配置、exp=iat+TTL 截断到秒、随机 jti、
kid 头）→ 紧凑 RS256 令牌 → `Authenticator.Authenticate`（验签+iss/aud/exp/iat+kid+sub）→
`httpserver.VerifiedIdentity{TenantID,UserID,ExpiresAt,Issuer,Subject}`。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-04-local-jwt-token-20261207/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`（`shasum -c` 全部 OK）。
Go 1.27.1 darwin/arm64；回归连一次性 PostgreSQL 16（`postgres:16-alpine`，127.0.0.1:55435，
独立容器，未触碰机器上其它在跑的 compose 项目），测后已销毁。`localauthtoken` 测试为纯
crypto，不依赖数据库。

- `go build -mod=readonly ./internal/localauthtoken/...` → EXIT=0；
  `go vet ./internal/localauthtoken/... ./internal/localauth/... ./internal/oidcauth/...`
  → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -v ./internal/localauthtoken/...` → **15/15 PASS**，EXIT=0
  （`02-localauthtoken-test.log`）。
- `go test -count=1 -p 1 ./internal/localauthtoken/... ./internal/localauth/...
  ./internal/credential/... ./internal/access/...` → 四包均 ok，EXIT=0（`03-regression.log`），
  确认未波及既有凭据/权限/认证包。
- `go build -mod=readonly ./...` → EXIT=0（`04-full-build.log`），全量构建无回归。

夹具说明（非回归）：首次并行跑回归时 `internal/access` 出现
`duplicate key ... pg_extension_name_index`，系多包并发对同一库执行
`000001_group_foundation.up.sql:3` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）
产生的目录竞态；以 `-p 1` 串行重跑即全过。本增量仅新增 `internal/localauthtoken`（无包导入），
不触及 `internal/access`，该现象与本增量无关，符合 AGENTS.md「历史基线」界定。

## 3 不证明什么

- **不证明登录能力**：本增量**无 HTTP 端点、未接线、未组入运行中的认证链**；`localauthtoken`
  当前无在线调用方，用户此刻**仍无法用本地口令登录**。登录端点（调用 `Login`+`Issue`）+
  本地与 OIDC 认证器组入 `httpserver.Authenticator` + 边缘限流属下一增量。
- **不证明令牌撤销/实时状态复验**：本 `Authenticator` 为**无状态**校验（验签+claims），**不**在
  每次请求时复验账户当前的锁定/禁用状态；用户被锁定或禁用后，已签发令牌在过期前仍有效。是否
  引入每请求状态复验或令牌撤销清单（jti 黑名单）属后续设计决策，本增量不背书。
- **不证明时钟偏移容差**：未配置 `WithLeeway`；签发与校验若跨服务且时钟不同步，临界过期令牌可能
  抖动。单二进制部署无此问题；多服务部署的 leeway 属后续考量。
- **不证明密钥的 PEM 加载/KMS 集成/轮换运维**：本增量只接受内存中的 RSA 密钥与公钥环；私钥从
  PEM/环境/KMS 的加载、kid 轮换的运维流程属后续增量。
- **不证明登录审计**：令牌签发/校验事件不入 `audit_events`（结构不允许，承 P6-02/P6-03）；
  认证事件如何审计是登录端点增量的设计决策。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- 增量 5（登录端点 + 认证器组入 + 限流 + 审计设计）：`POST` 登录端点调用 `localauth.Login` →
  `localauthtoken.Signer.Issue` 发放令牌；构造本地 `Authenticator` 并与 OIDC 认证器组入
  `httpserver.Authenticator`（按 issuer 路由）；私钥从环境/配置加载（`IM_*`）；边缘限流
  （`golang.org/x/time` 已在 go.mod）；**需决策**登录审计落地方式（专用认证事件表 vs 扩
  `audit_events`，后者触数据库层红线）。
- 增量 6（用户与权限管理 API）：管理员新建/停用用户、分配任职与 `admin_grants` 的 HTTP API，
  调用 P6-01 的 `SetUserPassword`/`DisableUserCredential`；管理台 UI 后置。
- 本增量 draft PR base=main `589cb9d`；合并顺序由用户决定。