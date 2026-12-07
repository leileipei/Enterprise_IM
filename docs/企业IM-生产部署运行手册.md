# Enterprise IM 生产部署运行手册

本手册覆盖**后端服务**的容器化部署打包与上线步骤。前端四平台客户端（Android /
iOS / macOS / Windows）的签名、公证与发行是**独立门禁**，不在本手册范围，见
[P5-02 四平台客户端验收](P5-02-四平台客户端验收.md)。

> **边界声明（必读）**：本手册描述如何把后端打包并部署到一套**你可控的**环境。
> 它**不构成生产放行**，也不证明客户环境可用。按仓库纪律，任何本地或 staging
> 证据都不等于客户环境验收。上线前必须完成下表全部客户输入检查点，并在客户
> 身份源、HTTPS 入口与真实组织数据下联调。

---

## 1. 部署产物

| 文件 | 作用 |
| --- | --- |
| `deploy/Dockerfile` | 多阶段构建后端全部服务二进制（非 root、静态、`CGO_ENABLED=0`） |
| `deploy/Dockerfile.dockerignore` | 构建上下文裁剪（保留 `go:embed` 的 Web 资源） |
| `deploy/migrate.sh` | 按序执行 `db/migrations/*.up.sql`（仅限全新库） |
| `deploy/docker-compose.yml` | 全栈编排：postgres / redis / migrate / api / outbox-worker，及可选 profile Worker |

镜像内含 8 个二进制：`im-api`、`im-outbox-worker`、`im-receipt-worker`、
`im-retention-worker`、`im-file-worker`、`im-file-cleaner`、`im-import-compare`、
`im-import-preflight`。测试专用的 `im-local-test-idp` **不**打入镜像。

---

## 2. 前置条件

- 一台可运行 Docker（含 Compose 插件）的主机；本手册以 `linux/arm64` 与
  `linux/amd64` 为例，镜像按构建机架构产出，跨架构需 `docker buildx`。
- 构建阶段需要网络以 `go mod download`（仓库无 vendor 目录）。
- PostgreSQL 16、Redis 7（compose 已内置；生产可指向托管实例）。
- 文件附件功能另需 S3 兼容对象存储与 ClamAV（默认关闭）。

---

## 3. 客户输入检查点（上线前必须逐项确认）

这些是**仓库无法自行产生**的外部依赖。任何一项未就绪，对应功能必须保持默认关闭
（fail-closed），不得强行启用。

| # | 检查点 | 未就绪时的行为 | 需要谁提供 |
| --- | --- | --- | --- |
| C1 | 客户 OIDC/SSO：issuer、audience、JWKS URL、回调注册、client_id | `IM_OIDC_ENABLED` 留空 → 仅健康探针，受保护 API 全部 404 | 客户 |
| C2 | 生产域名 + TLS 证书（HTTPS/WSS 反向代理） | 不应明文暴露；Web 登录要求精确 HTTPS 回调 | 客户 |
| C3 | 客户环境 PostgreSQL / Redis / S3 实例与最小权限凭据 | 无 | 客户 / DBA |
| C4 | 真实组织 / 人员数据导入（受控追加导入或身份管理流程） | 无业务数据 | 客户 |
| C5 | 客户端签名 / 公证 / 真机（macOS、iOS、Windows、Android 真机） | 客户端不可发行 | 客户（独立门禁） |

---

## 4. 构建镜像

```sh
# 在仓库根目录执行。<tag> 用你的版本标识。
docker build -f deploy/Dockerfile -t enterprise-im-backend:<tag> .
```

多阶段构建：构建阶段 `golang:1.27-alpine` 拉取模块并编译，运行阶段 `alpine:3.20`
以非 root 用户 `im` 运行。若构建机无法访问 Docker Hub，可先在联网机器构建后
`docker save` / `docker load`，或推送到客户私有镜像仓库。若构建机无法访问
`proxy.golang.org`（模块默认代理），用 `--build-arg GOPROXY=<可用镜像>,direct`
覆盖，例如 `--build-arg GOPROXY=https://goproxy.cn,direct`。

---

## 5. 配置

所有开关默认关闭（fail-closed），仅由 `IM_*` 环境变量显式启用。核心变量：

| 变量 | 必填 | 说明 |
| --- | --- | --- |
| `IM_DATABASE_URL` | 是 | PostgreSQL DSN；生产须显式主机/端口/库/用户，`sslmode=verify-full` + 显式证书路径 |
| `IM_HTTP_ADDR` | 否 | 监听地址，默认 `:8080` |
| `IM_METRICS_ENABLED` | 否 | `true` 暴露 `GET /metrics`（Prometheus 文本格式，仅进程/运行时指标）；缺省/`false` 返回 404 |
| `IM_OIDC_ENABLED` | 启用 IM 时必填 | `true` 才挂载受保护 API；缺省/`false` 仅健康探针 |
| `IM_OIDC_ISSUER` / `IM_OIDC_AUDIENCE` / `IM_OIDC_JWKS_URL` / `IM_OIDC_ALLOWED_CLIENT_IDS` | 启用 OIDC 时必填 | 见 C1 |
| `IM_MESSAGE_RATE_PER_SECOND` | 否 | 每用户每秒发送上限，默认 10，范围 1～10000 |
| `IM_REALTIME_REDIS_URL` | 实时通知时必填 | 须同时 `IM_OIDC_ENABLED=true`；`IM_REALTIME_STREAM` 默认与 Outbox 一致 |

功能级配置（各自有专门文档，此处不展开）：

- Web 页面：`IM_WEB_ENABLED` + `IM_WEB_*`（授权码 + PKCE 公共客户端，精确 HTTPS 回调）
- 文件附件：`IM_FILE_UPLOAD_ENABLED` / `IM_FILE_BUSINESS_ENABLED` + `IM_FILE_*`，见
  [附件运行配置](企业IM-P4-26-附件运行配置.md)
- 设备送达 / 已读：`IM_RECEIPTS_ENABLED` + `IM_RECEIPT_*`，见
  [P5-01 验收](P5-01-设备送达与已读验收.md)
- 受控导入：`IM_IMPORT_ENABLED`（需非超级用户、无 BYPASSRLS 的数据库角色）
- 原生客户端认证：`IM_NATIVE_ENABLED` + 各平台 `IM_NATIVE_*`

凭据一律经环境变量或 secret 注入，**不得**写入镜像、compose 文件或仓库。

监控指标：`IM_METRICS_ENABLED=true` 时 `GET /metrics` 输出 Prometheus 文本格式
（`text/plain; version=0.0.4`），仅含进程存活、运行时长与 Go 运行时内存/协程计数，
**不含任何请求内容、身份或租户数据**；默认关闭，未启用时 `/metrics` 返回 404。
启用后生产应在反向代理层将 `/metrics` 限制为仅内网/监控系统可达，不经公网暴露。
指标为低频抓取设计（运行时内存统计会短暂停顿），不宜按请求采集。

---

## 6. 部署步骤（compose 示例）

```sh
cd deploy

# 6.1 准备环境变量（示例为本地默认，生产须替换为客户值并经 secret 管理注入）
export IM_IMAGE_TAG=<tag>
export IM_DB_PASSWORD='<生产密码>'
# 按需追加 IM_OIDC_* / IM_REALTIME_* 等（见第 5 节）

# 6.2 确认端口空闲（默认 55432 / 16379 / 18080，仅绑定 127.0.0.1）
#     生产应置于私网、由反向代理终结 TLS，不直接发布数据库/Redis 端口。

# 6.3 启动核心栈（postgres → migrate → redis → api → outbox-worker）
docker compose up -d

# 6.4 观察迁移与就绪
docker compose logs migrate      # 期望 "applied 26 migration(s)"
docker compose ps                # api 应为 healthy
```

`migrate` 是一次性服务，**仅适用于全新数据库**。已有库必须先核对已应用迁移、
备份，再只执行未应用的脚本；切勿把 `migrate.sh` 指向存量库重跑。

启用可选 Worker（各自需额外配置，未配置时会按设计退出或降级）：

```sh
docker compose --profile receipts up -d    # 需 IM_RECEIPTS_ENABLED + C1
docker compose --profile retention up -d  # 需显式 IM_BODY_CLEANER_ENABLED / IM_DIGEST_CLEANER_ENABLED
docker compose --profile files up -d      # 需完整 IM_FILE_* S3/扫描配置
```

---

## 7. 部署后验证

```sh
BASE=http://127.0.0.1:18080
curl -fsS "$BASE/health/live"   >/dev/null && echo "live ok"
curl -fsS "$BASE/health/ready"  >/dev/null && echo "ready ok"   # 数据库不可达时返回 503
# 未启用 OIDC 时，受保护路由应全部 404（fail-closed）：
curl -s -o /dev/null -w '%{http_code}\n' "$BASE/api/v1/me"      # 期望 404
```

启用 OIDC 后，须用客户身份源签发的真实访问令牌走通 `GET /api/v1/me` 与至少一条
受保护业务链路，方可认为部署有效。

---

## 8. 备份与恢复

后端数据库备份与恢复由 `deploy/backup.sh` 与 `deploy/restore.sh` 提供，均为单事务
`pg_dump` / `psql` 逻辑备份，需在具备 postgres 客户端工具的环境运行（主机安装
postgresql-client，或复用 postgres 镜像经 compose 网络访问，示例如下）。

### 8.1 备份

```sh
# 复用 postgres:16-alpine，经 compose 网络连到 postgres 服务；<project> 为 compose 项目名
docker run --rm --network <project>_default \
  -v "$PWD/deploy:/deploy:ro" -v "$PWD/backups:/backup" \
  -e IM_DATABASE_URL="postgres://<user>:<pass>@postgres:5432/<db>?sslmode=disable" \
  -e BACKUP_DIR=/backup \
  postgres:16-alpine sh /deploy/backup.sh
# 产物：<BACKUP_DIR>/enterprise_im-<label>.sql 与同名 .manifest.txt（sha256/大小/耗时）
```

`backup.sh` 拒绝覆盖已存在的同名备份（退出码 3），避免误毁既有备份。

### 8.2 恢复

```sh
docker run --rm --network <project>_default \
  -v "$PWD/deploy:/deploy:ro" -v "$PWD/backups:/backup" \
  -e IM_DATABASE_URL="postgres://<user>:<pass>@postgres:5432/<db>?sslmode=disable" \
  -e BACKUP_FILE=/backup/enterprise_im-<label>.sql \
  postgres:16-alpine sh /deploy/restore.sh
```

`restore.sh` 将完整 dump（结构 + 数据）应用到目标库。**灾难恢复须指向全新空库**
（dump 会重建结构），不得对已含对象的库直接恢复；脚本自身不删除任何对象。

### 8.3 演练结果（P5-19，2026-12-07）

postgres 16.14 上完成一次端到端演练（单次可复现，证据见
`docs/开发增量-P5-19-备份恢复演练-验收记录.md`）：全新库应用 26 迁移并播种核心组织链
数据 → `backup.sh` 备份（248,807 字节，耗时 0s）→ `DROP DATABASE ... WITH (FORCE)`
重建空库模拟灾难丢失（验证 0 表）→ `restore.sh` 恢复（耗时 1s）→ 备份前/后完整性
快照 `diff` **为空**：56 张基表、全部约束（check 208 / fk 123 / unique 105 / pk 117 /
exclude 5）、各表行数与逐条播种值**逐字节一致**。

结论：备份可产出、可从 dump 完整恢复、数据无损；小数据集恢复耗时为秒级，可作 RTO
计时基线。**真实 RTO 取决于客户数据量，须在目标规模数据上重测。**

### 8.4 RPO / RTO 与 PITR

- 逻辑备份（`pg_dump`）的 **RPO 等于两次备份间隔**。要满足 ≤5 分钟 RPO，仅靠定期
  `pg_dump` 不现实，须启用 **WAL 归档 + 时间点恢复（PITR）**。
- 本部署所用 postgres:16 镜像已验证具备 PITR 能力（`wal_level=replica`、内置
  `pg_basebackup`/`pg_ctl`/`pg_restore`、`ALTER SYSTEM` 可设归档参数）。生产启用要点：
  `archive_mode=on` + `archive_command` 指向可靠归档存储 + 定期 `pg_basebackup` 基础
  备份；故障时以基础备份 + `restore_command` 拉取 WAL，设 `recovery_target_time` 恢复。
- **RTO ≤ 2 小时、RPO ≤ 5 分钟为计划验收线**；本演练仅证明恢复机制与计时方法，
  不构成上述指标在客户环境达标的证明。

### 8.5 生产建议

- 备份调度、保留策略、异地/对象存储落地由运维侧制定并监控；备份文件含全量业务数据，
  须按机密数据管理（加密存储、最小访问、审计）。
- 定期（至少季度）在隔离环境执行恢复演练并记录耗时，验证备份可用性。

---

## 9. 运维边界

- **备份 / WAL / 存储残留**：正文与摘要清理只清空在线当前行；MVCC 旧版本、WAL、
  归档与备份需独立治理，本打包不证明安全擦除。
- **Outbox Stream**：生产者暂不裁剪 Stream，上线前必须监控积压并制定保留策略。
- **清理 Worker**：保全应在清理前登记；`000015`/`000016` 在有清理证据后拒绝回滚。
- **迁移回滚**：仅用于可丢弃的测试库；生产回执与审计按证据保留流程处理。

---

## 10. 不证明什么

- 本手册与 `deploy/` 产物只覆盖**后端打包与编排**；不证明客户环境已就绪。
- 不覆盖四平台客户端的签名、公证、发行与真机验收（独立门禁，见 P5-02）。
- 未在客户身份源、客户 HTTPS 入口与真实组织数据下联调前，**不得**声称生产可用。
- compose 默认以 OIDC 关闭启动，仅验证部署骨架（迁移、探针、fail-closed）；
  完整 IM 功能须启用 C1～C4 后另行验收。