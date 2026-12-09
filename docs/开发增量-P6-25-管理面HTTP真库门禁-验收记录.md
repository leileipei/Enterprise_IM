# 开发增量 P6-25 — 管理面 HTTP 真库门禁 · 验收记录

- 分支：`codex/p6-25-admin-realdb-gate-20261209`
- 基线：`cab339d`（main，P6-24 合并提交）
- 本增量提交（代码部分）：`a2937432af7e3a99c46159fa7b2ca1f5b7a4222c`
  （本验收记录紧随其后单独成一次提交，故此处只能引用代码提交的 SHA）
- 归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-25-admin-http-realdb-gate-20261209/`（目录 0700、文件 0600）

## 1. 这个增量解决什么

P6-20～P6-22 交付了管理面 API（用户搜索、建档、冻结、授权）与管理台 UI，P6-24 打通了本机运行路径。
但这三层一直**只用 stub 验证**：`internal/httpserver/admin_test.go` 里的 `adminStub` 与
`authFunc` 替掉了全部持久化，因此以下事实从未被真库证明过：

- 路由层声明的状态码与 `internal/access` 真实返回的 sentinel 是否对得上
  （例如"管理员 grant 缺失"到底是 403 还是 404、工号重复是否真被 UNIQUE 约束撞到）
- `POST /api/v1/admin/users` 写下去的行是否真的落进 `users` 与 `user_credentials`
- `PATCH /api/v1/admin/users/{id}` 的 `status` 是否真的持久化，而不只是回了 204
- `GET /api/v1/me` 返回的 self context 是否来自真库，而不是替身

本增量新增 **12 条真库断言**，把这四件事钉住。产品代码零改动。

## 2. 改动

只新增一个文件，**没有任何产品代码改动**：

| 文件 | 性质 |
| --- | --- |
| `internal/httpserver/admin_realdb_test.go` | 新增，12 个测试函数 + 夹具辅助函数 |

`git diff --stat cab339d..HEAD -- ':!docs' ':!*_test.go'` 为空，即非测试、非文档路径零改动。

### 门禁约定（与 `internal/access`、`internal/policystore` 一致）

- 开关是 `IM_TEST_DATABASE_URL`；**为空即 `t.Skip`**，默认测试路径不需要也不接触数据库
- **不**使用 `IM_TEST_INTEGRATION_GATE`，**不**走 `internal/testfixtures` 容器登记。
  理由：本门禁只需一个 PostgreSQL 实例，不需要浏览器夹具与 Redis/S3/ClamAV；
  `internal/access/migration_test.go` 与 `internal/policystore` 的真库门禁都是这个约定，新测试照抄
- 每个测试函数独立 `CREATE SCHEMA im_httpadmin_<UnixNano>`，`SET search_path TO <schema>, public`，
  结束 `DROP SCHEMA ... CASCADE`，测试之间不共享状态
- 迁移在测试内用 `conn.PgConn().Exec(ctx, ...)` 直接应用，只应用三个：
  `000001`、`000002`、`000027_user_credentials.up.sql`
  （必须带 000027，因为 `access.Service.CreateUser` 在 `InitialPassword != ""` 时写这张表）
- 身份全部虚构：租户/组织/人员 UUID 取 `...000301`～`...000381`，工号一律 `REALDB-*`，
  中文姓名均为虚构。令牌 `realdb-management-token` 是夹具常量，不是凭据

### 12 条断言

| # | 测试 | 断言 |
| --- | --- | --- |
| 1 | `TestAdminRealDatabaseRejectsMissingToken` | 无 `Authorization` → 401 `unauthorized` |
| 2 | `TestAdminRealDatabaseRejectsMissingActingMembership` | 无 `X-Acting-Membership-ID` → 400 `invalid_acting_membership` |
| 3 | `TestAdminRealDatabaseRejectsUnknownActingMembership` | acting membership 不在库 → 403 `invalid_identity` |
| 4 | `TestAdminRealDatabaseSearchesSeededPeople` | `GET /admin/users?q=` → 200，命中两条种子人员，`has_more=false` |
| 5 | `TestAdminRealDatabaseCreatesUserThenSearchesIt` | `POST` → 201 + UUID id；再搜得到；回库 `users.display_name` 一致 |
| 6 | `TestAdminRealDatabaseRejectsDuplicateEmployeeNo` | 重复工号 → 409 `employee_no_taken` |
| 7 | `TestAdminRealDatabaseRejectsShortInitialPassword` | 7 字符初始密码 → 400 `password_too_short` |
| 8 | `TestAdminRealDatabaseRejectsUnknownOrganization` | 组织不在库 → 404 `not_found` |
| 9 | `TestAdminRealDatabaseFreezesUserAndPersistsStatus` | `PATCH status=frozen` → 204 + `Cache-Control: no-store` + 回库 `users.status='frozen'` |
| 10 | `TestAdminRealDatabaseRejectsDeleteOnUsersCollection` | `DELETE /admin/users` → 405 + `Allow: GET, POST` |
| 11 | `TestSelfContextRealDatabaseRejectsBodyOnMe` | `GET /api/v1/me` 带 body → 400 `invalid_request` |
| 12 | `TestSelfContextRealDatabaseReturnsSeededIdentity` | `GET /api/v1/me` → 200，`tenant_id`/`user_id`/`global_employee_no` 与种子一致 |

装配方式沿用 `cmd/im-api/main.go` 的洋葱分层：
`HandlerWithAdmin(conn, auth, access.Service{DB: conn, Now: realdbNow})`
再套 `HandlerWithSelfContext(base, auth, policystore.Service{DB: conn})`。

## 3. 精确命令与退出码

工具链 `go1.27.1 darwin/arm64`（`codex-primary-runtime`）。

| 命令 | 退出码 | 结果 |
| --- | --- | --- |
| `go vet -mod=readonly ./internal/httpserver/` | **0** | 无输出 |
| `go build -mod=readonly ./...` | **0** | 无输出 |
| `env -u IM_TEST_DATABASE_URL go test -count=1 -v -run 'TestAdminRealDatabase\|TestSelfContextRealDatabase' ./internal/httpserver/` | **0** | 12 个 `--- SKIP`，`PASS` |
| `env -u IM_TEST_DATABASE_URL go test -count=1 ./internal/httpserver/` | **0** | `ok ... 237.916s`（整包既有基线未被新文件破坏） |
| `IM_TEST_DATABASE_URL=<本机临时 PostgreSQL 17> go test -count=1 -v -run 'TestAdminRealDatabase\|TestSelfContextRealDatabase' ./internal/httpserver/` | **0** | 12 个 `--- PASS`，`PASS`，`ok ... 1.064s` |

第 4、5 行两次独立运行整包均退出码 0（239.468s / 237.916s），互不依赖。

门禁用的 PostgreSQL 是当次 shell 内起的一次性容器：

```
docker run -d --rm --name im-p625-gate \
  -e POSTGRES_PASSWORD=<随机, 仅存在于当次 shell> -e POSTGRES_USER=gate_user -e POSTGRES_DB=gate_db \
  -p 127.0.0.1:<临时端口>:5432 postgres:17-alpine
IM_TEST_DATABASE_URL="postgres://gate_user:<redacted>@127.0.0.1:<临时端口>/gate_db?sslmode=disable" go test ...
```

镜像 `postgres:17-alpine` 来自本机既有缓存，未 pull。只绑定 `127.0.0.1`。
验证结束后 `docker rm -f im-p625-gate`，并销毁临时 DSN 文件；
`docker ps -a` 中已无 `im-p625` 残留。密码未写入任何文件、日志、提交或本记录。

## 4. 证据文件 SHA256

```
1a23c3f09d5df870f83f6ef73ed6869275919b4aef41368723c83ef4e00c7f58  environment.txt
fba10bdcdd05aa5dfe03b0431b3bd1f6dc8e4f14d25f9584a4c92b86f47becc3  realdb-gate-run.log
2dda7295e0566940fdf159e857f0ee9dfb0c36c3d930e5623fc84b9d7b05af04  static-checks.log
```

`realdb-gate-run.log` 中的 DSN 已统一脱敏为 `postgres://<redacted>@`；
落盘后再次全目录扫描 `gate_user:<32 位十六进制>`、`openssl`、`POSTGRES_PASSWORD`，
命中数为 0。

## 5. 不证明什么

- **不证明认证链可用**。12 条断言的 bearer 校验走同包 stub `authFunc`，
  它只检查 token 是否等于夹具常量。真实 OIDC 的 JWKS 拉取、签名校验、
  `exp` 处理、租户声明映射**均未被这些断言覆盖**。
- **不证明管理台能登录**。IdP 侧目前仍只登记 4 个原生客户端
  （`im-android`/`im-ios`/`im-macos`/`im-windows`），管理台的浏览器 PKCE 登录路径未打通，
  移交 P6-26。本增量的 12 条断言全部直接构造请求，绕过登录。
- **不证明 CI 默认路径覆盖这 12 条**。门禁默认关闭：没有 `IM_TEST_DATABASE_URL` 时全部 skip。
  仓库的默认 `go test ./...` 不会执行它们；要让它们跑起来，运行方必须自备并显式指定
  PostgreSQL 主机、端口、库名与凭据。
- **不证明授权模型正确**。断言 3 只覆盖"acting membership 查不到 → 403"，
  未覆盖 group_admin / org_admin 的 scope 边界、跨租户越权、grant 撤销后的即时生效等情形。
  管理员 grant 缺失时实测是 **404 `not_found`**（不是 403），这一点已被断言 8 固定，
  但"这个语义是否符合产品意图"是设计问题，测试只记录现状。
- **不证明并发与性能**。每个测试单连接、单 goroutine，无竞态、无负载、无长事务验证。
- **不构成生产可用**。本记录只是本机一次 opt-in 门禁的运行证据，
  不是客户环境放行，也不覆盖迁移在既有数据上的升级路径。

## 6. 对后续增量的移交

1. **`IM_TEST_DATABASE_URL` 门禁不需要容器登记**。凡是只依赖一个 PostgreSQL 实例的门禁，
   沿用本增量与 `internal/access`、`internal/policystore` 的约定即可；
   `IM_TEST_INTEGRATION_GATE` + `internal/testfixtures` 那套是为浏览器夹具与
   Redis/S3/ClamAV 准备的，普通 SQL 门禁挂上去只会增加失败面。
2. **P6-26：管理台浏览器 PKCE 登录**。当前 IdP 只有 4 个原生客户端，
   管理台在浏览器里没有可用的 client 与 redirect 登记，因此第 5 节的第二条缺口仍然存在。
   打通后，本增量的 12 条断言可以升级为"登录后带真实令牌"的版本。
3. **`000027_user_credentials` 的锁定列尚无人使用**。迁移里 `failed_attempts` /
   `locked_until` 只有 schema，登录锁定逻辑属于后续本地认证增量。

## 7. 作废与保留

- 无作废项。本增量未修改任何既有门禁测试的名称、断言语义或容器登记方式。
- 首次真跑即 12/12 PASS，无失败尝试需要保留。
- 本机既有缺口（非本增量回归，未修）：node 目录缺 npm/npx，
  导致 `go test ./internal/webclient/` 退出码 1。