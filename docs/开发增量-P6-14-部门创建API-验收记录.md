# 开发增量 P6-14 验收记录（部门创建 API：`POST /api/v1/admin/organizations/{uuid}/departments`）

2026-12-08 · 分支 `codex/p6-14-department-crud-20261208`（base `31019db`，即 main 当前头；
P6-01～P6-13 已分别并入 main，本增量直接以 main 为基）·
**产品代码增量（一个新文件 + 一处接口/路由扩展 + 测试），无迁移**。承接「方案 B：本地身份提供方」
第十四增量，对应用户与权限管理中心设计方案的 **§8.2「任职/部门」** 与 **P-A2「任职/部门分配 API」**
中的**部门本体创建**部分：P6-12 让管理员能把某人分进某个部门，P6-13 让其能把人从部门移出，但
**部门本身只能由种子 SQL / 迁移插入**——生产代码里没有任何路径能新建一个部门。本增量补上
`departments` 的创建操作，使「先建部门、再往部门里放人」成为完整可表达的链路。

## 0 授权与范围说明

授权链：用户选定方案 B 并逐增量推进；P6-13（部门分配终止 API）合并后用户指示「继续」，即确认推进
P6-14 = 部门创建 API。至此管理员可以建用户（P6-08）、改状态（P6-09）、授管理员角色（P6-10）、
追加组织任职（P6-11）、分配部门（P6-12）、终止部门分配（P6-13），但**部门这个实体本身仍是只读的**：本增量之前，`grep "INSERT INTO departments"`
在 `internal/` 的产品代码中零命中，只出现在测试种子里。

范围（本增量已定）：

- **新增 `internal/access/create_department.go`**：`Service.CreateDepartment` —— 在既有组织内新建一个
  `status='active'` 的部门，可选挂在一个**同组织且 active** 的父部门下，落库与审计同事务；
  组织内 code 重复则 `ErrDepartmentCodeTaken`（409）。
- **扩展 `internal/httpserver/admin.go`**：`AdminService` 接口新增 `CreateDepartment`；新增
  `POST /api/v1/admin/organizations/{uuid}/departments`，成功返回 201 + `{"id": "<新部门 UUID>"}`。

缺口与目的：没有部门创建，`AssignDepartment`（P6-12）与 `EndDepartmentAssignment`（P6-13）只能操作
预先存在的部门，客户环境里第一个部门无法在系统内产生；组织树因此不可 grow。

关键架构核实（决定本增量边界与实现）：

- **不改任何迁移（不变式 3）**：`departments` 的 `UNIQUE (tenant_id, organization_id, code)`、
  自引用复合外键 `(organization_id, parent_id)`、`status` 的 CHECK 全部已在 `db/migrations/` 中，
  本增量只是**写入方**，未新增/放宽任何约束、触发器或索引。
- **本路径无行可锁**：新建的部门尚不存在，`SELECT ... FOR UPDATE` 无从下手。授权仍走与其它管理写
  同构的 `resolve` + **lock-then-recheck**（不变式 2）：`resolve` 后若 `s.currentTime()` 推进则以新
  时刻重取 `at` 并重新 resolve，再判定组织可见性与授权范围。数据完整性由**数据库唯一约束**独立设防
  （不变式 3）：code 占用先做应用层预检给出干净的 409，`isUniqueViolation` 兜住预检与 INSERT 之间的
  残余竞态，两者都映射为 `ErrDepartmentCodeTaken`。
- **占用预检刻意不带 `status` 过滤**：`UNIQUE (tenant_id, organization_id, code)` 覆盖**所有**行，
  包括 `status='disabled'` 的行，因此预检也必须覆盖所有行，否则会出现「预检放行 → INSERT 撞约束」
  的不一致。测试专门固定了「部门停用后其 code 仍被占用」。
- **组织可见性先于父子与 code 判定**：目标组织必须 `status='active'` 且 `org_type <> 'virtual_group'`
  且在 `g.allows` 范围内；三者任一不满足都返回 `ErrNotFound`（404 `not_visible`），**不区分原因**，
  避免用错误码泄漏范围外/停用/虚拟组织是否存在。虚拟组织被排除的理由：它不承载成员，因此也不可能
  承载可被分配的部门。
- **父部门判定不泄漏跨组织存在性**：父部门查询带
  `tenant_id AND organization_id AND id` 三重谓词，因此「未知父」「他组织父」都是同一 404
  `parent_not_found`；父部门存在但非 `active` 才是 409 `parent_not_active`（可见性 404 **先于**状态 409）。
  复合外键 `(organization_id, parent_id)` 是跨组织错配的数据库层兜底。
- **拒绝 NUL 字节以免 503**：`code`/`name` 含 `\x00` 无法存入 text 列，会在 INSERT 时变成数据库错误
  并上抛为 503；本增量在入口 `strings.ContainsRune(..., 0)` 判掉，使畸形请求成为 400
  `invalid_request`（不变式 5 的错误语义分工）。
- **限幅对齐列形状**：`code ≤ 64`、`name ≤ 200`，超出即 `ErrInvalidRequest`；四个字段全部先
  `strings.TrimSpace` 再判空/判长，因此全空白 `code` 与空 `name` 都是 400 而非「空串入库」。
- **业务写与审计同事务（不变式 1）**：INSERT 与 `audit_events`
  （`action=department_create`、`resource_type=department`、`resource_id=新部门 UUID`、
  `reason=scope_granted`）同一事务；审计失败即 `errors.Join(ErrAuditUnavailable, err)` 整体回滚，
  不存在「部门建好但审计缺失」的路径。所有拒绝路径也先落 `deny` 审计再返回错误。
- **身份只来自已验证令牌**：`TrustedIdentity` 由 `authenticateAdmin` 从 Bearer 令牌 +
  `X-Acting-Membership-ID` 头组成，租户取自令牌而**不是**路径或请求体；请求体只有
  `code`/`name`/`parent_id`，组织 id 只来自路径。`tenant_id` 一律取 `id.TenantID`。
- **不要求 `group_admin`**：`organization_admin` 在其 scope 覆盖该组织时即可建部门，与
  `AssignDepartment`/`EndDepartmentAssignment` 同构。
- **零 go.mod 外依赖**：仅标准库与既有依赖（`pgx/v5`）。复用同包既有辅助 `resolve`/`audit`/`deny`
  （`service.go`、`admin_grant.go`）与 `isUniqueViolation`，未新增重复实现。
- **路由约定与既有两段式分派一致**：`/api/v1/admin/organizations/{id}/departments` 与
  `/api/v1/admin/users/{id}/{action}`（`dispatchAdminUserAction`）同为「两段 + 动作字面量」形态，
  后者的坏 id 与未知动作都返回 404 `not_found`；本路由照此实现（详见 §2 失败尝试第 2 条）。

遵循的不变式：

- **审计与业务同事务（不变式 1）**、**lock-then-recheck（不变式 2，`resolve` 后以新时间戳 recheck）**、
  **数据库层独立设防（不变式 3，未改迁移/CHECK/EXCLUDE/触发器）**、
  **fail-closed（不变式 4）**、**错误语义固定（不变式 5）**：401 未认证；403 身份失效；
  404 隐藏无权资源；409 状态/code 冲突；400 无效请求；503 服务/审计不可用。

## 1 交付物

| 文件 | SHA256 | 说明 |
|------|--------|------|
| `internal/access/create_department.go` | `f1ae0994e771f44dbe9520214785211bc5001e31e6f7363cbb6b7251f3f6854d` | `Service.CreateDepartment`（校验身份非空→trim 四字段→判空/限幅 64/200/拒 NUL →Begin→取 `at`→resolve+recheck→`g.empty()` 404→组织 active+非虚拟+`g.allows` 否则 404 `org_not_visible`→可选父部门三重谓词查询：NoRows 404 `parent_not_found`／非 active 409 `parent_not_active`→code 占用预检（不带 status 过滤）409 `department_code_taken`→INSERT `gen_random_uuid()`+`'active'`（`isUniqueViolation` 兜底同一 409）→audit `department_create`→Commit）；返回新部门 UUID |
| `internal/access/create_department_test.go` | `0a3d5b8e025f8945f4cea7cd1ecb45495a62c05d574c2b3827f426a5c24d85e8` | **集成测试（真实 PG，15 例）**：建部门并落 1 条 allow 审计（`status='active'`、`parent_id IS NULL`）；code/name 前后空白被 trim 后入库；挂在 active 父部门下则 `parent_id` 正确；org_admin 范围内可建；org_admin 范围外 404 + deny 审计且无 allow 审计；零授权 sees-nothing；行动会员/租户/用户缺失 → `ErrInvalidIdentity`；7 种畸形请求 → `ErrInvalidRequest`（含空 code、空 name、全空白 code、超长 code/name、含 NUL 的 name）；虚拟组织 404；停用组织 404；他租户组织 404；未知父与他组织父均 404 且未新增行；停用父 409 且无 allow 审计；code 重复 409（含「停用后 code 仍被占用」，且只有 1 条 allow 审计、orgA 只多出 1 行）；**另一组织可复用同一 code** |
| `internal/httpserver/admin.go` | `06101450589a88465dd64116b0c770d82cb465816d6f3156d58bae3e976b71b6` | `AdminService` 接口加 `CreateDepartment`；路由新增 `strings.HasPrefix("/api/v1/admin/organizations/")` 分支（置于 `/api/v1/admin/departments` 系列之后，非 POST → `Allow: POST` + 405）；`createAdminDepartmentRequest`（`code`/`name`/`parent_id`）与处理器 `createAdminDepartment`（`strings.Cut` 出 id 与动作，id 非 UUID 或动作非 `departments` → 404 `not_found`；`parent_id` trim 后非空且非 UUID → 400 `invalid_request`；成功 201 + `{"id": ...}`）；`writeServiceError` 新增 `ErrDepartmentCodeTaken` → 409 `department_code_taken` |
| `internal/httpserver/admin_test.go` | `f1f6243e86e5f1a19fdadb2a7af8334db5b60442ff21a349e6522e4675d221ad` | `adminStub` 补 `createDepartment` 字段 + 方法 + `testAdmin` 默认实现；新增 6 个路由测试：`TestAdminCreateDepartmentUsesVerifiedIdentity`（201 + 身份/组织/code/name 逐项核对）、`...AcceptsRootDepartment`（无 `parent_id` 时传空串）、`...RejectsInvalidRequest`（含 `parent_id="not-a-uuid"` → 400）、`...MapsServiceErrors`（403/404/409 `department_code_taken`/503 且不泄漏内部消息）、`...RejectsBadPaths`（6 例）、`...RejectsBadMethods`（GET/PUT/DELETE/PATCH → 405 + `Allow: POST`） |

数据流：管理员携本地/OIDC 令牌 + `X-Acting-Membership-ID` →
`POST /api/v1/admin/organizations/{organizations-uuid}/departments`，体 `{"code":"rd","name":"研发部","parent_id":<可选 UUID>}` →
`authenticateAdmin` 组 `TrustedIdentity` → `access.Service.CreateDepartment` 授权 + 组织/父部门/code 校验 +
INSERT + 审计 → 201 `{"id":"<departments-uuid>"}`。新部门 `status='active'`、
`tenant_id` 取自令牌；组织的既有行与 `user_organizations`/`user_departments` **逐字节不变**
（本操作不触碰任何任职数据）。

## 2 运行时证据

归档目录：`/Users/leo.cui/Documents/Codex/Enterprise_IM/P6-14-department-create-20261208/`
（目录 0700、文件 0600），证据 SHA256 见该目录 `SHA256SUMS.txt`。
Go 1.27.1 darwin/arm64；集成测试连一次性 PostgreSQL 16.14（`postgres:16-alpine`，127.0.0.1:55443，
独立容器 `im-p614-test`，`btree_gist 1.7` 已就位；建容器前用 `docker ps` 确认端口与容器名未被机器上
其它在跑的 compose 项目占用），测后已销毁。

- `gofmt -l`（四个交付文件）→ 无差异；`go build -mod=readonly ./internal/access/ ./internal/httpserver/` →
  EXIT=0；`go vet -mod=readonly` 同两包 → EXIT=0（`01-build-vet.log`）。
- `go test -count=1 -run 'TestCreateDepartment' ./internal/access/ -p 1 -v` → **15 例全 PASS**；
  `go test -count=1 -run TestAdmin ./internal/httpserver/ -v` → **44 例全 PASS**（38 既有 + 6 新增）；
  合计 **59 例 PASS、0 FAIL**（`02-unit-integration.log`）。
- `go test -count=1 -p 1 ./internal/access/... ./internal/credential/... ./internal/authaudit/...` →
  三包均 ok，EXIT=0（`03-regression.log` 批 1）；`go test -count=1 -p 1 ./internal/compositeauth/...
  ./internal/localauth/... ./internal/localauthconfig/... ./internal/localauthhttp/...
  ./internal/localauthtoken/...` → 五包均 ok，EXIT=0（批 2）；
  `go test -count=1 -p 1 ./internal/httpserver/...` → 整包 ok，EXIT=0（批 3，237.8s）。
- `go build -mod=readonly ./...` + `go vet -mod=readonly ./...`（全量复跑）→ 均 EXIT=0
  （`04-full-build.log`）。

夹具说明（非回归）：回归以 `-p 1` 串行跑，规避多包并发对同一库执行
`000001_group_foundation.up.sql` 的 `CREATE EXTENSION IF NOT EXISTS btree_gist`（集群级）产生的目录
竞态（P6-04 已界定为历史基线，与本增量无关）。本增量新增门禁全部落在
`-run 'TestCreateDepartment'` 与 `-run TestAdmin` 两个具名集合内，未改动任何既有门禁测试的名称、
断言语义或容器登记方式。

失败尝试记录（不覆盖，如实记述）：

- **首轮 `TestCreateDepartment` 15 例中 2 例失败**，均为测试侧行计数基线算错，产品代码无缺陷：
  `TestCreateDepartmentRejectsUnknownOrForeignParent` 得 2 行而断言写 1，
  `TestCreateDepartmentRejectsDuplicateCode` 得 2 行而断言写 1。根因是共用种子
  `seedAccess`（`migration_test.go:85`）本身就在 orgA 插入了一个基线部门 `depA`（code `'d'`），
  而 `seedDepartmentTargets`（`assign_department_test.go:30`）又往 orgA 插入了停用部门 `depDisabledID`。
  修法：前者断言改为 2 并注明「基线 = `depA` + 停用部门」，后者改为 2 并注明「基线 1（`depA`），
  只有被接受的那次创建才允许新增行」——**断言仍然表达「被拒绝的请求不得留下行」这一语义**，
  只是把基线算对。修正后 15 例全 PASS。
- **`TestAdminCreateDepartmentRejectsBadPaths` 首轮 1 例失败**：我给
  `/api/v1/admin/organizations/not-a-uuid/departments` 写的期望是 400 `invalid_id`，实现返回 404
  `not_found`。核实既有约定后确认**实现正确、断言写错**：仓库对坏 UUID 有两套并存约定——
  单段/动作型路由（`GET /users/{id}`、`POST /memberships/{id}:end`、`POST /grants/{id}:revoke`、
  `PATCH /users/{id}`）返回 400 `invalid_id`；而「两段 + 动作字面量」的分派
  （`dispatchAdminUserAction`，`admin.go:491`）把坏 id 与未知动作合并为 404，且已有测试
  `admin_test.go:539` 明确固定 `POST /api/v1/admin/users/not-a-uuid/password` → 404。
  本路由是同族形态，故保留 404 实现（也更符合 fail-closed：不泄漏路径是否存在），把断言改为
  404 `not_found` 并注明先例位置。**未为了让断言好看而改动产品代码的路由语义。**
- 上述两轮的中间日志未逐一单独归档，此处如实记述失败次数与原因；最终归档的
  `02-unit-integration.log` 只含修正后的通过运行。

## 3 不证明什么

- **不证明部门的改名、停用、启用**：`departments` 只有创建。改名（`name`/`code`）、停用
  （`status`）、重新启用都不在本增量，属后续增量。
- **不证明父部门变更（重新挂树）**：创建时可选 `parent_id`，但**已存在部门的换父**不在本增量；
  挂到停用父下会被 409 拒绝，而「把子部门从停用父下迁移出来」也未支持。
- **不证明部门层级深度与防环**：本增量只允许在既有 active 部门下挂一层新部门，天然无环；但**多层
  层级查询、深度限幅、迁移时的防环校验**不在本增量（`departments` 的防环触发器若存在于迁移中，
  本增量未新增测试去覆盖它）。
- **不证明并发竞态路径**：15 例是单连接串行测试，**未构造两个管理员同时用同一 code 建部门**去真实
  触发 `isUniqueViolation` 兜底分支；该分支的存在性由代码路径与 `UNIQUE` 约束保证，兜底命中本身
  未被运行时证据覆盖。lock-then-recheck 的 recheck 分支（`resolve` 后时钟推进）同样未被真实并发触发。
- **不证明按部门反查人员的查询面**：本增量只有写入侧；没有「某部门下的在职人员列表」端点，
  `GetManagedPerson` 仍只返回单个人的 `Departments`。
- **不证明组织本身的 CRUD**：`organizations` 的新建/改名/停用/虚拟组织维护不在本增量，测试中的组织
  由种子 SQL 直接插入（本增量只**读**组织的 `status`/`org_type`）。
- **不证明 `status` 的完整取值**：新建部门固定 `'active'`，调用方不能指定初始状态；
  `'disabled'` 只能由种子 SQL 产生。
- **不证明 code 的全局唯一或跨组织治理**：code 只在**组织内**唯一，同一 code 可在不同组织并存
  （已在测试中固定）；跨组织的 code 命名治理/前缀规范不在本增量。
- **不证明批量导入或幂等**：无批量创建端点，也无幂等键——重复提交同一 code 得到 409 而非
  「返回已存在的那个 id」。
- **不证明管理台 UI 与客户端对接**：本增量只有 HTTP API。
- **不证明审计查询/告警/留存**：`department_create` 审计仍只**写入** `audit_events`。
- **不构成生产放行**：本仓库任何证据都不构成客户环境放行。

## 4 移交

- **增量 15（候选，按风险从低到高）**：
  1. **部门改名 API** `PATCH /api/v1/admin/departments/{uuid}` —— 最简单，无 EXCLUDE/区间风险；
  2. **部门停用 API** `POST /api/v1/admin/departments/{uuid}:disable` —— 需先定：部门下仍有 active
     分配时是拒绝（409）还是级联终止。**建议拒绝**：级联会改 `user_departments`，等于把两个语义
     混进一个操作，且与 P6-13 已固定的「关闭分配不动组织」边界相悖；
  3. **按部门反查人员列表查询面** —— 纯读路径，风险最低但需定义分页与可见性裁剪。
- **后续加固**：主职部门/主职任职设定 API（主职全局 EXCLUDE，最险）；任职/分配改期与延长 API
  （含 `effective_to` 的事前指定）；组织 CRUD；审计查询/告警/留存；P-A4 引导 CLI（首个 group_admin
  的受控一次性引导）。