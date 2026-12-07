# 开发增量 P5-16 验收记录（httpserver 深审第一组：回执/设备/客户端策略/自身上下文）

2026-12-07 · 分支 `codex/p5-16-httpserver-receipts-devices-20261207`（base
`b4f311a`，即 P5-12/#113 合入 main 后的 tip）· **纯审查增量：零代码改动、
零测试改动、零依赖变化、零迁移**。承接 P5-15 §7 移交第 1 项（"httpserver
其余 33 个非测试文件的深审，建议按包拆增量"）的**第一组**。

## 0 授权与范围说明

授权链：用户指令「继续」——按 P5-15 §7 移交建议推进 httpserver 分包深审。
本增量覆盖第一组 4 个文件（912 行，安全关键的回执/设备路径）：

| 文件 | 行数 | 内容 |
|------|------|------|
| `internal/httpserver/receipts.go` | 377 | 回执/同步/未读路由与 DTO |
| `internal/httpserver/devices.go` | 375 | 设备注册/吊销/续期、关闭态、写限速 |
| `internal/httpserver/client_policy.go` | 93 | 客户端策略 GET/PUT 与能力发现 |
| `internal/httpserver/self_context.go` | 67 | `/api/v1/me` 身份自举 |

审查方式：逐行通读 + 装配链追踪（`cmd/im-api/main.go` 洋葱装配 →
`receipt_runtime.go` 组装函数 → fail-closed 回退）。剩余两组（目录/审计/
管理类、实时/消息/文件类，29 文件）移交后续增量，见 §5。

## 1 审查结论：无缺陷

### 1.1 receipts.go

- **路由严格形态**：action 白名单（sync/delivered/read/receipts/unread），
  路径段数精确匹配（`receipts/users` 必须恰 4 段，其余必须恰 2 段），
  会话 ID `validUUID` + `strings.ToLower`（:108）；方法强制（delivered/
  read 为 PUT，其余 GET），405 带 `Allow`。
- **认证与身份**：`bearerIdentity` → `deviceActingIdentity`（成员头恰一次
  + UUID + 全字段 ToLower）→ `receiptDeviceHeader`（设备头恰一次、token
  43 字符 base64url strict、32 字节、重编码往返一致——与 sync proof 同一
  规范化标准 `validReceiptProof`）。
- **输入严格性**：PUT 拒绝任何查询串；`decodeReceiptJSON` 体白名单
  （delivered 仅 `sync_proof`、read 仅 `seqs`）；`receiptSeqList` 要求
  严格递增（`n <= last` 拒绝）+ canonical 整数（往返一致，拒前导零/加号），
  read ≤500、receipts 查询 ≤100；sync `limit` ≤500 默认 100、
  `message_format` 仅 `typed_v1`；unread/users 拒绝多余查询参数。
- **sync 响应 fail-closed**（`deviceSyncDTO` :325-376）：非 redacted 消息
  缺内容租约或任一时间为零值 → 整体错误（"content lease unavailable"）；
  `cache_until` 钳制到 JWT 过期（绝不延长令牌）；online 租约四重校验
  （非零、晚于 ServerTime、≤5s 窗口、≤ContentExpiresAt）；**写出前复查
  令牌未过期**（:181-184，过期则 401）——与 P5-15 已审的下载路径同一
  lock-then-recheck 纪律。
- **错误映射封闭**（`writeReceiptError` :265-283）：400/404/410
  （sync_proof_expired）/409（sync_gap、sync_context_changed）/429 +
  `Retry-After: 1`（sync_proof_quota）；默认落入 `writeDeviceError`。

### 1.2 devices.go

- **路由严格形态**：`/api/v1/devices`（GET 列表、POST 注册）、
  `/devices/<uuid>`（DELETE 吊销）、`/devices/<uuid>/renew`（POST）；
  其他形态 404；ID `validUUID` + ToLower；方法强制带 `Allow`；除列表 GET
  外一律拒绝查询串。
- **renew 绑定**：设备头 ID 必须与路径 ID 一致（:136-139，否则 401
  invalid_device）——防止用 A 设备令牌续期 B 设备；体 ≤2048 字节且仅允许
  空对象（字段白名单为空 → 任何键拒绝）。
- **注册体**：恰三字段全 required（`len(seen) != len(fields)` 拒绝）、
  拒 null/重复键/未知键/尾随数据（EOF 校验 :282-284）、UTF-8 校验、
  Content-Type 精确 `application/json`、≤2048 字节。
- **错误映射 fail-closed**（`writeDeviceError` :212-238）：409
  registration_exists（含 device_id）/401（带 `WWW-Authenticate: Bearer`）
  /400/403/404/409（quota、version_conflict）/429 + `Retry-After`；
  **默认 503 unavailable**——无 500 泄漏路径，符合不变式 5。
- **关闭态与限速**：`HandlerWithClosedReceipts`（:48-56）在功能关闭时把
  全部回执/设备/策略路由 404（不变式 4 fail-closed）；
  `HandlerWithReceiptWriteLimit`（:355-375）对回执路由的
  POST/PUT/DELETE 先做按用户写限速再放行。
- **装配链确认**：`assembleReceiptRoutes`/`assembleDeviceRoutes`
  （`cmd/im-api/receipt_runtime.go:61-71`）在 `!cfg.Enabled` 时返回
  ClosedReceipts 包装；main.go 另有总开关回退（:291-293）——双层关闭态
  一致。

### 1.3 client_policy.go

- 方法矩阵正确：admin/client-policy GET+PUT，me/client-capabilities 仅
  GET（PUT → 405 `Allow: GET`）；拒绝查询串；GET 要求空体。
- PUT 体恰五字段全 required，`expected_version` canonical 非负整数
  （乐观并发，冲突经 `writeDeviceError` → 409 version_conflict）。
- `canonicalReceiptInt`（:22-25）：ParseInt + 非负 + 正数选项 +
  `FormatInt(n,10) == raw` 往返一致——拒绝前导零、加号、空白。
- **设计观察（非缺陷）**：capabilities 响应 `ReceiptsEnabled: true` 为硬
  编码——该路由仅在回执启用时装配（§1.2 关闭态 404），故值由装配门保
  证而非查询得出；语义自洽，记录备查。

### 1.4 self_context.go

- `/api/v1/me` 仅 GET；**显式拒绝 `X-Acting-Membership-ID` 头**（大小写
  不敏感遍历 :37，:60-66）——自举路由不允许冒充成员身份，与其余路由的身
  份模型区分清晰；拒绝查询串与非空体（1 字节探测）。
- 错误映射：ErrForbidden → 403 invalid_identity；其余 → 503（先
  `slog.ErrorContext` 记录再 fail-closed），日志仅含错误对象不含令牌，符
  合安全红线。

## 2 跨文件一致性核对

- 三处 token/proof 规范化（`validReceiptProof`、`receiptDeviceHeader`
  内联、`canonicalReceiptInt`）标准一致：固定长度 + strict base64url +
  32 字节 + 重编码往返。
- 429 一律带 `Retry-After: 1`；401 一律带 `WWW-Authenticate: Bearer`
  （`writeDeviceAuthError`）。
- 身份小写化在本组全部入口完成（oidcauth DB 侧规范化 + 入口 ToLower 双
  保险，与 P5-15 观察项⑤结论互证）。
- 关闭态（ClosedReceipts）、总开关（main.go `!enabled`）、组件级
  （assemble 函数）三层 fail-closed 一致。

## 3 运行时证据

- `go build -mod=readonly ./...`（**全仓**）→ EXIT=0
- `go vet -mod=readonly ./internal/httpserver/... ./cmd/im-api/...` → EXIT=0
- `go test -count=1 ./internal/httpserver/...` → **ok 238.22s，EXIT=0**
  （该包无任何夹具依赖测试——`grep -l IM_TEST_INTEGRATION_GATE
  internal/httpserver/*_test.go` 计 0——故本包测试为全量有效证据，非
  AGENTS.md 所述裸跑基线失败场景）
- 完整输出：归档 `01-build-vet-test.log`（SHA256 见 `SHA256SUMS.txt`）
- 归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P5-16-httpserver-receipts-devices-20261207/`
  （目录 0700、文件 0600）

## 4 不证明什么

- **不证明剩余 29 个 httpserver 非测试文件无问题**：仅覆盖第一组 4 文件；
  目录/审计/管理类与实时/消息/文件类移交后续增量（§5）。
- **不证明服务层内部行为**：`policystore` 回执/设备/策略实现的正确性依赖
  既有具名门禁测试（P5-01～P5-10 系列与 P5-14 整轮门禁），本增量为 HTTP
  接线层静态审查 + 本包无夹具测试全量通过。
- **不证明并发/故障注入行为**：写限速、租约竞争等运行时行为不在静态审查
  范围。
- **不证明生产可用**：本仓库全部增量均为开发期验证，不构成生产就绪声明。

## 5 移交

- httpserver 深审第二组（目录/审计/管理类，约 8 文件 1580 行）：
  directory.go、admin.go、audit_admin.go、legal_hold_admin.go、
  import_admin.go、retention_admin.go、retention_batches_admin.go、
  retention_history_admin.go。
- httpserver 深审第三组（实时/消息/文件/群务类，约 21 文件）：realtime.go、
  conversations.go、groups.go、message_*.go、file_*.go（除已审的
  file_download/file_search）、group_*.go、native_auth.go、server.go、
  runtime_health.go 等。
- 三个 draft PR（#114 P5-13、#115 P5-15、#116 P5-14）合并顺序由用户决定；
  本增量 base 为主干，与三者独立。