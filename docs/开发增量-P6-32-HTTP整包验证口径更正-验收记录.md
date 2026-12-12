# 开发增量 P6-32：HTTP 整包验证口径更正（验收记录）

分支：`codex/p6-32-httpserver-verification-baseline-20261213`
基线：`main` = `9377074`（`fix(download): 畸形任职头改用 invalid_acting_membership 并补门禁（3 例 + 5 处变异验证） (#153)`）
性质：**纯文档增量，零 Go 代码改动。**

---

## 1. 解决什么

P6-31 在 §3.4 把 `./internal/httpserver/` 整包跑不动这件事定性为
「一处既有挂起」，并据此在 §6.8 立了一条移交项、在 §8 第 2 项把它抬成
**基础设施级阻碍**，声称「任何后续增量都必须带 `-skip` 才能跑完整包」。

这个定性是错的。它把**超时预算不足**误读成了**测试挂起**。

本轮用一次整包实测推翻它，并把可复用的验证口径固化下来，
使后续增量不必再背负一条不存在的基础设施阻碍。

## 2. 改动

**本增量不改变任何生产代码路径。**

改动清单只有一项：新增本文件
`docs/开发增量-P6-32-HTTP整包验证口径更正-验收记录.md`。

**零 Go 代码改动。** 之所以不制造代码改动，是因为 AGENTS.md 的既有门禁约束
（不得修改既有门禁测试的名称、断言语义、容器登记方式）已经封死了
「为了显得有工作量而动手」这条路 —— `TestFileContentServerDefaultTotalTimeout`
本来就没有缺陷需要修。

## 3. 精确命令与退出码

### 3.1 整口径：整包全绿（本轮新增，首次取到）

```
$ cd Enterprise_IM && env -u IM_TEST_DATABASE_URL \
    /opt/homebrew/bin/go test -mod=readonly -count=1 -timeout 900s ./internal/httpserver/
ok  	github.com/leileipei/Enterprise_IM/internal/httpserver	238.438s
EXIT=0
```

预算 900 秒，实测 238.438 秒。P6-31 用的预算是 `2m30s`（150 秒），
**装不下这个包**，所以它看到的是 `panic: test timed out after 2m30s`。

### 3.2 慢测试逐个耗时（本轮新增，首次取到）

```
$ cd Enterprise_IM && env -u IM_TEST_DATABASE_URL \
    /opt/homebrew/bin/go test -mod=readonly -count=1 -timeout 400s -v \
    -run 'TestFileContentServerDefaultTotalTimeout|TestFileContentServerDefaultReceiveTimeout' \
    ./internal/httpserver/
=== RUN   TestFileContentServerDefaultReceiveTimeout
--- PASS: TestFileContentServerDefaultReceiveTimeout (60.00s)
=== RUN   TestFileContentServerDefaultTotalTimeout
--- PASS: TestFileContentServerDefaultTotalTimeout (150.00s)
PASS
ok  	github.com/leileipei/Enterprise_IM/internal/httpserver	210.550s
EXIT=0
```

两个测试都**按设计值准时跑完并通过**：60.00 秒对应
`filetransfer.ReceiveTimeout`，150.00 秒对应 `filetransfer.UploadTimeout`。
它们不是挂起，它们是**在等**。

### 3.3 误判是怎么发生的

`internal/filetransfer/upload.go:18-20`：

```go
const ReceiveTimeout = 60 * time.Second
const UploadTimeout = 150 * time.Second
const UploadRenewInterval = 15 * time.Second
```

`internal/httpserver/file_content.go:19` 的 `HandlerWithFileContent` 把这两个常量
透传给 `:22` 的 `fileContentHandler(..., receive, total time.Duration)`，
后者校验 `receive <= 0 || total < receive` 即报错 —— 超时可注入，默认值就是那两个常量。

`internal/httpserver/file_content_server_test.go` 里：

- `TestFileContentServerDefaultReceiveTimeout`（`:119`）：`conn.SetDeadline(now+70s)`，
  断言 `resp.StatusCode != 503 || elapsed < 59*time.Second || elapsed > 67*time.Second`
  → 设计上就要等 60 秒。
- `TestFileContentServerDefaultTotalTimeout`（`:154`）：`client.Timeout = 160 * time.Second`，
  断言 `elapsed < 149*time.Second || elapsed > 158*time.Second`
  → 设计上就要等 150 秒。
- 同文件 `TestFileContentServerDeadlines` 另有两处 `time.Sleep(12 * time.Second)`。

合计约 210 秒纯等待。3.2 的实测包耗时 210.550 秒正好吻合。

**P6-31 看到的 `(1m6s)` 不是它卡住的时长，而是 150 秒预算耗尽那一刻它的已运行时长。**
测试从 `t=0` 就开始正常计时，跑到第 66 秒时整个包的预算被烧光，
`go test` 于是打印当时正在跑的测试名 —— 看起来像「挂在这个测试上」，
实际是「预算不够，烧完了」。

差值也很直白：整包需要 ≥ 238 秒，预算给了 150 秒，**差 88 秒**。

### 3.4 快口径：仍然有效，但解释要改

P6-31 §3.4 里这条命令与它的实测数字**仍然有效、仍可引用**：

```
$ env -u IM_TEST_DATABASE_URL /opt/homebrew/bin/go test -mod=readonly \
    -timeout 280s -skip 'TestFileContentServerDefaultTotalTimeout' ./internal/httpserver/
ok  	github.com/leileipei/Enterprise_IM/internal/httpserver	88.989s   exit=0
```

只是解释从「排除一个挂起的测试」改成「**排除一个按设计要等 150 秒的测试，
以便在 280 秒预算内快速看一眼包**」。它是一条**提效口径**，
不再是一条绕开故障的**必要手段**。

## 4. 凭据红线核查

本轮**全程未使用数据库**，产物只有两个测试日志，
不含连接串、主机端口、令牌或人员数据。

```
$ grep -rnE 'postgres://[a-z0-9]|sslmode=(require|prefer)|eyJhbGciOi|BEGIN [A-Z ]*PRIVATE KEY|password=[^<]' \
    <归档目录> docs/开发增量-P6-32-HTTP整包验证口径更正-验收记录.md
无命中
```

需要说明：本文件里出现的这条**扫描命令自身**含有 `postgres://`、
`password=` 等模式字面量，`grep` 自扫会命中本文件 ——
**那不是泄漏**，是模式文本。

## 5. 证据 SHA256

归档目录：`~/Documents/Codex/Enterprise_IM/P6-32-httpserver-verification-baseline-20261213/`
（目录权限 `0700`，文件 `0600`）。
按 P6-27 起的处理，**只放证据日志，不放验收记录副本** —— 记录本身在仓库里，
复制一份会让「哪份是权威」变得含糊。

| 文件 | SHA256 |
| --- | --- |
| `01-httpserver-full-package.log` | `7f8683f23dfd5da7ac6491f579b7b0e4477c7323e10d37afd00932e9d5799441` |
| `02-slow-pair-verbose.log` | `46b8644f557fd64d9dc033b16c721c7eed97f6997442648540c71d95282256e0` |

提交 SHA 不进本表 —— 记录写不出自己的 SHA，沿用 P6-27 起的处理。

## 6. 本增量不证明什么

1. **不证明生产可用**，不构成客户环境放行（AGENTS.md 禁止事项）。
2. **未用 `-race`。** 两个慢测试各睡 60/150 秒，`-race` 会显著改变耗时，
   本轮口径不适用于竞态检测。
3. **未跑集成门禁夹具。** 本机无 Docker 数据库，
   `IM_TEST_INTEGRATION_GATE` 相关测试全程未执行。
4. **未跑 `./...`。** 历史基线约百级夹具依赖失败，另有
   `./internal/webclient/` 9 个测试因本机无 node 恒失败
   （`Node required for file unit tests`）。这些**都不是回归**，
   也不在本轮口径覆盖范围内。
5. **`TestFileContentServerDefaultTotalTimeout` 的 9 秒硬区间（149–158s）
   在高负载下有抖动风险。** 本轮是在机器近乎空闲时取到的 150.00 秒。
   若机器繁忙， elapsed 有可能被推出区间而使断言失败 ——
   这是该测试**既有**的脆弱性，不是本轮引入的，本轮也没有改它。
6. **整包 238.438 秒只测过一次**，未复测。900 秒预算的实际余量（约 3.8 倍）
   看起来充裕，但**抖动余量未知**。
7. **不证明整包耗时与两个慢测试的耗时可相加。** 整包 238.438 秒里，
   两个慢测试与其他测试是并行调度的（`go test` 包内测试默认串行，
   但 `TestFileContentServerDeadlines` 等另有等待），
   238.438 与 210.550 的差值不应被当成任何可解释的量。

## 7. 作废与保留

### 7.1 作废：P6-31 §3.4 整节的「挂起」定性

作废的是这两个结论：

- 「`go test ./internal/httpserver/` **整包跑会在超时处失败**」
- 「`TestFileContentServerDefaultTotalTimeout` …… 在 `main` 上**原样挂起**」

**两者都错。** 整包在 900 秒预算下全绿（238.438 秒，EXIT=0）。
`main` 上同样全绿 —— 本轮基线就是 `main` = `9377074`，
零代码改动即得到上述结果，因此「基线挂起」的观察同样不成立：
基线从未挂起，只是预算不足被杀。

P6-31 引用的这段现场原文，保留在此备查（**结论已作废，文字不再作为依据**）：

```
panic: test timed out after 2m30s
FAIL	github.com/leileipei/Enterprise_IM/internal/httpserver	150.810s
```

```
	running tests:
		TestFileContentServerDefaultTotalTimeout (1m6s)
```

`150.810s` 与 `2m30s` 预算的贴合，本身就是「预算耗尽」而非「测试卡死」的自证。

### 7.2 作废：P6-31 §6.8 第 8 项

原文：

> 8. **`TestFileContentServerDefaultTotalTimeout` 的挂起未诊断。**
>    本轮只证明了它在 `main` 上原样挂起（因此不是回归），
>    **没有去查它为什么挂**。这是一条新的移交项。

**整条作废。** 无挂起可诊断。它为什么「挂」这个问题本身不成立 ——
它没有挂，它按 `UploadTimeout = 150s` 在等，并且等完了，然后通过了。

### 7.3 作废：P6-31 §8 第 2 项

原文：

> 2. **诊断 `TestFileContentServerDefaultTotalTimeout` 的挂起**（§6.8）。
>    它在 `main` 上原样挂起，使 `./internal/httpserver/` **无法整包验证**，
>    任何后续增量都必须带 `-skip` 才能跑完整包。这是**基础设施级**阻碍，
>    建议优先级实际上高于第 1 项。

**整条作废。** 不存在基础设施级阻碍。整包可全绿，
后续增量**不需要**再带 `-skip`。

### 7.4 保留：P6-31 其余各项不受影响

明确保留，本轮未触碰：

- §3.1、§3.2、§3.3、§3.5、§3.6 —— 全部与整包超时无关。
- §3.4 里那条**快口径命令与 88.989 秒实测数字**（见 3.4，解释已更正，数字仍有效）。
- §4、§5、§6 其余各项（除 §6.8 第 8 项）。
- §8 第 **1、3、4、5、6、7** 项（原生客户端文案、node、冻结生效性门禁、
  并发门禁、生产 IdP 登记、夹具下沉与 OIDC 复查）。

## 8. 对后续增量的移交（按优先级）

P6-31 §8 去掉已作废的第 2 项后，重排如下：

1. **生产 IdP 登记说明。** 已第六次移交仍未做。纯文档、成本最低、拖欠最久。
   建议作为下一次「快赢」增量优先处理。
2. **原生客户端补 `invalid_acting_membership` 文案**（P6-31 §8 第 1 项）。
   `clients/enterprise_im/lib/ui/client_shell.dart:465` 目前把
   `invalid_identity || identity_changed || reauthenticate` 映射为
   「身份或任职已失效，请重新登录。」；P6-31 后下载路径不再回 `invalid_identity`，
   会落到兜底文案。应与 `internal/webclient/assets/admin-console.js:126` 对齐。
   **需要 flutter/dart 工具链**，本机不可用 —— 若实施，
   验收记录必须明写「改动未经工具链验证」。
3. **安装 node 以解锁 webclient e2e**（P6-31 §8 第 3 项）。
   9 个测试因缺 node 未运行，其中含下载路径的 403 断言，该断言至今从未执行过。
4. **消息发送路径的冻结生效性门禁**（P6-30 §8 第 1 项）。仍需 `000006+` 夹具。
5. **并发门禁**（P6-30 §8 第 3 项）。`FOR SHARE` + lock-then-recheck 无门禁覆盖，
   对应不变式 2。
6. **夹具下沉、OIDC 复查**（P6-30 §8 第 5、6 项）。未触及。
7. **整包耗时基线只测过一次**（本轮新增）。238.438 秒是单次采样。
   若后续增量要复用 900 秒预算这条口径，建议再测一次以确认抖动余量；
   在只有单次采样前，不要把 238 秒当成稳定数字写进任何门禁阈值。