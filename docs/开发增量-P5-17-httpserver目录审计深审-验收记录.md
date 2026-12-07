# 开发增量 P5-17 验收记录（httpserver 深审第二组：目录/审计/法务保留/导入/留存管理）

2026-12-07 · 分支 `codex/p5-17-httpserver-directory-audit-20261207`（base
`b4f311a`，即 P5-12/#113 合入 main 后的 tip）· **纯审查增量：零代码改动、
零测试改动、零依赖变化、零迁移**。承接 P5-15 §7 移交第 1 项的分包深审
**第二组**（P5-16 为第一组）。

## 0 授权与范围说明

授权链：用户指令「继续」——按 P5-16 §5 移交推进第二组。本增量覆盖 8 个文
件（1580 行，管理与合规路径）：

| 文件 | 行数 | 内容 |
|------|------|------|
| `internal/httpserver/directory.go` | 329 | 目录查询（组织/成员/人员搜索/工号查找/成员档案） |
| `internal/httpserver/admin.go` | 304 | 管理路由骨架、bearer 解析、身份与错误写出基座 |
| `internal/httpserver/legal_hold_admin.go` | 229 | 法务保留 放置/释放/列表 |
| `internal/httpserver/import_admin.go` | 194 | 受控导入 API（预授权/幂等应用/查询） |
| `internal/httpserver/audit_admin.go` | 155 | 审计事件查询 |
| `internal/httpserver/retention_admin.go` | 154 | 留存策略 GET/PUT |
| `internal/httpserver/retention_batches_admin.go` | 127 | 留存批次列表 |
| `internal/httpserver/retention_history_admin.go` | 88 | 留存策略历史 |

审查方式：逐行通读 + 消费链追踪（TrustedIdentity/ImportPrincipal 流向
policystore/access/importapply 的每条使用点）。

## 1 审查结论：无安全缺陷；2 项 Info 观察（§3）

### 1.1 admin.go（身份与错误基座）

- `bearerIdentity`：Authorization 头恰一次、Bearer  scheme 大小写不敏感、
  token 拒空白/控制字符、≤8192；`ErrAuthUnavailable` → **503 与 401 严格
  区分**（故障不暴露为凭据无效）；验证后身份 TenantID/UserID 再过
  `validUUID` 形态门。
- `authenticateAdmin`：成员头恰一次 + UUID；**不做 ToLower**——本组重点核
  查项，结论见 §1.8（三个消费组全部有防御或天然安全）。
- `rejectAdmin` 仅记录路径与错误码（不记录令牌/身份值），符合安全红线；
  `writeServiceError` 默认分支先 `slog.Error` 再 503——无 500 泄漏。
- 管理搜索：q 必填 1–100 rune、UTF-8 有效、拒 NUL；limit 1–50 默认 20；
  参数白名单 1–2 个。
- `:end` 动作：段内禁斜杠、`:end` 后缀精确、目标 UUID、体必空、204 +
  `Cache-Control: no-store`。

### 1.2 directory.go

- 四类路由全部严格形态：organizations（无查询串）、organizations/<uuid>/
  members（恰 2 段）、users（q 搜索 / employee_no 查找二选一）、
  memberships/<uuid>（无查询串）。
- 搜索下限 2 rune（`refine_search` 过宽拒绝）、上限 100；工号 ≤128 rune；
  limit ≤20；分页 after 必须 UUID。
- `writeDirectoryError` 封闭映射：400/403/404 + 默认 `slog` 后 503。

### 1.3 legal_hold_admin.go

- `decodeLegalHoldInput`：MaxBytesReader 1024、恰两字段（request_id +
  case_reference/approval_reference）、拒重复键/null/尾随数据/非法 UTF-8
  （RuneError 探测）、request_id 必须 UUID（幂等键）、reference 为有效
  UTF-8 字符串。
- 路由：list 恰 2 段、release 恰 4 段且 hold UUID；会话/保留 ID
  `validUUID` + ToLower；POST 拒查询串、Content-Type 精确
  `application/json`；place 幂等（created → 201，重复 → 200）；
  409 `file_cleanup_in_progress` 显式分类。

### 1.4 import_admin.go（受控导入）

- **独立命名空间** `/api/admin/import-batches`（非 /api/v1）：全库唯一使
  用点确认，受控导入 API 有意隔离；`service==nil` 时 404
  `IMPORT_DISABLED`（fail-closed，不变式 4）。
- 每请求 16 字节 crypto/rand 关联 ID → 上下文 + `X-Request-ID` + 拒绝日
  志，可追溯且不落敏感值。
- 认证加固：30s 认证期限、`ExpiresAt` 非零且未过、Issuer/Subject 非空、
  业务 ctx 期限钉到令牌过期时刻（`RequestContext(start, ExpiresAt)`）。
- **单飞槽**：POST 并发 1（占槽失败 409 `IMPORT_BUSY`；GET 忙时 202
  Accepted）——导入串行化在 HTTP 层即成立。
- 输入治理：Content-Type 经 `mime.ParseMediaType` 精确 json；
  **Content-Encoding 仅允许缺省/空/identity**（拒压缩体）；ContentLength
  预检 + MaxBytesReader 双保险；读期限钉到 ctx；413 与 503 区分
  （MaxBytesError 定向分类）。
- 幂等/冲突：请求 ID 为 UUID 幂等键；Rejected → 409、Replay → 200、新
  建 → 201；错误映射封闭（含 `COMMIT_OUTCOME_UNKNOWN` 显式分类），默认
  503 `IMPORT_DATABASE_UNAVAILABLE`。

### 1.5 audit_admin.go

- 参数白名单 ≤9 键；limit canonical（`strconv.Itoa` 往返一致）1–100；
  action 形态 `^[a-z][a-z0-9_]{0,63}$`；outcome 白名单 allow/deny；
  actor_user_id/resource_id ToLower + UUID/形态校验委托
  `access.ValidateAuditResourceFilter`（resource_id 必须伴随合法
  resource_type）与 `ParseAuditTimeRange`；cursor ≤1024。

### 1.6 retention_admin.go / retention_batches_admin.go / retention_history_admin.go

- 留存策略 PUT：恰三字段全 required（拒重复/null/尾随）、MaxBytesReader
  1024、Content-Type 精确、`expected_version` 乐观并发（400
  `invalid_retention_policy` 分类）、GET 体必空、拒查询串。
- 批次列表：kind 白名单 body/digest、limit 1–500、cursor ≤1024、会话 ID
  ToLower、错误映射封闭（本文件自带显式 503 分支，见 §3 Info-2）。
- 历史列表：limit canonical 往返一致、参数 ≤2 键、体必空。

### 1.7 跨文件一致性

- 所有写路由：体必空或严格 JSON、拒查询串、Content-Type 精确、
  `Cache-Control: no-store`（writeAdminJSON 统一设置）。
- 所有 UUID 入参 `validUUID` 形态门 + 必要处 ToLower；所有错误映射默认
  503，无 500 泄漏路径。
- 幂等键设计一致：导入 request_id（UUID）、法务保留 request_id、留存
  expected_version、回执 duplicate 标志。

### 1.8 P5-15 观察项⑤ 证据链在本组的闭合（补充）

第二组的 `TrustedIdentity`/`ImportPrincipal` 消费链核查完毕：

- **access 包**：`ActingMembershipID` 全部流向 SQL 参数或 uuid 审计列
  （Postgres 规范化），**零 Go 字符串比较**（grep 证实仅空串/形态检查）。
- **importapply 包**：`service.go:37` 服务入口显式
  `strings.ToLower(p.Identity.ActingMembershipID)`——与 policystore 各入口
  同款防御。
- 结论：大写成员头最坏导致行失配→拒绝（fail-closed），**不可能误匹配提
  权**；⑤ 证据链在全部三个消费组闭合。

## 2 运行时证据

- `go build -mod=readonly ./...`（全仓）→ EXIT=0
- `go vet -mod=readonly ./internal/httpserver/... ./internal/access/... ./internal/importapply/...` → EXIT=0
- `go test -count=1 ./internal/httpserver/...` → **ok 238.25s，EXIT=0**
  （该包零夹具依赖，全量有效证据，同 P5-16）
- 完整输出：归档 `01-build-vet-test.log`（SHA256 见 `SHA256SUMS.txt`）
- 归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P5-17-httpserver-directory-audit-20261207/`
  （目录 0700、文件 0600）

## 3 Info 观察项（非缺陷，如实记录，不动代码）

- **Info-1 整数解析规范化不一致**：audit 查询、回执分页、留存历史的 limit
  用 canonical 往返一致校验（拒 `+5`/`05`），而 admin 人员搜索、法务保留
  列表、留存批次列表用裸 `strconv.Atoi` + 范围检查（接受 `+5`/`05`）。
  两种写法都强制范围（1–50/1–500），无越界可能；仅解析严格度不一致，属
  无害风格差异。若未来统一，建议向 canonical 写法收敛。
- **Info-2 可观测性差异**：`retention_batches_admin.go` 默认 503 分支未
  像其余处理器的 `writeServiceError`/`writeDirectoryError` 那样先
  `slog.Error` 再写出——故障时少一条服务端日志。非安全问题（客户端仍收
  封闭错误码），属可观测性不一致。

两项均不构成立项修复门槛（与 P5-11a 深审"值得修"门槛一致：无正确性/安
全影响），移交清单记录备查。

## 4 不证明什么

- **不证明剩余 21 个 httpserver 非测试文件无问题**：第三组（实时/消息/文
  件/群务/原生认证/服务器基座）移交 P5-18（§5）。
- **不证明服务层内部行为**：access/importapply/policystore 实现正确性依
  赖既有具名门禁测试（含 P5-14 整轮 17/17）；本增量为 HTTP 接线层静态审
  查 + 本包无夹具测试全量通过。
- **不证明并发/故障注入行为**：导入单飞槽、期限传播的实际运行时行为不在
  静态审查范围。
- **不证明生产可用**：本仓库全部增量均为开发期验证，不构成生产就绪声明。

## 5 移交

- httpserver 深审第三组（约 21 文件）：realtime.go、conversations.go、
  groups.go、message_content.go、message_search.go、
  cross_message_search.go、message_projection.go、files.go、
  file_content.go、file_content_modes.go、file_capabilities.go、
  file_retention_policy.go、file_upload_policy.go、group_owner_transfer.go、
  group_invite.go、group_remove.go、group_policy_recheck.go、
  group_roster.go、native_auth.go、server.go、runtime_health.go。
- §3 两项 Info 观察备查，未达立项门槛。
- 四个 draft PR（#114～#117）合并顺序由用户决定；本增量 base 为主干，相
  互独立。