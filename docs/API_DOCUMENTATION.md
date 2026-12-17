# Nebula 首期 API 契约

## 1. 文档范围与状态

额度设置以千分之一积分为单位。从 `0.10.0` 开始，北辰用量和调用金额返回精确十进制字符串，可能超过三位小数。待核账调用的状态值为 `pending_review`，计入已扣金额的部分为零。usage/call/input DTO 使用 snake_case。Key 申请提交组织、项目和名称。审批可沿用成员已有额度，新成员可从零开始配置。

导师项目用量响应同时返回顶层 `free_models` 项目汇总和 `members[].free_models` 成员明细；两者的每个模型均包含 `id`、`name`、固定 `credits: "0.000"` 与 `calls`。同一模型的项目 `calls` 必须等于全部成员对应 `calls` 之和。

`members[].keys[]` 同时返回 `models` 白名单摘要（`id`、`name`），供调用日志和输入监控按“项目 → 成员 → Key → 模型”进行级联筛选；下级为空表示当前上级范围内全部。

本文档定义首期控制面 `/api/v1` 与模型网关 `/v1` 的已实现契约。Gin Handler、控制面 Service、Redis SSE、审批事务和网关运行逻辑均已落盘；实际运行依赖已初始化的 PostgreSQL、Redis 和有效环境配置。

契约依据参考项目真实 Controller、Schema 与 Gateway 路由重新设计，不兼容旧 `/api/nebula/gateway`、无 `/v1` 路径别名或 internal usage/monitor 路由。

## 2. 通用约定

### 2.0 运维健康检查

| 方法 | 路由 | 鉴权 | 成功 | 用途 |
| --- | --- | --- | --- | --- |
| GET | `/health/live` | 无 | `200` | 进程存活探针，不访问依赖 |
| GET | `/health/ready` | 无 | `200` | PostgreSQL、Redis 与嵌入的迁移清单核验通过时就绪 |

`/health/ready` 返回 `Cache-Control: no-store`。依赖或迁移校验失败时返回 `503`，`checks.postgres`、`checks.redis`、`checks.schema` 的值是 `ok` 或 `unavailable`。开始停机后仍到达的请求可能收到 `503` 和 `{"status":"unavailable"}`。生产发布时响应还带公开的 `release` 标识，用于从公网确认请求命中了本次发布。不返回数据库连接信息、账号或内部异常。

开始停机时，控制面的 SSE 状态流关闭，客户端重连后通过 REST 刷新状态。已在途的网关 SSE 和 WebSocket 可在 20 秒宽限内继续处理。Responses WebSocket 和逐请求计费的 Realtime WebSocket 在宽限期以 `server_draining` 拒绝新的 `response.create`。仍未关闭的网关 WebSocket 在强制收尾时尽量发送关闭码 `1001`，待核或中断的调用沿用原结算规则。

### 2.1 传输与格式

- 控制面使用 HTTPS 和 UTF-8 JSON，事件流使用 SSE。网关的 HTTP 与 WebSocket 客户端使用 `https://` 和 `wss://`。本机开发可直接通过回环地址使用 HTTP。
- 非回环明文访问 `/api/v1`、`/v1`、`/v1beta` 或 `/v2` 返回 426，并提示更换 HTTPS Base URL。后端在校验凭据、读取正文前拒绝。使用受信代理时，只有配置中的代理连接发送单个 `X-Forwarded-Proto: https` 才能证明 HTTPS。本机 Compose 的 25555 由固定 `172.30.10.2` 前端代理访问回环 Host，只有该来源的单个 `X-Forwarded-Proto: http` 在 local/development/test 下放行；任意客户端自填的协议头不会放行。学校前端的明文 426 返回简化 JSON `error.code=HTTPS_REQUIRED`。
- 控制面正文默认最多 1 MiB、读取合计 15 秒。北辰网页登录的上限为 32 KiB，导出确认和本机会话请求各为 1 KiB。网关正文默认最多 100 MiB、读取合计 120 秒，支持大正文落入临时文件。声明长度和分块传输都受字节上限约束。读取时限约束请求正文，后续流式响应可继续。
- 控制面时间字段使用 RFC 3339 UTC，例如 `2026-08-18T09:30:00Z`。
- 资源 ID 为 UUID 字符串；模型的对外 `model_id` 为字符串。
- 未知 JSON 字段应拒绝并返回 `VALIDATION_ERROR`。
- 首期列表按文档指定的稳定字段排序并全量返回，`meta.next_cursor` 固定为 `null`；引入分页时必须同时更新 Handler、Service、本文档和测试。

### 2.2 控制面鉴权

- 受保护接口使用 `Authorization: Bearer <access_token>`。
- Access token 为短期 JWT；Refresh token 为不透明随机值，只通过 `Secure; HttpOnly; SameSite=Lax` Cookie 传输。
- Refresh token 每次刷新都轮换。轮换进行中，同一旧凭证的并发请求返回 `409 REFRESH_IN_PROGRESS`，且不写 Cookie。服务器在写出 200 前，在 Redis 同一次原子操作中写入完成标记并清除进行中标记。此后重放旧凭证立即返回 401 并撤销会话组，旧 access、继任 access 和继任 refresh 一并失效。
- 登录成功和失败、密码重置及教师激活写入 PostgreSQL `auth_audits`。记录事件、结果、用户、规范化邮箱、身份、失败码和请求编号，不记录密码、验证码、JWT 或 refresh token。重置和激活的审计与状态更新同事务；审计失败不会留下未审计的状态变化。
- 退出撤销该次登录及其续期后的 access 和 refresh。重置密码通过 PostgreSQL 密码版本使个人全部旧 access、refresh 和已发登录挑战失效。受保护请求会校验当前账号和身份，新格式 access token 同时检查会话组。
- `/api/v1/auth` 及其子路径的响应统一使用 `Cache-Control: private, no-store`，覆盖登录、选择身份、刷新、错误与预检响应。HTTPS 下的登录挑战和刷新 Cookie 始终具有 `Secure`。
- 鉴权 Cookie 的入口校验 `Origin` 和 `Sec-Fetch-Site`。允许配置的前端或请求自身来源。同源客户端可省略 `Origin`，不发这两项头的旧客户端也可继续调用。同站跨源浏览器请求需要匹配配置的 `Origin`，跨站或来源不符返回 `403`。
- RBAC 以服务端 JWT 身份和数据库中的最新用户状态为准，客户端不得提交或覆盖角色。

### 2.3 成功响应

控制面统一使用 envelope：

```json
{
  "data": {},
  "meta": {
    "next_cursor": null
  },
  "request_id": "01K2..."
}
```

单资源响应可省略 `meta`。创建成功使用 `201 Created`；无响应体的成功操作使用 `204 No Content`。

### 2.4 错误响应

```json
{
  "error": {
    "code": "VALIDATION_ERROR",
    "message": "request validation failed",
    "details": [
      {"field": "email", "reason": "invalid_format"}
    ]
  },
  "request_id": "01K2..."
}
```

| HTTP | 错误码 | 场景 |
| --- | --- | --- |
| 400 | `VALIDATION_ERROR`, `REJECTION_REASON_REQUIRED` | JSON、字段或业务输入不合法；驳回申请必须填写原因，通过意见可以省略 |
| 401 | `AUTHENTICATION_REQUIRED`, `INVALID_CREDENTIALS`, `TOKEN_EXPIRED` | 未登录或凭据失效 |
| 403 | `FORBIDDEN`, `ACCOUNT_DISABLED` | 角色或资源范围不允许 |
| 404 | `RESOURCE_NOT_FOUND` | 资源不存在或调用者不可见 |
| 408 | `REQUEST_BODY_TIMEOUT` | 请求正文未在总时限内读完 |
| 409 | `EMAIL_ALREADY_REGISTERED`, `RESOURCE_NAME_CONFLICT`, `INVALID_STATE_TRANSITION`, `PROJECT_HAS_NO_MENTOR`, `MENTOR_NOT_IN_ORGANIZATION`, `MENTOR_ALREADY_PROJECT_MEMBER`, `MODEL_NOT_READY`, `KEY_ALREADY_CLAIMED`, `REFRESH_IN_PROGRESS` | 唯一性、状态或首个轮换尚未完成时的并发刷新 |
| 410 | `BEICHEN_PENDING_ACTION_RETIRED` | 已退役的教师北辰待核 POST |
| 413 | `REQUEST_BODY_TOO_LARGE` | 请求正文字节数超限 |
| 422 | `VERIFICATION_CODE_INVALID`, `VERIFICATION_CODE_EXPIRED`, `INVITATION_INVALID` | 可解析但无法完成认证流程 |
| 426 | `HTTPS_REQUIRED` | 业务 API 需要可信 HTTPS 连接 |
| 429 | `RATE_LIMITED`, `VERIFICATION_LOCKED` | 冷却或失败锁定 |
| 500 | `INTERNAL_ERROR` | 未预期服务端错误，不泄露内部细节 |
| 503 | `DEPENDENCY_UNAVAILABLE` | PostgreSQL、Redis 或邮件服务不可用 |

### 2.5 核心资源形状

```json
{
  "user": {
    "id": "uuid",
    "name": "Alice",
    "email": "alice@example.com",
    "role": "student",
    "status": "active",
    "created_at": "2026-08-18T09:30:00Z"
  },
  "organization": {
    "id": "uuid",
    "name": "AI Lab",
    "description": null,
    "status": "active"
  },
  "project": {
    "id": "uuid",
    "organization_id": "uuid",
    "name": "Research Assistant",
    "description": null,
    "status": "active",
    "has_mentor": true
  },
  "model": {
    "id": "uuid",
    "model_id": "gpt-4.1-mini",
    "display_name": "GPT-4.1 mini",
    "description": null,
    "category": "text",
    "capabilities": ["chat", "tools"],
    "input_modalities": ["text", "image"],
    "output_modalities": ["text"],
    "context_window": 1048576,
    "max_output_tokens": 32768,
    "is_common": true,
    "status": "active"
  }
}
```

## 3. 认证与当前用户

| 方法 | 路由 | 鉴权 | 用途 |
| --- | --- | --- | --- |
| POST | `/api/v1/auth/verification-codes` | 无 | 发送学生注册验证码 |
| POST | `/api/v1/auth/register/student` | 无 | 学生注册（仅创建 student profile） |
| POST | `/api/v1/auth/login` | 无 | 校验账号密码，返回可选身份列表并写入 login challenge cookie |
| POST | `/api/v1/auth/session` | Login Challenge Cookie | 选择 `student` / `mentor` / `teacher` 身份并签发 JWT + refresh cookie |
| POST | `/api/v1/auth/refresh` | Refresh Cookie | 轮换 refresh token 并签发 access token（保留 session 身份） |
| POST | `/api/v1/auth/logout` | Refresh Cookie，或无 Cookie 时的现行 Access token | 撤销当前会话组，成功后清除 Cookie |
| POST | `/api/v1/auth/password/forgot` | 无 | 向已注册邮箱发送重置验证码；始终返回同一结果以避免枚举用户 |
| POST | `/api/v1/auth/password/reset` | 无 | 使用验证码重置密码并使该用户旧会话及挑战失效 |
| POST | `/api/v1/auth/teacher-invitations/activate` | 无 | 受邀老师设置姓名和密码并激活账户 |
| GET | `/api/v1/me` | 任意登录用户 | 获取当前用户、session 身份与全部可用身份 |

### 3.1 请求与响应

发送注册验证码：

```json
{"email":"alice@example.com","purpose":"student_registration"}
```

`purpose` 只能为 `student_registration`。成功返回 `202 Accepted`。在 `APP_ENV=local` 或 `test`、`SMTP_MODE=log` 且显式设置 `EXPOSE_VERIFICATION_CODE_IN_RESPONSE=true` 时，调试响应加入 `data.verification_code`。其他环境的成功响应仅含发送状态。

学生注册请求：

```json
{
  "name": "Alice",
  "email": "alice@example.com",
  "password": "user-provided-password",
  "verification_code": "123456"
}
```

注册成功返回 `201 Created` 和 `user`（`role=student`），并创建 `student_profiles` 行。账号与档案在同一事务提交。写入回滚后，可在验证码的原有效期内重新提交。导师身份只能由老师后续授予。

部署可通过运行时 Secret 配置固定学生/导师测试账号。bootstrap 会为 mentor 测试账号创建 `users.role=student` 及 student + mentor profile；已有同邮箱用户不会被 Secret 覆盖。

登录第一步返回可选身份列表（不签发 JWT）：

```json
{
  "data": {
    "user": {"id":"uuid","name":"Alice","email":"alice@example.com","role":"student","status":"active"},
    "identities": ["student", "mentor"]
  }
}
```

同时写入 HttpOnly `nebula_login_challenge` Cookie。挑战绑定校验密码当时的版本，5 分钟内仅一次消费。第二步选择身份：

```json
{"identity":"mentor"}
```

成功后清除 challenge cookie，设置 refresh cookie，并返回 session：

```json
{
  "data": {
    "access_token": "jwt",
    "token_type": "Bearer",
    "expires_in": 299,
    "identity": "mentor",
    "identities": ["student", "mentor"],
    "user": {"id":"uuid","name":"Alice","email":"alice@example.com","role":"mentor","status":"active"}
  }
}
```

`user.role` 与 JWT `role` claim 均为当前 session 身份，不是 `users.role` 列（非 teacher 账号该列恒为 `student`）。

`/me` 返回：

```json
{
  "data": {
    "user": {"id":"uuid","name":"Alice","email":"alice@example.com","role":"mentor","status":"active"},
    "identity": "mentor",
    "identities": ["student", "mentor"]
  }
}
```

统一登录请求：

```json
{"email":"alice@example.com","password":"user-provided-password"}
```

建立会话与 refresh 成功时设置新的 refresh Cookie，并返回当前身份和允许的身份列表。Refresh 失败响应不写 Cookie，避免覆盖另一请求成功设置的值。Redis 暂时失联时，接触该依赖的请求返回 `503 DEPENDENCY_UNAVAILABLE`，退出失败也保留 Cookie。既有的 refresh 记录可以续期到当前格式。旧版 access token 无法定位会话组，退出后仍可能在签发后 5 分钟内使用，且受原到期时间和密码版本限制。

忘记密码请求只包含 `email`。重置请求包含 `email`、`verification_code`、`new_password`。老师邀请邮件指向 `/activate-teacher#token=…`。学校 HTTPS 提供同一个页面。前端从片段读取令牌，向原激活 API 发送 `token`、`name`、`password`，成功返回 `201 Created`，受邀老师随后可登录。

## 4. 实时事件

| 方法 | 路由 | 鉴权 | Content-Type |
| --- | --- | --- | --- |
| GET | `/api/v1/events` | 任意登录用户 | `text/event-stream` |

客户端使用 fetch 流式请求携带 Bearer token，支持 `Last-Event-ID`。服务器默认每 12 秒复核账号、当前身份、密码版本和会话组。环境值更大时仍以 12 秒为复核间隔上限。Redis 等待和权限查询合用复核时点后的 2 秒余量，逾时关闭连接。从撤权到关闭连接不得超过 15 秒。令牌到期、授权失效或复核依赖失败时也会关闭连接。客户端会重新连接，收到 `401` 时可通过既有 refresh Cookie 续期。事件用于提示重新读取 REST 数据。

```text
id: 01K2...
event: api_key.status_changed
data: {"api_key_id":"uuid","status":"pending_teacher","updated_at":"2026-08-18T09:30:00Z"}

id: 01K2...
event: models.common_changed
data: {"revision":"01K2..."}
```

`api_key.status_changed` 仅发给该 Key 的学生。领取与重置事件包含 `action`，值为 `student_claimed` 或 `student_regenerated`。重置保留原状态，撤回事件的 `status` 为 `withdrawn`。事件只含 Key ID、状态、更新时间及相应动作。`models.common_changed` 发给全部已认证用户。断线重连、事件过期或 revision 变化后，客户端必须重新调用对应 REST 列表接口。

## 5. 学生接口

以下接口要求 `role=student` 且用户为 `active`。

| 方法 | 路由 | 用途 |
| --- | --- | --- |
| GET | `/api/v1/student/organizations` | 列出平台全部 ACTIVE 组织 |
| GET | `/api/v1/student/organizations/{organization_id}/projects` | 默认读取 Key 入项项目和导师。传 `purpose=model` 读取模型申请项目和导师 |
| GET | `/api/v1/student/models` | 模型广场 |
| GET | `/api/v1/student/model-catalog` | 搜索当前可结算的学校模型 |
| POST | `/api/v1/student/api-keys` | 提交 Key 申请 |
| GET | `/api/v1/student/api-keys` | 列出自己的申请和 Key |
| GET | `/api/v1/student/api-keys/{api_key_id}/review` | 查看本人 Key 审核及进度 |
| GET | `/api/v1/student/api-keys/{api_key_id}` | 查看本人 Key 连接详情，符合条件时可见凭据 |
| POST | `/api/v1/student/api-keys/{api_key_id}/models` 和 `/models/remove` | 旧写入口返回 HTTP 410 |
| GET / POST | `/api/v1/student/model-applications` | 查看本人模型申请或提交新申请 |
| GET | `/api/v1/student/model-applications/{application_id}` | 查看本人模型申请 |
| POST | `/api/v1/student/model-applications/{application_id}/withdraw` | 带 `comment` 撤回待审模型申请 |
| POST | `/api/v1/student/api-keys/{api_key_id}/claim` | 一次性领取已批准 Key |
| POST | `/api/v1/student/api-keys/{api_key_id}/regenerate` | 为本人的已领取 Key 重置凭据 |
| POST | `/api/v1/student/api-keys/{api_key_id}/withdraw` | 带原因撤回待审申请 |

组织和项目列表可供学生浏览。项目返回 `id`、`organization_id`、`name`、`status`、`has_mentor`、`can_apply` 和 `mentors[]`。候选含 `id`、`name`，取自各自项目的当前有效指派。默认 Key 入项模式排除学生本人。传 `purpose=model` 时纳入有项目导师身份的本人，标记 `is_self=true`。该模式要求有效的学生项目成员资格，缺少时返回 `can_apply=false` 及 `apply_blocked_reason=STUDENT_PROJECT_ACCESS_INACTIVE`。停用项目的原因是 `PROJECT_INACTIVE`，缺少对应流程可审核的导师时为 `PROJECT_HAS_NO_MENTOR`。提交时复核范围及身份。无可审核导师返回 409 并留审计。

`GET /api/v1/student/models` 提供预置模型与学生个人模型库，`POST /api/v1/student/models` 可收藏模型。官方控制台模型广场从 `/api/v1/student/model-catalog` 的完整目录读取「所有」和「已允许」，以 `allowed_projects[]` 为授权事实，并用组织列表将组织 ID 显示为名称。旧 `/student/models?key=…` 去掉 `key` 参数后进入同一目录。

目录搜索的 `q` 可省略，最多接收 128 个 Unicode 字符。查询去除首尾空白并忽略大小写，在模型标识、显示名称和描述中做子串匹配。`page` 取 1 至 10000，缺省 1。`page_size` 取 1 至 50，缺省 20。超限、非法编码和非整数分页返回 `400 VALIDATION_ERROR`。响应的 `data` 包含 `items`、`total`、`page` 与 `page_size`，按模型标识排序。有效页码超出结果时返回空 `items` 和实际匹配总数。

无搜索词的第一页还返回 `data.directory.models`。搜索项及首页每行均含 `school_model_id`（稳定 UUID）、`model_id`（调用时填写）和 `allowed_projects[]`（项目 ID、名称和组织 ID）。同名项目按 ID 识别。无有效授权时数组为空，授权读取失败返回 503。搜索总数、分页及首页目录统一使用后端的 `addable` 判定。北辰须有当前 Key 覆盖及稳定可结算报价，普通线路使用有效的 `raw_entry.credits_per_call`。首页响应可选的 `directory.unavailable_grants[]` 保留本人仍有效的暂不可用授权、原因和 `addable=false`。旧 `with_grant` 和 `without_grant` 字段继续随目录返回。

提交申请：

```json
{
  "name": "research-key",
  "organization_id": "uuid",
  "project_id": "uuid"
}
```

- 旧客户端传入的 `models` 和 `requested_monthly_credits` 会被忽略。新 Key 申请的历史额度字段为 `"0.000"`，实际额度由审批和项目分配决定。
- 服务端校验组织归属并存储 `project_id`。
- 同一学生的待审、已批准、已启用和已停用 Key 均占用名称，大小写不敏感。驳回或撤回后可复用。旧数据已有同名的 Key 保留当前名称，仍占用该名称。

创建成功返回 `201 Created`：

```json
{
  "data": {
    "id": "uuid",
    "name": "research-key",
    "status": "pending_mentor",
    "progress": {"current":"mentor_review","completed_steps":["submitted"]},
    "organization": {"id":"uuid","name":"AI Lab"},
    "project": {"id":"uuid","name":"Research Assistant"},
    "models": [],
    "key_prefix": null,
    "claimed_at": null,
    "created_at": "2026-08-18T09:30:00Z"
  },
  "request_id": "01K2..."
}
```

Key 申请返回 `type=key`、`review_mentor`、`status`、`progress`、时间和 `allowed_actions[]`。项目共同待办的 `review_mentor` 为空，教师改派后含导师 ID 和名称。审核详情按时间返回 `audits`，含 `action`、`actor_role`、`actor_user_id`、`comment` 及 `created_at`。审核路由、列表与事件均省略 `api_key`。本人仍具项目资格且已领取时，连接详情可返回经哈希校验的明文，并给出 `connection.can_view_key`、`connection.can_regenerate` 与可选 `credential_unavailable_reason`。原因值为 `not_issued`、`project_access_inactive` 或 `credential_unavailable`。本人连接详情、审核详情、领取和重置响应带 `Cache-Control: private, no-store`。

领取要求 Key 为 `approved`，学生账号、学生身份、项目和组织均为启用状态，且仍有该项目成员资格。成功时在一个事务中切换到 `active`、写入凭据和审计，返回以下字段。

```json
{
  "data": {
    "api_key": "neb_sk_live_once_only",
    "key_prefix": "neb_sk_live_abc1",
    "claimed_at": "2026-08-18T09:30:00Z"
  },
  "request_id": "01K2..."
}
```

重复领取返回 `409 KEY_ALREADY_CLAIMED`。资格失效或未批准时返回 `409 INVALID_STATE_TRANSITION`。事务失败可重试。重置适用于 `active` 或 `inactive` 的本人 Key，返回相同字段，保留原状态及首次领取时间。同一版本的并发重置只有一个成功，其他请求返回 `409 INVALID_STATE_TRANSITION`。未加密保存过的旧 Key 可以继续通过网关鉴权，恢复可查看明文需要重置。

撤回接受 `{"reason":"改选项目"}`，去除首尾空白后须为 1 至 1000 个字符。仅 `pending_mentor`、`pending_teacher` 可撤回，成功返回 `data.withdrawn=true`。保留申请、授权、额度和历史审计，状态为兼容客户端的 `rejected`，进度为 `withdrawn`，审计动作为 `student_withdrawn`。并发审批已先完成时返回 `409 INVALID_STATE_TRANSITION`。

本人 Key 列表和详情从同一项目成员月账读取 `member_monthly_credits`、`member_used_credits`、`member_pending_credits` 和 `available_effective`。最后一项是项目和个人两者的剩余额度中较小的数值，最低为零。字段使用十进制字符串，零值保留。

### 5.1 模型申请和本人授权

提交模型申请需要三个 UUID，且可提供备注。

```json
{"project_id":"uuid","mentor_id":"uuid","school_model_id":"uuid","note":"项目用途"}
```

返回 `201` 和申请对象。对象包括 `id`、`type=model`、`student_id`、`project`、`mentor`、`school_model_id`、公开 `model_id`、`status`、意见、`reviewed_by`、时间、`needs_reassignment` 及 `allowed_actions[]`。新审批记录包含 `reviewed_role`（`mentor` 或 `teacher`），旧记录可省略。待审申请的 `approval_blocked_reason` 可为 `PROJECT_INACTIVE`、`STUDENT_PROJECT_ACCESS_INACTIVE` 或 `MODEL_NOT_READY`。状态是 `pending_mentor`、`approved`、`rejected` 或 `withdrawn`。

提交及批准需要该项目的有效学生成员资格。学生可先通过 Key 审批取得成员资格，随后在领取 Key 前申请模型。同一账号的学生身份可以指定本人在该项目的有效导师身份。成员资格失效时返回 `409 INVALID_STATE_TRANSITION`，详情的 `reason` 为 `STUDENT_PROJECT_ACCESS_INACTIVE`。相同待审申请或已有授权也返回 `409 INVALID_STATE_TRANSITION`。项目外导师返回 404，未启用的校内模型返回 `409 MODEL_NOT_READY`。模型申请列表及导师的 Key 待办可传 `limit`（默认 50，最多 100）和 `before`（上一页最后一项的 `id`），按 ID 降序读取。

提交时，服务端按模型广场的规则复核当前线路。北辰使用同一条本校启用 Key 覆盖的可派发线路和有效普通档参考价。当前资格不足时返回 `409 MODEL_NOT_READY`，`error.details.reason_code` 为 `route_unavailable`（缺少覆盖或可派发线路）或 `quote_unavailable`（普通档报价待核实）。证据读取失败时返回 `503 DEPENDENCY_UNAVAILABLE`。教师仍可在北辰目录诊断和供应商候选目录核对扫描结果。

旧学生添加和移除两条 POST 对已认证学生返回 `410 STUDENT_MODEL_WRITE_RETIRED`，调用不会产生授权、额度或派发变化。收藏模型继续使用 `/student/models`。该路由的 `common_models[]` 和 `library_models[]`，以及本人 Key 的 `models[]`，只返回服务端 `addable=true` 的当前模型。本人 Key 响应另以 `unavailable_models[]` 保留仍在授权范围内但当前缺线路或报价的型号；学生模型广场另以 `unavailable_grants[]` 保留允许项目。`access_active` 表示 Key 与项目资格有效。北辰接入协议来自稳定报价，普通线路使用 `addable_protocols`。目录报价位于 `raw_entry.student_offers`，申请按钮还依赖返回的校内模型 UUID 和对应报价。

官方控制台把密钥审核与手工连接分成两个入口。审核只读取 `/student/api-keys/{id}/review`，本人主动查看时才请求连接详情，并按 `connection.can_view_key` 与 `connection.can_regenerate` 显示动作。OpenAI Chat 使用 `/v1/chat/completions` 和 Bearer 认证。Anthropic 使用 `/v1/messages`、`x-api-key` 或 Bearer 认证，请求版本为 `2023-06-01`。两者的 `model` 均填写公开 `model_id`，请求头携带密钥。


## 6. 项目导师接口

项目导师审批、调用日志、调用轮次、输入监控及项目用量的范围，以活跃导师档案、当前组织成员关系和明确的项目指派共同决定。项目导师在目标组织没有独立项目指派时，组织项目列表、项目申请和项目用量返回 `409 MENTOR_NOT_IN_ORGANIZATION`，响应不含组织或项目数据。已有组织资格但未负责具体项目时，项目详情返回 `404`。导师使用独立的管理授权读取项目报表。

以下接口要求 `role=mentor` 且用户为 `active`。

| 方法 | 路由 | 用途 |
| --- | --- | --- |
| GET | `/api/v1/mentor/organizations` | 列出本人已有有效项目指派的启用组织 |
| GET | `/api/v1/mentor/organizations/{organization_id}/projects` | 列出范围内启用项目的资料、负责状态和申请状态 |
| POST | `/api/v1/mentor/project-applications` | 申请负责项目 |
| GET | `/api/v1/mentor/project-applications` | 查看自己的项目申请历史 |
| GET | `/api/v1/mentor/api-key-reviews` | 列出负责项目中待初审申请 |
| GET | `/api/v1/mentor/api-key-reviews/{api_key_id}` | 查看待初审申请详情 |
| POST | `/api/v1/mentor/api-key-reviews/{api_key_id}/approve` | 批准申请并分配项目额度 |
| POST | `/api/v1/mentor/api-key-reviews/{api_key_id}/reject` | 驳回申请 |
| GET | `/api/v1/mentor/projects/{project_id}/api-keys` | 列出负责项目的 ACTIVE Key |
| POST | `/api/v1/mentor/api-keys/{api_key_id}/deactivate` | 停用负责项目的 ACTIVE Key |
| POST | `/api/v1/mentor/api-keys/{api_key_id}/activate` | 恢复仍有项目访问资格的 INACTIVE Key |

项目申请请求：

```json
{"project_id":"uuid"}
```

项目导师需要在该启用组织中已有有效项目指派，才可申请其启用项目。首次项目指派由导师完成。组织列表中的未负责项目和项目导师申请历史省略 `monthly_credit_quota`。同项目已有负责关系或待审申请时返回 `409 INVALID_STATE_TRANSITION`。

审核列表和详情展示申请学生、组织、项目、额度及时间。Key 待办由非申请人的有效项目导师审核，导师明确改派后仅目标项目导师可看和处理。并发后续请求返回 `409 INVALID_STATE_TRANSITION`。

已停用申请人的待审 Key 和模型申请从审核队列移出。按 ID 在原权限范围内仍可读取详情，`allowed_actions` 为空。有效学生的待审单若指向已停用导师，教师仍可按当前有效导师名单改派，或在符合兜底条件时审核。

通过请求接受 `{"monthly_credits":"20.00","comment":"optional"}`。额度省略时沿用成员现有分配，新成员为零。显式零和零模型均可通过。批准事务检查项目余额约束、导师上限和账务承诺，写入成员关系、额度和审计。成功返回 204。依赖失败时返回 `503 DEPENDENCY_UNAVAILABLE`，详情含 `{"operation":"api_key_approval","state_changed":false}`。驳回须提供原因。停用保留项目授权和历史账，尚未派发的预留释放。

### 6.1 项目模型审批和授权管理

下表路径省略 `/api/v1`。导师（`teacher`）可读取待审 Key 和模型申请、执行改派。模型兜底仅在项目没有可审核该申请的导师时开放，双身份申请人的有效项目导师身份也计入。Key 和直接授权继续按独立项目导师规则兜底。有合资格的项目导师时，导师执行兜底写入返回 409。

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/{mentor,teacher}/model-reviews` 和 `/{mentor,teacher}/model-reviews/{application_id}` | 项目导师可读指派给本人的申请，以及本人作为有效学生成员提交的待审申请 |
| POST | `/{mentor,teacher}/model-reviews/{application_id}/{approve,reject}` | 由当前指定导师审批，符合兜底条件时由导师审批。驳回或导师兜底须填写 `comment` |
| POST | `/{mentor,teacher}/model-reviews/{application_id}/reassign` | 使用 `mentor_id` 和 `comment` 改派给同项目的有效导师。项目导师入口只允许处理本人作为学生提交的待审模型申请，可接手或转交同项目导师 |
| GET | `/teacher/api-key-reviews` 和 `/teacher/api-key-reviews/{api_key_id}` | 查看待审 Key 或指定 Key 审核详情 |
| POST | `/teacher/api-key-reviews/{api_key_id}/{approve,reject,reassign}` | 兜底审核或为含历史 `pending_teacher` 的待审 Key 改派。兜底和改派须填 `comment`，改派须填 `mentor_id` |
| GET | `/{mentor,teacher}/projects/{project_id}/members/{user_id}/model-grants` | 读取该成员的项目授权，包括状态、有效性、公开模型与授予时间。项目导师可查看本人授权 |
| POST | `/{mentor,teacher}/projects/{project_id}/members/{user_id}/model-grants/{school_model_id}/{grant,revoke}` | 直接授予或撤销。已有待审模型申请时走审批。撤销及导师兜底须给 `comment` |
| GET | `/teacher/projects/{project_id}/{access-audits,legacy-model-grants}` | 查项目权限审计及旧授权回填结果。分页使用 `limit` 和 `before` |

有改派权限的模型详情可附 `reassignment_mentors[]`，含当前项目有效候选的 `id` 和 `name`。改派需要明确选择接手导师，申请人必须仍有有效学生身份。列表缺失时可重读详情。导师接手本人模型申请后成为当前审核人。模型审计保留 `student_id`、`actor_user_id` 及新的 `actor_role`，同账号的学生提交和导师审批分别记录 `student` 与 `mentor`。历史审计可省略身份。

写入成功返回 204。跨项目导师、越权改派和未经接手就审批他人待审单返回 404，申请已终结时返回 409。本人 Key 审核、本人直接授予或撤销模型、本人额度修改返回 403。导师可通过 `PATCH /mentor/projects/{project_id}/members/{user_id}/monthly-credit-quota` 调额，兼容通过 Key ID 调额的入口。成员 DTO 的 `teacher_quota_ceiling` 是导师设置的上限，当前账月设置为零时返回 `"0.000"`，无个人上限时省略。有效导师负责分配时，提高上限保留现有分配，降低上限可约束现有分配。无可独立处理的导师时导师也设置实际分配。可附 `expected_teacher_quota_ceiling`（积分字符串或 `null`）防止并发覆盖上限。导师在上限和项目预算内分配。实际分配的改变须覆盖已扣、在途和待核承诺。

## 7. 导师接口

以下接口要求 `role=teacher` 且用户为 `active`。导师使用平台级管理权限读取项目和成员用量，并通过专用接口调整项目成员额度。

### 7.1 路由

| 模块 | 方法 | 路由 | 用途 |
| --- | --- | --- | --- |
| 学生 | GET | `/api/v1/teacher/students?q=` | 列出全部学生账号及 mentor profile 状态 |
| 学生 | POST | `/api/v1/teacher/students/{student_id}/mentor-profile` | 为有效学生授予导师身份（创建或激活 mentor_profiles） |
| 学生 | POST | `/api/v1/teacher/students/{student_id}/mentor-profile/revoke` | 撤销导师身份 |
| 邀请 | POST | `/api/v1/teacher/invitations` | 邀请老师 |
| 组织 | GET | `/api/v1/teacher/organizations` | 组织列表 |
| 组织 | POST | `/api/v1/teacher/organizations` | 添加组织 |
| 组织 | PATCH | `/api/v1/teacher/organizations/{organization_id}` | 按读取版本修改明确提交的名称、说明或状态 |
| 项目 | GET | `/api/v1/teacher/projects` | 项目列表，可按 `organization_id/status` 筛选 |
| 项目 | POST | `/api/v1/teacher/projects` | 添加项目 |
| 项目 | PATCH | `/api/v1/teacher/projects/{project_id}` | 在同一事务修改项目资料和本月额度 |
| 项目 | GET | `/api/v1/teacher/project-budgets` | 读取账月内项目预算，支持部分结果 |
| 项目 | PATCH | `/api/v1/teacher/project-budgets/{project_id}` | 按版本和账月单独调整项目额度 |
| 项目 | GET | `/api/v1/teacher/projects/{project_id}/usage` | 查看项目账月余额和成员用量 |
| 项目 | GET | `/api/v1/teacher/project-spend` | 读取项目监控报表，支持部分结果 |
| 项目 | GET | `/api/v1/teacher/projects/{project_id}/mentor-candidates` | 搜索导师候选，`is_member` 表示已有导师指派 |
| 项目 | POST | `/api/v1/teacher/projects/{project_id}/mentors/{mentor_id}` | 确保组织成员关系并分配项目导师 |
| 项目 | DELETE | `/api/v1/teacher/projects/{project_id}/mentors/{mentor_id}` | 移除导师指派，保留学生资格和额度 |
| 项目申请 | GET | `/api/v1/teacher/mentor-project-applications` | 导师项目申请列表，`status=pending` 只返回有效账号的待审申请，省略筛选时保留历史 |
| 项目申请 | POST | `/api/v1/teacher/mentor-project-applications/{application_id}/approve` | 批准并幂等创建导师指派 |
| 项目申请 | POST | `/api/v1/teacher/mentor-project-applications/{application_id}/reject` | 驳回，原因必填 |
| 供应商 | GET | `/api/v1/teacher/providers` | 供应商列表 |
| 供应商 | POST | `/api/v1/teacher/providers` | 添加供应商并加密凭据 |
| 供应商 | GET | `/api/v1/teacher/providers/{provider_id}` | 供应商详情，不返回凭据密文或明文 |
| 供应商 | PATCH | `/api/v1/teacher/providers/{provider_id}` | 修改名称、URL、状态；可替换凭据 |
| 供应商 | DELETE | `/api/v1/teacher/providers/{provider_id}` | 北辰停用供应商及其 Key。普通供应商仍检查历史和线路约束后执行删除 |
| 供应商凭据 | POST / PATCH / DELETE | `/api/v1/teacher/providers/{provider_id}/credentials[/{credential_id}]` | 新增、修改或移除单把 Key。北辰的移除请求执行停用 |
| 模型 | GET | `/api/v1/teacher/models` | 通过当前 Key 覆盖、派发和计费资格的默认列表；`quote_provider_id` 标明合格参考价的实际供应商，读取失败或无法唯一匹配时为 `unknown`，客户端不得回退主 `provider_id` |
| 模型 | POST | `/api/v1/teacher/models` | 主动添加模型 |
| 模型 | GET | `/api/v1/teacher/models/detail?model_id=...` | 按业务模型 ID 查询模型及 binding 详情 |
| 模型 | PATCH | `/api/v1/teacher/models/configuration` | 请求体携带 `model_id`，配置模型元数据、常用标记和状态 |
| Binding | POST | `/api/v1/teacher/model-bindings` | 请求体携带 `model_id`，添加供应商 binding |
| Matrix 目录 | GET | `/api/v1/teacher/model-catalog-candidates?q=&page=&page_size=` | 老师新增模型向导分页搜索 |
| 模型测试 | POST | `/api/v1/teacher/model-probes` | 自动读取供应商 `/v1/models` 并测试文本/检索端点，返回可应用的标准化配置 |
| Binding | PATCH | `/api/v1/teacher/model-bindings/{binding_id}` | 修改上游名、adapter、priority 或状态 |
| 北辰同步与对账 | GET | `/api/v1/teacher/providers/{provider_id}/beichen?day=YYYY-MM-DD` | 按北京时间查看同步状态、模型报价和日对账 |
| 学校级模型用量 | GET | `/api/v1/teacher/model-usage?range=day\|month\|all&provider_id=uuid` | 教师按模型、项目成员、学校 Key 查看北辰调用用量；供应商筛选可省略 |
| 北辰区间对账 | GET | `/api/v1/teacher/providers/{provider_id}/beichen/reconciliation?range=day\|month\|all` | 按模型和供应商渠道比较本地扣分、Token 与北辰日账 |
| 北辰调用对账 | GET | `/api/v1/teacher/providers/{provider_id}/beichen/reconciliation/calls?day=YYYY-MM-DD&cursor=…` | 按北京时间分页查看本地调用、缺失字段及已验证回执 |
| 北辰逐笔对账 | GET | `/api/v1/teacher/providers/{provider_id}/beichen/receipts?day=YYYY-MM-DD&cursor=…` | 教师按北京时间分页查看学校已归档的北辰流水及关联的校内扣分 |
| 北辰手动同步 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/sync` | 执行一次有时限的同步，页面按数据类别显示各自结果 |
| 北辰 Key 网页核对 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/key-usage` | 读取已确认的官网分组和该 Key 的网页流水，可同时记录页面的目标倍率 |
| 北辰手动探活 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/probes` | 接受空请求体或 `{}`，排队后返回 202 |
| 北辰最近探活 | GET | `/api/v1/teacher/providers/{provider_id}/beichen/probes` | 查询任务进度和最多 100 个最近的 Key、模型、协议结果 |
| 启用北辰已发现模型 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/models/enable` | 教师提交 `model`，如已有校内别名可另传 `school_model`。学校复核当前目录和路由后，使模型可供学生申请或调用。 |
| 批量启用北辰模型 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/models/enable-batch` | 教师提交当前筛选出的 1 至 200 个模型，分别返回启用或跳过结果 |
| 按模型统一定价 | PATCH | `/api/v1/teacher/providers/{provider_id}/beichen/models/price` | 为同一模型的全部目录渠道设置教师价或恢复官网价 |
| 北辰采价授权 | GET / PATCH | `/api/v1/teacher/providers/{provider_id}/beichen/access/{credential_id}` | 读取配置状态，设置、轮换或停用该凭据的面板读取授权 |
| 北辰网页登录状态 | GET | `/api/v1/teacher/providers/{provider_id}/beichen/account` | 查看保存在该供应商下的网页账号及最近抓取摘要 |
| 北辰官网 Key 清单 | GET | `/api/v1/teacher/providers/{provider_id}/beichen/keys` | 读取上次保存的官网 Key 清单和同步状态 |
| 刷新北辰官网 Key | POST | `/api/v1/teacher/providers/{provider_id}/beichen/keys/refresh` | 用已配置的网页会话更新同一清单，返回更新结果 |
| 保存北辰网页登录 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/account/login` | 提交账号密码或网页 Token |
| 验证北辰网页会话 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/account/verify` | 在线检查会话状态，必要时续期密码模式的会话 |
| 生成旧版北辰本机授权 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/account/export` | 供既有脚本使用，提交 `{"confirm":true}` 后返回 `beichen-session.env` |
| 清除北辰网页登录 | DELETE | `/api/v1/teacher/providers/{provider_id}/beichen/account` | 清除已保存凭证及本机授权，并尝试退出对应的上游会话。已加载的版本交付会话可继续用于学校后台同步 |
| 抓取北辰官网目录 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/crawl` | 手动更新官网目录，返回本轮抓取摘要 |
| 预览或确认北辰绑定重建 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/rebind` | 按当前 Key 目录和别名调整绑定 |
| 北辰校内试算价 | PATCH | `/api/v1/teacher/providers/{provider_id}/beichen/price` | 指定模型手动设价或恢复跟随 |
| 北辰报价或账单导入 | POST | `/api/v1/teacher/providers/{provider_id}/beichen/import` | 按凭据导入受支持的 CSV |

官网 Key 清单可额外返回 `last_error`、`failed_page` 和 `match_issues`。读取失败时 `last_seen` 保留为上次成功读取时间，`keys` 返回已保存的清单。官网显示停用且已唯一匹配的 Key 仍返回 `credential_id` 和 `enabled=false`。

支持删除的资源以上表及各路由说明为准。供应商和 Key 也可通过 `status=inactive` 停用。

北辰 DELETE 保留供应商与凭据 ID，设置停用状态并保留相关账单和扫描进度。重复停用沿用原停用时间，仍可按原供应商 ID 查询对账。操作会核对已发布模型的剩余可用线路。

### 7.2 管理请求

组织创建接受 `name`、`description`、`status`。项目创建要求 `organization_id`、`name`、`monthly_credit_quota`，另可提交 `description`、`status`。

组织和项目返回 `updated_at`。写入时把原值完整传入 `expected_updated_at`，并提交要改的字段 `name`、`description` 或 `status`。用空字符串清除说明。项目同时接受 `monthly_credit_quota`（积分字符串）。调整项目额度时同时提交北京时间账月 `month`（`YYYY-MM`）与可选 `quota_change_reason`。专用预算 PATCH 使用相同的额度字段、版本和账月规则。

```json
{"expected_updated_at":"2026-11-29T02:30:00.123456Z","name":"实验项目","monthly_credit_quota":"80.000","month":"2026-11"}
```

版本或账月已变化时返回 `409 INVALID_STATE_TRANSITION`。预算不足以覆盖已分配和账务承诺时返回 `409 PROJECT_QUOTA_ALLOCATION_EXCEEDED`，`error.details.minimum` 给出可保存的最低额度。项目资料、默认额度、当前月桶与调额审计作为一次提交。项目审批在事务内复核导师账号、活跃导师档案、在该组织的独立项目指派、目标项目及组织状态。资格失效返回 `409 INVALID_STATE_TRANSITION`，申请仍待审。

普通供应商的创建和更新可以提交 `credentials` 数组。新 Key 提交 `label` 和 `credential`，更新 Key 以 `id` 指定，可修改 `label`、`group_hint`、`credential` 和 `status`，删除仅提交 `id` 和 `remove: true`。省略的 Key 保持原配置。单字段 `credential` 仍可创建首把 Key，更新时仅适用于供应商恰有一把 Key。提交新密钥需要可信 HTTPS，返回 `Cache-Control: no-store`。跨主机、端口或协议更新要求替换或移除所有旧 Key。新增、移除、替换和读取新目录一起提交，任一失败整批回滚。至少保留一把 Key，删除有探活等关联历史的供应商或 Key 返回 `409 INVALID_STATE_TRANSITION`，可改为停用。

老师邀请请求：

```json
{"email":"teacher2@example.com"}
```

成功后只有最新教师邀请可激活，重复或过期的链接返回 `422 INVITATION_INVALID`。发送失败返回 `503`。邀请到期或发信失败后，同邮箱可重发邀请或走学生注册验证码流程。有效邀请期间，请求学生注册验证码返回 `409 EMAIL_ALREADY_REGISTERED`。

迁移预置北辰供应商。学校部署随后按发布配置建立启用渠道，以官网登录身份关联分组和数字 Key ID。教师模型页读取已同步的可用模型、当前首选线路倍率和启用状态。项目用量按学生、模型汇总。其他供应商可用现有接口配置。

学校 HTTPS 入口承载控制台、`/api/v1/` 及网关已有的原生协议路由。访问 `GET /teacher/providers`、`GET /student/api-keys` 或 `GET /login` 返回官方 Vue 应用的 HTML；应用使用同源 API 登录、选择身份和检查权限。登录挑战和刷新 Cookie 使用 Secure。读取网页本身不授予教师或学生权限。

通过 Compose 构建的控制台镜像从 0.10.3 起包含静态文件 `/.well-known/nebula-release.txt`，匿名 GET 返回构建时根目录 `VERSION` 的一行文本。该文件用于识别前端部署版本。维护用 HTTPS API 的证书和服务状态须通过该入口单独验证。

该 HTTPS 监听另有只读 `GET`、`HEAD /.well-known/nebula-maintenance`。返回 JSON 字段 `email_delivery`，值为 `log_only` 或 `smtp_configured`，不含邮箱、凭据或账号信息。匿名读取不会发送邮件。其他方法返回 405。

维护 TLS 上另有 `POST /.well-known/nebula-maintenance/certificate-notice`。请求使用 `application/json`，含 `email_digest` 和 `request_nonce` 两个 64 位小写十六进制字段。邮箱摘要为 UTF-8 字符串 `nebula-certificate-notice-v1:` 加规范化注册邮箱的 SHA-256。随机数由每次同意投递时单独生成。服务端根据 `LAB_MAINTENANCE_RELEASE`、`LAB_CERTIFICATE_NOTICE_REQUEST_SHA256` 与 `LAB_CERTIFICATE_NOTICE_EXPIRES_AT` 核对批准。配置值为 UTF-8 字符串 `nebula-notice-request-v1:<版本>:<邮箱摘要>:<随机数>` 的 SHA-256。收件人来自匹配的激活账号，邮件只含服务端版本、配置的入口与当前叶证书指纹。

格式正确统一返回无正文的 202，收件及投递状态仅能在邮箱确认。未启用或已过期返回 404，方法错误 405，错误媒体类型 415，跨来源浏览器请求 403。请求体上限为 512 字节，拒绝查询参数、Cookie、Authorization、额外字段及无效摘要。每次启动最多处理一个匹配请求，Redis 跨实例去重 24 小时。

供应商创建：

```json
{
  "name": "Provider A",
  "base_url": "https://api.provider.example/v1",
  "credential": "provider-secret"
}
```

`credential` 只作为写入字段；服务端加密后保存，所有读取响应只返回 `credential_configured: true/false`。

北辰接口限老师访问，凭据必须属于指定的北辰供应商。教师通过 `POST /api/v1/teacher/providers/{provider_id}/credentials` 新增凭据时，可提交 `channel` 登记独立的 `CC1`、`G3`、`GM1` 或 `Gemini` 渠道，或提交 `replaces_credential_id` 接替原渠道，两字段互斥。有官网 Key ID `12098`、Gemini 登记或 0065 实际退役记录的停用凭据，可通过 `PATCH .../credentials/{credential_id}` 一并提交新 `credential` 和 `status: "active"` 原地恢复。仅有退役时间窗线索时，教师核实后须加上 `"confirm_retired_channel": "Gemini"`，否则响应 `400 VALIDATION_ERROR` 并提示待确认。创建凭据及携带新 Key 的更新需要可信 HTTPS，响应设置 `Cache-Control: no-store`。有凭据的北辰供应商保留北辰接口地址。

手动同步接受空请求体或 `{}`。概览中的 `datasets`、`models`、`comparison` 分别提供同步状态、报价和当日对账。`models[].catalog_source` 返回该目录行的来源（`key`、`website` 或 `both`）。`both` 只有在当前 Key 目录、分组和探活证据有效时才作为 Key 线路候选。成本的 `_micros` 字段以百万分之一北辰余额单位表示。`trial_credits` 和 `charged_credits` 用十进制字符串分别返回试算与实际结算积分，`pending_review_calls` 给出待核账笔数。`trial_credits` 与结算调用同一派发报价器和同一份 Token 证据：固定价、纯档位条件价、5 分钟/1 小时缓存、reasoning effort 倍率和教师手动价缺项回退都按该次调用的派发快照评估。试算积分包含派发时保存的学校系数，学校渠道为 1.10，显示额度封顶前的金额。无法定价的调用只计入 `trial_unpriced_calls`，不会显示为零。未知值为 `null`，可确认的零单独返回。原有 `trial_credit_milli` 由同一试算总额精确舍入到千分之一积分，不经过二进制浮点。

`credentials[].health` 包含 `credential`、`catalog`、`pricing`、`probe` 四个维度，各返回 `state`（`available`、`unavailable` 或 `pending`）和说明 `message`。`available_dimensions` 统计可用项。报价维度按当前可计算报价数判断。探活维度按有至少一种协议通过的模型占可探活模型的比例判断。

目录正常有效期为 30 分钟。只有扫描结果被明确记录为临时中断（如 HTTP 408/425/429、5xx 或网络错误）时，同一凭据版本和分组内已观察到的型号才可继续用于资格判断，直到目录上次成功或该型号上次观察满 72 小时。目录任一页明确返回 HTTP 401/403、收到 `GROUP_NOT_ALLOWED` 或 Key 已停用时不会开启宽限。没有完整分页证据的部分清单只为实际看到的型号刷新观察时间；其他型号继续使用各自的历史证据，完整成功扫描确认缺席的型号立即退出当前覆盖。指定 `credential_id` 手动重扫时先更新官网 Key 清单，再同步该渠道的用量和计费目录。官网清单未成功刷新时返回同步未完整，已成功写入的其他数据可在概览查看。

`model_catalog[].bound_routes` 按绑定返回 `school_model`、`upstream_model`、`credential_id`、`credential_label`、`key_enabled`、`protocol`、`priority`、`group_id`、`group_status`、`group_checked_at`、`catalog_state`、`price_state`、`price_covered`、`probe_state` 与最近探活 `probe`。`published` 表示校内模型和绑定已启用。`binding_ready` 还要求当前 Key 和分组的目录可核实。`bound_key_count` 按启用的绑定 Key 去重，`covered_bound_key_count` 只计目录当前确实列出绑定上游名的 Key。`bound_catalog_pending=true` 表示至少一条绑定的目录或分组待复核。`ready_count` 按已发布且就绪的 Key 和协议去重。部分已发布线路失去目录证据也会返回 `binding_issue`。

`GET .../beichen/capabilities` 的 `capabilities[]` 与概览中的 `models[]`、`model_catalog[].bound_routes[]` 和 `model_catalog[].student_offer_routes[]` 可返回 `catalog_grace=true` 和 `catalog_last_success_at`，表示该线路正在沿用目录证据。时间为 RFC 3339。完整扫描或目录证据失效后省略对应字段。报价刷新失败只影响展示的待刷新状态，不再返回或使用报价宽限；探活宽限仍通过 `probe_grace` 独立表达。

`model_catalog[].school_model_id` 是校内模型在 `models.id` 中的 UUID，与用量报表的 `school_model_id` 相同。每个有已确认校内身份的目录行都返回该字段，客户端据此精确关联同名上游模型的校内用量。同一上游名有多个当前校内目标时分别成行，各行使用自己的 UUID 和关联线路。当前目标的状态是 `active` 或 `pending_configuration`。有当前目标时，同名的 `inactive` 校内模型退出该上游名的当前目录行。仅官网发现、尚无校内身份的目录行省略该字段。旧响应没有此字段时，客户端可按 `school_model` 匹配，无法唯一确认时显示待确认。

教师概览 `model_catalog[].student_offers` 与学生端共用 `scope=school_reference`、`model_id`、`status`、可选 `reason_code`、`recommended_protocol` 和 `quotes[]`。当至少一条线路同时具备发布、当前 Key／分组目录、派发资格、仍有效的探活通过证据及普通档报价时，状态为 `stable`。时间在未来的观测退出稳定判定。健康线路只有特定输入档位或推理条件有价时可返回 `limited` 报价，通用状态为 `temporarily_unavailable`，除非另有稳定协议。每个协议按健康普通档、宽限普通档、仅高档依次选取，同档资格按绑定优先级和绑定 ID 排序。只有教师概览另有 `student_offer_routes[]`，列出实际绑定、凭据修订、分组、派发资格、探活、各线报价及原因。具备当前目录、派发资格和完整普通档报价的宽限线路可单独支持申请。模型层继续返回 `status=stable`，对应 `quotes[].probe_grace=true`。教师逐线路诊断会返回 `probe_grace=true`、`dispatch_eligible=true` 与 `stable=false`。网关为新请求优先尝试同协议的健康线路，再尝试宽限线路。已绑定资源和会话沿用创建时的线路。

教师模型管理按 `school_model_id` 合并当前目录。默认「可使用」从 `GET /api/v1/teacher/models` 读取 `addable=true` 和同一学校充分确认的参考价。在旧列表缺少 `addable` 或列表读取失败时，页面可使用概览中同一 `route_ref` 与协议的稳定普通档报价。诊断概览读取失败时，已成功读取的默认列表仍可显示学校参考价。点击「暂不可使用」可查看缺价等原因。已作废及仅官网可见条目各有入口。师生以推荐协议的普通档显示输入、输出和 `cache_read` 单价。教师展开行使用所选线路核实的上游生效价，未核实显示待核对。渠道与分组细节在型号诊断内读取已取得的数据。

每条报价含 `protocol`、`route_ref`、`quote_version`、本次读取时刻 `quoted_at`、`effective_at`、可空 `valid_until`、`source=manual|follow`、`price_status=quoted|limited` 和 `bands[]`。单位 `credits_per_million_tokens` 用精确十进制字符串表示。费率为 `"0"` 时已确认零价，适用但缺项为 `null`，不适用项目列在 `not_applicable`。每档的 `min_input_tokens` 含端点，`max_input_tokens` 不含端点，空上限表示该档无额外上限。档位可带 `reasoning_effort`，Anthropic 缓存写按 5 分钟、1 小时和 12 小时拆分。旧手动价缺缓存项时，只有该线路有效的跟随报价才提供 `follow_fallback`。命中其中任一 `when_usage_includes` 项时，整笔使用 `follow_fallback.bands`。调用仍按实际派发时保存的快照结算。

`quotes[].valid_until` 对应跟随报价快照的 `expires_at`。计费临时刷新失败时，仍在有效期内的报价可用于新准入和派发。过期报价仅在诊断中显示待刷新。完整手动价优先于用量推算价，同时仍须符合线路的目录、分组及探活资格。已派发的请求按当次保存的计费证据结算。

北辰 HTTP 请求在上游连接就绪后核对线路和报价。已选线路在等待连接时变更，网关可尝试同协议的备用线路。Responses 和 Realtime 的上游 WebSocket 握手也使用相同检查。已连接的会话可在同一 Key 修订与分组下使用新一版报价。Key 或分组变化时，客户端需重新连接。Realtime 的会话设置及音频输入可触发自动生成，网关在转发这些帧前检查当前线路。

同一上游名的目录和官网证据会分发到所有同名校内行。`catalog_keys` 和 `credential_ids` 随后按该行的 `preferred_routes`、`bound_routes` 中出现的渠道过滤，只保留当前校内模型可用的 Key。相同 Key 同时属于两个校内模型时，两行都会显示；不同渠道各自绑定时分别显示。某行只有在自己没有当前目录证据时才进入 `published_unavailable`，不会因为同上游其他校内行的 Key 被误判。

对 `/beichen/rebind` 发送 `{"preview":true}` 生成预览。返回的 `evidence_versions` 按 Key 排序，包含 `credential_id`、`credential_revision`、`group_id`、`catalog_observed_at` 和 `evidence_since`。`preview_token` 同时绑定这些版本和 `changes`。发送 `{"preview":false,"preview_token":"…"}` 确认。确认时遇到同步锁冲突、目录过期、权限失效或证据及计划变化，返回 `409 INVALID_STATE_TRANSITION` 并回滚全部绑定变更。教师需重新预览。成功日志记录操作人、供应商与变更数量。

指定恢复线路时，在预览请求的 `preview_token` 传入 `restore/<school_model_id>/<credential_id>`。服务端仅检查这个校内模型和接替凭据。预览和确认均使用网关的认证失败和探活判断。目标线路出现 401 或 403 时，需要恢复上游认证并重新预览。目标线路的探活证据更新也会使旧令牌失效。确认时提交服务端返回的完整令牌。定时扫描更新候选及线路证据。北辰 `POST .../reset-catalog` 返回 `409 INVALID_STATE_TRANSITION`，教师可通过启用或重绑调整线路。

`/v1/models` 明确返回 `GROUP_NOT_ALLOWED` 后，当前凭据和分组在 `bound_routes` 和能力记录中返回 `group_status=not_allowed` 和 `catalog_state=group_blocked`。这把 Key 的线路退出推荐及报价覆盖。已发布模型没有就绪线路时，`binding_issue.code=group_not_allowed` 和 `action_hint` 会提示恢复权限后重扫。一次成功扫描会清除目录接口对当前分组的拒绝。模型探活的拒绝证据按该 Key、型号和协议分别保存，经对应线路复查后清除。

`GET .../beichen/capabilities` 按 Key 和原始上游型号返回 `bindings`、`supported_protocols`、`available_protocols`、`responses_ready`、`recommended_protocol`、`availability` 和报价字段。`responses_ready` 表示存在当前已发布的 Responses 绑定。只有通过当轮探活的协议出现在 `available_protocols`。教师 `/api/v1/teacher/models` 的北辰线路复用同一协议判定。概览的 `route_availability` 汇总已发布线路，缺少当前绑定或探活证据时显示待核实。探活和报价都核对当前凭据版本及已知换组时间。陈旧目录保留供核对，`price_covered` 为 `false`，等待符合当前证据的探活。

已发布型号的 `price_covered` 表示至少一条当前有效的 Key 线路证据有可计算报价，不要求该线路已有就绪绑定；没有就绪绑定但当前 Key 有手动价或可按 Token 计算的 `conditional` 时也可为 `true`。待配置型号按绑定或可用的 Key 目录判断。手动价及可按 Token 计算的 `conditional` 都计入。通过缺价字段可核查反推价和缺字段的档位。批量启用逐条验证启用后的线路。

`model_catalog[].published` 表示校内模型已发布，`active` 表示已发布且至少一条北辰线路就绪。已发布型号即使没有就绪绑定，也按当前 Key 条目判断报价覆盖。当前报价状态为 `missing` 或 `derived`，且没有手动价、可计算条件价或有价备用线路时，`route_availability.availability` 返回 `unavailable`，`blockers[].code` 为 `price_missing`，`price_blocker.code` 为 `missing_price`。存在手动价、可计算条件价或有价备用时不返回 `unavailable`。未发布缺价型号返回 `not_published`。能力记录也返回 `published`。可用于学生价的官网报价通过 `models[].quote_usable` 标识。采价续期失败时，仍有可用官网报价的 Key 在 `datasets[].refresh_error` 显示失败原因。

线路就绪且报价阻止启用时，`model_catalog[].price_blocker` 返回 `{code, message}`，其中 `message` 说明涉及的字段及适用的档位号。常见代码包括 `missing_price`、`billing_mode_non_token`、`price_conditions_invalid`、`tier_missing_input`、`tier_missing_output`、`tier_range_invalid` 和 `effort_multiplier_invalid`。概览的 `blockers` 使用 `price_missing` 或 `conditional_price` 汇总报价原因，并显示线路原因 `no_candidate`、`multi_candidate` 或 `auth_failed`。

使用官网报价时，概览的 `models[].price_conditions` 保留官网原值。可按 Token 解析的报价在 `price_conditions_exact` 中显示实际使用的报价字段，数值以字符串返回以保留小数精度。空或省略的计费模式默认按 Token 处理，明确以 Token 为主时会忽略附带的按次、图像和视频单价。

选中历史流水反推报价时，`models[].price_status` 为 `derived`、`price_source` 为 `derived_from_usage`，`price_observed_at` 为反推时间。`price_conditions` 和 `price_conditions_exact` 给出这份基础单价，缓存价缺证据时省略对应字段。`upstream_rates` 已应用当前 Key 的已核实倍率。能力目录的 `price_state` 同样标记 `derived`。反推价只作审计和页面参考，不自动扣费：结算遇到没有教师手动价的反推价时，调用保持 `pending_review`，原因记为 `derived_price_requires_review`。教师确认正式官网价或保存手动价后，后续调用才可结算。

带上下文倍率的官网报价保留 `intervals` 中的四项倍率和档位标签。`price_conditions_exact` 将倍率应用到基础单价，并使用下限包含、上限不包含的边界。未命中该类档位时使用基础价。`website_directory.price_unit` 为「元（北辰余额单位）」。官网报价按 1:1 读取，界面上的 `$` 不触发货币换算。

`website_directory` 返回完整官网目录状态、`last_success` 和 `last_error`。`fresh` 表示近期完整采集，`stale` 表示当前使用部分更新或保留的快照，`unverified` 表示等待取得官网目录。`model_catalog` 合并官网与启用 Key 的目录，并保留已发布但失去目录覆盖的模型。`source` 为 `website`、`key` 或 `both`。`catalog_state` 为 `key_listed`、`website_only`、`published_unavailable` 或 `catalog_missing`。`key_count` 等于 `current_key_count`，只统计当前 `/v1/models` 的 Key 目录证据；`current_key_count` 按 `catalog_keys[].state=listed` 且非陈旧的 Key 去重，`stale_key_count` 统计扫描失败或超过 30 分钟未刷新、沿用上次结果的 Key，两者为零时省略。`catalog_keys[].stale` 标记这些保留条目；这些条目保留供核对，退出 `current_key_count` 和 `key_count`。每条线路的探活状态取该线路当前有效的证据。目录表 `provider_model_catalog.catalog_source` 的写入值为 `key` 或 `website`，迁移 `0061_provider_catalog_source.sql` 新增非空列并默认 `key`，同时把旧 `raw_entry->>'source'='beichen_website_group'` 的行回填为 `website`。读取端同时接受 `both`，并按 Key 证据处理；`website` 仍须已有活动绑定才能进入启用预览。

目录计数反映抓取新鲜度。判断某条陈旧线路是否仍可用时，核对 `bound_routes[]` 或 `student_offer_routes[]` 的 `catalog_grace` 与线路资格。

`catalog_state=published_unavailable` 表示该模型曾发布（校内模型已启用、存在绑定或保留的绑定异常），但当前启用的渠道 Key 都没有在 `/v1/models` 列出它。该型号的稳定分组取逐线路证据，缺少稳定线路时列入「暂不可使用」。`binding_issue.code` 通常为 `catalog_missing` 或 `catalog_stale`，后者表示只剩陈旧的 Key 目录记录。`website_only` 型号汇总在 `website_only_models`。

`model_catalog[].retired=true` 表示校内历史目录和绑定关联的渠道已停用，且没有其他启用线路、启用别名或待核对的接替 Key。`historical_channels` 为去重后的原渠道。仍启用的旧绑定可在当前型号详情核对。概览保留作废型号，独立的 `GET .../beichen/capabilities` 不将同一作废集合列入 `capabilities` 和 `gaps`。批量启用、当前模型计数及筛选均排除作废型号。教师从「模型管理 → 已作废」读取历史用量。

`website_directory.last_run` 是最近一次后台抓取的摘要，尚无运行记录时为 `null`。摘要包含 `started_at`、`duration_ms`、`platform_count`、`group_count`、`model_count`、`expected_model_count` 和 `failures`。同一平台出现在不同渠道下时分别计数。模型按去掉首尾空白的官网原名去重，保留大小写及版本差异。分组按照分组 ID 去重，没有 ID 时用渠道内的平台和分组名识别。`expected_model_count` 含原响应中所有 `models` 和 `supported_models` 数组中能辨认的型号。当平台资料损坏时，本轮成功归入平台的模型数可能低于它。失败项提供 `path`、`reason` 以及可读取的 `channel_id`、`channel` 和 `platform`。

`website_directory.last_run.key_model_comparisons` 按学校渠道返回 `/v1/models` 与当前官网分组的对照。`matched` 提供 `key_model`、`channel_model`、匹配方式和 `price_complete`。名称相同优先，其次核对可以双向唯一匹配的写法变体。`only_key` 和 `only_channel` 保留各自的官网或请求原名。`state=unavailable` 表示 Key 目录读取失败，`unverified` 表示分组或渠道证据不足。两种状态都不把未知结果当作已确认差异。整批身份读取失败时摘要提供 `key_model_error`。

官网分组的 `account_rate_multiplier` 按来源优先级处理。`GET /api/v1/groups/rates` 直接返回该分组时，使用该表的账户倍率，优先级最高。该端点只返回分组 ID 和倍率，不提供来源或 Key 编号，因此直接命中时 JSON 省略 `account_rate_source` 和 `account_rate_key_id`。倍率表整表失败、缺少该组、只有其他组单条损坏或账单没有有效倍率时，才允许对该无冲突分组回退。Key 账单回退只适用于标准余额计费且高峰关闭的分组，并要求同一把活跃 Key、同一分组、账单分组号和 Key 编号明确、账单分组默认倍率与官网一致、采样仍有效，并与最近 30 分钟抓取的北京时间当天同 Key 同组完整用量精确匹配。完整用量需有请求，实付除以原价的比值必须等于账单生效倍率。共用官网目录只在该组只有一把活跃 Key 时发布 `key_billing`，并返回该 Key 的数字 `account_rate_key_id`。

Key 证据不足时，只有标准余额计费、分组默认倍率有效且高峰开关明确关闭的分组才发布 `group_rate`。`account_rate_multiplier` 取分组默认倍率，`effective_multiplier` 仍为同一倍率，`account_rate_key_id` 省略。高峰开启或状态未知时不得回退，新跟随价保持待核。同一个官网分组存在多把 Key 时，任意一把 Key 的账单有效倍率与分组默认不同且未通过同 Key、同分组的用量核验、账单分组号冲突、高峰状态冲突或明确 `GROUP_NOT_ALLOWED`，冲突优先于其他 Key 的 Key 账单或分组默认值，整个分组不发布新的回退倍率。该组已有同 Key、同组仍有效的旧报价时可以继续使用，否则新报价待核。官网目录没有列出该组时，通过该 Key 的账单与型号清单核实。目录抓取整表失败且没有冲突时，无冲突分组可以按上述条件回退，`website_directory.last_run.account_rate_error` 记录「官网账户倍率表读取失败」；存在冲突时记录「北辰账户倍率证据冲突」及具体原因。部分已检查渠道既没有 Key 账单证据、也不满足 `group_rate` 条件时，记录「部分北辰渠道的账户倍率未核实」。

个人生效倍率与分组默认不同且独立核验通过时，使用 `key_billing`。缺少近期用量、比值不符或账单缺少独立身份字段时记录冲突，禁止以分组默认值覆盖。每把 Key 发布回退报价前会检查同组已有的账单冲突及近期目录中对应分组的冲突。

`website_locations` 带官网原名、渠道、平台、分组、采集时间、缓存状态、`price_scope` 和报价存在标记。`price_scope=platform` 表示报价发布在平台条目，`price_scope=group` 表示发布在分组条目。缺少该字段的旧数据按分组条目显示。`price_complete` 表示该官网报价具备所声明计价方式的必要单价，`has_price` 表示至少找到一个数值单价。`catalog_keys` 带实际覆盖的 Key 及上游型号，或者给出需要核查的 Key。`state` 可为 `listed`、`missing`、`pending`、`failed` 或 `ambiguous`。已覆盖条目用 `match` 说明原名、名称归一或教师别名，并保留独立的 Key 型号 ID 供教师操作。弱匹配可以识别唯一的日期版本，保留型号数字和具有实际含义的变体。当前 Key 的报价待确认时，官网价栏显示已读到的完整报价及其所属分组。

当前分组缺少该型号的官网基础价时，采价先查同一平台的活跃分组和平台级条目，同平台无匹配价时再查其他平台。范围限本轮官网目录，已停用和缓存保留的报价不参与。忽略大小写的精确型号名优先，归一化拼写只在双向唯一匹配时采用。匹配到的有效 Token 价必须一致。比较使用实际计费字段，保留 Token 单价缺失与显式零价的差别。报价冲突记录在 `datasets` 的 `prices` 条目，当前分组有损坏价时保持缺价。共享基础价继续乘当前 Key 已核实的生效倍率，学生实价再乘学校系数。

`catalog_differences` 按启用 Key 返回已知分组、核对时间、`website_only` 和 `key_only`。官网分组与当前 Key 目录均可对比时标为 `compared`。比较使用保留的官网数据时标为 `stale`。缺少一方证据时标为 `unverified`。`website_only_models` 汇总当前 Key 均未匹配的官网型号及候选渠道，`website_only_status` 表示该汇总的核对状态。

相同分组号来自不同渠道、平台分组信息不一致、Key 没有完整分页证据，或缺失型号仍在确认时，目录差异显示待核对。全局结果只有在全部启用 Key 都可对比时才为 `compared`。命令行 `beichen-crawl --compare-models` 在核对不完整时输出 `key_model_error`、`complete=false`，并以非零退出码结束。

`website_directory.groups` 按平台和分组返回 `observed_at` 与 `retained`。`retained=true` 表示整组或组内部分型号沿用以前的快照。`incomplete` 表示该片段本轮未完整解析。`website_directory.last_run.failures` 记录待核验的平台及其连续确认轮数，也会单独记录报价错误。覆盖待核验时 `expected_model_count` 纳入前一次保存的覆盖规模，已确认下线的平台退出快照。抓取所用的数据库网页登录或版本交付会话在保存前更换时，`failures` 出现 `path=session`，已保存的目录标记为 `stale`，展示上次成功时间。`kind=catalog` 的 `last_error` 会说明目录缩水的确认进度或模型分页失败的页码。对 Key 日用量，`kind=key_usage` 的 `last_error` 及 Key 用量错误可列出失败账日、页码和沿用快照的采集时间。

探活 POST 返回任务对象，GET 返回 `{run, results}`。概览中的 `probe_run` 使用相同任务对象。任务对象含 `state`（`idle`、`queued`、`running`、`completed` 或 `failed`）、`started_at`、`finished_at`、`error_code` 和可空 `local_failures`。`local_failures[]` 以 `credential_id`、`model`、`protocol`、`error_code`、`detected_at` 单独列出无法在本地派发的线路，例如 Key 无法解密；这些本地诊断不占派发预算，也不更新最近上游探活时间。同一供应商在排队或执行时收到重复 POST 会合并。没有启用且已同步目录的 Key 时 POST 返回 400，供应商不存在或并非北辰时返回 404。未登录返回 401，角色不符返回 403。两个接口均返回 `Cache-Control: private, no-store`。

`budget_exhausted` 表示仍有探活待派发且当日预算用尽，`next_attempt` 为北京时间零点。`sweep_limit_reached` 表示达到当批 32 次且还有可派发线路，返回 `state=queued` 和 `next_attempt`，后台通常约 5 秒后续跑。`retry_after` 表示剩余 Key、型号和协议组合须遵守上游截止时间，适用于带有效未来截止时间的 HTTP 402、408、429 或 5xx。日预算和上游等待返回 `state=failed` 与下次尝试时间。手动提交可提前排队，新一轮跳过开始前 HTTP 402 和历史 401/403 的截止时间。日预算、其他状态的截止时间和本轮新收到的 402 等待仍生效。

写入故障导致本轮待续跑时，`error_code` 为 `incomplete`，`next_attempt` 通常约 5 秒后。已成功保存的线路可在 `results` 中查看。原 Key 和分组证据仍匹配的终态按原始派发时间 `checked_at` 补写。补写沿用原尝试的预算记录，分组证据变化的线路重新探活。

`results` 按 `checked_at` 倒序，每个当前组合只保留最新结果。每项包括 `provider_id`、`credential_id`、`model`、`protocol`、`status_code`、`error_code`、`duration_ms`、`checked_at` 和 `detail`。尚未收到 HTTP 状态时 `status_code=0`，通过时 `error_code=null`。HTTP 402 的探活错误为 `payment_required`。`detail` 提供探活载荷限制、适用的失败分类和 `retry_at`。等待期间维持真实观测的 `checked_at`。历史结果可能仍包含 `deferred: true`，本地凭据读取失败用 `local: true` 标记。`last_passed_at` 可在失败结果中返回，取当前 Key 与分组下最近的通过，并可从尝试历史的成功终态回退。网关明确拒绝后的失败复测保留拒绝标记，只有真实通过可以清除。上游对账标识只写尝试表。

维护用的 `beichen/access/{credential_id}` 可读该凭据的同步状态、分组与北辰 Key 数字 ID。学校自动部署通过官网普通账号建立这些关联。旧版专用读取凭据的接口保留兼容。

北辰网页登录接口使用教师身份和标准响应封装。提交凭证使用可信 HTTPS 入口，JSON 请求体为 `{"mode":"password","email":"…","password":"…"}` 或 `{"mode":"token","token":"…"}`。账号状态返回 `configured`、`mode`、`email`、`status`、`expires_at`、`last_verified_at`、`last_error`、`failure_count` 和 `crawl`。密码及访问、续期凭证只用于上游请求。状态为 `active`、`expired`、`error` 或 `none`。没有可用数据的时间和错误字段为 `null`。

登录和验证如已写入业务失败状态，仍返回该账号状态对象，中文原因在 `last_error` 中。Token 模式提交后可用「验证」检查当前访问权限。`crawl` 包含 `last_run_at`、`platforms`、`models`、`failures`。后面三项为计数，尚未抓取时均为 `null`。有失败项时，`failure_details` 包含渠道、平台、字段位置和失败原因。手动抓取返回本轮摘要。参数错误返回 `400`，供应商不存在返回 `404`，已有抓取正在运行时返回 `409`，上游或数据库不可用时返回带中文原因的错误。

本机窗口的 HTTP 服务仅监听 `127.0.0.1` 的随机端口。浏览器通过同源 WebSocket 完成登录、刷新、测试抓取和关闭，连接和后续操作各使用一次性随机校验值。已部署的旧版脚本可继续向 `POST /api/v1/beichen/local-session/{provider_id}` 提交学校本机授权以读取短期北辰访问 Token。只有有效授权、启用的供应商和仍在职的授权教师才能使用该接口。再次生成授权或替换、清除网页登录配置会撤销旧授权。

教师点击「刷新探测」依次调用供应商级 `/beichen/sync`、概览回读和 `/beichen/probes`。部分同步失败时仍可提交其余线路，同步期间若有任务启动，由后端合并或排队手动请求。供应商级手动同步会先更新官网 Key 清单，再为各活跃 Key 执行用量和账单任务。账单任务同时重新读取 `/v1/models`。后台和手动同步均独立刷新完整官网目录，从登录后的 Key 清单核实分组，再读取该分组的模型、报价和倍率规则。教师模型页的「用指定 Key 重扫」向同步接口提交 `credential_id`，同步该 Key 的账单、目录、报价和近期用量。`/beichen/catalog/rescan` 为单独读取 `/v1/models` 的维护接口，只刷新该 Key 的模型清单。学校预配渠道优先使用学校网页会话，网站提前拒绝会话时自动续期后重试一次。手动同步遇到官网目录或采价失败会返回同步未完成。成功保存的结果可在概览查询，价表错误记录在 `datasets`。常规账单成功后约 10 分钟续采，仍按快照截止时间和上游 `Retry-After` 调度。官网型号价格优先精确匹配 Key 清单，点号和连字符只在双向唯一匹配时将条款记到实际 Key 型号。教师换 Key 进度中的 `sync.usage` 对应单 Key 网页用量同步。

官网目录和 Key 清单都已核对，且只有倍率表返回 401 或 403 时，仍按分组和 Key 账单证据核验回退倍率。无法形成回退时，`billing.last_error` 同时保留倍率表的 HTTP 状态码与回退失败原因。Key 账单明确拒绝或证据冲突时，当前报价失效。单模型报价或协议格式错误列入 `website_directory.last_run.failures`。同组归属核实后可继续更新其他有效报价。

`datasets` 的 `billing` 条目包含 `billing_state` 和 `effective_multiplier`。有对应记录时还包含保留小数精度的 `effective_multiplier_text`、`group_id`、`group_rate`、`peak_enabled`、`peak_rate` 和倍率版本的 `observed_at`。`effective_multiplier` 是采集时已应用账户倍率和高峰规则的有效倍率，`group_rate` 是分组默认倍率。`account_rate_multiplier` 和 `account_rate_source` 只在 `billing_state=current` 且来源为 `key_billing` 或 `group_rate` 时返回。官网账户倍率表直接命中时，`effective_multiplier` 以表值为基础并按高峰规则计算，该 `Dataset` 不单独返回表值或其来源。直接命中值出现在 `website_locations[].groups`，来源和 Key 编号省略。`Dataset` 本身没有 `account_rate_key_id`，该字段只在目录或 `key_capabilities[].website_group` 的 `key_billing` 来源出现。`account_rate_multiplier` 为 `key_billing` 时取 Key 账单生效倍率，为 `group_rate` 时等于标准分组默认倍率。返回账户倍率的版本中，高峰关闭时 `effective_multiplier` 与账户倍率相同，高峰开启时 `effective_multiplier` 可能等于账户倍率乘以高峰倍率。`current` 表示最近一次读取已确认，`stale` 保留上次倍率和 `last_success`，`unverified` 表示还没有可用依据。官网已列分组没有表值直接命中，也没有形成上述回退来源时，`group_rate` 只供展示，新跟随价保持待核。官网目录没有列出该组时，通过该 Key 的账单与型号清单核实。连续失败记录在 `failure_count`，最多记到六次，达到三次时 `alert` 为真。

`billing` 的 `account_rate_multiplier` 和 `account_rate_source` 只在 current 的 `key_billing` 或 `group_rate` 出现。目录 `website_locations[].groups` 在官网表直接命中时返回表值，省略来源和 Key 编号。`key_capabilities[].website_group` 的分组 ID、名称和默认倍率来自分组观察或当前清单；首次成功计费前，官网直读账户倍率可来自该 Key 自己的官网核对快照，要求 30 分钟新鲜度且分组配对；之后 `group_rate` 账户倍率从匹配的当前倍率版本直接填充，不依赖 `billing_account_rate` 轮次匹配；官网表直接值和 `key_billing` 账户倍率才需要该子对象的 `credential_revision` 和 `last_success` 与当前计费轮次一致。直接命中官网表的值不产生 Key 编号；有效 `key_billing` 证据才带来源和可验证的该 Key 数字编号；`group_rate` 带来源但不带个人 Key 编号。账户倍率证据的轮次或修订不匹配时只隐藏账户倍率，不单独撤销报价；确认 Key 编号变化、同 Key 换组或明确无组时，失效旧倍率和报价并撤销在途采价。清单省略分组时，同一 Key 沿用既有确认绑定，已核实的新 Key 编号仍会使旧报价失效。旧快照失效时以当前 billing 成功轮次写入的官网直接表值优先；计费陈旧或本轮报错时清除旧账户倍率、来源和 Key 编号。`key_billing` 表示同一把 Key 的账单与最近 30 分钟完整用量通过核验，只有该组仅有一把活跃 Key 的共用目录才发布。`group_rate` 表示 Key 证据不足后采用的标准分组默认倍率，只有高峰开关明确关闭时才发布。同一分组任意 Key 存在倍率、分组号或高峰冲突时，冲突优先阻断该组的 `key_billing` 和 `group_rate`。`billing.last_error` 中的「北辰官网账户倍率未核实」类错误只在官网已列分组无法形成可结算来源时写入；整表失败、缺组、单条损坏或账单缺少有效倍率都进入回退判断，但存在冲突时必须保留「北辰账户倍率证据冲突」及具体原因。官网倍率表返回 402 或 429，或返回带 `Retry-After` 的其他暂时错误时，本轮不生成回退倍率，也不推进 `last_success`：`last_error` 记录 `rate_limited` 或 `budget_exhausted`，`next_attempt` 取上游截止时间，旧倍率和时间继续可查。Key 账单 404、缺少 `group_id` 等回退校验原因只在 `group_rate` 也无法形成时才可能出现在这里。Key 账单或型号清单明确返回 `GROUP_NOT_ALLOWED` 时，已确认的分组标为 `not_allowed`，当前报价失效。如果 `group_rate` 成功，不因 Key 证据不足写这个错误。目录抓取整表失败且无冲突时，`website_directory.last_run.account_rate_error` 记录「官网账户倍率表读取失败」；有冲突时记录冲突原因。标准 Key 账单格式允许省略分组号，Key 回退核验仍要求响应明确提供对应的 `group_id`。缺失或为 0 时记录「Key 账单缺少分组号（group_id 未提供或为 0）」。

`catalog_keys[].group_diagnosis` 的 `model_outside_key_group` 表示型号在其他官网分组且当前 Key 的目录未列出，`price_outside_key_group` 表示型号有其他分组报价、当前 Key 分组缺价，`group_rate_mismatch` 表示同一分组的官网与 Key 计费规则不一致。`website_locations[].groups` 返回官网分组倍率和可用的高峰规则。`website_locations[].price_conditions_exact` 以十进制字符串保存可显示的单价数字，供报价对比使用。Key 分组沿用陈旧记录时，`group_stale` 为真。

概览的 `datasets[]` 中，`kind=billing` 可返回从 Key 清单核实的 `group_id`、`group_name`、`group_rate` 和 `group_status`。`pending` 表示归属待同步，`assigned` 表示清单确认绑定分组，`not_found` 表示已匹配的 Key 明确未绑定分组，`not_allowed` 表示计费或模型清单接口明确返回 `GROUP_NOT_ALLOWED`。`not_allowed` 保留清单确认的分组。分组状态与 `billing_state` 分别记录归属和生效倍率的核实结果。Key 计费和模型清单已核实的同步可以成功提交，缺少价表另由 `kind=prices` 的 `official_price_missing` 表示。已具备反推单价的模型用 `price_status=derived`、`price_source=derived_from_usage` 和 `price_observed_at` 标明来源与时间。

官网 Key 清单显式返回 `group_id: 0` 或 `group_id: null`，且没有可用的嵌套分组 ID 时，可以判定无组并返回 `not_found`。网络失败、清单不可用或分组字段缺失不能据此判定无组。系统可保留上次确认绑定，同时本轮归属显示 `pending`。

本轮已核对该模型而没有可用报价时，概览的 `models[].price_status` 可返回 `not_listed`。官网目录未列出当前分组时，经 Key 账单和实际型号清单核实后，同样可用本轮官网的一致基础价。只有历史流水的型号标 `derived`，仅作审计。分组待核、价表缺失或过期、已列出的同名条目缺少有效价格，通常返回 `pending_confirmation`。

概览的 `archived_usage` 以北京时间按日、模型和凭据汇总持续采集的原始流水。`rows`、`unmatched_rows`、`unpriced_rows` 分别表示已采集笔数、未能归属学校扣款的笔数和无法确认余额实扣的笔数。`observed_cost` 汇总已知原始实扣，`matched_cost`、`matched_base_credits`、`matched_charged_credits` 与 `margin_credits` 只比较同一批可匹配且金额齐全的调用。官网更正金额后会更新差额，保留原学生扣分。

`website_sync` 汇总当前学校预配的有效渠道。按 `channels` 查看渠道总数。`priced_channels` 只计入当前有效、未过期的网页报价渠道。`price_last_seen` 表示最近观察到网页模型价格的时间。`receipt_checked_channels` 计数曾成功读取逐笔流水分页的渠道，`receipt_last_checked` 为最近成功读取一页的时间，`receipt_caught_up_channels` 计数已读到末页的渠道。时间可为空。这组状态反映当前同步进度，查询不同账日时含义相同。

该概览响应使用 `Cache-Control: private, no-store`。通过学校维护 HTTPS 登录的指定教师可收到 `maintenance_workspace` 对象。对象为空表示等待校方提供远程应用地址，配置完成时包含 `launch_url`。其他账号的概览省略此字段。该字段只提供导航，网页授权状态和采集进度分别由 `web_login_required` 与 `website_sync` 表示。

逐笔对账的 `day` 默认为北京时间当天。第一页省略 `cursor`，后续传入上页的 `data.next_cursor`，保持同一供应商和日期。每页最多 50 行，以流水发生时间倒序排列。最后一页的游标为 `null`。游标错用到其他账日或供应商、游标内容错误及日期格式错误均返回 400。每行含 `occurred_at`、`model`、`upstream_user_id`、`row_id`、`website_key_id`、`matched`、`student_name`、`base_credits`、`school_multiplier`、`charged_credits`、`actual_cost` 和 `difference_credits`。两个归档行键为十进制字符串。

精确身份已定位时可以读取原校内账务，`matched` 表示已核实正式学生回执关联。`category` 使用下述未关联分类，另外有 `verified` 和 `school_probe`。`school_status` 为 `charged`、`pending`、`closed_without_evidence`、`school_probe` 或 `unknown`。当笔缺项和本地结算原因通过 `reason_codes` 与 `settlement_reason` 返回。已核实探活流水带 `probe_id`。当前实扣与初次确认值不同会标 `probe_cost_corrected`。金额和积分用十进制字符串表示，缺少依据返回 `null`，确认零值返回 `"0"`。两侧扣款金额都已确认且 `matched=true` 时，差额等于学校已扣积分减去北辰余额实扣乘 100。此查询只读账本。诊断不可用时仍从唯一匹配的校内调用保留已扣积分和基础积分，同时保留各侧北辰实扣；`matched=false`，类别、匹配状态和差额留待恢复后核对。

按凭据的旧价格请求包含 `credential_id`、`model`、`mode`。设置 `manual` 时同时提供 `rates`，其中 `input`、`output` 必填，`cache_read`、`cache_write` 可空，四项均以百万分之一校内积分/百万 Token 表示。恢复 `follow` 时省略 `rates`。教师页按模型统一定价使用下面的新接口，其请求直接使用积分十进制字符串，不能混用单位。新调用的教师基础价参与正式扣费，再应用请求发出时保存的学校系数；已入账调用保持原金额。

#### 北辰官网 Key 清单

清单和刷新接口要求教师登录。GET 只读取学校数据库。POST 使用已配置的网页会话读取北辰 `GET /api/v1/keys?page=1&page_size=100` 并检查分页完整性。总数变化、分页结构异常或上游服务错误时最多从第一页重读一次。密钥页仅给出分组 ID 或分组明细不全时，由 `GET /api/v1/channels/available` 按同一个 ID 补全。

`data.status` 为 `unsynced`、`current`、`stale`、`session_expired` 或 `unavailable`。成功时 `last_seen` 更新为读取时间。北辰返回 401 或会话已知过期时返回 `session_expired`，保留最近成功的清单及时间。已保存的清单超过 30 分钟未更新时显示 `stale`。并发刷新返回 `invalid_transition`。

清单读取失败时可返回 `last_error` 及 `failed_page`。`last_seen` 仍表示最近一次完整成功的观察。完整清单存在渠道归属疑问时，`match_issues` 按原因统计渠道数。`insufficient_key_evidence` 表示遮罩证据不足或无匹配项，`tied_website_candidates` 表示多个同强度候选，`multiple_school_credentials` 表示多个校内渠道指向同一官网 Key。

多页 Key 清单的两次完整读取结果不一致时，同步状态为 `unavailable`，`last_error` 提示待核验，`failed_page` 指向复读时首先发现差异的位置。返回上次已保存的 `keys` 和 `last_seen`。

读取 Key 清单所用的网页会话在保存前更换时，同步状态为 `unavailable`，`last_error` 提示会话已更换，并返回上次已保存的 `keys` 和 `last_seen`。数据库保存的会话和版本交付的会话均采用此规则。

`data.keys` 的每一项包含北辰 `id`、`name`、脱敏后的 `key_prefix`、`group_id`、`group_name`、分组倍率 `rate`、`status`、`enabled`、`created_at`、`last_seen`、匹配的学校 `credential_id` 和 `match_status`。`peak` 包含 `enabled`、`rate`、`start` 和 `end`，取官网 Key 页的 `group.peak_rate_enabled`、`group.peak_rate_multiplier`、`group.peak_start` 和 `group.peak_end`。倍率用十进制字符串传输，未知字段为 `null`。匹配状态为 `matched`、`unmatched` 或 `ambiguous`。教师模型页按清单时效以及校内启用 Key 的匹配状态提示刷新，另列官网仍启用且未匹配校内 Key 的条目。

`observed_at` 是当前分组、倍率和高峰规则版本首次读到的时间。`changed_at` 是当前版本与上一版本发生变化时的抓取时间，首次建立基线或尚未采集版本时为 `null`。`last_seen` 随每次成功读取推进，便于判断数据是否新鲜。两次抓取之间发生的变化以实际读到的时间登记。

`beichen-crawl --keys` 的 `keys[].models` 来自 `channels/available` 的同一分组，`actual_models` 和 `actual_model_count` 来自使用当前 Key 发出的 `GET /v1/models`。`matched` 同时保留 Key 型号原名和渠道型号原名，名称完全一致或写法可以双向唯一匹配时成立。`only_key` 和 `only_group` 分别列出只在实际清单或只在官网分组出现的型号。一侧资料无法核实时，差异字段为 `null`。

`model_check=checked` 表示读取到非空清单，`empty` 表示上游明确返回空清单。`unverified` 表示官网未提供可请求的完整 Key，`unavailable` 表示模型读取失败，两者的实际型号数和清单均为 `null`。此时命令保留其余 Key 的结果并返回非零退出码。用于查看型号的完整 Key 只在本次请求期间留在内存。

##### 接口稳定性清单

| 接口 | 稳定性 | 用途 |
| --- | --- | --- |
| 北辰 `GET /api/v1/keys` | `experimental` | 上游网页接口，分页和分组字段按当前实测兼容 |
| 北辰 `GET https://api.beichenapi.com/v1/models` | `experimental` | 用该把 Key 授权读取型号清单，显式空列表与授权失败分别处理。可读的非空清单解除旧目录拒绝，缺少分页结束标记或夹有无效型号时只采纳有效行。空协议数组仅在探活时推断候选，实际通过才补录协议 |
| `GET /api/v1/teacher/providers/{provider_id}/beichen/keys` | `stable` | 教师读取当前清单、倍率、高峰规则及最后变化时间 |
| `POST /api/v1/teacher/providers/{provider_id}/beichen/keys/refresh` | `stable` | 手动触发与定时抓取共用的同步流程 |

### 7.1 北辰批量启用与按模型定价

概览的 `bound_routes[].dispatch_ready` 表示该已发布线路具备派发资格，包含报价、目录与探活判断。已验证通过的线路在连续三个完整北京时间自然日都观察到失败且没有通过之前，仍可凭任一当前证据边界内的真实通过维持可用。排队、冷却、日预算和缺测不会生成失败日。`bound_routes[].probe` 与探活 GET 保留最近观测，稳定报价诊断的 `probe_state` 描述派发所凭的验证状态，`probe_checked_at` 为最近观测时间。宽限线路返回 `probe_state=passed`、`probe_grace=true`，同时保留最新失败的 `probe.checked_at`、状态和原因；教师页显示“可用 · 最近一次失败，宽限中”并列出失败时间与原因。停用、目录级认证或分组权限限制及报价要求仍独立生效。网关在向上游写出第一字节前再次核对已选 Key 修订、分组、目录证据、快照时间和倍率版本；发现变化时重新选路或拒绝，未确认可结算报价不会放行，实际发送后的结算固定在当次确认快照。探活 HTTP 401/403、明确分组拒绝及学生真实调用触发的明确网关拒绝立即阻断对应线路，临时失败复测不会解除。

新版批量启用可附加 `upstream_models`（校内 UUID 对应预览所选上游名称的映射）。每项在自己的事务中按确认行重新校验，缺价、目录失效或写入失败单独返回。已有发布也要通过报价校验后才返回 `already_active`。重建预览的 `skipped` 记录缺价或候选不唯一的线路，被跳过的线路保留原绑定。

全部 Key 定价可附加 `confirmed_credential_ids`，限定此次确认的 Key 清单。响应 `applied_credential_ids` 只列成功项，`failures` 列各失败 Key 的编号、错误码和原因。`inheritance_error` 报告未来 Key 规则的保存错误。该规则供保存后新建、且随后发现该型号的 Key 自动采用。旧客户端省略确认清单时使用原接口语义。

这两个接口仅允许教师访问，使用控制面响应 envelope。不存在或非北辰的 `provider_id` 返回 `404 RESOURCE_NOT_FOUND`；未登录为 401，非教师为 403。JSON 未知字段、模型名无效、数组长度或价格格式错误返回 `400 VALIDATION_ERROR`，数据库不可用返回 503。

`POST .../beichen/models/enable-batch` 接收 `models` 数组，每批 1 至 200 个模型。每项可传校内模型 UUID（`school_model_id`）或最长 256 字符的上游名称。教师页优先提交 UUID，旧客户端可提交唯一的上游名称。响应的 `model` 使用请求项，成功的 `model_id` 是校内 UUID。

单个和批量启用都支持新 Key 首次接入。校内别名命中现有模型时优先使用别名目标；别名指向的名称已不在 `models` 中时，回退到同一上游名对应的模型。候选没有关联 UUID，或关联的是停用、已不存在的校内模型时，也可使用同一上游名下唯一已确认的当前校内目标。首次自动建立绑定只使用同一把 Key 和同一上游型号，可覆盖多个协议，并须通过当前目录权限、探活和报价检查。别名目标与上游名目标是两个不同的活跃或待配置模型时，概览的每个目标行都关闭启用并返回 `multi_school`。这种映射冲突不能通过提交任一校内 UUID 绕过，需先修正别名或模型映射。

已有线路的 Key 仍为 `active`，且当前 Key 版本被目录认证或探活确认 401/403 时，启用以 `auth_failed` 阻断并提示教师显式重绑。停用或退役 Key 可按唯一候选修复，多个候选会阻断修复。

首次启用选中有旧 `inactive` 绑定的协议时原地恢复该绑定。已发布且仍有当前网站目录证据的旧线路，只在没有任何可接替的当前 Key 目录时支持幂等启用，批量返回 `already_active`。存在可接替的当前 Key 时，名称或陈旧别名查询返回 `no_candidate` / `route_not_ready`，且不占批量去重位；同一校内 UUID 随后可按 Key 候选修复绑定，并保留原绑定 UUID 和优先级。同批按校内模型 UUID 去重，事务成功提交或确认 `already_active` 后占用去重位置。

首次发布及新建、修复绑定时，排除当前 Key 和分组证据下最近探活明确被 401、403 或对应认证、分组错误拒绝的候选。已发布绑定的派发继续读取该线路的探活宽限和网关拒绝证据。

单个启用被阻断时，HTTP `400 VALIDATION_ERROR` 的 `error.details.code` 返回具体原因。批量启用在 `skipped[].code` 返回相同的阻断码，教师概览的 `model_catalog[].blockers[].code` 使用同一组阻断码和提示。`no_candidate` 表示没有符合当前目标的线路，`multi_school` 表示按上游名称无法唯一选中当前校内目标，`multi_candidate` 表示候选线路不唯一，`auth_failed` 表示原绑定认证失败，`price_missing` 表示缺少可用报价或校内倍率，`probe_failed` 表示已配置协议都因当前探活证据无法派发。上游名称有多个活跃或待配置目标时，拆分的各阻断行返回 `multi_school`，提示“该上游名称对应多个活跃校内模型，请指定校内模型 ID”。

`no_candidate` 的只读诊断同时出现在单个响应的 `error.details` 和批量项的 `skipped[].details`。`rows` 是读取到的候选目录行数，`available` 是通过 Key、供应商和目录新鲜度基础检查的行数，`catalog_current` 是通过完整目录、分组和密钥可读检查的行数，`alias_missing` 是别名存在但目标模型不存在的行数，`target_missing` 是别名与上游名都找不到目标的行数，`key_listed` 是通过当前 Key 目录检查的行数，`group_allowed` 是通过分组权限检查的行数。`candidate_rows` 是生成的目标候选数，`matching_school` 是直接命中当前唯一目标的候选数，`fallback_school` 是通过唯一目标回退命中的候选数，`schools` 是当前可选校内目标数。计划状态包含布尔值 `north_ready`、`ambiguous`、`catalog_blocked`、`foreign_active`、`multiplier_set`，以及整数 `writes`、`routes`。这些诊断不返回凭据、Key 或上游响应正文。

`probe_failed` 使用同一组计数，并额外返回 `probe_failures` 和 `probe_codes`。每项探活证据包含协议、`status_code`、`error_code`、`failure_code`、检查时间和稳定代码，例如 HTTP 404 为 `model_probe_404`。单个、批量和教师概览共用这一诊断；其他仍然健康的型号继续独立处理。

```json
{
  "enabled": [{"model": "model-a", "model_id": "uuid"}],
  "skipped": [{"model": "model-b", "reason": "no_price", "code": "price_missing", "message": "第 2 档缺少输出 Token 单价（output_price）"}]
}
```

`no_candidate` 批量项示例中的 `details` 使用 `{"rows":1,"available":1,"catalog_current":0,"alias_missing":1,"target_missing":0,"key_listed":1,"group_allowed":0,"candidate_rows":0,"matching_school":0,"fallback_school":0,"schools":1,"north_ready":false,"ambiguous":false,"catalog_blocked":false,"foreign_active":false,"multiplier_set":false,"writes":0,"routes":0}`。`probe_failed` 附带 `{"probe_codes":["model_probe_404"],"probe_failures":[{"protocol":"openai_responses","probe_code":"model_probe_404","status_code":404,"error_code":"http_error","failure_code":"endpoint_unsupported","checked_at":"2026-11-29T09:03:41Z"}]}`。其他阻断码不附加诊断。

`reason` 包括 `not_found`、`already_active`、`duplicate_school_model`、`route_not_ready`、`no_price` 和 `enable_failed`。各模型独立提交，已健康启用的模型再次提交时返回 `already_active`。可计算的纯 Token 条件价可用于启用，空或省略的 `billing_mode` 默认按 Token 处理。单个启用的错误提示和批量结果的 `message` 使用与概览相同的报价说明。

`PATCH .../beichen/models/price` 请求示例：

```json
{
  "model": "model-a",
  "mode": "manual",
  "rates": {"input": "150", "output": "750", "cache_read": "15", "cache_write": "0"}
}
```

新接口的 `rates` 是**积分/百万 Token 的十进制字符串**，不是 JSON 数字，也不是旧接口的百万分之一积分整数。输入与输出必填，缓存项省略按零；最多六位有效小数，范围为 0 至 1000000。服务端精确乘 1000000 后存储，不用浮点数转换。教师价是未乘学校系数的基础价，不再乘渠道倍率；学校渠道通常再乘 1.10 扣学生积分。`{"model":"model-a","mode":"follow"}` 恢复官网价且必须省略 `rates`。

同一模型在供应商当前目录下的全部渠道在一个事务、同一生效时刻写入。教师价持续生效，直到主动恢复跟随；官网同步继续保存报价，不会覆盖教师选择。响应为 `{"saved":true,"credentials":[{"credential_id":"uuid","label":"渠道名称"}]}`，没有该目录模型时为 404。只影响保存之后派发的请求，不追改历史扣款。

### 7.2 学校级北辰用量与区间对账

**北辰待核自动结算**

服务器约每分钟扫描。生产 Compose 在证据期限缺省或为空时采用 72 小时。已有足够证据的调用按原派发价格或已核实回执结算。期限届满且仍缺证时按零积分关账并释放预留。暂时写入失败或原终态仍在恢复队列时保留预留并继续重试。已关账后到达的可信证据用于对账。

两条旧教师入口 `POST /api/v1/teacher/providers/{provider_id}/beichen/pending-audit` 与 `POST /api/v1/teacher/providers/{provider_id}/beichen/resolve-terminal-pending` 已退役。有效的教师会话收到 `410 BEICHEN_PENDING_ACTION_RETIRED`，未登录为 401，非教师及停用账户为 403。对预览、确认以及旧页面重发的请求均使用 `Cache-Control: private, no-store`。退役处理直接返回状态，任何请求正文都无法读取预览或修改账务。

`GET .../beichen/reconciliation` 的 `data.pending_settlement` 随只读对账响应一起返回。它描述当前供应商的待处理队列和全站扫描状态，与对账日期、严格口径和未关联流水游标无关。

| 字段 | 含义 |
| --- | --- |
| `state` | `running` 为最近扫描运行正常。 `retrying` 为当前供应商有待重试任务或最近全站扫描遇到单笔错误。 `paused` 为校内自动收口暂停。 `stale` 为启用后尚无扫描记录或三分钟未更新。 `configuration_error` 为配置无效。 `failed` 为最近一次全站扫描失败。 `unavailable` 为独立状态查询失败，此时只读 `state`，汇总与逐笔仍可使用。 |
| `window_seconds` | 当前配置的证据等待秒数，启用并配置有效时返回。已接管的记录以各自保存的期限为准。 |
| `terminal_policy_paused` | 既有缺终态策略开关已暂停此类调用的本地试算与零额关闭。已经核验的回执可继续处理。 |
| `pending_calls`、`overdue_calls`、`retrying_calls` | 当前等待处理的调用数、已有到期任务的待处理数，以及其中已排期重试的笔数。到期数和重试数可能重叠。 |
| `awaiting_enrollment_calls` | 当前校内待核但尚无未完成后台任务的调用数，计入 `pending_calls`。归属优先取派发渠道，旧账可沿用保存的供应商。 |
| `next_retry_at`、`last_scan_at` | 当前供应商最早的持久重试排期和最近一次全站扫描状态更新时间。暂无记录时为 `null`。 |

运维可用内部维护命令 `pending-trial` 只读核对原待核原因、复验结果、报价引用、预计积分、上界和原整积分预留。`quote_ready` 表示试判可给出候选扣分，`reserve_only` 表示仅有预留上界。`await_evidence`、`evidence_conflict`、`terminal_policy` 与 `finalization_queued` 分别表示待补证据、证据冲突、缺终态规则和已排队的原终态。试判数值供运维排查，实际扣分由后台锁内复核后决定。

自动收口由服务器内部任务运行。学生逐笔回执继续使用 `settlement_state='charged'` 表示已结账。证据不足关闭时，`charged_credits='0'`、`pending_credits=null`、`base_credits=null`，`settlement_source`、`reason_code` 及 `amount_source` 为 `insufficient_evidence_closed`。精确定价为零的回执继续显示相应报价来源。学生回执以 `receipt_applied=false` 表示匹配的迟到回执只用于对账。教师逐笔对账可通过 `pricing_detail.closure_reason` 查到缺证原因，并核实后来证实的上游成本及学校承担金额。金额尚无证据时为空。

官方学生控制台用 `reason_code` 区分「证据不足关闭」与正常结算。教师对账页读取 `pending_settlement` 展示扫描与当前供应商的重试状态。教师项目、学生和模型用量按各自的查询范围展示实际已扣积分及待核预留。

`GET /api/v1/teacher/model-usage` 与 `GET .../beichen/reconciliation` 仅允许教师，均返回 `Cache-Control: private, no-store`。`range` 省略或为空时为 `all`；只接受 `day`、`month`、`all`，其他值返回 **422 `VALIDATION_ERROR`**（`details.field=range`）。无效 UUID 返回 400；显式指定不存在或非北辰供应商返回 404；未登录 401、角色不符 403、数据库不可用 503。

共同顶层字段为 `range`、`start`、`end`、`timezone`。时区固定 `Asia/Shanghai`，时间以 RFC 3339 UTC 返回，区间左闭右开。`day` 是北京时间当天 00:00 至次日 00:00；`month` 是本月 1 日至次月 1 日；`all` 的 `start=null`、`end` 为查询时刻。总计基于当前数据库中仍保存的业务记录，不补造已经清理的历史 Token。

学校用量可选 `provider_id`，省略时汇总所有北辰供应商。根据派发快照中的发送时刻落入北京时间派发日或派发月，旧记录使用 `sent_at`。一笔派发归属可确认、已离开进行中状态的网关调用计一次。待核账和上游失败后释放预留的调用也计入，`outcome=pending` 和未派发的调用排除。

| 学校用量字段 | 内容 |
| --- | --- |
| `totals` | 用量字段及去重的 `students` / `keys` 数量 |
| `models[]` | 型号身份与用量字段，按 `model`、`model_key` 排序 |
| `students[]` | `user_id`、`user_name`、`project_id`、`project_name` 与用量字段；同一账号在不同项目分行，`models[]` 给出各模型积分、Token 和调用数 |
| `keys[]` | `api_key_id`、`api_key_name`、`user_id`、`user_name`、`project_id`、`project_name` 与用量字段，另含该 Key 的 `models[]` |

每行的 Key 用量和型号明细使用相同的项目、学生和 Key 归属。历史记录中的同一 Key 若关联不同学生或项目，会按记录分别返回。

同一派发区间内，各层按查询时的状态统计以下指标。

| 用量字段 | 统计口径 |
| --- | --- |
| `dispatched_calls`、`calls` | 相同的派发调用数。`calls` 保留旧计数口径。 |
| `settled_calls` | 已结算笔数，含零额。北辰使用 `beichen_state=charged`，无北辰账务状态的旧行使用 `billing_state=charged`。 |
| `credits` | 已结算调用的积分合计。北辰已扣行使用精确扣分 `beichen_credit_exact`。无北辰账务状态、`billing_state=charged` 的旧行按 `credit_milli × 0.001` 还原，例如 400 千分积分对应 0.400 积分，规范十进制字符串为 `"0.4"`。两种来源按结算状态互斥，避免重复累计。 |
| `zero_cost_calls` | 已结算中实扣恰为零的笔数。北辰按精确扣分判断，旧行按 `credit_milli` 判断。 |
| `pending_review_calls`、`pending_calls` | 当前处于 `pending_review` 的笔数。`pending_calls` 是兼容字段。结算或释放后退出待核统计。 |
| `pending_review_credits` | 所选范围内待核调用当前预留的积分合计，十进制字符串。可出现有待核笔数且预留为 `"0"`。 |
| `token_missing_calls` | 完全缺少可用 Token 计数的笔数。上游明确报告的零 Token 是有效观测。 |
| `completeness`、`charged_tokens_missing_calls` | 全部调用的 Token 均完整时为 `complete`，有可用计数且存在缺项时为 `partial`，无可用计数时为 `missing`（含空结果）。后者统计北辰 `charged` 中计数缺项或全缺的笔数。 |

型号身份在学校、学生、Key 的各层 `models[]` 使用同一规则。客户端按 `model_key` 关联模型和明细。

| 型号字段 | 含义 |
| --- | --- |
| `model_key`、`school_model_id` | 有校内身份时以调用保存的校内模型 UUID 归组，键为 `school:<uuid>`。无可确认的校内身份时按供应商、派发渠道及不区分大小写的上游名分别归组，键为 `upstream:<provider_uuid>:<credential_id>:<lowercase_name>`，`school_model_id=null`。 |
| `school_model` | 可查到的校内模型标识（`models.model_id`），含停用模型。当前资料缺失时为 `null`，仍保留已存 UUID。 |
| `model`、`upstream_models` | `model` 保留上游名称作为显示字段，取该分组在此报表范围内最近派发的原名，同一时刻按原名排序。不同身份可有相同显示名。`upstream_models` 列出本行范围内见过的派发原名，保留大小写和标点。 |
| `identity_sources` | 本行的归属依据，可同时包含 `call_model_id`（调用保存的 UUID）及 `configured_alias`（缺少 UUID 时使用有效别名）。`upstream_name` 表示仅按上游原名归组，校内身份未确认。 |

别名只用于未保存有效 UUID 的旧行。按派发时的供应商、渠道和上游名查现有别名，渠道专属优先于供应商默认，目标须对应现有校内模型。已保存的 UUID 在换绑或新增别名后仍有效。以 `claude-fable-5-1` 和 `claude-fable-5.1` 为例，只有记录指向同一个校内 UUID 时合并。不同 UUID 各自归组。缺少校内身份证据时按供应商、渠道和完整上游名分别列出，两个渠道的同名调用在配置别名或确认校内身份前保留为两行，并保留标点和版本号。

`credits` 按上表累计已结算积分。已回报的 Token 独立于扣费状态汇总，包括待核或中断调用已记录的分项。OpenAI Chat、Responses 和 Realtime 的原始输入包含缓存，依据明确的缓存明细或未命中数拆分。Anthropic 的原始输入是未缓存输入。Gemini 的已知输入包含工具提示，已知输出包含思考 Token。缺少互斥分项时，`tokens` 包含可以从原始总量或协议计数确认的用量，`tokens_missing` 表示其中尚未归入四类的数量。结合 `completeness` 判断覆盖范围。Token 和计数为 JSON 数字，积分为十进制字符串。

学生自己的用量（`GET /api/v1/student/usage`）和教师「学生用量」账本（`GET /api/v1/teacher/usage/students`）按调用受理时保存的北京时间账月统计。`calls` 是账本中的已结算笔数，含零额。对比次数时，先将学生、项目、Key、供应商和数据保留范围对齐，再用教师模型报表的 `settled_calls` 对照账本 `calls`。月末受理、次月派发的调用计入教师模型报表的次月，结算仍入学生的原账月。

调用对账的 `day` 默认是北京时间当天，响应为 `items` 和可空的 `next_cursor`。每页最多 50 条，以调用派发时间、调用 ID 倒序排列。后续页传回此前的 `next_cursor` 并沿用同一供应商和账日。接口仅供教师读取，返回 `Cache-Control: private, no-store`。

逐笔记录含 `request_id`、协议、模型、派发渠道与 `usage_state`。`reported` 表示四项可确认，`partial` 表示可用计数不完整或存在矛盾，`missing` 表示没有可用计数，`interrupted` 表示响应中断。`recorded_usage_state` 保留历史记录的原始状态。`local_tokens` 与 `receipt_tokens` 分别提供未缓存输入、输出、缓存读、缓存写。不可用字段为 `null`，逐项原因见 `missing_token_reasons`。原始输入、输出、显式总计、思考与工具提示计数单独返回。

`base_credits` 是已记账的基础积分，`expected_credits` 是可追溯到独立计价的基础积分，`actual_credits` 是唯一匹配的北辰回执实扣乘 100。`difference_credits` 等于独立计价减回执实扣积分，`base_difference_credits` 等于已记账基础积分减回执实扣积分。缺少任一依据时，对应差额为 `null`。学校系数、学生实扣、学校承担、档位及价格版本随逐笔记录返回。已用回执实扣补记的跟随价行只有 `base_credits`，独立计价为空。此接口的逐笔差额使用通过校验的回执，区间利润仍以完整日账为依据。

区间对账的 `end` 固定为北京时间次日 00:00，汇总与未关联流水均排除该时刻及之后的数据。`range=all` 的 `start` 为 `null`，其他范围从对应起点开始。

响应顶层的 `totals`、`models`、`keys`、`coverage` 是「全部已观察」。可包含当天、陈旧、部分同步及只有一侧有记录的账日。`comparable_only` 使用严格入选日期重算同样四项。两种视图内均并列展示两侧各自的 Token 和笔数。逐笔比较 Token 需要核实同一批请求及两侧的分项定义和完整性。

`unmatched_scope` 只影响归档未关联列表，默认为 `observed`。传入 `comparable` 时，列表使用顶层 `coverage.eligible_dates` 限定流水发生日。可选 `unmatched_category` 按优先级取 `conflict`（冲突）、`local_call`（已定位校内调用）、`identity_incomplete`（身份线索存在但条件不齐）、`candidate`（可排查但证据不足）、`missing_evidence`（缺字段或无校内证据）。空值显示所有类别。非法口径或类别返回 422。第一页省略 `unmatched_cursor`，后续页传回 `unmatched_next_cursor` 并沿用供应商、范围、口径和类别。游标格式或任一范围不符时返回 400 `VALIDATION_ERROR`，从第一页重新查询。

| 对账字段 | 内容 |
| --- | --- |
| `totals.local` | 来源为学校网关调用行。`requests` 按可确认派发归属且已离开网关在途状态的调用行计数，同一调用的多次尝试仍只计一笔。`tokens` 是归一化后的已知总量，另有四项拆分、`completeness`、`credits`、`pending_calls` 及可空的 `estimated_micros`。`tokens_missing` 是已含于总量的待归类 Token。`charged_tokens_missing_calls` 是已扣款但 Token 不完整的调用笔数。 |
| `totals.upstream` | `requests` 是入选归档行数和快照或导入回报笔数之和。`tokens` 对每份入选证据取显式总量与已知四项和的较大值，再求和，另有四项拆分及 `completeness`。`actual_cost` 是实扣十进制字符串，`unit` 为上游原单位，`billed_micros` 兼容旧日账。`website_key_ids` 给出证据保存的官网 Key 编号。`source` 为按字母排序去重的来源，以逗号连接，无来源时为 `null`。`website_receipts` 为已确认归档，`key_usage` 为单 Key 网页日快照，`csv` 为手工日汇总，`export` 为官网逐笔文件的汇总。`stale` 标识陈旧证据。`mixed_units` 为真时以 `amounts_by_unit` 保留原币实扣。 |
| `totals.money` | `student_yuan`、`base_yuan` 为十进制字符串，`actual_yuan`、`margin_yuan`、`margin_rate` 为十进制字符串或 `null`。`margin_available` 及其同义字段 `coverage.comparable` 只表示金额差额可用。 |
| `models[]` | `model`、`local`、`upstream`、上述五个金额字段、`local_share` / `upstream_share`，按模型名排序 |
| `keys[]` | 按供应商渠道聚合的 `credential_id`、`label`、`local`、`upstream`、金额及占比。渠道复用时，`upstream.website_keys` 返回各原官网 Key 编号、笔数及按原单位列出的金额。旧版已删除渠道的标签可空 |
| `models[].match_status` / `keys[].match_status` | `matched` 表示该分组两侧都有记录，另外两种状态为 `local_only` 和 `upstream_only`。逐笔核验结果见 `coverage.verified_matched_calls`。 |
| `coverage` | `days_expected` 和 `days_present` 以「渠道 × 账日」计数。`covered_dates` 列出本视图内所有应同步渠道均已同步的北京时间日期，去重并升序，无日期返回 `[]`。`comparable_days` 是该数组的长度。`missing_days` 列出至少缺一条渠道的日期，`credentials[]` 可定位具体渠道。`key_usage_days`、`key_usage_model_days`、`stale_key_usage_days` 以官网 Key 和日期计所用网页快照数、模型实扣已核对的有效快照数、陈旧快照数。另含 `pending_calls`、`unpriced_calls`、`multiplier_mixed`，以及仍未修复的 `rejected_rows` 和去重 `rejection_reasons`。 |
| `coverage.eligible_dates` / `comparable_only` | 严格入选日期已经关账、应同步渠道齐全、证据新鲜且实扣已知及单位可比。`excluded_days` 按日期列出 `open_day`、`incomplete_sync`、`stale`、`missing_cost`、`incompatible_unit` 中适用的原因。无入选日期时分别返回 `[]` 和 `null`。日期相同的两侧仍可能纳入不同的调用。 |
| `coverage.verified_matched_calls` / `verified_matched_complete_token_calls` | 按本地归属日统计已扣款、认领无冲突且本地派发渠道和存储型号与回执一致的调用。只作证据的回执也计入，回执是否实际用于补记须查其应用状态。第二个字段是其中本地四项 Token 完整的笔数。上游逐笔完整性由各自的证据支持，跨零点时同一笔可以落在两侧相邻账日。 |
| `unmatched_upstream` | 每页最多 50 条未关联已验证校内扣款或学校探活费用的归档流水。保留原官网 Key、已知余额实扣、各 Token 分项、分类及可重叠的原因代码。`local_source=unique_claim` 要求独立响应号、渠道、派发固定的官网 Key、原型号和从发出前 2 秒到结束后 2 分钟的时间窗均满足且两侧唯一。`local_status` 给出确有归属的校内账务状态。只有回执线索时可返回 `receipt_without_unique_claim`。 |
| `unmatched_total` / `unmatched_filtered_total` | 当前账日口径全类别流水总数和所选类别的笔数。日快照属于区间汇总。 |
| `unmatched_category_counts` / `unmatched_reason_counts` | 按类别和原因统计当前口径全部未关联流水。各类别互斥，总和等于 `unmatched_total`。原因可重叠。分类读取失败时两个统计为 `null`，分页降级为全部类别。 |
| `unmatched_category` / `unmatched_next_cursor` / `unmatched_scope` | 实际使用的类别、下一页游标和账日口径。末页游标为 `null`。 |
| `unmatched_breakdown` | 选定类别时按北京时间账日、校内渠道、官网 Key 和首个诊断原因聚合。含笔数、已知 Token 小计、已知北辰余额实扣小计和实扣未知笔数。无已知值的小计为 `null`。只有时间窗口不满足时，逐笔的 `time_offset_seconds` 和分组的 `earliest_offset_seconds` / `latest_offset_seconds` 给出距窗口边界的秒数，负数为早于窗口。 |
| `school_probe_expenses` | 已核实的学校探活流水笔数 `rows`、已知余额实扣小计 `known_actual_cost` 和实扣未知笔数 `unknown_cost_rows`。归档成本在原北辰余额单位内精确求和。严格视图按其入选日期计算。实扣缺失或无已确认金额时为 `null`。 |

汇总侧的 `completeness` 为 `complete`、`partial` 或 `missing`。`partial` 的总量是已知小计，可以为 0。只有显式总量 0 而四项不齐时也属于 `partial`。`missing` 表示没有可用 Token 计数，汇总的数字字段此时用 0 占位，展示为未知。单个分项的确切零或缺项可通过逐笔的可空计数核实。页面使用各侧完整性及来源解释数值，账日同步、金额差额、已验证关联分别有上述独立证据。

本地侧与学校用量使用同一归属、Token 和学生扣分口径。现代账目取记录的精确扣分，已结算的旧账使用 `credit_milli × 0.001`。同一笔只计入一次。历史日账以供应商、官网 Key 和北京时间账日为逻辑范围；同一官网 Key 被另一校内凭据刷新或重复导入时，仍只选一份快照并把能确定 Key 的重复导入归到同一份证据。官网归档回执的 `actual_cost` 沿用北辰余额单位并归为 `CNY`，官网 CSV 的 `Billed Cost` 保持 `USD`。两种来源同时出现时合计为 `null`、`mixed_units=true`，各源金额分别列在 `amounts_by_unit`，不得相加。手工导入只更正该型号，其余官网记录继续参与汇总。快照无法重建更正后的合计时账日标为不完整。明确回报的零提供 `"0"`，缺失或混币合计为 `null`。`estimated_micros` 需要完整报价和用量。

学校金额按 **100 积分 = 1 元** 换算。`student_yuan` 取已扣积分乘 0.01，`base_yuan` 取保存的基础积分或按该笔学校系数反推后的折算值。`actual_yuan` 适用于明确为 CNY 的上游金额和既有手工日汇总余额口径。官网 CSV 的 `Billed Cost` 使用 USD。当前无历史汇率来源，USD 原额可查，`actual_yuan`、`margin_yuan`、`margin_rate` 留空，相关账日排除原因为 `incompatible_unit`。账务诊断的 `daily_checks` 返回 `upstream_currency` 与 `upstream_actual_cost`，不可换算时 `upstream_credits` 和 `diff_credits` 为 `null`，状态为 `missing`。`local_share` / `upstream_share` 是 Token 占比，总 Token 为零时为 `"0"`。

覆盖范围从渠道的北京时间创建日与所选区间起点较晚者开始。在用渠道算至今天，停用渠道算至停用当天，均含当天。官网快照明确确认的零用量账日也算已同步。区间内保存的历史证据沿用原归属。`missing_days` 按日期排序且去重，`credentials[]` 可定位同一天缺哪条渠道。`comparable_days` 统计同步完成的日期数，符合严格金额比较条件的具体日期见 `eligible_dates`。`unpriced_calls` 是已扣款但未保存基础积分的调用数，`multiplier_mixed` 表示范围内出现过不同学校系数。

#### Key 网页核对

`POST .../beichen/key-usage` 使用教师身份，要求启用的 `credential_id`。可提交 `{"credential_id":"渠道 UUID","target_multiplier":"0.6","expect_claude":true}`。两个目标字段均可省略，空倍率字符串可清除目标倍率。成功返回 `{"synced":true}`。并发核对同一 Key 时返回状态冲突。网页读取失败返回 503，本次已验证的分组或已读完的账日仍可保存。

北辰网页请求使用会话 Token。先用 `GET /api/v1/keys` 确认 `id`、`user_id` 和 `group_id`，再用 `GET /api/v1/channels/available` 读取该组型号、价格和 `rate_multiplier`。用量使用 `GET /api/v1/usage`，传 `api_key_id`、同一天的 `start_date` 和 `end_date`、`timezone=Asia/Shanghai`、分页参数和 ID 升序。每笔必须匹配账号、Key 和日期。`total_cost` 可作为网页原价字段，实付取 `actual_cost`。教师概览的 `key_capabilities[]` 包含 `website_key_id`、`website_group` 和 `group_status`。分组状态与计费同步共用。`website_group` 的分组 ID、名称和默认倍率来自分组观察或当前清单；首次成功计费前，官网直读账户倍率可来自该 Key 自己的官网核对快照，要求 30 分钟新鲜度且分组配对；之后 `group_rate` 账户倍率从匹配的当前倍率版本直接填充，官网表直接值和 `key_billing` 才需要 `billing_account_rate` 的修订和成功时间匹配当前计费轮次。账户倍率证据轮次或修订不匹配时只隐藏账户倍率，不单独撤销报价；确认 Key 编号变化、同 Key 换组或明确无组时，失效旧倍率和报价并撤销在途采价。清单省略分组时，同一 Key 沿用既有确认绑定，已核实的新 Key 编号仍会使旧报价失效。官网表直接值不产生 Key 编号，有效 `key_billing` 才带来源和数字编号，`group_rate` 带来源但不带个人 Key 编号；旧快照或 Key 编号变化时不展示旧个人倍率，缺少分组资料时为 `null`。

`GET .../beichen?day=YYYY-MM-DD` 响应的 `key_capabilities[]` 按渠道提供 `models`、`has_claude`、`balance`、`unit` 和模型、用量各自的状态、时间与错误。`daily_usage` 为所选北京时间日期的数据。`model_stats` 给出模型分项，模型日期未确认时 `model_stats_day` 为空。`observed_multiplier` 等于 `actual_cost/cost`，原价缺失或为零时留空。`multiplier_diff` 表示相对 `stored_multiplier` 的偏差严格超过 5%。`stored_multiplier` 只在当前版本不是未绑定的 `key_billing` 个人倍率时返回；旧 Key 的个人倍率不会显示在新 Key 上。金额和倍率以十进制字符串返回。`group_check` 为 `old_group`、`mismatch`、`target_observed` 或 `pending`。

导入请求包含 `credential_id`、`kind`、`csv`。报价表头为 `model,input,output,cache_read,cache_write`，价格为每百万 Token 的百万分之一北辰余额单位。用 `prices` 导入已应用倍率的最终报价，用 `prices_base` 导入需乘北辰倍率的已确认基础报价。日用量 `usage` 表头为 `date,model,requests,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,billed_upstream_micros`。日期为北京时间，实扣使用百万分之一北辰余额单位，空白表示缺失。概览 `comparison[]` 返回 `upstream_actual_cost`、`upstream_currency` 和可查到的 `website_key_ids`。

`usage_export` 接受北辰用量页的逐笔导出原始表头，并要求 `full_day_confirmed: true`。先在北辰选择一把 Key 和一个已结束的完整北京时间账日，取消模型、请求类别等可能使记录不完整的筛选，再导出。每行 `Time` 须含时区，换算出的北京时间日期须一致。每行 `API Key Name` 须与所选供应商凭据标签匹配。行数和文件大小仍受 CSV 限制。服务按模型汇总 Token 和以裸十进制表示的美元实付 `Billed Cost`，再统一换算成微美元。某字段在任一记录中缺失时，该模型日汇总的字段保持为空。记录内的 IP 和请求细节不入库。

明细导入只用于补账。文件内容可以验证日期，覆盖整个账日仍需导入者核对筛选范围。渠道账日已有已确认的官网快照或归档流水时，拒绝再导入该日逐笔文件。补账可替换同日、同模型的旧补账。成功同步官网日账后，读侧使用官网记录及对应模型的手工更正，逐笔导入原额继续保留。概览的 `upstream_usage_source` 沿用 `usage`（官网 Key 快照或已确认归档）、`csv`（手工汇总）、`export`（逐笔导入补账）或 `null`（来源缺失）。

模型创建和修改可提交 `credit_multiplier` 十进制字符串，范围为 `0.01` 至 `1000000000`，最多两位小数。零、负数、超精度和空字符串返回 `400 VALIDATION_ERROR`。待配置模型可先省略倍率。启用时，请求新倍率或沿用数据库中已有倍率都必须通过同一规则；已有 `0.001`、`1.251` 等值时返回 `409 MODEL_NOT_READY`，消息写明“低于 0.01”或“超过两位小数，请先修正”。候选模型还需有可派发线路。教师页面的启用步骤提供倍率输入，可直接修正后点击启用，无需刷新或重新打开。已有倍率变化时追加倍率审计，`multiplier_change_reason` 省略时记录 `update`。原倍率为空时的首次设置无需原因。

教师默认模型列表只读，仅返回已发布、倍率为正并通过当前可用判定的型号。待配置、停用及失去覆盖的型号仍可按原编号读取详情。`GET /api/v1/teacher/models/detail` 的 `model.binding_revisions` 按协议返回当前线路版本，只有实体绑定的协议才返回对应键。即使详情按 `credential_id` 筛选，版本仍覆盖整个模型。新增路由的 `POST` 和编辑路由的 `PATCH` 可提交 `expected_binding_revisions`，直接传回详情中的版本对象，无绑定时发送 `{}`。省略字段时服务器在准备写入前读取版本。保存时核对受影响的协议，发现更新后返回 `409 INVALID_STATE_TRANSITION`，刷新模型详情后重试。

通用供应商的 `POST /api/v1/teacher/providers/{provider_id}/reset-catalog` 按 Key 应用成功的完整目录。显式空数组表示目录已清空。失败或错误响应保留上次目录。成功的扫描将消失的绑定停用，只有缺少其他可用线路时才停用模型。仍在目录内的型号进入待配置，清空原倍率和常用标记。模型、授权、倍率审计及用量保留原标识，项目模型分项和学生账本继续查询历史调用。

`context_window`、`max_input_tokens` 和 `max_output_tokens` 在 PATCH 中支持三态：省略保持不变、`null` 清空、正整数更新；它们只表示模型容量，不参与计费。`model_id` 创建后只读。能力只允许 `reasoning`、`vision`、`tool_calling`、`structured_output`、`web_search`、`coding`、`embeddings`、`rerank`、`realtime`、`image_generation`、`video_generation`、`speech_to_text`、`text_to_speech`。激活模型或变更供应商、渠道 Key 和绑定时，相关模型在事务内锁定。若停用、移除或替换会让已发布模型失去最后一条可派发线路，接口回滚并返回 `409 MODEL_ROUTING_REQUIRED`。`details.model_ids` 只列出此次失去最后线路的模型。

```json
{
  "model_id": "school-model",
  "provider_id": "uuid",
  "upstream_model_name": "upstream-model",
  "adapter": "openai_compatible",
  "priority": 100,
  "status": "active",
  "probed_adapters": ["openai_compatible", "openai_responses"],
  "expected_binding_revisions": {}
}
```

`adapter` 可选值及职责：

| Adapter | 公共协议入口 | 上游协议 |
| --- | --- | --- |
| `openai_compatible` | `/v1/chat/completions`、`/v1/completions` | OpenAI Chat/Completions |
| `openai_responses` | `/v1/responses`、`/v1/responses/compact` | OpenAI Responses |
| `openai_embeddings` | `/v1/embeddings` | OpenAI Embeddings |
| `openai_images` | `/v1/images/generations`、`/v1/images/edits`、`/v1/images/variations` | OpenAI Images |
| `openai_audio` | `/v1/audio/transcriptions`、`/v1/audio/translations`、`/v1/audio/speech` | OpenAI Audio |
| `openai_video` | `/v1/videos`、资源查询、内容下载和 remix | OpenAI Videos |
| `openai_realtime` | `/v1/realtime` | OpenAI Realtime WebSocket |
| `openai_moderations` | `/v1/moderations` | OpenAI Moderations |
| `anthropic` | `/v1/messages` | Anthropic Messages |
| `cohere_rerank_v2` | `/v2/rerank` | Cohere Rerank v2 `/v2/rerank` |
| `google_gemini_v1beta` | `/v1beta/models/{model}:...` | Google Gemini 原生 `v1beta` |

新增路由一次提交 `probed_adapters` 中探测通过的协议，服务端在同一数据库事务中保存各绑定及停用被替换的线路。任意一项写入失败会回滚整批。网关按调用协议选择对应绑定。

老师负责配置平台模型和绑定。学生领取 Key 后可以给原 Key 添加已开放的模型。

## 8. 网关 API

网关不使用控制面 envelope，成功和失败响应保持对应 OpenAI、Anthropic、Cohere 或 Google Gemini 协议原生格式。OpenAI 与 Anthropic 入口位于标准 `/v1`，Cohere Rerank 保持官方 `/v2`，Google Gemini 保持官方 `/v1beta` 原生路径。

会记录调用的 HTTP 请求可带 `X-Agent-Turn-Id`。该值只用于网关本地的轮次关联，同一学生、项目及 API Key 内复用同一个值会续接同一轮次。换项目、学生或 Key 后会建立独立轮次。新轮次的详情 ID 由网关分配。旧 UUID 值可在对应归属续接原轮次，旧客户端省略该头时仍可按上游上一响应、会话和工具状态续轮。

### 8.1 路由

| 协议 | 方法 | 路由 | 请求形态 |
| --- | --- | --- | --- |
| OpenAI | GET | `/v1/models` | JSON |
| Codex | GET | `/v1/codex/model_catalog` | Codex 模型目录 JSON |
| OpenAI | POST | `/v1/chat/completions` | JSON，支持 `stream=true` SSE |
| OpenAI | POST | `/v1/completions` | JSON，支持 `stream=true` SSE |
| OpenAI | POST/WS | `/v1/responses` | JSON SSE 或 Responses WebSocket；Codex CLI `response.create` 原样透传并改写 model |
| OpenAI | POST | `/v1/responses/compact` | JSON |
| OpenAI | POST | `/v1/embeddings` | JSON |
| Cohere Rerank | POST | `/v2/rerank` | JSON |
| OpenAI | POST | `/v1/images/generations` | JSON |
| OpenAI | POST | `/v1/images/edits` | multipart/form-data |
| OpenAI | POST | `/v1/images/variations` | multipart/form-data |
| OpenAI | POST | `/v1/audio/transcriptions` | multipart/form-data |
| OpenAI | POST | `/v1/audio/translations` | multipart/form-data |
| OpenAI | POST | `/v1/audio/speech` | JSON，响应音频流 |
| OpenAI | POST | `/v1/videos` | JSON 或 multipart/form-data；返回异步 Video resource |
| OpenAI | GET | `/v1/videos/{video_id}` | JSON |
| OpenAI | GET | `/v1/videos/{video_id}/content` | 视频二进制流 |
| OpenAI | POST | `/v1/videos/{video_id}/remix` | JSON。使用原视频的线路，按视频创建受理和结算 |
| OpenAI | POST | `/v1/moderations` | JSON |
| Anthropic | POST | `/v1/messages` | JSON，支持 `stream=true` SSE |
| Google Gemini | POST | `/v1beta/models/{model}:generateContent` | JSON |
| Google Gemini | POST | `/v1beta/models/{model}:streamGenerateContent` | JSON；`alt=sse` 时为 SSE |
| Google Gemini | POST | `/v1beta/models/{model}:embedContent` | JSON |
| Google Gemini | POST | `/v1beta/models/{model}:batchEmbedContents` | JSON |
| OpenAI Realtime | WS | `/v1/realtime` | WebSocket 双向事件 |

不提供旧 `/api/nebula/gateway/*`、`/models`、`/chat/completions`、`/messages` 等别名，也不提供 health、usage、monitor 或 provider internal 路由作为公共 API。

协议实现依据：

- OpenAI Responses：[Create a model response](https://developers.openai.com/api/reference/resources/responses/methods/create/) 与 [Compact a response](https://developers.openai.com/api/reference/resources/responses/methods/compact/)
- OpenAI Embeddings：[Create embeddings](https://developers.openai.com/api/reference/resources/embeddings/methods/create/)
- OpenAI Images：[Images API](https://developers.openai.com/api/reference/resources/images/)
- OpenAI Audio：[Audio and speech](https://developers.openai.com/api/docs/guides/audio)
- OpenAI Videos：[Videos API](https://developers.openai.com/api/reference/resources/videos/)
- OpenAI Realtime：[Realtime and audio](https://developers.openai.com/api/docs/guides/realtime) 与 [WebRTC](https://developers.openai.com/api/docs/guides/realtime-webrtc)
- OpenAI Moderations：[Moderation](https://developers.openai.com/api/docs/guides/moderation)
- Anthropic Messages：[Messages API](https://docs.anthropic.com/en/api/messages)
- Cohere Rerank v2：[Rerank API](https://docs.cohere.com/reference/rerank)
- Google Gemini：[Generating content](https://ai.google.dev/api/generate-content)、[Embeddings](https://ai.google.dev/api/embeddings) 与 [All methods](https://ai.google.dev/api/all-methods)

### 8.2 鉴权与授权

- OpenAI-compatible HTTP 使用 `Authorization: Bearer <nebula_api_key>`。
- Anthropic Messages 同时接受协议原生 `x-api-key: <nebula_api_key>`；要求并透传合法 `anthropic-version`。
- Google Gemini 原生路由接受 `x-goog-api-key: <nebula_api_key>` 或 `Authorization: Bearer <nebula_api_key>`；禁止使用 `?key=`，网关向上游覆盖为供应商凭据。
- Realtime 和 Responses WebSocket 接受 `Authorization: Bearer <nebula_api_key>`。浏览器可在 `Sec-WebSocket-Protocol` 提交 `nebula-api-key.<nebula_api_key>`。查询参数中的 API Key 会被拒绝。网关要求上下游应用子协议一致。Realtime 先与上游完成协商，再在客户端握手返回同一协议；上游没有选择客户端提供的应用协议时，客户端握手返回 502 `subprotocol_mismatch`。Responses 的首帧才能确定线路，因此先接受客户端协商，再仅向上游提交该协议；上游未选择同一协议时，网关在转发首帧前返回 `subprotocol_mismatch` 并以 1002 关闭。用于鉴权的子协议、Cookie、转发身份和由 `Connection` 列出的逐跳头只在本跳处理。
- WebSocket 在上游拨号前检查 GET、HTTP/1.1 Upgrade、版本 13、握手 Key 与 Origin。同源校验同时比较协议和主机，配置的公开前端 Origin 也可使用。Responses 握手后 15 秒内须发首个 `response.create`。每名学生在一个网关进程内最多同时打开 `NEBULA_STUDENT_CONCURRENCY_LIMIT` 条 WebSocket，打开连接和生成分别检查名额。连接使用 Ping/Pong，读端在 90 秒内未收到 Pong 时关闭。
- Responses WebSocket 使用同一个 `/v1/responses`，在首个 `response.create` frame 中提取公开 model 并改写为上游 model；`OpenAI-Beta`、Codex metadata Header、`previous_response_id`、`prompt_cache_key`、加密 reasoning/compaction item 和未知字段均透明保留。
- Key 必须为 `active`，账号和学生身份必须启用。调用还要求有效的项目成员关系、项目和组织。项目资格失效时，`/v1/models` 和 Codex 目录返回空列表。调用模型取该学生在 Key 所属项目的当前授权。网关选路、预留及上游派发都复核授权，模型、binding 和 provider 均须为 `active`。
- Responses 和 Realtime WebSocket 持有原 Key 版本和项目授权标识。后台每秒复核，Responses 在首帧前先复核 Key 资格。新生成执行即时准入，Realtime 的客户端输入帧转发前也即时复核，因为音频可触发自动生成。撤销后重新授予会产生新的授权标识，旧连接仍会失效。查询失败会关闭连接。
- 异步视频查询、内容下载和 remix 用可核实的创建记录匹配原 Key、学生、项目、模型、线路和凭据。即使同学生同项目的另一把 Key 获准使用该模型，视频仍须通过创建该资源的 Key 访问。资源不存在、归属冲突或项目授权已失效时返回 `404 resource_not_found`。账本或模型资料读取失败返回 `503 dependency_unavailable`。
- `/v1/models` 和 `/v1/codex/model_catalog` 返回 `Cache-Control: no-store`。默认保留可用、短暂降级及可尝试的待探活模型。使用 `?include_unavailable=1` 可查看仍有效授权但线路暂不可用的模型。Codex 目录沿用客户端格式和模型族筛选。

网关仅受理已发布且倍率符合 `0.01` 至 `1000000000`、最多两位小数规则的模型，并按计费规则执行月度积分准入及调用记录。停止使用旧零倍率或旧非法倍率模型后，账本仍显示原记录。目录查询、视频状态查询和内容下载不计费。

网关依赖不可用时返回 503。失效或无法匹配的 API Key 返回 401。选路时发现无模型授权返回 `400 model_not_allowed`，选路后的预留或派发复核发现授权已失效返回 `403 model_not_allowed`。额度不足返回 429。Gemini 的空正文、畸形 JSON 和尾随数据在额度预留前返回 400。含正文的 POST 在通过鉴权后才检查正文大小，真正超限时返回 413。

受理时按首选路由检查，派发前再按实际路由检查。默认仅北辰路由检查待核金额，同学生跨 Key、跨项目共用额度。待核积分合计加本笔默认预留达到上限时返回 HTTP 429，响应头 `X-Nebula-Error-Code` 为 `unresolved_exposure_limit`。所有路由都检查并发，已达并发限制时优先返回 429 `student_concurrency_exceeded`。

| 后端环境变量 | 默认值 | 含义 |
| --- | ---: | --- |
| `NEBULA_UNRESOLVED_EXPOSURE` | 1 | 设为 `0` 整体回退，所有路由恢复按学生待核笔数准入，达到上限返回 429 `pending_review_limit`，关闭推荐分项自动结算 |
| `NEBULA_STUDENT_PENDING_REVIEW_LIMIT` | 20 | 整体回退模式的待核笔数上限 |
| `NEBULA_STUDENT_UNRESOLVED_CREDIT_LIMIT` | 1000 | 每学生待核预留上限，整积分 |
| `NEBULA_STUDENT_PENDING_RESERVE_CREDITS` | 10 | 每笔新待核调用预留的整积分，折合 0.1 元 |
| `NEBULA_STUDENT_CONCURRENCY_LIMIT` | 5 | 同一学生的所有 Key 和项目共用。直接运行、本地 Compose 和生产 Compose 都可用环境变量覆盖，未设置时使用 5 |

笔数、额度和并发数接受正整数，缺省或无效时使用默认值。按默认值，已有 98 笔各 10 积分时，第 99 笔可发出。已有 99 笔各 10 积分时，下一笔北辰请求正好触顶，须等部分记录完成核账后再试。

`NEBULA_PENDING_AUTO_SETTLE` 默认 `1`，单独设为 `0` 仍计算待核预留并执行金额准入，仅关闭推荐分项自动扣款。推荐分项适用于 OpenAI Chat、Responses 和 Anthropic Messages。`NEBULA_PENDING_AUTO_SETTLE_YUAN`（默认 `0.001` 上游元）和 `NEBULA_PENDING_AUTO_SETTLE_RELATIVE`（默认 `0.01`，即 1%）可设为非负有限数，无效值使用默认值。区间宽度满足任一阈值或金额唯一时，按推荐分项交给原定价流程。成功后 `pricing_detail.auto_settled=true`，另存上下界、推荐金额、历史比例和策略版本。

Gemini 原生 `generateContent` 和 `streamGenerateContent` 的纯文本调用在终态用量、型号及报价可核对时按已确认的输入、输出和缓存读取计价。工具提示和思考 Token 分别计入输入和输出。缺少缓存写入回报时保留缺项供回执核对。未取得可信终态、媒体请求或有效单价缺失的调用进入待核。

`MaxYuan` 已含北辰分组倍率。学生上界为 `MaxYuan × 100 × 学校倍率`，缺学校倍率按 2 换算。同一基础报价 0.250012 元，学校倍率 1.10，分组倍率 1、2 分别预留 28、56 整积分。已知上界向上取整并限制在 1 至 1000，首次未知上界取默认预留，两者均以学生剩余额度为限（可为 0）。候选扣款低于或等于未取整上界时按原值扣款。高出不超过 `0.000000001` 积分时只扣到上界，高出更多则继续待核。原有教师定价能确定唯一金额时优先入账，例如 `estimated_unique_amount` 的 0.03602500007040 积分沿用教师价。

老师模型 Probe 支持 `chat_completions`、`responses`、`messages`、`embeddings`、`rerank`。每次请求固定先调用同一供应商的 `GET /v1/models`，按大小写不敏感的完整上游模型 ID 精确匹配目录条目。匹配条目的纯文本 `description` 直接写入建议配置的描述；`model_type`、`tags`、`supported_endpoint_types` 与 description 共同映射类别、输入/输出模态和固定能力。容量采用固定优先级：响应中明确命名的结构化字段最高，其次从 description 的“100 万令牌”“1M context”“128K 上下文”“最大输出 16K”等格式提取，再按具体模型族推断，最后使用 128K 上下文、128K 最大输入和 4K 最大输出。更具体的模型族规则先于通用规则，例如 `claude-sonnet-4-5` 不会误匹配 Claude 5，`glm-5` 使用 1000K/16K。之后按请求顺序执行所选真实端点。浏览器响应不包含上游响应 body，只返回各请求的 endpoint、path、HTTP 状态、耗时、截断标志、通用错误和标准化配置。已注册供应商只提交 `provider_id`，凭据不返回浏览器；手写 Key 不持久化。手写 Base URL 只允许公网 HTTP/HTTPS，不跟随重定向，并在连接阶段再次拒绝私网、localhost、链路本地和云元数据地址。单项上游响应最多读取 64 KiB；不把 usage、价格、Content-Length 或 `max_bytes` 当成容量。

```json
{
  "results": [
    {"endpoint":"models","path":"/v1/models","http_status":200,"duration_ms":31,"truncated":false,"limits":{"context_window":128000}},
    {"endpoint":"responses","path":"/v1/responses","http_status":200,"duration_ms":804,"truncated":false,"limits":{}}
  ],
  "configuration": {
    "description":"Model description",
    "category":"text",
    "capabilities":["reasoning","tool_calling"],
    "input_modalities":["text"],
    "output_modalities":["text"],
    "context_window":128000,
    "max_input_tokens":128000,
    "max_output_tokens":8192
  }
}
```

控制台顶部四节点是唯一的步骤导航，第一节点不提供“下一步”按钮；模型 ID 和名称完整后“基础配置”节点解锁。进入第二节点时先写入默认配置：描述使用显示名称与 model ID，类别为 `text`，输入/输出模态为 `text`，能力为空，上下文和最大输入为 `128K`，最大输出为 `4K`，常用模型为否，倍率为 `1.00x`。随后用 `/v1/models` 的真实 description、确定性元数据映射和 Probe 明确返回的字段覆盖默认值；测试完成自动关闭一键配置弹窗并回到第二节点，不展示上游响应正文。Binding 新增和编辑均使用 Portal 居中弹窗，不使用页面内固定定位面板。

### 8.3 代理与故障切换

- 保持协议原生 request/response、状态码、SSE 事件、multipart 文件和 WebSocket frame，不使用控制面 envelope。每类协议只选择同协议 adapter，不做跨协议 DTO 转换。
- `/v1/responses/compact` 是独立无状态 compact：网关不得裁剪返回 `output`，也不得解析或替换 opaque `encrypted_content`；Codex CLI 使用的 tools、reasoning、text、prompt cache 与 service tier 字段仅改写顶层 model。
- Responses WebSocket 的每个 `response.create` 单独受理。网关关联响应 ID，在对应终帧或断开后结算。北辰 Responses 同一连接只接受一笔在途生成。已完成响应的重复终帧会被过滤。无法唯一关联的业务帧仍走原协议错误。
- Realtime 的显式发起和服务器语音检测（VAD）发起都需要生成预留。空连接和仅收发 session、音频输入、转写等控制事件不创建预留。显式 `response.create` 在转发前准入；VAD 或空闲检测生成在上游 `response.created` 到达时准入，准入成功后才把该事件和随后的生成帧转给客户端。没有 VAD 活动或不存在可关联预留的 `response.*` 业务帧返回 `untracked_response` 并以 1011 关闭，不写账、不透传计费。北辰 Realtime 逐笔保留用量供查账。活动调用每 5 分钟续租。
- Videos 创建或 remix 成功后，账本或持久化调用终态保存新 ID、创建 Key、学生、项目、模型、线路和凭据。查询、内容下载和再次 remix 均回到原线路。视频状态与内容 GET 可省略请求正文和 Content-Type。
- OpenAI 和 Cohere 请求体中的公共 `model` 会替换为 Binding 的上游模型名；Gemini 的路径模型会替换为上游模型名，`batchEmbedContents.requests[*].model` 同步改写为 `models/{upstream_model_name}`。
- 候选 binding 按 `priority ASC, id ASC` 排序。
- 按候选次序推进，最多尝试三次。确定未连接且未派发时可切换同协议备用线路。普通供应商明确返回 HTTP `429` 时允许安全重试，优先下一线路，单线路保留限流重试。遵守 `Retry-After`；超过 5 秒或客户端剩余时限时保留上游限流响应。
- 可能已派发、北辰已返回响应、鉴权/参数错误或上游 `5xx` 时结束本次尝试，避免重复生成和重复扣账。
- 网关直接连接经解析检查的公网 IP，使用原供应商主机名校验 TLS。上游重定向会返回 502 `upstream_redirect`。响应正文连续 2 分钟读不到数据时中断。
- SSE 逐块转发并刷新。收到终帧或断流后才结算和释放并发。上游明确报错时，客户端收到原协议错误事件。已发送字节且缺终帧时，网关中断 HTTP 传输。开始发送前发现正文读取失败时返回 502。流式传输已经发出的字节始终来自同一线路。
- OpenAI Chat、Responses、Anthropic Messages 和 Gemini 的 HTTP 生成可根据首段正文识别误标的 JSON 或 SSE。首段不能识别时沿用响应头，原响应头和转发字节保持一致。正文末尾是完整的 SSE 数据时，连接正常结束即使缺空行也可观察，仍须核对各协议的终态。只有已确认的 SSE 响应使用 500 毫秒和 256 KiB 的补读硬上限；即使请求正文声明 `stream:false`，实际返回 SSE 也按该上限停止。已确认的非流式 JSON 生成请求和北辰资源类 HTTP 请求保留原有的取消宽限，以便完整正文到达后正常结算。Responses WebSocket 在客户端断开或生成超时时可在同样预算内观察已有调用的帧，读取阶段按分片扣减 256 KiB，单帧恰好等于上限仍可成功，超过上限即停止。断开后的观察只用于记录，上游正文关闭在后台收尾，终态写入不等待 Close 返回。
- 用量终态写入失败先重试原事务，再尝试项目原有的持久重放队列。两处都写不进去时，进程有空闲名额可暂存后重试。上述四种生成保留上游协议结果。缺失 Token 保持空值，显式零保留。Anthropic 的 `message_start.output_tokens` 仅作暂态，事件名只写在 `event: message_start` 时也同样处理，重复开始帧不能覆盖已确认输出；未收到 `message_delta` 或终态输出时保留 `terminal_usage_incomplete`。Gemini 缺少 `cachedContentTokenCount` 时不把缓存读写成零，保留 `cache_read_not_in_usage_metadata`。原因可通过现有用量查询的 `usage_reason` 查看。
- WebSocket 转发上游发送的合法关闭码和原因，传输异常使用 1011。上游明确以 401、403 或 429 拒绝派发时，该尝试保存原状态，调用记为 `upstream_failed`。
- 所有候选失败时，以目标协议的原生错误结构返回最后一个可解释错误，并附服务端 `request_id` 响应 Header；不得泄露供应商凭据或内部 URL。

### 8.4 协议错误

HTTPS 和请求体失败沿用网关协议错误形状。OpenAI 兼容接口返回 426 `https_required`、408 `request_body_timeout` 或 413 `request_body_too_large`。Anthropic 使用 `invalid_request_error` 和对应的原因，Gemini 依次使用 `FAILED_PRECONDITION`、`DEADLINE_EXCEEDED` 和 `RESOURCE_EXHAUSTED`，Cohere 使用 HTTP 状态与 `message`。临时上传目录不可写或空间不足时返回 503，OpenAI 兼容错误码为 `request_spool_unavailable`。在可用传输上，Gemini 查询参数 Key 仍会在鉴权前拒绝，网关先验证 Header Key 再读取需要处理的正文。

OpenAI-compatible 示例：

```json
{
  "error": {
    "message": "The requested model is not allowed for this API key.",
    "type": "invalid_request_error",
    "param": "model",
    "code": "model_not_allowed"
  }
}
```

Anthropic-compatible 示例：

```json
{
  "type": "error",
  "error": {
    "type": "permission_error",
    "message": "The requested model is not allowed for this API key."
  }
}
```

## 9. 用量与监控接口

### 学生月度用量

`GET /api/v1/student/usage?month=YYYY-MM` 使用北京时间账月。省略 `month` 时取本月。调用在受理时归入账月，之后补记仍更新原账月。需要学生身份，响应范围为当前学生在所属项目中的 Key。

| 位置 | 字段与类型 | 含义 |
| --- | --- | --- |
| `data` | `month: string`、`projects: array`、`models: array`、`totals: object` | `projects` 保留项目 → Key → 模型结构。`models` 按模型 ID 合并本人所有项目和 Key。 |
| `projects[]` | `project_id`、`project_name`、`quota`、`used`、`pending`、`available`、`in_flight_credits` 均为字符串，另有 `keys: array`、`calls: number` | `available` 为该学生在此项目内的个人余额。 |
| `projects[].keys[]` | `id`、`name`、`status`、`used`、`pending`、`in_flight_credits`、`available_effective`、`project_member_available` 均为字符串，另有 `models: array`、`calls: number`、`pending_calls: number`、`available?: string` | `available` 为旧 Key 月桶余额，无该月桶时省略。停用 Key 有该月已结算或零额调用、待核、在途占用或可汇总 Token 时仍显示。 |
| 两处模型数组项 | `id: string`、`name: string`、`credits: string`、`calls?: number` | 模型 ID 为公开模型标识，名称保留调用时记录的名称。保留原有 `calls` 口径和零值省略行为。 |
| `totals` | `credits: string`、`calls: number` | 所有可见 Key 的模型账本积分和次数汇总，范围与 `data.models` 一致。空数组返回 `[]`。 |

`calls` 来自月账本，包含已结算的正额与零额调用。金额先在服务端按十进制精确求和，返回字符串并至少保留三位小数，例如 `"0.00040000000000001"`。跨项目或跨 Key 显示同一模型时，可直接使用 `data.models` 中的汇总值。最近调用 `GET /api/v1/student/usage/recent?range=today|month|all` 是分页明细，包含不同结算状态。首屏返回 `range_start`、`range_end`；今天和本月分别固定首屏时的北京时间左闭右开区间，`next_cursor` 携带该区间，跨零点翻页仍查原范围。旧游标按其中的 `created_at` 重建首屏范围。明细 `credits` 仅在调用成功且结算完成时返回积分字符串；失败或未结算为 `null`，Token 证据仍独立返回。`tokens.input` 是普通净输入，缓存读写单列，不能拿原始 `input_tokens` 与净输入相加。缺项为 `null`，页面显示「未回报」。对比月度金额和次数时使用同一账月的 `totals` 与 `models`。

展示选定 Key 的有效可用积分时读取 `available_effective`。项目个人额度和项目总额度分别扣除已用与在途占用后，取较小值并以零为下限。`project_member_available` 等于所属项目条目的 `available`。字段描述有费用请求的积分条件。实际调用还要满足 Key 与模型状态、授权及并发等条件。全部项目的在途占用取各项目的 `in_flight_credits`，待核笔数与预留取 `totals` 的待核字段。

项目、Key、模型及 `totals` 还包含下列字段。

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `tokens` | 对象，`input`、`output`、`cache_read`、`cache_write`、`total` 每项为整数十进制字符串或 `null` | 输入为拆分后的净输入，已归类的缓存读写分别计入对应字段。分项返回已有证据的合计，无证据为 `null`，显式 0 为 `"0"`。已知总量可以包含无法分入四项的 Token。 |
| `completeness` | `"complete"`、`"partial"` 或 `"unknown"` | 全部样本的四项证据完整且与已报告总量相符时为 `complete`。有证据但存在缺项时为 `partial`。无可用证据时为 `unknown`。 |
| `token_coverage` | 对象，`calls`、`known_calls`、`complete_calls` 为整数，`unclassified_tokens` 为整数十进制字符串或 `null` | 样本包括已结算、待核以及另有 Token 证据的已结束调用。原始记录已清理的历史已结算调用也计入样本总数。`known_calls` 是有任一项 Token 证据的次数。`unclassified_tokens` 是已知总量中无法拆入四项的数量，无证据为 `null`。 |
| `cache_hit_rate` | 0 到 1 的数字或 `null` | 在净输入和缓存读均有证据、且两项之和大于零的同一批样本中，以总缓存读除以总净输入加总缓存读。无样本时为 `null`。 |
| `cache_hit_coverage` | 对象，`sample_calls` 为整数，`cache_read_tokens`、`input_with_cache_read_tokens` 为整数十进制字符串或 `null` | 命中率的样本数、分子及分母。可与 `token_coverage.calls` 对比覆盖情况。无样本时分子和分母为 `null`。 |
| `pending_review_calls`、`pending_review_credits` | 整数、十进制字符串 | 本账月北辰 `pending_review` 的调用笔数及预留积分合计。预留金额会随核账进度更新，核账完成后退出待核统计。 |
| `legacy_aggregate_gap`、`legacy_aggregate_gap_note` | 十进制字符串、说明或 `null` | 成员桶已用总额减去可归属逐笔（月账本）金额的只读差额。历史迁移删除了明细而桶保留金额时为正，说明为「历史汇总缺明细」；逐笔明细高于桶时为负并提示核对。零差额省略说明。该字段只读，不参与扣款、额度或待核判断。 |

项目和 Key 的 `in_flight_credits` 与旧字段 `pending` 等值，均为受理时在月桶里的在途占用。`available` 沿用额度扣除已用和在途占用的口径。Key 的 `pending_calls` 是 `pending_review_calls` 的兼容别名。项目与 Key 的旧布尔字段 `pending_review` 在有待核调用时为 `true`，无待核调用时省略。待核积分可能为零，此时仍以笔数判断是否有待核调用。

### 教师按学生用量

教师在控制台「学生用量」`/teacher/student-usage` 查看每位学生的用量，并展开项目、Key 和模型。两个接口均校验教师登录及当前账号状态，返回 `Cache-Control: private, no-store`。查询只能读取账本和用量证据。

| 路由 | 查询参数 |
| --- | --- |
| `GET /api/v1/teacher/usage/students` | `month=YYYY-MM`，`project_id`，`search`（128 字以内，按姓名或邮箱做大小写无关的文字包含匹配），`page`（默认 1），`page_size`（默认 20，最大 100），`sort=credits\|calls\|tokens`（默认 `credits`），`order=asc\|desc`（默认 `desc`）。 |
| `GET /api/v1/teacher/usage/students/{user_id}` | `month=YYYY-MM`，`project_id`。 |
| `GET /api/v1/teacher/usage/students/{user_id}/calls` | `month=YYYY-MM`，`project_id`，必填 `key_id`、`model_id`，`limit`（默认 20，最大 100），`cursor`。按学生、Key、模型和同一账月只读分页逐笔调用。 |

省略账月时取北京时间本月，省略项目时取所有项目。调用受理时存下的 `user_id` 和账月决定历史归属。停用学生、移出项目或历史 Key 缺少当前资料时，仍按保存的归属统计。项目数和 Key 数只计所选范围内有已结算、零额、待核或可汇总 Token 的项目和 Key。列表先筛选并按原始数值排序，同值按 `user_id` 排序，Token 未知的行排在最后。`total` 是筛选后的总人数，超过末页返回空 `items` 并保留该人数。

教师学生行的 `legacy_aggregate_gap` 与学生项目口径相同，按该学生所选月份全部项目汇总；`legacy_aggregate_gap_note` 给出「历史汇总缺明细」或逐笔高于桶的提示。它是只读差额，不改变已扣积分、次数、排序或待核统计。

列表成功响应示例

```json
{
  "data": {
    "month": "2025-01",
    "items": [{
      "user_id": "018a0000-0000-7000-8000-000000000001",
      "user_name": "学生甲",
      "user_email": "student@example.test",
      "project_count": 2,
      "key_count": 4,
      "credits": "0.70000000000000007",
      "calls": 8,
      "zero_cost_calls": 1,
      "total_tokens": "1110",
      "completeness": "partial",
      "pending_review_calls": 1,
      "pending_review_credits": "7.000",
      "last_call_at": "2025-01-31T16:00:01Z"
    }],
    "page": 1,
    "page_size": 20,
    "total": 1,
    "unattributed_upstream": {
      "rows": 4,
      "debit_rows": 3,
      "balance_debit": "0.000000000000000003"
    }
  },
  "request_id": "example"
}
```

- `calls` 是已结算调用数，包含扣费调用及 `zero_cost_calls`。待核笔数和预留积分由 `pending_review_*` 提供。积分保留实际精度并至少显示三位小数。
- `total_tokens` 是已知 Token 合计，无证据时为 `null`。最近调用时间是纳入统计的逐笔记录里最晚的 `created_at`，仅存月账本时为 `null`。账号资料缺失时显示历史姓名和 `user_email: null`。
- `unattributed_upstream` 按上游 `occurred_at` 取同一北京时间账月的**全校**已归档数据，独立于项目、搜索、排序和分页。 `rows` 为暂无可核验学生归属的归档笔数。已核验回执只确认对应的流水行。缺回执时，无冲突的响应编号和派发快照必须能唯一定位一条归档流水。 `debit_rows` 为有可确认的余额扣款笔数，`balance_debit` 为余额单位的十进制合计，无扣款证据时为 `null`。已确认余额扣款为零也计入 `debit_rows`。
- 列表按账月及所选项目在服务端复用最多 5 秒的快照。学生汇总和全校未归属金额来自同一次读库快照，搜索、排序和翻页可复用快照。超过 10000 名学生的范围由数据库直接精确分页。明细实时读取，列表与明细刷新时间可相差一个缓存窗口。列表读库超过 3 秒返回 `503 DEPENDENCY_UNAVAILABLE`。

明细返回 `data.user_id`、`data.user_name`、`data.user_email`、`month`、`totals`、`projects[].keys[].models[]`、`models[]`，各层提供 `zero_cost_calls`。 `projects[].used` 和 `keys[].used` 取同一范围的月账本合计。额度、在途占用及 `available` 按历史账月的额度桶读取。缺少当前 Key 资料时，使用快照名称及 `status: "unknown"`。接口返回 Key 标识、名称和状态等报表字段。

明细还返回 `historical_turns[]`。教师可以按学生和项目读取超过调用保留期的历史轮次；该归档不随账月筛选，每行以 `started_at` 显示原轮次时间，最多 500 行。每行包含 `root_prompt`、`credits`、`prompt_tokens`、`completion_tokens`、`total_tokens`、`project_id`、`user_id`、`api_key_id`、`history_read_only: true`、`history_scope_unknown: true`、历史 `call_count` 和当前 `linked_call_count`。这些行与所选账月的账单汇总、现存 Key/模型和逐笔调用并列展示，不伪造已清理的调用。读取这类提示词同样先提交 `prompt_access_audits`，审计类型为 `teacher_history`。教师访问导师专用轮次接口仍返回 `403`；教师通过 `/teacher/usage/students/{user_id}` 的详情读取同一历史内容。

教师逐笔接口按 `created_at` 和调用 ID 倒序返回 `items`、`next_cursor`。每项返回结算积分 `charged_credits`、待核预留 `pending_credits`、`tokens` 净输入/输出/缓存读/缓存写/已知总量，以及回执中的 `base_credits`、`school_multiplier`、`actual_cost`、`amount_source` 和补记标记。失败或未结算调用的 `charged_credits` 为 `null`；缺少 Token 或金额依据也为 `null`。读取有服务端超时且不影响学生列表；教师接口均使用 `Cache-Control: private, no-store`。

无登录凭证时返回 `401 AUTHENTICATION_REQUIRED`，非教师和停用账户返回 403。无效月份、UUID、分页值或枚举返回 `400 VALIDATION_ERROR`。明细范围内无用量返回 `404 RESOURCE_NOT_FOUND`，读库异常返回 `503 DEPENDENCY_UNAVAILABLE`。

### 学生单笔回执

学生使用 `GET /api/v1/student/usage/calls/{request_id}` 查自己的一笔北辰消费。请求编号取自学校网关响应头 `X-Request-ID`。编号为 1 至 128 个 ASCII 字母、数字或 `- _ . : ~`；不接受 `/`、反斜杠、NUL、空白、单独 `.`/`..` 或重复请求头。网关收到不安全或重复的请求头时生成新的可查询编号，并只回写一个平台编号；上游同名响应头不会覆盖或追加。金额以十进制字符串返回，缺失值为 `null`。

| 字段 | 含义 |
| --- | --- |
| `base_credits`、`base_source` | 基础积分及依据。来源标记区分网关用量与报价、官方用量与报价、按官方实扣折算和历史账目。 |
| `school_multiplier`、`charged_credits` | 请求发出时确定的学校系数和学生实际用掉的积分。由学校接管的四条北辰渠道在新请求上使用 1.10。其他凭据及历史派发保留原系数。 |
| `actual_cost`、`receipt_applied` | 能关联的北辰原始实扣，以及本次是否依据回执完成补记。1 个北辰余额单位折合 1 元人民币或 100 个基础积分。 |
| `request_id`、`model_id`、`channel`、`billing_state` | 请求归属和当前结算状态。 |
| `model_name`、`created_at` | 调用时的模型名称和 UTC RFC3339 请求创建时间，均为字符串。 |
| `input_tokens`、`output_tokens`、`cache_read_tokens`、`cache_write_tokens`、`total_tokens` | 与月度接口相同的本地逐笔拆分口径，已知值为整数十进制字符串，缺项为 `null`。 |
| `usage_state`、`usage_reason` | 网关记录的 Token 证据状态及缺项原因。无状态时省略 `usage_state`，无原因时 `usage_reason` 为 `null`。 |

匿名返回 401，其他身份返回 403。在本人范围内找不到唯一、可读的北辰调用时统一返回 404，包含本人请求编号重用、他人的调用和其他供应商的调用。

学生控制台金额区使用 `charged_credits`、`pending_credits` 和结算状态。请求编号、模型、时间与 Token 明细用于定位调用。

### 项目用量与监控

教师使用 `PATCH /api/v1/teacher/projects/{project_id}/members/{user_id}/monthly-credit-quota`，导师使用 `PATCH /api/v1/mentor/api-keys/{api_key_id}/monthly-credit-quota` 调整负责项目内学生的项目月额度。两者要求 `month`、`expected_monthly_credits` 和 `monthly_credits`，支持 `quota_change_reason` 和 `increase_only`，成功返回 204。账月或原额度已变化返回 `409 INVALID_STATE_TRANSITION`。原额度冲突会附带 `error.details.current_monthly_credits`。成员新额度低于精确已扣、在途和待核预留之和时返回 `400 VALIDATION_ERROR`，项目额度不足以覆盖各成员承诺时返回 `409 PROJECT_QUOTA_ALLOCATION_EXCEEDED`。学生用完当月个人额度后，新网关请求返回 `member_quota_exceeded`。已发出的请求按实际用量结算。

项目及成员报表的 `in_flight_credits` 和 `pending_review_credits` 都返回以积分计的十进制字符串。在途预留取月桶，待核预留汇总正式待核调用的整积分。`pending` 为两者之和。`pending_review_calls` 只计 `beichen_state=pending_review`，`pending_review` 表示其笔数大于零，预留为零的待核调用也计入笔数。待核调用的总 Token 都有记录时，`pending_review_tokens` 返回整数十进制字符串，缺少记录或无待核时为 `null`。`beichen_unmatched_calls` 单独描述回执匹配状态。

教师项目用量、项目监控和导师项目用量在 `members[].keys[]` 中返回 `pending_review_credits`，以积分计的十进制字符串，按项目、账月、成员及 Key 归集。没有待核调用时金额为 `"0.000"`，有待核调用但预留为零时同时返回 `pending_review: true` 和 `pending_review_credits: "0.000"`。

项目 `spendable` 为额度扣减已扣（含小数余数）、在途和待核预留后的余额，最低为零。`available` 表示尚可分配的额度，成员 `available` 表示个人使用余额与项目 `spendable` 的较小值。成员的 `student_status` 为 `active`、`disabled` 或 `historical`，`is_student` 标记目前可调额的学生资格。停用学生仍占用已分配额度。历史月读取该月的月桶和加入时间，保留确有当月账务证据的成员。

例如，某项目额度为 `"20.000"`，精确已扣 `"1.2504"`，在途预留 `"0.200"`，且只有一笔待核预留 10 积分。项目报表返回 `pending_review_credits: "10.000"`、`pending: "10.200"`、`spendable: "8.5496"`。同一笔调用的待核预留也计入所属成员的报表。若已分配额度和成员承诺没有抬高项目下限，项目调额的 `error.details.minimum` 为 `"11.451"`。这笔已扣和两类预留若都属于同一成员，其额度也至少要覆盖这 `"11.451"` 积分。

导师使用 `GET /api/v1/mentor/projects/{project_id}/usage` 查看项目额度分配、成员 Key 进度与实际开销。`GET /api/v1/mentor/call-logs`、`GET /api/v1/mentor/call-turns` 和 `GET /api/v1/mentor/input-monitor` 使用游标分页与项目范围授权。

三个列表显式传入 `project_id` 时必须先验证当前导师的项目指派。未负责该项目返回 `403 FORBIDDEN`，不会用 `200` 空列表代替，也不会写入零结果提示词审计。未传 `project_id` 时仍只返回当前导师负责项目的数据。

调用轮次详情 `GET /api/v1/mentor/call-turns/{turn_id}` 只返回与该轮次学生、项目和 Key 一致的调用。逐笔输入详情 `GET /api/v1/mentor/input-monitor/{call_id}` 使用调用记录的归属核对输入记录。导师缺少负责项目的权限或在该范围内找不到详情时返回 `404`。逐笔输入列表返回预览，详情返回全文。轮次列表和详情保留原有的 `root_prompt` 字段。

超出调用保留期后仍有轮次快照的历史记录继续进入导师列表和详情，响应带 `history_read_only: true`、`history_scope_unknown: true`。`root_prompt`、`credits` 和 Token 来自原轮次快照，`call_count` 为历史总数，`linked_call_count` 为当前仍能关联的调用数。此类记录不伪造调用明细；教师按项目、学生、Key、时间筛选时仍可读取。没有当前调用且没有历史快照的轮次详情返回 `404`。轮次列表、轮次详情和逐笔输入详情读取提示词时仍先提交 `prompt_access_audits`；拒绝的列表筛选不写空审计。

轮次和逐笔输入的列表、详情均先提交持久访问审计，再返回提示词。审计写入失败时返回 `500 INTERNAL_ERROR`。这些响应使用 `Cache-Control: no-store`。

教师报表 `project-spend` 与 `project-budgets` 支持 `month`、`organization_id` 和 `q`。成功行仍在 `data` 中。个别项目无法读取时返回 HTTP 200，`meta.partial=true`，`meta.errors` 逐项给出 `project_id`、`project_name`、`code`、`message`。所选月结束后才创建且没有当月账目的项目不纳入该月，已有项目缺账在列表中显式标记，单项目查询返回 404。网关拒绝额度时返回 429。

教师项目监控用 `charged`、`quota` 和 `spendable` 展示同一账月的已扣、总额度和可用积分。学生月度小计只汇总本次成功读取的项目，部分失败时显示覆盖提示。保留字段 `free_models` 提供模型和零额入账次数，逐笔价格及零额原因由逐笔证据确认。

## 10. 明确排除项

- 不实现账户储值、RPM、Token 限制或通知中心。
- 不提供资源删除接口。
- 不代理 Files、Uploads、Batches、Fine-tuning 或 Assistants/Threads 等有状态资源 API；这些接口没有可在每个请求中稳定取得的公开 model，若未来纳入必须新增资源 ID 到 Binding 的完整归属状态与授权契约，不能按默认 Binding 猜测上游。
- 不提供旧路由兼容层、别名、双写或 internal usage/monitor 路由。

## 10. 官方 Web 控制台消费约定

仓库内 `frontend/` 是上述契约的官方 Vue 客户端。Vercel 项目的 Root Directory 为 `frontend`，生产页面使用 `https://www.lyn91r.cn`，并通过 `VITE_API_BASE_URL=https://api.lyn91r.cn` 调用 API；`frontend/vercel.json` 将 Vue Router history 路由统一回退到 `/index.html`，因此 `/login`、`/teacher/...` 等前端路由支持直接访问和刷新。本地 Vite 仍使用 `/api` 与 `/v1` 代理。生产 API 由 Cloudflare Tunnel 暴露为 `https://api.lyn91r.cn`，Tunnel Service 指向内部 `http://backend:8080`；cloudflared 通过生产 `edge` 网络直接访问 backend 并连接 Cloudflare edge，不改变公开路由或 HTTP 契约。控制面 CORS 只允许正式前端 Origin，并允许 credentials、Authorization、Content-Type 和 Last-Event-ID；Realtime WebSocket 同样校验正式前端 Origin。

- access token 只保存在 Pinia 内存中，不写入 localStorage、sessionStorage 或 URL。
- refresh token 由 HttpOnly Cookie 管理。工作区请求共享一次 refresh，多标签页在浏览器支持时也会串行更新会话 Cookie。遇到 `409` 或暂时依赖故障时，当前请求显示失败，已打开的工作区保留。
- 公开登录、注册、找回和教师激活页面直接显示。工作区进入时可从 Cookie 恢复登录。自动刷新会同步用户和身份，发现账号或身份变更时终止旧请求并重新进入工作区。
- 当前用户与角色以 `/api/v1/me`/session 响应为准，路由守卫不能替代服务端权限校验。
- 工作区路由使用全局唯一的技术名称，中文页面标题存放在独立的路由元数据中；导师与老师均可使用“项目管理”标题，但 `/mentor/projects` 与 `/teacher/projects` 必须同时保留独立路由记录。
- 官方 API client 对控制面 GET 与写请求维护仅存在于内存的活动计数：GET 活动只驱动全局不占布局的顶部进度条，学生、导师、老师页面及候选弹窗通过局部 `LoadingRegion` 在自身内容区域显示骨架；刷新保留已渲染数据，写请求显示提交状态并由具体操作按钮阻止重复提交。计数必须在成功、结构化错误、网络错误和 `401` refresh 重试后清零；该 UI 状态不改变请求、响应 envelope、鉴权或错误处理契约。
- 页面切换、弹层、状态和加载反馈遵循 `prefers-reduced-motion`；关闭位移、缩放、旋转和 shimmer 后仍必须保留文字、禁用态与 `aria-busy` 等可访问状态。
- 老师模型卡片将 `status=pending_configuration` 且 `route_ready=true` 的模型展示为“已就绪”；`route_ready` 只作为权威派生条件，不再重复渲染为卡片小泡泡。该展示映射不修改 API 返回的模型状态，启用/停用仍遵循模型状态契约。
- `/api/v1/events` 使用带 `Authorization` Header 的 fetch streaming，不使用原生 EventSource；收到状态事件后重新获取 REST 权威数据。
- API Key 明文只在本人查看、领取或重置时显示和复制，关闭后不写入浏览器持久存储。
- 老师控制台不提供项目成员和 ACTIVE Key 浏览入口，前端不得扩大服务端可见范围。
