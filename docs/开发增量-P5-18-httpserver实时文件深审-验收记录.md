# 开发增量 P5-18 验收记录（httpserver 深审第三组：实时/消息/文件/群务/原生认证/服务器基座）

2026-12-07 · 分支 `codex/p5-18-httpserver-realtime-files-20261207`（base
`b4f311a`，即 P5-12/#113 合入 main 后的 tip）· **纯审查增量：零代码改动、
零测试改动、零依赖变化、零迁移**。承接 P5-17 §5 移交的分包深审**第三组**
（最后一组；P5-16 为第一组、P5-17 为第二组）。

## 0 授权与范围说明

授权链：用户指令「继续」——按 P5-17 §5 移交推进第三组。本增量覆盖
`internal/httpserver` 剩余 21 个非测试文件（共 3001 行，实时/消息/文件/
群务/原生认证/服务器基座）：

| 文件 | 行数 | 内容 |
|------|------|------|
| `internal/httpserver/conversations.go` | 478 | 会话列表/消息分页/直聊建会话/文本与文件消息发送 |
| `internal/httpserver/realtime.go` | 322 | WebSocket 实时通道（票据/身份复查/连接限额/健康联动） |
| `internal/httpserver/groups.go` | 260 | 群创建与群务子路由分发 |
| `internal/httpserver/file_upload_policy.go` | 247 | 文件上传策略 public/admin 双视图 |
| `internal/httpserver/native_auth.go` | 190 | 原生认证路由（限速/读期限/严格解码） |
| `internal/httpserver/message_content.go` | 184 | 消息体严格解码（含代理码点扫描器） |
| `internal/httpserver/files.go` | 164 | 文件预留/状态路由 |
| `internal/httpserver/file_retention_policy.go` | 138 | 文件留存策略路由 |
| `internal/httpserver/message_search.go` | 126 | 会话内消息搜索 |
| `internal/httpserver/cross_message_search.go` | 124 | 跨会话消息搜索 |
| `internal/httpserver/group_owner_transfer.go` | 112 | 群主转让 |
| `internal/httpserver/group_invite.go` | 112 | 群邀请 |
| `internal/httpserver/group_remove.go` | 93 | 群成员移除 |
| `internal/httpserver/file_content.go` | 83 | 文件内容上传（PUT） |
| `internal/httpserver/message_projection.go` | 82 | 消息投影（redacted/legacy 占位） |
| `internal/httpserver/file_capabilities.go` | 63 | 文件能力通告 |
| `internal/httpserver/group_policy_recheck.go` | 53 | 群策略复查 |
| `internal/httpserver/group_roster.go` | 49 | 群成员名单 |
| `internal/httpserver/server.go` | 47 | 服务器基座（路由注册/关闭态） |
| `internal/httpserver/runtime_health.go` | 41 | 运行时健康探针 |
| `internal/httpserver/file_content_modes.go` | 33 | 文件内容 GET/PUT 模式开关 |

审查方式：逐行通读 + 消费链追踪（消息/文件/群务入参到 policystore 调用
的每条使用点；files.go 预留 ID 追至服务层 `GetOwnFile`）。

## 1 审查结论：无安全缺陷；本组新增 2 项 Info 观察（§3）

### 1.1 conversations.go

- 会话列表：查询参数白名单、`decimalDigits` + 范围校验、cursor ≤256、
  体必空；`serveMessagePage`：`after_seq` 必填 + `decimalDigits`、limit
  1..500、`message_format` 仅 `typed_v1`。
- `serveTextMessage`：设备头若出现必须成对合法
  （`receiptDeviceHeader` → ctx，缺头不送）；体 ≤128KB；Content-Type
  精确 `application/json`（charset 仅 utf-8）。
- 文件消息：`sendFile` 缺失 → 503 `file_message_unavailable`
  （fail-closed，不变式 4）；`writeMessageError` 封闭映射（410
  `retry_window_expired`、409 系、429、默认 `slog` 后 503，无 500 泄漏）。
- `startDirectConversation`：`DisallowUnknownFields` + EOF 尾检 + target
  UUID 形态门。

### 1.2 message_content.go（严格解码）

- `decodeMessageSendRequest` 严格类型化解码：拒重复键、null、尾随数据、
  非法 UTF-8；按 `message_type` 字段白名单（text/file）、未知键拒绝；
  终验委托 `policystore.ValidateMessageSendRequest`。
- 无 `message_type` 走 legacy 路径（`DisallowUnknownFields` 仅
  client_msg_id/text）。
- **file 类型拒重复键 + `validJSONSurrogates` 手写扫描器**：拒绝孤立代理
  码点、要求合法代理对，防止 `encoding/json` 将孤立代理静默替换为
  U+FFFD 改变 caption/字段同一性；扫描器对 `\"`/`\\` 转义处理正确
  （核对转义分支覆盖）。

### 1.3 realtime.go

- 一次性票（Issue/Consume）+ subprotocol 传票据（`enterprise-im.v1` +
  `ticket.` 前缀 + TicketKey 校验）；socket 拒绝 Authorization 头/查询串/
  体；读限 1024（只写 socket，消息内容不经 WS）。
- ready 帧 `resync_required:true`；5s 周期 + 通知触发身份复查
  （`RealtimeIdentityActive`：错误→InternalError 关闭、失效→PolicyViolation，
  均 fail-closed）；30s ping；全部写带 5s 超时。
- 每用户 5 连接/全局 5000 限额（mutex + ToLower key）；source 不可用时
  `/health/ready` 联动 503；关闭态装配。

### 1.4 groups.go + group_* 5 文件

- `createGroup`：体 ≤4096、成员 1..20、含自身去重、名称 ≤120 rune 且无
  控制字符、幂等（201 created / 200 重复）。
- 子路由严格白名单分发（membership/members/leave/invitations/removals/
  owner-transfers/policy-rechecks/messages），无通配泄漏。
- 各 POST 体 ≤1024、恰字段全 required、UUID 校验、拒重复键/尾随数据；
  错误映射封闭（403 `group_permission_denied` 分类、409
  `owner_transfer_required`/`idempotency_conflict`/`group_policy_blocked`）。

### 1.5 message_search.go / cross_message_search.go

- 6 段路径严格形态、会话 ID ToLower、`NormalizeMessageSearchQuery`、
  limit 1..50（cross 版另有 canonical 往返校验）、cursor ≤2048、kind 白
  名单 all/direct/group、体必空。

### 1.6 message_projection.go

- redacted 处理 fail-closed：file 消息附件缺失强制 Redacted；available
  需 size>0 + filename + media type；legacy 客户端文件消息给占位文本——
  无内容泄漏路径。

### 1.7 files.go（含疑点排除）

- reserve/status 路由严格；`decodeFileObject` 4096 严格解码、`fileDecimal`
  canonical 字符串整数、幂等 201/200、`writeFileError` 封闭（410/413/
  415/409 系、默认 503）。
- **疑点已排除**：`parts[4]`（文件 ID）未在 HTTP 层过 `validUUID`，但服
  务端 `internal/policystore/file_reservation.go:107 GetOwnFile` 有完整防
  御（fileIdentity + directoryUUIDPattern → ErrFileNotFound(404) +
  ToLower），且 reserve 路径经 `files.NormalizeCreate`
  （`create.go:47-50` uuidPattern 校验）——委托服务层安全，非观察项。

### 1.8 file_content.go / file_content_modes.go / file_capabilities.go

- PUT-only 上传（GET 放行给已审的下载处理器）；octet-stream 精确；读/写
  期限 + ctx 期限 + AfterFunc 强制关体；构造期边界校验（receive≤0 或
  total<receive 拒绝装配）；ErrNodeBusy → 429 + Retry-After。
- GET 需 businessEnabled 否则 503、PUT 需 uploadEnabled；caps 仅反映装配
  （"never a file grant"）；拒绝 Content-Encoding/TransferEncoding/
  ContentLength≠0。

### 1.9 file_upload_policy.go / file_retention_policy.go

- 共享 `decodeFileObject` 严格解码；public/admin 路由分视图（public GET
  只回有效策略，隐藏 budget/version/approval——`filePolicyDTO(p, !public)`）；
  PUT 仅 admin；history 用 canonical limit。

### 1.10 native_auth.go

- RawPath 拒绝（404 防路径编码歧义）；全请求 5s 读期限（slowloris 防护）
  + 未消费体 Connection close；client IP 经 netip（拒 unspecified/zone）；
  per-IP `AllowRequest` 限速（429 + Retry-After，ceil(delay)≥1）；
  ctx.Done 关体 goroutine。
- `decodeNativeJSON` 4096 限 + 413 + 超时/400 区分 + `decodeReceiptJSON`
  严格白名单；`nativeAuthError` 封闭（401 invalid_grant / 默认 503 不泄漏
  细节）；`HandlerWithClosedNativeAuth` 关闭态 404。

### 1.11 server.go / runtime_health.go

- 健康探针、单一 2s 预算、nil 检查拒绝装配（无静默降级路径）。

## 2 运行时证据

- `go build -mod=readonly ./...`（全仓）→ EXIT=0
- `go vet -mod=readonly ./internal/httpserver/...` → EXIT=0
- `go test -count=1 ./internal/httpserver/...` → **ok 238.24s，EXIT=0**
  （该包零夹具依赖，全量有效证据，同 P5-16/P5-17）
- 完整输出：归档 `01-build-vet-test.log`（SHA256 见 `SHA256SUMS.txt`）
- 归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P5-18-httpserver-realtime-files-20261207/`
  （目录 0700、文件 0600）

## 3 Info 观察项（非缺陷，如实记录，不动代码）

- **Info-3 429 退避头不一致**：`writeMessageError`（conversations.go）与
  realtime claim 的 429 分支未设 `Retry-After`，而 receipts/devices/native/
  file_content 的 429 均设。客户端退避策略不一致，无害（非安全缺陷）。
- **Info-4 可观测性差异（P5-17 Info-2 同族）**：message_search/
  cross_message_search/files 的 `writeFileError` 默认 503 分支未像
  `writeMessageError` 那样先 `slog` 再写出——故障时少一条服务端日志。
  非安全问题（客户端仍收封闭错误码）。

两项均不构成立项修复门槛（与 P5-11a 深审"值得修"门槛一致：无正确性/安
全影响），移交清单记录备查。

## 4 不证明什么

- **不证明服务层内部行为**：policystore/files/access 实现正确性依赖既有
  具名门禁测试（含 P5-14 整轮 17/17）；本增量为 HTTP 接线层静态审查 +
  本包无夹具测试全量通过。
- **不证明并发/故障注入行为**：realtime 连接限额、身份复查、单飞类路径
  的实际运行时行为不在静态审查范围。
- **不证明生产可用**：本仓库全部增量均为开发期验证，不构成生产就绪声明。

## 5 移交

- **无剩余 httpserver 非测试文件**：至此 P5-11a §8 / P5-15 §7 / P5-16 §5 /
  P5-17 §5 移交清单全部闭合（33+2 文件深审完毕），httpserver 深审收官。
- §3 两项 Info 观察备查，未达立项门槛（连同 P5-17 Info-1/Info-2 累计
  备查）。
- 五个 draft PR（#114～#118）与本增量 PR 合并顺序由用户决定；本增量
  base 为主干，相互独立。