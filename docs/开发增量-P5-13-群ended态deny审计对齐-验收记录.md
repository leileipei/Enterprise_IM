# 开发增量 P5-13 群 ended 态发消息 deny 审计对齐 — 验收记录

- 分支：`codex/p5-13-group-ended-deny-audit-20261206`（base `b4f311a`，P5-12 合并提交）
- 日期：2026-12-06（CST）
- 来源：P5-11a 验收记录 §8 移交清单深审观察项 **①**——群 `ended` 状态发消息
  无审计 deny（`group_message_send.go` 原 410-412 行），与直聊路径
  `messages.go:221-226`（`conversation_unavailable` 审计 deny）不一致。
- 范围：仅 `internal/policystore` 群消息发送路径 + 新增测试；**零** HTTP 层、
  Web 客户端、迁移改动；对外错误语义不变（仍 `ErrMessageNotAvailable`）。
- 证据归档：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P5-13-group-ended-deny-audit-20261206/`
  （目录 0700、文件 0600）。证据 SHA256 见该目录 `SHA256SUMS.txt`。

## 1. 变更内容

| 文件 | 变更 |
| --- | --- |
| `internal/policystore/group_message_send.go` | `sendGroupMessageOnce` 中 `groupStatus != "active"`（非 `policy_blocked`，即 `ended`）分支补 `finishMessageSend(..., "deny", "conversation_unavailable", at)` 后再返回 `ErrMessageNotAvailable`；与直聊 `messages.go:221-226` 及本函数 `policy_blocked`、`group_member_unavailable`、`conversation_context_changed` 各 deny 分支同构（审计与返回同事务提交） |
| `internal/policystore/group_message_send_test.go` | 新增 `TestSendGroupTextMessageAuditsDenyOnEndedGroup` |

设计说明：

- 原因码沿用既有 `conversation_unavailable`（`conversations.go:147`、
  `message_pull.go:99`、直聊 `messages.go:222` 已用）；`audit_events.reason`
  无封闭集 CHECK（`000003_policy_store.up.sql:8` 仅非空校验），不新增码值。
- 资源 ID 传 `groupID`，与本函数其余群 deny 分支一致（直聊传空串因其会话
  不可用场景；群行存在且已锁定，记录资源 ID 可审计性更强）。
- 非成员探测路径不变：成员检查先于状态检查，仍走 `group_member_unavailable`
  或成员不可用分支，`TestSendGroupTextMessageOutsiderCannotProbeBlockedGroup`
  复验通过。
- 不变式核对：本变更只**增加** deny 审计行，不改变任何 allow 路径、错误语义
  （401/403/404/409/503 映射不变）、fail-closed 默认值或数据库约束。

## 2. 精确命令与退出码

测试夹具：临时 PostgreSQL 16（本地一次性容器，凭据不入归档）：

```sh
IM_TEST_DATABASE_URL='<本地临时容器 DSN>' \
  go test -count=1 -timeout 120s -v \
  -run TestSendGroupTextMessageAuditsDenyOnEndedGroup ./internal/policystore/
```

**红（修复前）**：退出非 0，`group_message_send_test.go:757: ended group deny
audit: 0 <nil>`——错误语义 `ErrMessageNotAvailable` 已正确，仅审计行缺失
（red-test.log）。

**绿（修复后）**：退出 0，PASS（green-named-tests.log，含防探测与任职校验
两个相邻回归用例，共 3 用例全过）。

构建健康（仓库纪律）：

```sh
go build -mod=readonly ./...        # 退出 0（build-vet.log）
go vet   -mod=readonly ./internal/policystore/        # 退出 0（build-vet.log）
```

全包回归：

```sh
IM_TEST_DATABASE_URL='<本地临时容器 DSN>' \
  go test -count=1 -timeout 30m ./internal/policystore/
# 结果见第 3 节
```

## 3. 运行时验证结果

全包回归（`go test -count=1 -timeout 30m ./internal/policystore/`，临时
PostgreSQL 夹具，**624.43s 完整跑完**，退出 1 为夹具红基线，见
full-package-regression.log）：

- **顶层 FAIL 39 个，与 P5-11a 验收记录记载的基线数量完全一致**，且逐项
  归因全部为夹具缺失：`IM_TEST_REDIS_URL` 缺失 14、专用上传角色缺失 17、
  生产 API readiness 父行 2（各 ~21–24s）及对应顶层父行；日志中**不存在
  任何非夹具原因**的失败（无标注子测试为 0）。
- 群消息发送 / 直聊消息 / 会话路径**零失败**；名称含 group 的两个失败子测试
  （`TestFileBusinessProcessRP14/group_unknown`、
  `TestWebFileRealLifecycle/group`）经核对均为文件业务流测试因
  `IM_TEST_REDIS_URL` 缺失而失败，与本变更无关。
- 本变更新增用例 `TestSendGroupTextMessageAuditsDenyOnEndedGroup` 在全量
  运行中通过（非 -v 模式无 PASS 行；具名运行见 green-named-tests.log）。
- 同一基线连跑两轮（首轮输出仅尾 30 行、第二轮全量落盘），失败构成一致。

结论：修复后全包回归**基线不变、零新增失败**，符合 AGENTS.md「夹具红基线」
记载（历史基线非回归）。

## 4. 不证明什么

- 本记录只证明**群 ended/suspended 态发消息的 deny 审计**与直聊对齐；
  **不证明生产可用**，不构成客户环境放行。
- 移交清单其余 5 项 Info 观察项（②～⑥）仍按 P5-11a 结论保留为设计选择或
  不可触发项，未动。
- 全包回归夹具缺口（Redis、专用上传角色、生产 API 依赖）与深审范围外路径
  （文件搜索、HTTP 层、租约语义）仍非本增量范围。
- 未覆盖 Web 客户端对新增审计行的展示（审计行只增不改，无对外语义变化）。