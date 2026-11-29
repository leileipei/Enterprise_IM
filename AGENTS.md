# Enterprise IM — 工程纪律

集团多组织企业 IM：Go 1.27 后端（PostgreSQL + Redis + S3 + OIDC）+ Flutter 四平台客户端。
产品基线：`enterprise_im_group_v2_2.docx`；实施路径：`docs/企业IM-开发计划与实施路径-v0.1.md`。
当前阶段：P1～P4 已完成本地验收；P5-01（设备送达、已读与 Web 接入）验收通过；
P5-02（四平台客户端）移动模拟器专项与完整 Go/race 复验通过，四平台最终验收
incomplete（macOS/Windows/签名/真机/远端 CI 等剩余门禁的条件与状态见
`docs/P5-02-四平台客户端验收.md`，真机按用户要求暂缓）。开工前先读最新一份
`docs/开发增量-*-验收记录.md` 与 P5-02 状态页确认当前代码边界，不得越过或假设未验收的能力。

## 构建与测试

- 构建一律 `go build -mod=readonly`；禁止引入 go.mod 之外的依赖
- 单元测试：`go test -count=1 <pkg>`
- 集成门禁：依赖 Docker 夹具（PostgreSQL/Redis/S3/ClamAV），通过
  `IM_TEST_INTEGRATION_GATE` 与 `internal/testfixtures` 容器登记启用。
  **裸 `go test ./...` 会出现依赖夹具的用例失败（历史基线约百级），这些不是回归**；
  门禁判定以当前验收记录列出的具名测试为准，新增门禁测试必须登记容器标签
- 离线证据核验入口 `python3 scripts/test-native-clients.py --help`：只核对本地证据合同，
  不构建、不发消息、不认证生产者；其"通过"必须配合可信 runner 原件使用
- 客户端构建脚本（`scripts/build-client-*`）要求显式传入固定 SDK 路径
  （`--flutter-sdk`、`--android-sdk` 等），不使用机器默认

## 代码必须遵守的不变式

1. **审计与业务同事务**：业务写入的审计失败即整体回滚；不存在"业务成功但审计缺失"的路径
2. **lock-then-recheck**：任何锁等待之后，用新语句、新时间戳重新检查授权与资源状态，
   再提交（参见 `internal/policystore/messages.go` 的 SAVEPOINT 模式）
3. **数据库层独立设防**：任职区间（GIST EXCLUDE）、防环触发器、文件状态机、限幅
   都在 `db/migrations/` 约束中；不得为通过应用层测试而放宽任何 CHECK/EXCLUDE/触发器
4. **fail-closed 默认值**：所有业务开关（文件、回执、实时、Web、原生认证、导入、清理
   worker）默认关闭，仅由 `IM_*` 环境变量显式启用；新增能力必须保持这一点
5. **错误语义固定**：401 未认证；403 身份失效；404 隐藏无权资源；409 状态/版本冲突；
   503 认证/审计/数据库不可用（含 JWKS 降级）
6. 新增 API 遵循 `cmd/im-api/main.go` 的洋葱式 `HandlerWithXxx` 装配分层，
   配置解析失败即启动失败，不允许静默降级
7. 新迁移按 `db/migrations/` 现有编号顺延（当前至 000026）

## 交付流程

- 一个增量 = 一个分支（沿用 `codex/` 或 `dev/` 前缀命名）+ 一个 **draft PR**，
  base 固定为上一增量提交；多个增量不共享分支
- 每个增量必须在 `docs/` 产出 `开发增量-Px-NN-验收记录.md`，包含：
  精确命令与退出码、证据文件 SHA256、归档目录路径、明确的"不证明什么"边界声明
- 验收记录只能由运行时证据支撑，**禁止手写 "passed"**；失败尝试保留，不覆盖
- 本机证据归档到 `/Users/leo.cui/Documents/Codex/Enterprise_IM/<增量id-日期>/`
  （目录 0700、文件 0600）；凭据、扫描定义、构建样本不进入归档与仓库

## 安全红线

- 令牌、私钥、人员数据不得出现在日志、JSON、提交、终端历史
- 测试夹具中的身份、组织、人员全部虚构
- macOS 上 `/tmp` 是符号链接，物理路径用 `/private/tmp`；已有输出与符号链接不覆盖
- 外部连接显式指定主机/端口/证书路径，不沿用 `PG*` 或 HOME 默认
- `~/.codex/` 与本仓库历史归档目录只读，不得修改

## 禁止事项

- 不得修改既有门禁测试的名称、断言语义或容器登记方式
- 不得让默认值变为"开启"，不得移除 fail-closed 分支
- 不得用平台标签改写规避验收（macOS 产物不算 Windows 结果，模拟器不算真机）
- 不得声称生产可用；本仓库任何证据都不构成客户环境放行
