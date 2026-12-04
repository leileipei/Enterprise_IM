# 开发增量 P5-09n：/data/misc user-CA 观察项记录（纯记录）

日期：2026-12-04（CST）。分支 `codex/p5-09n-user-ca-20261204`，base main `bb0b1a2`（Merge PR #100 / P5-09l）。**零产品代码改动，纯观察项记录，无新证据文件（无需 SHA256 归档）。**

## 1. 目标

闭合 P4 遗留「/data/misc CA 持久观察项」（P5-09l 验收记录 §11 行 233："`/data/misc` CA 持久观察项未动"）：P5-05 验证（2026-11-30）经 `/data/misc/user/0/security/cacerts/` 安装 user CA 成功，P5-09l 验证（2026-12-03）经 `/data/misc/user/0/cacerts-added/` 注入不生效（webview net_error -202）。两路径均涉及模拟器用户信任库，但指向不同目录且结果不同。本文只记录两路径证据原文与差异，不下机制结论，不做代码改动，不重跑取证。

## 2. 证据（两路径区分）

### 2.1 P5-05 成功路径（2026-11-30，wire.jsonl 取证）

取证源 wire.jsonl（绝对路径见 §5），行 9526 / 10090 / 10190 `event.result.output`（早前轮已核实，未复跑）：

- 行 9526（11:44）：目录列出 `/data/misc/user/0/security/cacerts/0f1ba813.0`，680 B，SELinux 标签 `u:object_r:misc_user_data_file:s0`。
- 行 10090（12:17）：标记 `--- install user store CA ---`。
- 行 10190：`== alice user CA ==` 与 `== bob user CA ==` 各含一个 680 B `0f1ba813.0`。

### 2.2 P5-09l 不生效路径（2026-12-03）

主引用源（本分支可见）：`docs/开发增量-P5-09l-验收记录.md`，以下引文均已逐字核对（2026-12-04）：

- §3「证据环境」表「模拟器」行（行 58）："CA 注入有效解法（本增量实测，双端）：bind mount apex 信任库——`mount --bind /data/local/tmp/cacerts-ro /apex/com.android.conscrypt/cacerts`（内含环境 CA `bad3977e.0`）+ `am force-stop org.chromium.webview_shell`；`/system/etc/security/cacerts` 与 `/data/misc/user/0/cacerts-added/` 注入均不生效（见归档 `env-notes.md` §1）。bind mount 重启后失效（本增量未重启，全程有效）"
- §8「失败尝试保留」（行 167-169）："CA 注入前两次：`/system/etc/security/cacerts` 注入（webview net_error -202）、`/data/misc/user/0/cacerts-added/` 注入（keystore2 无加载日志）均不生效 → bind mount apex 解法（§3）。"
- §9「命令与退出码」（行 184-186）："CA bind mount（双端同命令）：`adb shell \"mount --bind /data/local/tmp/cacerts-ro /apex/com.android.conscrypt/cacerts\"` → rc 0；`adb shell am force-stop org.chromium.webview_shell` → rc 0。"

辅助引文（wire.jsonl 取证，早前轮已核实）：

- 行 50954（`event.part.think`）：含 `12-03 14:54:47.683 E/chromium: [ERROR:ssl_client_socket_impl.cc(877)] handshake failed; returned -1, SSL error code 1, net_error -202`、`/data/misc/user/0/cacerts-added/{bad3977e.0, 8db7d83e.0}`（subject_hash_old 命名）注入无效；同块含"runtime system trust store 在 /apex/com.android.conscrypt/cacerts"。
- 行 52809（`event.args`，tool.call Write）：09l 期 `env-notes.md` 的 Write，content 开头"以下均为 att harness（/private/tmp/im-p5-09l/…）与模拟器本地状态…`/system/etc/security/cacerts` 注入不生效（webview net_error -202）"，可作旁证。

### 2.3 两路径差异

| 项 | P5-05 成功路径 | P5-09l 不生效路径 |
| --- | --- | --- |
| 注入目录 | `/data/misc/user/0/security/cacerts/` | `/data/misc/user/0/cacerts-added/` |
| 文件名 | `0f1ba813.0` | `bad3977e.0`、`8db7d83e.0`（subject_hash_old 命名） |
| 观察结果 | CA 被信任，验证通过 | webview net_error -202（handshake failed） |

待查方向（本文不下结论）：(1) 两目录是否为不同信任源；(2) 文件名命名差异对扫描逻辑的影响；(3) keystore2 目录扫描时机与 webview 进程生命周期的关系（09l 为注入后执行 force-stop）。

## 3. 性质判定

环境观察项，非产品缺陷：产品代码不读取这两个目录；客户端经系统信任库信任（09l 有效解法为 bind mount `/apex/com.android.conscrypt/cacerts`）。两路径差异全部在 harness/模拟器环境的注入方式上。本增量纯记录，零代码改动，零新证据文件。

## 4. 不证明什么

- 不证明 `/data/misc/user/0/cacerts-added/`（或 `/data/misc/user/0/security/cacerts/`）路径在生产设备/正式安装环境可用；全部证据来自模拟器 harness 环境。
- 不证明 webview 信任行为机制根因（cacerts-added 注入为何不生效未定论）。
- 不改变 P5-09l 的验收结论（有效解法仍为 bind mount apex）。
- 本文档不构成任何客户环境放行；不声称生产可用。

## 5. 精确取证命令

wire.jsonl 绝对路径（Kimi Code 会话事件日志，只读）：

    /Users/leo.cui/.kimi-code/sessions/wm_f244a451-9819-4d7a-bd9f-3133ec79dd16/session_ca8ed110-ec9d-439f-83fe-aa2de0d34a89/agents/main/wire.jsonl

P5-05 成功路径（event.result.output）：

    sed -n '9526p' <wire.jsonl> | jq -r '.event.result.output'
    sed -n '10090p' <wire.jsonl> | jq -r '.event.result.output'
    sed -n '10190p' <wire.jsonl> | jq -r '.event.result.output'

P5-09l 辅助引文：

    sed -n '50954p' <wire.jsonl> | jq -r '.event.part.think'
    sed -n '52809p' <wire.jsonl> | jq -r '.event.args'

主引用源核对：

    grep -n -i 'cacert' docs/开发增量-P5-09l-验收记录.md

注：wire 行抽取字段前须先 `jq -c '{type}'` 确认记录类型（行号命中≠该类型记录）；行 52082 为 compaction 记录不作证据，不引用。
