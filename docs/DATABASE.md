# Nebula 数据库设计

## 1. 文档范围

入口安全改动沿用现有表和密文格式。API Key 认证对每个已配置的 pepper 计算一个 HMAC，并通过现有唯一索引查找 `api_keys.key_hash`，原 Key ID、状态、版本、白名单和额度照常校验。AES-256-GCM 先用写入密钥尝试解密，再试另一个已配置密钥。供应商材料与学生 Key 沿用不同的关联数据。旧 Key 的 `key_ciphertext` 可为空，网关仍可通过旧哈希验证它。

`scripts/wipe-gateway-call-history.sh` 默认在 PostgreSQL 的可重复读、只读事务中预览。显式传入 `--yes` 后，在同一写事务锁住额度、账本及调用表，复查在途调用、未完成的派发或终态任务、北辰待核、未释放额度和项目／学生／Key 的精确金额差额。清理仅选中已完结、无扣款和用量证据的非北辰失败调用，按调用 ID 删除关联输入和尝试。轮次内含保留记录时整轮保留。月度聚合、额度桶、已扣及零额成功调用、北辰回执与凭据保持可查。具体步骤见 [安全清理调用历史](TESTING_AND_TROUBLESHOOTING.md#安全清理调用历史)。

迁移按文件名顺序登记在 `schema_migrations`。0.28.6 基线的文件编号在 `0035` 和 `0037` 之间有历史空档。0.29.0 在 `0071` 后新增 `0072_beichen_channel_identity.sql`；`0073` 为 Key 生命周期，本修复轮新增 `0074_beichen_receipt_cap.sql` 与 `0075_beichen_archive_backoff.sql`。

迁移 `0078_migration_checksums.sql` 要求 `schema_migrations.checksum_sha256` 保存 64 位小写 SHA-256。校验输入把 CRLF 统一为 LF，使 Windows 与 Linux 上同一份 SQL 的校验值一致。第一次升级会给已登记且仍存在于发布包中的旧迁移补录当前包的校验值。旧历史只有文件名，这次补录无法追溯当年实际执行的文件内容。以后如需改数据库，新增编号的迁移。校验值缺失或不同会阻断迁移和新版后端就绪。

迁移 `0085_auth_audits.sql` 新增 `auth_audits`。每行记录 UUIDv7、发生时间、`login/password_reset/teacher_activation` 事件、成功或失败、用户、规范化邮箱、身份、失败码和请求编号。失败行必须有 `failure_code`，成功行必须为空。表不保存密码、验证码、JWT、refresh token 或 API Key。登录成功和失败在认证服务内写入；密码重置和教师激活与各自状态更新处于同一事务，审计写入失败会回滚状态更新。

生产由 `scripts/provision-database-role.sh` 的 `provision_database_runtime_role` 幂等创建或刷新独立运行角色。该角色只能连接数据库、使用 public schema、读写业务表和序列，不能创建表或其他 schema 对象，也不能写 `schema_migrations`。管理 DSN 只用于迁移、恢复点和角色初始化；运行、维护和目录 worker 使用 `DATABASE_RUNTIME_URL`。脚本只授予权限，不删除、替换或迁移现有数据。

迁移程序在一条 PostgreSQL 专用连接上持有会话锁。读取版本、执行各自的事务、登记版本和释放锁都经该连接。单份 SQL 与该份版本记录一起提交。若后续文件失败，先前已提交的迁移仍留在数据库中。迁移程序遇到当前发布不认识的已登记版本会退出。后端只读核验本包要求的版本，应用回滚对更高的数据库版本另做兼容性审批。

学生北辰逐笔回执通过迁移 0038 新增的 `gateway_calls (user_id, request_id)` 索引定位。查询同时核对调用用户和 API Key 所有者，在本人范围最多读取两个候选，同编号有歧义时返回 404。精确扣分来自 `gateway_calls.beichen_credit_exact`，上游实扣和应用标记取关联的 `beichen_call_receipts`。查询只读。

迁移 0039 在每笔北辰请求上保存发出时的学校系数、基础积分和计价依据，旧调用沿用原规则。上游流水保存原始实扣。学生月度额度和实际用量分别记录，教师直接分配的个人额度优先于后续 Key 审批的默认值。

迁移 0040 将官网的阶梯和缓存报价与对应的 Key、采样时间及报价版本关联。迁移 0041 记录学校管理的渠道、北辰使用明细和扫描位置。服务器重启后从已保存的位置继续，尚未能与学校请求匹配的明细也能独立留存。

教师逐笔对账按 `beichen_upstream_usage_rows.occurred_at` 选北京时间账日。供应商更正后的实扣来自这张归档表。无歧义的派发身份允许读取既有校内账务及待入账状态。学生已扣取已结账的精确学生积分，旧账可读精确扣分或整毫积分。基础积分先取原列和合法的 `pricing_detail.base_credits`，再按有证据的完整校内金额和原倍率反推。封顶后的学生扣分只有能确认未封顶时才可作反推依据。缺证关闭保留基础积分为空。差额要求核实正式回执和两侧金额。网页报价与流水进度仍取当前授权版本。

额度审批、项目/Key 调额与撤销必须同时锁定项目、Key 和当月 bucket。额度字段、bucket 与不可变审计在同一事务中提交。维护服务启动时及每分钟预建 bucket，并恢复租约过期超过 15 分钟的 pending 调用。分钟恢复与小时维护各自使用 PostgreSQL 会话锁。

成员级零额调用从 `monthly_usage_cube` 按 `(project_id, month, user_id, model_id)` 汇总 `zero_cost_count` 生成 `members[].free_models`，再按模型求和生成项目级 `free_models`。历史零价调用和北辰以零积分入账的调用均可计入。聚合只表示零额入账次数，逐笔价格、北辰实扣及关闭原因按原记录核对。

本文档定义 Nebula 首期 PostgreSQL 持久化契约，与 `internal/infrastructure/db/ent/schema` 和控制面事务实现对应。仓库提供显式 `cmd/migrate` 初始化入口，服务启动不自动迁移；Docker 本地环境通过一次性 `migrate` service 执行同一入口，成功退出后 backend 才启动。项目不迁移参考项目历史数据。

设计依据来自参考项目真实 Alembic Migration、SQLAlchemy Model、Controller、Schema 与网关路由。新系统是 greenfield replatforming，不兼容旧表结构。

## 2. 全局约束

| 项目 | 约束 |
| --- | --- |
| 数据库 | PostgreSQL |
| ORM | Ent |
| 主键 | 应用侧生成 UUIDv7 |
| 表名 | snake_case，无 `nebula_` 前缀 |
| 时间 | `timestamptz`，应用和数据库统一使用 UTC |
| 大小写不敏感文本 | PostgreSQL `citext`；未来迁移必须先启用 `citext` extension |
| 删除策略 | 首期资源不提供删除 API；外键使用 `RESTRICT`，资源通过状态启用或停用 |
| 软删除 | 不使用 `deleted_at` |
| 凭据 | 用户密码保存强密码哈希。供应商凭据加密保存。学生 API Key 保存带 pepper 的哈希和加密密文 |

系统创建项目/Key 月度 credit bucket、调用日志、月度用量聚合、输入监控与治理审计表；余额、RPM、Token 限制、模型市场价格、通知和智能路由不在本期范围。验证码、refresh session、老师邀请令牌和 SSE 事件存放在 Redis。教师待激活账号的邮箱预留截止时间写入 PostgreSQL。

老师模型向导的默认基础配置和一键配置结果属于保存前的客户端状态，不新增草稿表。一键配置使用的手写 Key、供应商 `/v1/models` 响应和真实端点响应均不持久化；只有老师点击“保存基础配置”后，标准化字段才写入 `models`。Matrix 候选与供应商 Probe 共用同一套确定性映射：原始纯文本 `description` 直接作为模型说明，容量按结构化字段、description 明确值、模型族规则、全局默认的优先级得到；推导结果本身不新增持久化字段。

## 3. 枚举

| 枚举 | 值 |
| --- | --- |
| `user_role` | `student`, `mentor`, `teacher` |
| `user_status` | `pending_invite`, `active`, `disabled` |
| `resource_status` | `active`, `inactive` |
| `mentor_project_application_status` | `pending`, `approved`, `rejected`, `cancelled` |
| `model_category` | `text`, `image`, `audio`, `video`, `multimodal`, `embedding`, `rerank` |
| `model_status` | `pending_configuration`, `active`, `inactive` |
| `model_binding_adapter` | `openai_compatible`, `openai_responses`, `openai_embeddings`, `openai_images`, `openai_audio`, `openai_video`, `openai_realtime`, `openai_moderations`, `anthropic`, `cohere_rerank_v2`, `google_gemini_v1beta` |
| `api_key_status` | `pending_mentor`, `pending_teacher`, `approved`, `active`, `rejected`, `inactive` |
| `api_key_audit_action` | `mentor_approved`, `mentor_rejected`, `teacher_approved`, `teacher_rejected`, `mentor_revoked`, `mentor_deactivated`, `mentor_activated`, `student_withdrawn`, `student_claimed`, `student_regenerated`, `student_model_added`, `student_model_removed` |

## 4. 表结构

除特别说明外，所有 `id` 均为非空 UUIDv7 主键，`created_at` 和 `updated_at` 均为非空 `timestamptz`。

### 4.1 `users`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键，不可变 |
| `name` | varchar(64) | 否 | - | 非空字符串 |
| `email` | citext | 否 | - | 最大 254 字符，全局唯一 |
| `password_hash` | varchar(255) | 否 | - | 密码哈希，敏感字段 |
| `auth_version` | bigint | 否 | 0 | 非负。改密、邀请签发与激活、已释放占位账号转为学生时递增 |
| `role` | enum | 否 | - | `student/mentor/teacher`。已释放的 `pending_invite` 教师占位允许经学生验证码注册转为 `student` |
| `status` | enum | 否 | `active` | `pending_invite/active/disabled` |
| `teacher_invite_expires_at` | timestamptz | 是 | NULL | 邮箱预留截止时间。仅 `role=teacher` 且 `status=pending_invite` 时可设置 |
| `created_at` | timestamptz | 否 | 当前时间 | 不可变 |
| `updated_at` | timestamptz | 否 | 当前时间 | 更新时刷新 |

索引：唯一索引 `email`；普通索引 `(role, status)`。

学生可公开注册，创建后为 `active`。老师可为学生授予导师档案。一旦同邮箱用户已经存在，引导程序保留现有账号资料和认证版本。首个老师可由运行环境初始化，后续老师由邀请创建，待激活为 `pending_invite`。

`0077` 为已有账号设置 `auth_version=0`。成功改密在 PostgreSQL 同一条条件更新中修改密码哈希并递增版本。建立和续期会话期间持有账号行的共享锁，和改密更新按先后顺序完成。登录挑战、refresh 记录和 access token 必须匹配当前版本。旧 Redis 会话记录自然到期。

`0084_teacher_invitation_lease.sql` 新增邮箱预留截止时间及状态约束。重发时递增账号版本并更新截止时间。激活按账号、邮箱、待激活状态、截止时间和版本进行条件更新，成功时清空预留并写入密码。发送失败仅释放本次签发对应的版本。超时或已释放的占位可在同一事务经验证码转为学生并创建学生档案，保留原账号编号和记录创建时间。升级时旧邀请缺少对应版本，旧占位自动释放，需继续激活教师身份时可用原入口重发。

### 4.2 `organizations`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键 |
| `name` | citext | 否 | - | 最大 128 字符，全局唯一 |
| `description` | varchar(1024) | 是 | NULL | 组织说明 |
| `status` | enum | 否 | `active` | `active/inactive` |
| `created_at` | timestamptz | 否 | 当前时间 | 不可变 |
| `updated_at` | timestamptz | 否 | 当前时间 | 更新时刷新 |

索引：唯一索引 `name`；普通索引 `status`。不保存组织编码。

### 4.3 `organization_members`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键 |
| `organization_id` | uuid | 否 | - | FK -> `organizations.id` |
| `user_id` | uuid | 否 | - | FK -> `users.id` |
| `created_at` | timestamptz | 否 | 当前时间 | 加入时间 |

索引：唯一索引 `(organization_id, user_id)`；普通索引 `user_id`。

该表保存组织成员关系。导师权限还依赖活跃的导师档案和单独的项目指派。老师拥有平台级权限。

### 4.4 `projects`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键 |
| `organization_id` | uuid | 否 | - | FK -> `organizations.id`，不可变 |
| `name` | citext | 否 | - | 最大 128 字符，同组织内唯一 |
| `description` | varchar(1024) | 是 | NULL | 项目说明 |
| `status` | enum | 否 | `active` | `active/inactive` |
| `created_at` | timestamptz | 否 | 当前时间 | 不可变 |
| `updated_at` | timestamptz | 否 | 当前时间 | 更新时刷新 |

索引：唯一索引 `(organization_id, name)`；普通索引 `(organization_id, status)`。不保存项目编码、类型、owner 或预算。

### 4.5 `project_members`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键 |
| `project_id` | uuid | 否 | - | FK -> `projects.id` |
| `user_id` | uuid | 否 | - | FK -> `users.id` |
| `created_at` | timestamptz | 否 | 当前时间 | 加入时间 |

索引：唯一索引 `(project_id, user_id)`；普通索引 `user_id`。

该表保存项目成员、学生额度和已有项目数据。课题导师的审批和调用读取由 `project_mentor_assignments` 决定。

#### `project_mentor_assignments`

迁移 `0077` 创建此表。复合主键 `(project_id,user_id)` 指向 `projects` 和 `users`，并建立 `user_id` 索引。 `created_at` 为必填的指派时间，默认当前时间。`active_project_mentors` 只纳入同时具备当前组织成员关系、启用账号和启用导师档案的指派。

旧库有明确批准时间且匹配现有成员行的指派会自动保留。旧版直接指派缺少独立审计，回填根据导师档案时间、成员记录、学生额度、历史 Key 及其审批时间识别。无法证明是导师指派的旧成员行继续作为学生历史保留。移除导师只删除指派，项目成员、Key、额度和账务事实继续有效。

### 4.6 `mentor_project_applications`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键 |
| `project_id` | uuid | 否 | - | FK -> `projects.id` |
| `mentor_id` | uuid | 否 | - | FK -> `users.id`，必须为导师 |
| `status` | enum | 否 | `pending` | `pending/approved/rejected/cancelled` |
| `reviewed_by` | uuid | 是 | NULL | FK -> `users.id`，审核老师 |
| `review_comment` | varchar(1000) | 是 | NULL | 审核意见；驳回时必填 |
| `reviewed_at` | timestamptz | 是 | NULL | 审核时间 |
| `created_at` | timestamptz | 否 | 当前时间 | 申请时间 |

索引：同一 `(project_id, mentor_id)` 最多一个 `pending` 申请的部分唯一索引；普通索引 `(status, created_at)`、`(mentor_id, created_at)`。

老师批准时，事务锁定目标项目与组织，核验导师在该组织的独立指派和有效档案，按待审状态更新申请并幂等写入组织成员与项目指派。教师可直接在启用组织的启用项目中完成首次指派，已有待审申请在同一事务中办结。历史申请保留供查阅。

### 4.7 `providers`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键 |
| `name` | citext | 否 | - | 最大 128 字符，全局唯一 |
| `base_url` | varchar(2048) | 否 | - | 上游基础 URL |
| `status` | enum | 否 | `active` | `active/inactive` |
| `created_at` | timestamptz | 否 | 当前时间 | 不可变 |
| `updated_at` | timestamptz | 否 | 当前时间 | 更新时刷新 |

索引：唯一索引 `name`；普通索引 `status`。不保存接口类型、超时、自定义 Header JSON。

迁移 0008 已将加密凭据移至 `provider_credentials`，一条供应商记录可以暂时没有凭据。迁移 0037 仅在缺少控制台能识别的北辰记录时，插入名称为「北辰」、地址为 `https://api.beichenapi.com` 的启用行。同名已被占用时给新行加数字后缀。已有北辰按地址识别并保留其名称、状态、凭据与绑定。该迁移不创建凭据、模型、绑定或账单。

迁移 `0067_beichen_credential_retired_at.sql` 为 `provider_credentials` 增加可空的 `retired_at timestamptz`。已有停用渠道用迁移时的 `updated_at` 回填。停用北辰渠道时记录时间，重新启用时清空，改名、分组和采价配置不会改写停用时间。`updated_at` 继续用于价格和回执版本。区间对账要求渠道同步至 `retired_at` 所在的北京时间账日，包含停用当天。

学校维护 HTTPS 的服务器证书和私钥存于学校 Docker 的 `maintenance-tls` 命名卷，私钥目录仅由运行后端的用户读写。它们不存入业务数据库，供应商凭据仍使用原有加密存储。

0.13.0 的 HTTPS 控制台复用现有服务器证书、用户和供应商凭据记录。学校前端静态文件服务不访问证书卷或业务数据库。

0.11.0 的证书通知只读查找现有激活用户；绑定邮箱仍取自 `users.email`。Redis 以到期键记录一次通知申请，24 小时内抑制重复发送。此功能不更改账号、凭据、证书或学生用量。

### 4.8 `models`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 内部主键 |
| `model_id` | citext | 否 | - | 最大 256 字符，对外模型 ID，全局唯一 |
| `display_name` | varchar(256) | 否 | - | 展示名 |
| `description` | varchar(2048) | 是 | NULL | 模型说明 |
| `category` | enum | 否 | `text` | 模型类别 |
| `capabilities` | jsonb string[] | 否 | `[]` | 能力标识集合 |
| `input_modalities` | jsonb string[] | 否 | `[]` | 输入模态集合 |
| `output_modalities` | jsonb string[] | 否 | `[]` | 输出模态集合 |
| `context_window` | integer | 是 | NULL | 正整数 |
| `max_input_tokens` | integer | 是 | NULL | 正整数；模型容量，不参与计费 |
| `max_output_tokens` | integer | 是 | NULL | 正整数 |
| `is_common` | boolean | 否 | false | 是否属于全局常用模型 |
| `status` | enum | 否 | `pending_configuration` | `pending_configuration/active/inactive` |
| `credit_multiplier_milli` | bigint | 是 | NULL | 倍率乘 1000 后保存。`active` 要求至少 10 且能被 10 整除，待配置可为空 |
| `created_at` | timestamptz | 否 | 当前时间 | 不可变 |
| `updated_at` | timestamptz | 否 | 当前时间 | 更新时刷新 |

索引：唯一索引 `model_id`；普通索引 `(status, is_common)`、`(category, status)`。

学生提交申请时只提供 `model_id` 和可选 `display_name`。系统按 `model_id` 大小写不敏感去重；不存在时以名称默认等于 ID 的 `pending_configuration` 模型创建，已存在时忽略申请名称并复用平台权威配置。`capabilities` 只允许固定枚举，v0.8 迁移将历史自由文本能力全部清空。

迁移 `0087_positive_published_model_multiplier.sql` 将旧零倍率、低于 `0.01` 或无法表示为两位小数的启用模型转为 `inactive`。`active_model_requires_credit_multiplier` 要求启用模型的毫单位倍率至少为 `10` 且能被 `10` 整除，因此脚本直接改状态也无法绕过。迁移保留倍率原值、模型 UUID、授权、倍率审计、调用快照和月账本。新调用准入同时检查现行状态及倍率规则，历史结算沿用调用时的快照。

### 4.8.1 `matrix_model_catalog`

Matrix 候选目录以 `model_id citext UNIQUE` 保存合并后的描述、owner、模型类型、端点类型、标签、原始条目数组、状态、最后出现时间和同步时间。同 ID 多条源记录合并为一行；集合取并集，描述选择最长非空纯文本，原始条目保留。成功快照中消失的记录标为 `inactive`，失败快照不改变上次成功数据。该表不直接关联学生白名单或平台 `models`。

### 4.9 `model_bindings`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键 |
| `model_id` | uuid | 否 | - | FK -> `models.id` |
| `provider_id` | uuid | 否 | - | FK -> `providers.id` |
| `upstream_model_name` | varchar(256) | 否 | - | 供应商实际模型名 |
| `adapter` | enum | 否 | - | `openai_compatible/openai_responses/openai_embeddings/openai_images/openai_audio/openai_video/openai_realtime/openai_moderations/anthropic/cohere_rerank_v2/google_gemini_v1beta` |
| `priority` | integer | 否 | 100 | 非负；数值越小优先级越高 |
| `status` | enum | 否 | `active` | `active/inactive` |
| `created_at` | timestamptz | 否 | 当前时间 | 不可变 |
| `updated_at` | timestamptz | 否 | 当前时间 | 更新时刷新 |

索引：唯一索引 `(model_id, provider_id, adapter)`；普通索引 `(model_id, status, priority)`、`(provider_id, status)`。

教师批量保存协议绑定时先锁定 `models` 中对应一行，再用每个协议的线路版本复核请求。新增、修改及停用被替换的线路在一笔事务中提交。同一协议版本只能成功写入一次。通用供应商重置时，每把 Key 的目录更新、失效绑定停用和模型状态变更也在同一事务。仍有有效绑定的型号可通过其他线路调用。目录中消失的模型和绑定保留原有记录及所有历史关联。

一个模型可绑定多个供应商，也可在同一供应商下按协议分别建立 Binding。Chat/Completions、Responses、Embeddings、Images、Audio、Videos、Realtime、Moderations、Anthropic Messages、Cohere Rerank v2 与 Google Gemini `v1beta` 都使用独立 adapter。网关只选择与入口协议匹配且模型、binding 和 provider 均为 `active` 的候选，按 `priority ASC, id ASC` 稳定排序。

当前模型列表根据读取时的 `models`、`model_bindings`、启用凭据及 `provider_model_catalog` 计算。北辰须由同一线路的 Key 目录来源 `key` 或 `both`、分组、已保存的探活和有效价格共同确认。仅官网来源的 `website` 目录行仍保留供诊断。同一模型的备用线路可独立满足这些条件；教师默认列表的 `quote_provider_id` 由承载合格报价的活动绑定确定。列表资格属于读时派生状态，暂不可用的有效授权仍可通过 `active_student_project_model_grants` 查到。

### 4.10 `api_keys`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 申请与密钥的统一主键 |
| `owner_user_id` | uuid | 否 | - | FK -> `users.id`，必须为学生 |
| `project_id` | uuid | 否 | - | FK -> `projects.id`；组织由项目唯一确定 |
| `name` | citext | 否 | - | 最大 128 字符 |
| `status` | enum | 否 | `pending_mentor` | Key 生命周期状态 |
| `key_hash` | bytea | 是 | NULL | 带 pepper 的 HMAC，全局唯一，重置时与密文同时更新 |
| `key_prefix` | varchar(32) | 是 | NULL | 可展示前缀，随凭据更新 |
| `key_ciphertext` | bytea | 是 | NULL | 加密后的学生 Key。旧版本可为空 |
| `key_version` | bigint | 否 | 0 | 领取、重置与停用递增，用于防止并发写覆盖并使旧连接失效 |
| `legacy_name_duplicate` | boolean | 否 | false | 迁移标记的历史同名 Key，可保留名称和恢复启用 |
| `review_mentor_id` | uuid | 是 | NULL | 教师明确改派的导师，NULL 表示项目导师共同待办 |
| `claimed_at` | timestamptz | 是 | NULL | 首次领取时间，不可变 |
| `revoked_at` | timestamptz | 是 | NULL | 最近一次停用时间，恢复时清空 |
| `created_at` | timestamptz | 否 | 当前时间 | 申请时间 |
| `updated_at` | timestamptz | 否 | 当前时间 | 状态变化时刷新 |

非空的 `key_hash` 全局唯一。`pending_mentor/pending_teacher/approved/active/inactive` 五种状态占用名称与项目名额。名称用 `citext` 匹配。迁移 `0073` 保留已出现的同名 Key，将旧索引遗漏的重复记录标为 `legacy_name_duplicate`。新申请按两类索引查占用，普通记录由部分唯一索引防止并发重复。

`organization_id` 由 `projects.organization_id` 确定。`rejected` 后允许复用名称。

### 4.11 `api_key_models`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键 |
| `api_key_id` | uuid | 否 | - | FK -> `api_keys.id` |
| `model_id` | uuid | 否 | - | FK -> `models.id` |
| `created_at` | timestamptz | 否 | 当前时间 | 关联创建时间 |

旧数据保留 `(api_key_id, model_id)` 唯一约束和原始关联。迁移 `0093` 的触发器拒绝写入、修改或清空。执行授权统一读取项目授权表。

#### 项目授权和模型申请

迁移 `0093_student_project_model_access.sql` 在 `0092_beichen_pending_settlements.sql` 之后执行。授权回填依照项目成员、有效 Key 和模型资格，自动结算使用原调用的派发证据和月账本。

- `student_project_model_grants` 用 `(student_id, project_id, model_id)` 约束唯一关系，`model_id` 指向校内模型 UUID。保存 `id`、`granted_at` 与可空 `revoked_at`。撤权保留行，重新授权更新 `id`，已连接的旧 WebSocket 仍持有过期授权标识。学生和网关目录从 `active_student_project_model_grants` 取有效项目授权，网关预留与派发锁定相同授权和资格行。模型发布、学生档案、账号、项目成员、项目或组织状态都会影响关系是否有效。
- `student_model_applications` 保存学生、项目、模型、指定导师、申请和决定意见、审核人及时间。状态是 `pending_mentor`、`approved`、`rejected` 或 `withdrawn`。同一学生项目模型最多一张待审申请。提交与批准锁定有效的学生项目成员关系。提交事务同时锁定已发布的模型，再查询当前线路、Key 目录与报价，符合广场资格才写入申请和提交审计。导师审批锁定该项目的有效指派，并校验当前指定导师。双身份导师接手或改派本人申请时锁定本人学生资格和导师指派，再检查同项目目标导师。旧待审记录可继续读取和撤回，取得资格后可批准。批准、授权和审计在同一事务提交。
- 迁移 `0100_model_application_dual_identity.sql` 移除模型申请原有的学生与指定导师、学生与审核人账号不等约束。新增 `reviewed_role`，记录新决定使用的 `mentor` 或 `teacher` 身份。`student_model_review_identity` 要求记录审批身份时有审核人。`student_model_same_account_review` 要求同账号审核时明确记录 `mentor`，且审核人等于指定导师。写时触发器 `student_model_dual_identity_scope` 监听审核字段以及 `status`、`reviewed_at`：待审行指派给本人，或本人以项目导师身份进入 `approved` 时，该账号在申请项目中必须同时具备有效的学生成员关系和 `active_project_mentors` 指派。终态写入会重新校验，不能先写审核人、再删除资格后只更新状态绕过。触发器不扫描、不回填旧行，历史审批保持可读；也允许原指派失效后由导师执行兜底。原状态约束、外键和待审唯一索引继续生效，旧审批身份保留 NULL。
- `project_access_audits` 追加项目、学生、执行人、模型、对象类型和 ID、动作、前后状态、原导师、新导师、原因及时间。迁移 `0100` 新增可空 `actor_role`，模型申请的提交和撤回记 `student`，审批和改派记录实际使用的 `mentor` 或 `teacher`，随模型审批产生的授权也记录审批身份。历史记录保持原字段数据，缺失的身份保留 NULL。无导师提交失败写 `submission_blocked`，没有申请 ID。迁移来源写 `legacy_backfilled`，人工授权、撤权和重新授予均有记录。
- `legacy_key_model_migration` 为每条旧关联记录 Key、学生、项目、模型和迁移结果。只有该学生项目恰有一个占位 Key 且为有效 `active`、有哈希、学生及项目资格可核实、在该组织有成员记录、模型启用且倍率为正时才回填。迁移标签为 `backfilled`、`multiple_live_keys`、`inactive_key`、`ineligible_project_student` 或 `inactive_model`。后四类仅供教师追溯。存在多个独立且已核实的项目时分别判断各项目。
- `project_members.teacher_quota_ceiling_milli` 保存导师给成员的上限，NULL 表示仅受项目预算等约束，零表示明确的零上限。迁移从已标记为导师分配的当前额度初始化上限。项目有可独立处理的导师时，提高上限保留导师的实际分配，降低上限最多把分配收至新上限，并检查已扣、在途和待核约束。无独立项目导师时导师可兜底设置分配和上限。`quota_adjustment_audits` 记录前后额度和前后上限。成员用量按 `student_profiles`、账号状态及成员关系识别可管理的学生，兼容基础角色为 `mentor` 的双身份学生并保留历史账行。

### 4.12 `api_key_audits`

| 字段 | 类型 | 可空 | 默认值 | 约束与说明 |
| --- | --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 | 主键 |
| `api_key_id` | uuid | 否 | - | FK -> `api_keys.id` |
| `actor_user_id` | uuid | 否 | - | FK -> `users.id`，执行该操作的用户 |
| `action` | enum | 否 | - | Key 审核或授权动作，不可变 |
| `comment` | varchar(1000) | 是 | NULL | 审核通过时可选，指定的驳回或撤销操作需提供原因。增删模型授权时记录公开模型 ID |
| `created_at` | timestamptz | 否 | 当前时间 | 动作发生时间，不可变 |

索引：普通索引 `(api_key_id, created_at)`、`(actor_user_id, created_at)`。

审计记录只追加。领取和重置分别写 `student_claimed`、`student_regenerated`。新建的 `student_withdrawn` 和原有的 `mentor_rejected/teacher_rejected/mentor_revoked` 要求 `comment` 非空。迁移允许历史撤回审计保留空原因。动作前缀确定展示身份。

迁移 `0047_student_key_model_audit.sql` 增加 `student_model_added`。迁移 `0060_student_key_model_removal.sql` 扩展约束以允许 `student_model_removed`，保留历史审计和模型授权。两种动作均要求 `comment` 包含公开模型 ID。每个实际变更写一条记录，重复提交没有变更时也没有新增审计。

### 4.13 `auth_audits`

| 字段 | 类型 | 可空 | 说明 |
| --- | --- | --- | --- |
| `id` | uuid | 否 | UUIDv7 审计主键 |
| `occurred_at` | timestamptz | 否 | 默认数据库当前时间 |
| `event` | varchar(32) | 否 | `login`、`password_reset` 或 `teacher_activation` |
| `outcome` | varchar(16) | 否 | `succeeded` 或 `failed` |
| `user_id` | uuid | 是 | 已知用户，未知邮箱失败为空 |
| `email` | citext | 是 | 规范化邮箱，不保存密码或令牌 |
| `identity` | varchar(16) | 是 | 激活或选择后的身份 |
| `failure_code` | varchar(64) | 是 | 失败事件必填，成功事件为空 |
| `request_id` | varchar(128) | 是 | 关联 HTTP 请求编号 |

`occurred_at,id`、用户和邮箱分别有查询索引。认证审计只追加，不提供删除接口。

### 4.14 `test_account_retirement_audits`

0102 建立维护审计表和数据库函数。主键是 `(user_id, auth_version_after)`，`user_id` 限制删除并继续指向原账号。每次实际停用记录 `retired_at`、数据库操作者 `retired_by`、来源 `explicit` 或 `0101`，以及旧用户、学生档案、导师档案状态。缺少的档案状态为空。`forced` 表示操作明确接受项目暂时失去最后一位有效导师，`forced_orphan_projects` 保存这些项目的 UUID。恢复时填入 `restored_at` 和 `restored_by`。

`retire_test_account(target_id, source, force_retirement)` 在事务内依次锁账号、两个身份档案和受影响项目，返回 `changed_auth_version` 与加锁后得出的 `affected_projects`，停用存在的档案并递增账号会话版本。档案枚举的停用值为 `disabled`。若启用项目在停用后将没有其他有效导师，默认抛出异常并回滚。`force_retirement` 为真时才允许继续，并把项目集合写入审计。维护命令的报告直接使用函数返回的项目集合，避免并发停用遗漏。已完成停用或导师档案已非 `active` 时返回零行，调用方按 `changed: false` 处理。纯学生档案没有导师档案，仍按学生停用流程处理。恢复函数复核用户版本和此次写入的档案，恢复旧状态并继续递增会话版本，已签发的会话保持失效。成员、指派、申请、Key、授权、额度和调用的关系仍使用原用户 ID。可选 0101 只有显式执行才调用停用函数，且传入默认安全条件。

## 5. 关系图

```mermaid
erDiagram
    USERS ||--o{ ORGANIZATION_MEMBERS : joins
    ORGANIZATIONS ||--o{ ORGANIZATION_MEMBERS : contains
    ORGANIZATIONS ||--o{ PROJECTS : owns
    USERS ||--o{ PROJECT_MEMBERS : joins
    PROJECTS ||--o{ PROJECT_MEMBERS : contains
    USERS ||--o{ MENTOR_PROJECT_APPLICATIONS : submits
    PROJECTS ||--o{ MENTOR_PROJECT_APPLICATIONS : receives
    PROVIDERS ||--o{ MODEL_BINDINGS : provides
    MODELS ||--o{ MODEL_BINDINGS : routes_through
    USERS ||--o{ API_KEYS : owns
    PROJECTS ||--o{ API_KEYS : scopes
    USERS ||--o{ STUDENT_PROJECT_MODEL_GRANTS : receives
    PROJECTS ||--o{ STUDENT_PROJECT_MODEL_GRANTS : scopes
    MODELS ||--o{ STUDENT_PROJECT_MODEL_GRANTS : grants
    API_KEYS ||--o{ API_KEY_MODELS : legacy_history
    API_KEYS ||--o{ API_KEY_AUDITS : records
    USERS ||--o{ API_KEY_AUDITS : acts
```

## 6. 状态机与事务规则

### 6.1 API Key 状态机

```text
pending_mentor --负责导师批准--> approved --学生领取--> active
pending_mentor --导师驳回--> rejected
pending_teacher --导师改派--> pending_mentor
pending_mentor/pending_teacher --无独立导师时导师兜底--> approved/rejected
pending_mentor/pending_teacher --学生带原因撤回--> rejected（进度 withdrawn）
active --负责导师停用--> inactive --负责导师恢复--> active
```

- 项目的有效导师可审核 Key 待办，改派后由对应导师审核。导师兜底仅在项目无可独立审核的导师时可用。通过与驳回以旧状态条件更新，并写审核记录。
- 批准事务校验组织、项目、申请状态和成员额度，建立学生组织和项目成员关系。额度须覆盖已扣、在途和待核，且在项目预算及导师上限内。允许零模型与零额度的 Key 获批。
- 撤回以待审状态为条件更新，并在同一事务写入审计。Key、模型授权、额度和历史记录继续保留。
- 领取和重置在同一事务校验项目资格，再按原状态及 `key_version` 更新哈希、密文和前缀，最后写审计。提交后发布状态事件。仅当解密结果与已保存哈希匹配时，详情才返回明文。
- 停用仅允许 `active -> inactive`，同时写入 `revoked_at`、版本和审计。停用前尚未派发的调用释放预留。已派发调用沿原结算流程完成。

### 6.2 导师项目申请

- 申请人必须拥有活跃导师档案及该组织中的有效项目指派，目标项目和组织必须为 `active`。
- 同一导师对同一项目最多存在一个 `pending` 申请。
- 老师批准时重新核验项目、组织和导师权限，在同一事务幂等创建 `organization_members` 和 `project_mentor_assignments`。驳回时必须填写原因，终态申请保留历史。

### 6.3 一致性边界

应用事务和授权层负责校验用户角色、成员类型、项目归属、导师负责范围、Key 状态迁移和领取条件。项目导师的组织资格以至少一条有效独立项目指派为凭据。导师缺少目标组织资格时，组织项目列表、申请和用量统一返回 `409 MENTOR_NOT_IN_ORGANIZATION`，不读取或返回目标组织数据。

项目与组织使用数据库保存的微秒精度 `updated_at` 作为编辑版本。项目编辑、移除导师和成员调额先锁项目行。导师调额随后锁指派资格，额度写入按项目月桶、成员及其月桶顺序加锁。按请求固定的北京时间账月取桶，并在取锁后核对数据库当前时间。成员调额校验原额度。项目资料、默认额度、同月额度桶及审计随事务一并提交。

预算下限取已分配承诺、逐成员承诺之和、项目整体账务承诺中的最大值，以千分积分向上取整。逐成员承诺取个人额度与精确扣分加在途再加待核预留的较大值，含额度为零但已有补扣的成员。项目承诺纳入千分以下扣分余数。项目月账报表读取一致的只读快照。本月尚未建桶时可从当前项目和成员配置显示初始额度，历史月依据其月桶、加入日期及当月账务事实查询。历史没有个人月桶时保留成员或用量证据，个人额度按零显示。停用成员的额度仍在分配合计中。

将模型设为 ACTIVE，或停用、移除及替换供应商、渠道 Key 和绑定时，应用在事务中按模型 ID 顺序锁定受影响的模型。撤销前后使用网关的同一套派发资格核对线路，包括可读取凭据、协议可用性和北辰可结算报价。已发布模型若因此失去最后一条可派发线路，事务回滚。原先已无可派发线路的模型保留记录和授权，也不阻止其他模型维护。目录自动更新证据。已绑定型号重新出现在目录时，原启用线路可以自动恢复。

## 7. Redis 外部状态

| Key/Stream 逻辑 | 内容 | 生命周期 |
| --- | --- | --- |
| 邮箱验证码 | 验证码哈希、用途、失败次数、锁定状态 | 注册校验通过后仍按原期限有效，邮箱唯一约束阻止重复开户。改密校验通过时原子消费 |
| 登录挑战 | 用户、密码版本，Redis 键由挑战令牌哈希派生 | 5 分钟，原子读取并删除 |
| Refresh session | 用户、身份、密码版本、会话组，Redis 键由令牌哈希派生 | 轮换原子写入新记录、旧令牌记录和进行中标记。写 200 前原子写入完成标记并清除进行中标记。完成后重放旧令牌即原子撤销会话组 |
| 会话组撤销 | 会话组标记，由退出或重用已轮换令牌写入 | 标记期限覆盖 refresh 与 access 的最长配置期限 |
| 老师邀请 | 令牌哈希、邮箱、邀请人、受邀账号 ID、签发时账号版本 | 邀请 TTL，激活后删除。重发后旧版本即失效 |
| 用户 SSE stream | Key 状态事件 | 有界 Redis Stream |
| 全局模型 SSE stream | 常用模型变更事件 | 有界 Redis Stream |

Redis 不是业务权威数据源。客户端 SSE 断线重连后必须重新调用 REST API 获取权威状态。

异步视频用 `gateway_calls` 的成功创建或 remix 记录核实 Key、学生、项目、模型、原线路和凭据。结算待重试期间，`gateway_call_finalizations` 中的成功终态可以证明已创建。查询窗口由 `GATEWAY_RESOURCE_ROUTE_TTL_HOURS` 控制，查询、下载及 remix 均复核当前项目模型授权。旧 Redis 数据缺少完整归属证据时，只有数据库证据能恢复访问。

## 8. Docker 本地持久化

- PostgreSQL 数据保存在命名卷 `nebula-api_postgres-data`，Redis AOF 保存在 `nebula-api_redis-data`。
- `scripts/compose.ps1` 从 Doppler `nebula-api/dev_personal` 中的本地 `DATABASE_URL` 派生 PostgreSQL 初始化账号、密码和数据库名，并把容器内 DSN host 改为 Compose service `postgres`；不落盘真实值。
- 生产部署由 `/opt/nebula-api/scripts/fetch-production-configuration.sh` 直连 Doppler `nebula-api/prd`，使用按名 REST 查询注入独立的 `DATABASE_URL`，只接受 loopback 或 Compose `postgres` host，改写为容器 DNS 后在服务器本机构建版本化应用镜像并显式执行一次性 `migrate` service；backend 仍不得隐式迁移。cloudflared 只加入 `edge` 网络，不加入内部 `data` 网络，因此 Tunnel 不改变数据库网络边界。
- 生产 PostgreSQL 使用 `deploy/docker-default-seccomp-v26.1.4-enosys.json`。该文件保持 Docker 26.1.4 默认允许列表，仅将默认拒绝 errno 设为 `ENOSYS`，用于兼容旧宿主机 libseccomp 无法识别新 syscall 的场景；不得替换为 `seccomp=unconfined`。
- 生产 PostgreSQL 同时加入内部 `data` 网络和仅该服务使用的 `management` 网络，并映射到服务器本机 `127.0.0.1:15432`，仅用于通过 SSH tunnel 的受控管理访问；公网不开放 5432，应用仍通过 Compose 内部 `postgres:5432` 连接。
- `migrate` 在 PostgreSQL 健康后依序执行二进制内的 SQL 迁移。Cloudflare 部署在迁移前保留 PostgreSQL 自定义格式转储、Redis RDB、迁移版本清单及校验和。学校恢复点还需包括维护 TLS 命名卷。恢复时要配套取得同一时期的加密主密钥、API Key pepper 和认证配置。详情见[发布与恢复操作手册](TESTING_AND_TROUBLESHOOTING.md#发布与恢复)。
- 普通 `docker compose down` 不删除命名卷；`down -v` 会永久删除本地数据库和 Redis 数据，属于需明确授权的破坏性操作。

## 9. 用量与监控表

`project_month_credit_buckets` 与 `api_key_month_credit_buckets` 按北京时间月份保存额度、分配、charged 和 pending。`monthly_usage_cube` 永久保存项目、用户、Key、模型维度聚合。每小时分批清理超过 90 天的监控文本，再按时间选择最多 1000 笔超过 365 天且可清理的已结束调用。在同一事务锁定所选调用，先删除其尝试记录，再删除已经没有尝试或监控文本引用的调用。保留仍在途、仍被监控文本引用，以及北辰未释放账务的原始调用与尝试。访问审计、额度调整审计和倍率调整审计永久保留。

维护服务把每分钟的额度恢复与每小时的清理和对账诊断分别记入 `maintenance_state` 的 `credit-maintenance-recovery` 和 `credit-maintenance-hourly`。成功时间和最近错误各自更新。容器健康要求两类任务都在本次进程启动后成功，最近无错误，而且分钟记录在 3 分钟内、小时记录在 70 分钟内。

`maintenance_state.last_error` 是文本，维护任务可以保存 `item_retry`、`disabled` 等状态。迁移 `0094_beichen_try_json.sql` 新增 `beichen_try_json(text)`，返回可解析的 JSON 对象，输入为空、普通文本、其他 JSON 类型或损坏对象时返回 SQL `NULL`。北辰按原有状态名称、凭据版本和分组读取认证失败、分组拒绝和目录缩减证据。损坏的版本时间或分组编号视为无证据。迁移只新增函数，原有状态行无需回填。

`repair-call-turns --dry-run` 执行同一修复事务并回滚。每批候选查询结束后才读取或更新同一事务的其他数据。合并只接受调用明细齐全且已结束的轮次，并重新统计调用序号及精确积分。

迁移 `0088_gateway_turn_scope.sql` 为 `gateway_calls` 增加指向轮次的复合外键，核对 `(turn_id, project_id, user_id, api_key_id)`，删除轮次时只将引用中的 `turn_id` 置空。`gateway_call_turn_correlations` 以项目、学生、Key 和客户端关联值的 SHA-256 摘要为主键，指向该归属的轮次。这保证同一归属的续轮只查到一个结果，客户端原始关联值无需入库。预留事务按已锁定的学生行串行登记关联和调用序号。历史合并工具按相同范围合并并保留客户端关联。

迁移 `0089_gateway_turn_scope_legacy_compat.sql` 在调用插入或归属字段变化前核对完整轮次范围。历史导入、外部回执修复或其他补账把 `project_id`、`user_id`、`api_key_id` 改成新归属时，失效的 `turn_id` 自动置空；调用、回执、账务和原始请求仍保留。显式写入同归属的有效轮次时关联保持。该触发器只处理轮次归属，不改变北辰金额、凭证、绑定或外部回执字段，因此无 turn 的历史调用可以继续入库。

0088 在重建轮次缓存前先按 `turn_id` 汇总。某个轮次的积分、Token 或调用数超过目标列容量时，只把该轮次写入 `gateway_call_turn_scope_faults`，保存 `reason`、出问题调用的 ID 和完整数值证据；该轮次保留迁移前的缓存值，其他轮次继续更新。故障表不阻止迁移完成，正常数据仍受原有 `bigint`、`int` 和非负约束保护。迁移器复跑时已记录版本直接跳过，故障行不重复。

迁移 `0090_gateway_turn_legacy_views.sql` 建立 `gateway_call_turn_legacy_views`。它同时以 `IF NOT EXISTS` 确保早期 0088 已存在的数据库具备故障表，避免前向升级依赖文件重放。只有旧轮次确实丢失了调用明细或轮次快照能证明原提示词不能再由现存调用重建时，才生成只读视图。视图保存原提示词、积分、Token、状态和开始时间；轮次 API 通过 `history_read_only`、`history_scope_unknown` 和 `linked_call_count` 标明历史证据不完整。没有现存调用且没有视图的轮次从业务查询隐藏。0090 还建立轮次缓存重算函数和调用归属变更后的触发器，0089 解除关联或调用改归其他项目时同步清理旧轮次的提示词、积分和 Token，避免旧导师通过轮次入口读到已移走的调用。

教师学生用量详情读取 `gateway_call_turn_legacy_views` 时，以该学生和可选项目为范围返回 `historical_turns`。该归档不按账月筛选，按原轮次 `started_at` 倒序，最多 500 行；每行仍显示原轮次时间。成功返回提示词前在 `prompt_access_audits` 写入 `access_type='teacher_history'`、教师访问人、结果轮次 ID 和查询范围；保存失败时整个详情读取失败。

升级为原轮次的 UUID 保留归属内关联。已有串组调用按其记录的归属拆到独立轮次，保留原调用、尝试和输入的 ID。轮次费用和 Token 按归属内现存调用重算，月度账本沿用原有调用归属。已超出 365 天调用保留窗口的旧轮次也从现存明细重建，已无可核明细的轮次标记为 `outcome_unknown`。重建轮次只使用现存同归属输入；无法由现存调用重建的保留期旧轮次由 0090 的只读视图补回原提示词和金额。被重建轮次的迁移前快照保存在 `gateway_call_turn_scope_history`，供受控数据库恢复。合并轮次时快照继续随保留的轮次保存，显式清理轮次时一并清理快照。若某笔串组旧调用所属项目已不存在，原调用记录保留并解除错误轮次关联。

`prompt_access_audits` 记录访问人、过滤范围、实际返回的记录 ID、数量和时间。`turn_list`、`turn_detail` 引用轮次 ID，`list`、`detail` 引用逐笔监控输入 ID。详情审计同时记录所属项目、学生和 Key。审计只记录是否使用关键词搜索，不保存关键词或提示词正文。应用在读取事务提交审计后才返回内容。

学生月度用量的只读汇总在同一个可重复读事务中执行两条查询，分别读取汇总和额度。用量按 `user_id`、`project_id`、`api_key_id`、`model_id` 与账月归属。查询先限定该学生所属项目内的自有 Key，再在每个 Key × 模型上合并月账本和逐笔证据。月账本沿用以 `month` 开头的索引，调用查询可利用 `gateway_calls_student_receipt_lookup (user_id, request_id)` 的用户前缀及 `gateway_calls_key_created (api_key_id, created_at)` 的 Key 前缀。过滤使用调用受理时记录的 `month`，因此跨月派发或补记仍归入原账月。汇总复用现有表和索引。最近调用的首屏把北京时间「今天」或「本月」解析为固定 `[start,end)`，游标编码范围和时间界限；旧游标以原首屏调用时间重建，不会跨零点漂移。最近调用的积分 SQL 仅对成功且已结算记录返回数值，其他状态为 SQL `NULL`，Token 证据仍分别聚合。

教师北辰模型用量读取 `gateway_calls` 的派发快照。用 `COALESCE(beichen_price_at, beichen_dispatch_at)`，旧行用 `sent_at`，按北京时间左闭右开的区间选取有派发渠道和上游型号、`outcome <> 'pending'` 的调用。教师报表使用派发月，学生账本使用受理时写入 `monthly_usage_cube.month` 的账月。跨月派发及之后的结算会在两个时间口径下落入不同月份。

教师模型用量的 `calls` 和 `dispatched_calls` 是同一范围中的行数。`settled_calls` 计 `beichen_state='charged'` 及无北辰账务状态时 `billing_state='charged'` 的旧调用，精确扣分为零（旧调用的 `credit_milli=0`）仍计入，另记 `zero_cost_calls`。`credits` 对北辰已扣行只取 `beichen_credit_exact`，对缺少北辰账务状态的已结算旧行回退为 `credit_milli * 0.001`。两者按 `beichen_state` 是否为空互斥，不能相加；因此 400 千分积分计为 0.400 积分。仅 `pending_review` 行的 `unresolved_credit_milli` 计入待核预留合计，该列保存整积分。释放的行保留派发证据，退出待核且不作为已结算。Token 回报独立统计。分项、显式总量和原始输入均缺时计入 `token_missing_calls`，明确数值 0 保留为已知。`completeness` 标记整组覆盖情况。

教师模型用量优先用 `gateway_calls.model_id` 保存的 UUID 归组，左连接 `models.id` 仅补充校内标识，停用或缺少当前模型资料的调用仍归入原 UUID。不可用 UUID（空值或全零）才按派发供应商、凭据和上游名查 `upstream_model_aliases`，渠道专属优先。命中且 `school_model` 能对应 `models.model_id` 时归入该 UUID。其余记录按供应商、派发渠道和小写上游名称归组并标明仅有上游名证据；不同渠道的同名旧调用分别成行。查询无需新增列，也无需用当前绑定反推历史身份。

学生余额查询读取所属项目的 `project_month_credit_buckets` 和个人的 `project_member_month_credit_buckets`，两边均按额度减已扣、千分之一积分以下的余数和在途占用。有效可用额取两边的较小值，最低为零。本月个人额度取 `project_members.monthly_credit_quota_milli`，与网关受理时刷新月桶的来源相同。历史账月优先读该月份的月桶。缺少历史桶时，当前额度仅回退给该月已加入项目的成员；Key 可用额还须等到批准审计月份（旧记录无审计时取 Key 创建月）。加入项目或获批之前的月份不借用当前额度。已退出成员或删除 Key 的历史用量从月账本/调用快照恢复名称和用量，不丢账。Key 月桶继续提供旧字段 `available`。

教师和导师的项目账月报表区分三种账务信息。月桶的 `pending_milli` 以千分之一积分为单位记录在途预留，`beichen_state='pending_review'` 行的 `unresolved_credit_milli` 以整积分为单位记录待核预留。项目账月查询先把待核整积分之和乘以 1,000，再与月桶在途预留、已扣和小数余数按同一单位计算。项目及成员调额校验使用同一份月账查询。项目余额扣除精确已扣积分和两类预留，成员余额取个人和项目两者中的较小值。成员详情的 Key 待核预留按同一项目和账月，从同一批待核调用按学生及 Key 汇总整积分。北辰回执匹配单独汇总。Token 汇总只统计正式待核行。至少一行缺失 Token 总量时呈现未知。

教师学生用量由 `monthly_usage_cube` 与 `gateway_calls` 按调用时记录的学生、项目、Key 和模型全外连接聚合。两个来源先按这四个字段各归为一行，利用精确十进制 `numeric` 汇总已扣积分并避免连接放大计数。学生当前状态和项目成员资格只影响正常业务权限。教师报表从使用事实确定历史范围，当前用户、项目与 Key 资料用于名称、邮箱、状态和额度展示。明细用一条 SQL 按学生整体、项目、Key、模型各层合计，积分、已结算次数、零额次数及待核字段可逐层核对。

教师逐笔查询另按 `month + user_id + project_id + api_key_id + model_id` 过滤 `gateway_calls`，分页上限为 100，限时读取并使用模型与回执的左连接。单个旧 Key、缺失模型资料或未匹配回执只使对应证据为 `NULL`，不会阻断学生列表或其他 Key/模型。已扣积分只对成功结算行显示，待核预留单列；查询不写账、不触发重扫或补记。

列表在同一只读、可重复读事务中读取学生汇总和未确认归属流水。报表进程按数据库、账月和项目范围缓存，最长 5 秒，最多保留 8 份快照，每份最多 10000 名学生。同一范围同时到达的请求共用一次冷读。缓存用精确十进制积分和整数 Token 排序，统计人数后再分页。超出缓存人数预算时由 PostgreSQL 执行精确搜索、排序及分页。列表读库限时 3 秒。账本复用以 `month` 开头的现有索引，指定项目或学生时逐笔底表可利用项目或用户前缀索引。全校账月首次加载仍要汇总该账月的逐笔用量。

北辰未确认归属汇总从 `beichen_upstream_usage_rows` 按北京时间取发生时间。归属证据要求无冲突的响应声明指向同一网关调用。已核验回执用上游流水行号、渠道凭据、上游 Key、模型和发生时间确认归档行。缺少回执时，同一响应编号必须在派发快照限定的渠道凭据、上游 Key、模型和时间窗口内只有一条候选。唯一性检查覆盖跨账月的派发时间窗口，可利用归档的凭据和发生时间索引。满足上述条件的待核调用也有可核验的流水归属。余额扣款采用归档中 `billing_type=0`、无订阅、币种为 USD 或缺省的已知 `actual_cost`。

积分对 `charged_milli + charged_milli_remainder` 以 PostgreSQL `numeric` 求和，再乘以 `0.001` 转为积分字符串。次数取 `charged_count + zero_cost_count`，原始调用过保留期后仍可查询该次数。Token 用 `gateway_calls` 的可空协议计数按教师报表口径拆分，Anthropic 输入单列，OpenAI 含缓存的输入拆成净输入和缓存分项，Gemini 另计工具输入和推理输出。归类不全时保留已有分项与已知总量，清理过的账本调用计入覆盖总数。Key、项目及模型的待核积分直接相加 `pending_review` 行的整积分预留。Key 和成员月桶的 `pending_milli` 除以 1000 得到在途占用。

迁移 0029 增加单次调用的上游凭据、绑定和模型标识，以及缓存读、缓存未命中、缓存写和推理用量。可空列区分显式 0 和缺项。用量状态 `reported`、`missing`、`interrupted` 分别表示已报告、未取到和传输中断。上游 `credit` 的缩放值仅表示供应商原始额度数值，不作为美元成本参与对账。

生成期间，调用保持 `billing_state=pending`，派发中的尝试占用学生并发。SSE 和 WebSocket 生成每 5 分钟更新租约。普通线路的终态、计数、额度调整和调用轮次在同一事务写入。北辰 Realtime 的每个响应各有一行，记录响应 ID、原生 Token 和缓存读，用量交给待核账。Cohere 搜索单位保存为 `pricing_detail.cohere_billed_search_units`，Token 字段继续读取上游的 Token 计数。

Realtime 开连和仅发送会话控制事件不创建 `gateway_calls`。显式生成在客户端 `response.create` 转发前建行；VAD 或空闲生成在上游 `response.created` 到达时建行。没有可关联调用的上游生成事件会被关闭，不产生账本行。上游握手明确拒绝时，网关补记一次未派发的失败调用和尝试，用于保存 401、403 或 429 状态。

迁移 0082 新增 `gateway_call_finalizations`。主键 `call_id` 外键关联 `gateway_calls.id`，父行删除时清理队列。终态事务多次失败后，网关将派发归属、用量和终态保存到 `terminal jsonb`。队列写入也有限次重试。两种写入都失败时记录 `retry_queued=false`，进程可用空闲的内存重试名额继续尝试。OpenAI Chat、Responses、Anthropic Messages 和 Gemini 生成的上游响应保留原协议结果。

迁移 `0098_gateway_usage_retries.sql` 增加 `failed_attempts bigint NOT NULL DEFAULT 0` 和可空的 `last_error_code text`。分钟维护按 `retry_at` 重放，在锁住原调用后按 `call_id` 和所读终态内容取得队列项。删除队列项、回写用量和额度终态在同一事务提交，重放失败时队列项随事务回滚而保留。失败项记录错误代码和累计失败次数，延后一分钟再试，同批其他调用继续。旧队列项可直接重放，现有调用记录无需回填。过期租约回收跳过已排队调用。未派发的过期预留按失败释放，并按原 `turn_id`、`call_index` 更新轮次笔数、状态和 `finished_at`。轮次结束时间取关联调用的最新终态时间。北辰明确收到上游 401、403 或 429 的调用记为 `upstream_failed` 并释放预留。

迁移 0030 增加北辰同步状态、不可变的上游报价和倍率版本、校内手动价版本以及按凭据、模型和北京时间日期保存的北辰账单。试算按调用时刻选择对应的有效版本，日汇总按明示的缓存口径计算；数据缺失的比较项保持为空。同步任务的租约防止多实例重复拉取。

迁移 0031 在已有北辰账单上增加逐笔明细来源 `export`。凭据标签与有无已确认官网 Key 快照的检查在同一个凭据锁事务内执行。入库只保存按日、凭据和模型汇总的用量、实付金额及操作人。官网同步保留原有导入记录，手工汇总 `csv` 优先于同一模型的逐笔导入。

迁移 0032 在 `gateway_calls` 记录北辰发件凭据、上游模型、发件时间、报价版本、倍率版本、核账原因和精确积分 `beichen_credit_exact`。状态 `beichen_state` 分为已预留 `reserved`、待核账 `pending_review`、已扣 `charged` 和已释放 `released`。只有已扣行有精确积分，待核账行的精确积分为空。最终结算锁定调用行，在同一事务释放预留并更新项目、成员、Key 月桶、用量汇总和对话轮次。已结算回执可安全重放。月桶、汇总和轮次中的 `charged_milli_remainder` 保存不足千分之一积分的余数，以 PostgreSQL `numeric` 精确累计。重建缺失月桶时，先对明细的整数与余数求完整金额，再拆回两列，保留跨行进位。北辰待核和已扣记录保留供查账。用量在返回后确定，一次高用量调用的最终费用可能超出发出时的剩余额度。

迁移 0069 为 `gateway_calls` 增加 `unresolved_credit_milli bigint NOT NULL DEFAULT 0`。该字段按**整积分**保存待核金额，只允许非负数。历史 `pending_review` 行每笔回填 10 积分（0.1 元），其他行初始为 0。首次进入待核时保存单笔预留，有可计算的金额上界时按下文规则更新，缺少新证据的重放保留原值，确认扣费或释放时在同一事务内清零。索引 `gateway_calls_user_beichen_state (user_id, beichen_state)` 仅收录待核行，用于跨项目、跨月汇总该学生所有 Key 的待核积分。实际扣费与月额度仍使用各自的账本字段。

`NEBULA_PENDING_AUTO_SETTLE` 默认 `1`。成功且无其他待核原因的调用，先使用派发报价。缓存分项导致金额仍不确定时，从派发报价读取四项有效上游费率，乘以 `10^-12` 换算为元/Token。`NEBULA_PENDING_AUTO_SETTLE_YUAN` 默认 `0.001`，`NEBULA_PENDING_AUTO_SETTLE_RELATIVE` 默认 `0.01`。绝对宽度或相对于金额下界的宽度满足阈值即可进入试算。下界为零时仅使用绝对阈值。

已扣调用的 `pricing_detail` 保留原有价格明细，并附加 `auto_settled=true`、`min_yuan`、`max_yuan`、`recommended_yuan`（均为上游元）、`recommended_read_tokens`、`recommended_write_tokens`、`prior_read_share` 和 `policy_version=pending-audit-v1`。推荐分项仅用于定价，调用行保留上游观测。先验用派发前 30 天内同学生、同 `model_id`、同协议且当时已扣款的 Token 加权比例。模型改显示名后仍共用历史。Anthropic 用缓存读除以普通输入、缓存读和缓存写之和，OpenAI 用缓存读除以输入。有效比例限制在 0.05 至 0.95，无有效样本用 0.5。

后台只读试判逐笔使用 PostgreSQL 可重复读事务，读取时不锁定调用行。试判和结算共用证据分类和派发报价器，保留 `beichen_dispatch_quote` 及旧行的派发时点查价规则。`ReservedWholeCredits` 读取原行的整积分列 `unresolved_credit_milli`。`UpperCredits` 和 `CandidateCredits` 是精确十进制积分字符串，空值表示缺少对应结果。上界尚未应用同学生其他调用占用、取整及预留上下限。

每轮以数据库时间划定候选范围，按 `(created_at,id)` 顺序分批向后读取。开始时按 `beichen_review_reason` 汇总全部 `pending_review` 的数量和最早创建时间。`gateway_call_finalizations` 中已排队的北辰在途记录也会试查，同一调用只占一个候选位置。扫描期间已结清或消失的候选计入跳过。只读命令每轮从队首读取当前证据，进度通过日志输出。另行启用的自动结算使用持久任务表。

#### 待核自动收口与迟到证据

迁移 `0092_beichen_pending_settlements.sql` 增加 `gateway_calls.beichen_pending_since` 和首次进入待核时写入该时间的触发器。存量行的该列保持空。启用后逐批接管，存量从该笔登记时起计时，新调用从首次进入待核起计时。后续复查和重启不重置期限。`school_absorbed_credits` 的新约束允许缺证关闭且未核实成本的行使用 `NULL`。迁移只扩展结构，关账由服务在启用后写入。

`beichen_pending_settlements` 每笔调用一行。`call_id` 为调用外键和主键，父调用清理时级联删除。`policy_version` 保存 `beichen-evidence-close-v1`，`pending_since`、`enrolled_at` 和 `deadline_at` 保存起算、接管和截止时间。`review_reason` 保存接管时的原因，`reason` 和 `evidence` 保存最近一次或终态判断的原因、原观察、报价引用和回执归属。网站核验完成的回执可先存为 `receipt_evidence` 与 `receipt_observed_at`，以便入账事务失败后复用。

| 任务状态 | 含义 |
| --- | --- |
| `waiting` | 继续复查证据、等待原终态恢复或等缺终态策略恢复。 |
| `retry` | 写入或读取失败。`error_code`、`consecutive_failures` 和 `next_attempt_at` 记录重试，按连续失败次数递增到最多 15 分钟。 |
| `settled` | 原派发报价或已核实回执足以结算。`released_whole_credits` 记录释放的原整积分预留。 |
| `insufficient_evidence` | 截止后锁内复核仍缺证。与精确定价为零的 `settled` 区分。 |
| `resolved_elsewhere` | 网关终结或回执处理先完成账务，任务据此记录最终状态。 |

活动任务按 `next_attempt_at,deadline_at,call_id` 索引扫描。单笔锁内复验状态，优先等待持久终态恢复，然后核对可信回执及派发报价。存在金额区间或只知道部分计费用量时继续留待核，估算上界仅用于预留。结清事务写调用、账月三层月桶、用量汇总、对话轮次和任务，一并释放待核整积分预留。错误回滚后另存重试状态。已持久证据的账务失败原样保留待核。`maintenance_state.name='beichen-pending-settlement'` 记录这一循环的心跳及错误码。

教师区间对账在同一个可重复读的只读事务读取后台状态。当前供应商队列按 `gateway_calls.beichen_state='pending_review'` 汇总，缺少供应商 ID 的旧行可按派发凭据归属。只有已登记且仍未完成的任务计入到期数，`state='retry'` 的任务提供重试数和最早排期。全站扫描新鲜度使用 `maintenance_state.updated_at`。两条退役 POST 在教师鉴权之后直接返回，调用、预留、额度桶、回执、用量汇总和审计均不写入。B7 复用迁移 0092 的结构。

证据不足关闭兼容 `beichen_state=billing_state='charged'`，学生精确扣分为 0，仍计一次零额调用，`actual_credits`、`school_absorbed_credits` 及派发基价为空。`pricing_detail` 带 `settlement_policy`、`amount_source='insufficient_evidence_closed'`、`closure_reason`、`cost_bearer='school'` 和 `late_evidence_policy='reconciliation_only'`。与原归属和账月一起保留供对账。迟到网关用量可更新用量证据并写 `late_terminal_at`，金额维持已结状态。关闭后按 `late_recheck_at` 的独立索引、每轮最多 20 笔核对本地归档。已核实的迟到回执以 `applied=false` 保存，通过 `late_receipt_row_id` 关联，按 `actual_cost × 100` 记录学校成本，学生积分、精确余数、用量次数和预留维持关账结果。归属不明的成本仍可在渠道归档观察，暂不归到具体学生调用。启用策略期间由网关直接结清的精确定价调用也保存 `settlement_policy`，后续迟到回执只用于对账，重启或暂停策略后沿用此规则。

试算以 `max_yuan × 100 × COALESCE(beichen_school_multiplier, 2)` 为学生积分上界。派发报价已含北辰分组倍率。自动定价候选超过上界 `1e-9` 积分以上则待核，容差内最多扣到上界，月桶按实际学生扣款更新。已有教师价和唯一金额路径保持业务优先级，包括 `estimated_unique_amount`。Gemini 原生文本按可确认的分项和派发时的有效报价结算。缺失的缓存写入保留为空，回执可用于差额核对或补记仍待核的调用。

结束事务先锁学生行，再锁调用行，单独查询同学生其他待核行之和，得到剩余额度。默认预留和上界预留均截到剩余额度，额度用完只挂待核状态、预留 0。已知上界先向上取整并限制在 1 至 1000 整积分。`NEBULA_UNRESOLVED_EXPOSURE=0` 将准入回退到旧的每学生待核笔数限制（默认 20），同时停用分项试算。仅 `NEBULA_PENDING_AUTO_SETTLE=0` 时保留新金额准入和上界预留。两种切换均只作用于之后的处理。

迁移 0049 为 `gateway_calls.usage_state` 增加 `partial`，用 `usage_reason` 保存网关无法确认完整用量的原因，用 `tool_prompt_tokens` 保存 Gemini 单列的工具提示计数。网关用量字段可空，明确上报的零单独保存。账务待核原因记录在 `beichen_review_reason`。区间与逐笔查询按已有原始分项读取历史数据，迁移无需重写历史调用或金额。

一次生成只更新受理创建的一行 `gateway_calls`。校内模型由 `model_id` 记录，派发线路由 `binding_id`、`provider_credential_id` 和 `upstream_model_name` 记录。上游正文未给出模型或回报冲突时，已确认的计数仍可保存，北辰账务继续按既有证据要求判断。能用协议计数唯一算出的输入分项写入原列，仍不确定的分项保持为空并记录 `usage_reason`。断流、观察超限和不支持的正文编码可留下独立原因。

完整且适用派发时费率的用量可以即时结算。待核调用匹配到可信回执后，跟随价以回执实扣乘 100 计算基础积分。可计算的派发时教师价继续适用。同一事务内应用学校系数，已保存 `student_cap_milli` 的历史调用按原上限入账。已结算且用量为 `partial` 的调用，只有保存了派发价格时点且原计费依据为 `confirmed_tokens_only` 或 `estimated_unique_amount` 时，才可能凭可信回执按原价补记正差。原始协议计数和回执计数分别保存在 `gateway_calls`、`beichen_call_receipts`。

回执补记与首次入账使用同一派发报价：固定四项费率、纯档位条件和教师手动价都能参与补记，缺失所需费率时只保留原扣款与待核证据，不再把额度封顶当成差额扣满。`beichen_call_receipts.base_credits` 保存乘学校系数前的基础积分，`school_multiplier` 保存 1 或 1.10，`cap_credits` 保存派发封顶；已应用行满足 `credits_booked = LEAST(base_credits*school_multiplier, cap_credits)`。没有基础价的历史行走旧口径 `credits_booked = actual_cost*100`。首次按 0 积分结算、随后补记成功的调用会从 `zero_cost_count` 移入 `charged_count`。

教师对比的 `trial_credits` 与结算共用派发报价。对已结算调用优先复用包含渠道倍率的基础积分，缺少已保存金额时用原始计数和派发快照重算。教师试算乘派发时保存的学校系数，显示封顶前金额。未知金额只计入未定价笔数。

迁移 0033 为报价增加 `panel` 来源，新增 `beichen_panel_snapshots` 保存凭据版本、分组、有效期和同次采集的倍率版本。按发送时点和实际渠道查价，基础价应用一次倍率，最终价直接使用。采价过期、被撤销、模型被移除或遇到不支持的计价方式时，对应面板报价失效。迁移 0034 的 `beichen_panel_access` 按凭据保存北辰分组、加密面板令牌、修改人和修改时间。停用行覆盖部署默认值。个人扣费只采用能够归属于该次调用的完整明细，共享渠道的日账用于对账。

迁移 0042 给报价快照增加 Key 密文的 SHA-256 摘要，用于确认调价前后还是同一把 Key。每个快照仍保留采样时的凭据版本。目录、标准价、计价条件和对应倍率在同一个同步事务中保存。`model_pricing` 的 JSON `null` 值表示本轮完整核对后分组未列出该模型，键缺失表示未建立这项证据。采集失败写入 `beichen_datasets`，已有报价可用至原定有效期。若账单成功返回但仍无法核实分组，或者确认倍率或分组变化，旧价提前失效。显式停用采价会立即撤销报价。

官网报价的常规有效期为成功观测后 20 分钟，若期间发生高峰倍率切换则提前到切换时刻截止。读取时仍需匹配凭据、分组及当前有效倍率版本。

迁移 0043 仅扩展 `gateway_calls.beichen_base_source` 的具名 CHECK，新增 `teacher_manual_price`，不改历史记录。查找旧约束时同时匹配来源列和原枚举值，保留来源与基础积分的空值一致性约束，以及基础积分乘派发时学校系数等于已扣积分的恒等式。重复执行该迁移仍得到相同约束。

迁移 `0076_beichen_confirmed_price_scope.sql` 新增 `beichen_model_price_defaults`，按供应商、上游型号和生效时间保存面向未来 Key 的教师价格规则。新版全部 Key 操作逐把处理已确认的凭据。独立保存的默认规则适用于生效后新建、且派发前已发现该型号的 Key，显式 Key 定价优先。价格函数保留原上游报价查询，学校价在原名无版本时可匹配大小写变体。新派发保存用于计价的目录原名，转发使用绑定登记的原名。

迁移 `0080_beichen_price_model_case.sql` 增加型号匹配索引。上游和学校报价按忽略大小写的型号选择生效版本，档位快照和回执也使用相同的型号语义。新调用在 `beichen_dispatch_model` 保存计价使用的目录原名，在 `upstream_model_name` 保存绑定派发原名。

迁移 `0083_beichen_dispatch_quote.sql` 增加 `gateway_calls.beichen_dispatch_quote`。派发登记以同一语句的已提交视图保存当时已生效的手动价、官网固定费率、条件报价和适用倍率。开始向上游写出第一字节前，网关在锁定 Key 行的同一事务内核对已选凭据修订、分组、目录、快照时间、上游版本、倍率版本和学校版本，并要求存在可结算报价；任何一项变化都重新选路或拒绝，未确认报价不会写入实际派发。额度试算、派发记录和结算复用这份确认后的快照，首扣、回执补记、待核回放及教师试算也使用它。迁移前无快照的调用按原派发时间查历史报价。保存了缺项快照的调用维持当时的报价状态。

学校参考报价读取当前 `model_bindings`、Key 及分组目录、`upstream_probes` 和当前派发报价。固定跟随费率已经包含渠道倍率，条件价使用快照中的渠道倍率和适用条件。手动价以基础积分保存，读端按实际绑定应用学校系数。跟随报价以 `beichen_panel_snapshots.expires_at` 为准，派发时重新核对条件价与倍率版本。计费刷新临时失败时，仅在 `beichen_datasets` 的 `prices` 记录 `last_error`。明确拒绝或倍率冲突按原规则写入失效快照并标记 `stale_at`。已派发请求按写入 `gateway_calls.beichen_dispatch_quote` 的费率结算，历史记录缺少派发快照时由 `beichen_dispatch_quote_at` 按派发时点查询。完整手动价优先于用量推算价。

教师价事务最多 30 秒，先把新版本写为采样时刻后 1 分钟生效，提交后尝试前移。前移失败仍保留已保存的新版本，到点后自动生效。派发登记时，新价同时满足已提交和已生效才进入快照。

教师按模型设置价格时，读取指定北辰供应商下 `provider_model_catalog.status='active'` 的全部凭据，按凭据 UUID 顺序以 `FOR SHARE OF p FOR NO KEY UPDATE OF c` 加锁，重新核实目录归属后只取一次 `clock_timestamp()`。所有 `beichen_price_versions` 校内价格版本在同一事务内写入，`track='school'`、`source='teacher'`、`basis='manual'` 或 `follow`，并带教师 ID；实际新增的版本共用一个 `effective_at`，相同观察继续幂等。手动输入价、输出价必须存在，费率以「积分/百万 Token × 1,000,000」整数保存，范围为 0..1,000,000,000,000；恢复跟随时四项费率全部为空。HTTP 按模型定价输入为十进制积分字符串，以有理数精确缩放，缺省缓存价按零处理。

固定跟随费率已包含应计渠道倍率，`beichen_token_credits` 已含余额乘 100 的换算。手动费率本身以积分保存，函数结果额外除以 100 得到基础积分。条件价按保存的渠道倍率计入一次。校内价缺少必需费率时，整笔使用该快照内的官网价。首扣已采用官网价的调用在补记时继续沿用该依据。已验证的待核跟随价回执可沿用原始实扣。基础积分再乘派发时保存的学校系数，学校渠道采用 1.10。手动价成功计价的来源为 `teacher_manual_price`。

批量启用按请求顺序去重，每批 1..200 个模型，每项使用独立的 serializable 事务并重试序列化冲突或死锁。目录缺失、已完成发布、线路未就绪或实际可用的北辰线路缺少可计算报价时分别跳过。手动价、含输入、输出和缓存费率的固定跟随价及可计算的纯 Token 条件价都可通过检查。明确为零的缓存费率有效。单模型启用、批量启用和概览预检共用线路计价判断。成功项复用模型、绑定和审计写入，单项失败不撤销其余成功项。

启用前按原始上游名称汇总其校内身份。首次启用可将尚无直接校内关联的候选用于该名称的唯一校内模型，身份来源为 Key 目录中解析出的型号或别名，以及原有北辰绑定。按校内 UUID 执行的批量项仍检查该上游名称下的全部校内身份。多个未确定线路来源须先由教师绑定。选定协议的绑定和模型发布状态在原启用事务内写入。

已有绑定的自动修复只替换停用或退役 Key。Key 状态仍为 active 时，当前凭据版本的目录认证失败标记或绑定协议探活 401/403 会阻断整个启用计划，即使另有一把健康首接 Key。该检查与目录可达性分开，失败项不会写入模型、绑定或发布审计。

北辰报价快照中的空或省略 `billing_mode` 默认按 Token 处理。已明确以 Token 为主的报价可包含按次、图像和视频字段。原始 `model_pricing` 保留官网值。按报价扣分时在 `gateway_calls.pricing_detail.ignored_non_token_fields` 记录值非 `null` 的已忽略字段名，包括零值和空字符串。分档用 `intervals[0].image_output_price` 这样的路径表示。主计费模式未声明且存在非零附带费用时，须有明确的 Token 档位或有效的输入、输出价，其中至少一个价格大于零。

仅含绝对单价的旧档位独立提供输入和输出单价。空白单价按缺项处理，Token 单价为零时仍是有效报价。带倍率的官网档位沿用符合条件的基础价，显式档位价优先，倍率用精确十进制计算。官网档位范围为 `(min_tokens, max_tokens]`，计价时转换为整数下限包含、上限不包含的范围。未命中倍率档时用基础价。绝对单价档有缺项或空档，以及缺少实际使用的缓存价或推理强度倍率时，结算进入待核账。

迁移 0045 给 `provider_model_catalog` 添加非空 `supported_protocols text[]`。目录同步写入适配器枚举，保留同一 Key 版本最近探活确认的协议。已有空数组按目录记录推断，下一次目录写入或成功探活时落库。`upstream_probes` 按供应商、凭据、模型和协议存最新结果，记录 HTTP 状态、受限错误代码、耗时、时间和输出 Token 限制。入库时复核 Key 版本和目录归属，成功结果与协议确认在同一事务保存。概览和最近结果接口只使用当前 Key 版本及目录的证据。

教师模型目录和能力接口读取已有 `model_bindings`、`provider_model_catalog`、`beichen_datasets`、分组观测版本、报价快照以及 `upstream_probes`。读取时用当前凭据版本及已知分组变化约束目录、报价和探活。探活同时核对 `beichen_probe_usage` 的派发时间，避免采用换组前发起、换组后才保存的结果。作废判定读取历史目录、绑定状态与关联渠道，历史用量沿用原账本归属。

探活 HTTP 401/403 在现有 `upstream_probes.detail` 中记录 `probe_auth_rejected=true`。同一线路证据边界内，后续超时或临时失败保留该标记，验证通过时清除。真实网关拒绝继续使用 `gateway_rejected`。新 Key 版本或新分组按当前证据起点重新排首探。

教师首次启用时，按上游名称、已有绑定和 Key 目录别名定位 `models.id`。同名且状态为 `active` 或 `pending_configuration` 的已确认校内目标只有一个时，未关联目标或仍关联历史目标的合格候选可建立到该 UUID 的协议绑定。写入 `model_bindings`、校内模型状态和需要的倍率审计在同一事务提交。阻断时整次操作不产生这些写入。

模型没有活动北辰绑定时，选中的协议可原地恢复对应的 `inactive` 绑定，沿用原绑定 UUID 和优先级。更新条件包括原绑定状态、凭据、上游名和优先级。

`provider_model_catalog.catalog_source` 由迁移 `0061` 新增，无取值约束，默认 `key`，旧官网行回填 `website`。当前 Key 目录写入器只写 `key`，官网目录清理逻辑只处理 `website`。读取端把 `key` 和 `both` 都视为 Key 目录载体；`both` 仍须满足当前目录、分组和探活证据，才能生成线路候选。仅 `website` 的行继续要求已有活动绑定。教师概览的 `models[].catalog_source` 返回该列原值，合并后的 `model_catalog[].source=both` 则由同一行的 Key 与官网证据共同推导。

启用预览读取 `upstream_model_aliases` 时分别解析 `alias.school_model` 与 `provider_model_catalog.model_id` 对应的 `models` 行。别名目标存在时优先使用；别名目标不存在时回退到上游名目标。两条路径同时指向不同的活跃或待配置 `models` 行时，界面分别保留目标并进入多目标阻断。该解析只读，不新增或修复别名记录。

教师概览的目录身份来自 `model_bindings.model_id` 对应的 `models.id`。同一原始上游名分别绑定多个校内模型时，概览按 `models.id` 拆成多行，返回各自的 `school_model` 与同名 UUID 字段 `school_model_id`；绑定证据和启用预览仍按原始上游名聚合，以保持单个启用动作和 Key 线路检查。目录合并以原始上游名到行号数组建立关联，把同一 Key 和官网证据分发给所有同名校内行。各行再按 `preferred_routes`、`bound_routes` 的渠道集合过滤 `catalog_keys`，并从剩余 Key 证据生成 `credential_ids`，避免把其他校内模型的 Key 混入。没有绑定或别名证据的官网目录没有可确认的校内 UUID，该字段省略。库存、价格和 Key 证据查询不新增表或列。

`beichen_probe_jobs` 为每个供应商保留请求、开始、完成时间、错误代码和可续期的执行租约。手动提交可唤醒等待中的任务。执行中的手动请求合并，自动任务接到手动请求后在释放租约时保留它。未完成任务保留原开始时间，单批尝试用满 32 次后领取新的 `job_id`，跳过原开始时间以来已完成的线路。仍有可派发线路时约 5 秒后续跑，日预算用尽后等北京时间零点。`beichen_website_catalogs` 按凭据保存最近核实的官网分组型号清单、Key 版本和时间，供按 Key 核对和能力诊断使用。

续批判断网关拒绝线路是否已复测时，尝试必须同时匹配当前 `credential_revision`、`group_id`、`evidence_since` 和派发时间边界。旧 Key 或旧分组下迟到完成、或缺少证据字段的历史尝试不作为本轮已完成，至少会再真实派发一次；同一当前证据下仍只复测一次。

迁移 `0079_scan_progress_and_retry.sql` 记录普通供应商的 `provider_catalog_retries`、网页会话代号 `session_generation`、探活延期时间及逐笔回执进度。普通目录同步保存前复核地址、供应商版本、Key 版本和扫描顺序。目录失败只推进重试时间。供应商及其 Key 批量写入共用同一事务和供应商行锁，保存后仍需至少有一把 Key。探活用量外键继续保护历史。

迁移 `0081_beichen_scan_evidence.sql` 增加 `beichen_datasets.catalog_complete_at`，只记录最近成功且有完整分页证据的 Key 清单。没有该时间的旧目录仍能证明已观察到的型号。目录比对还要求当前分组和凭据版本一致、没有未确认的型号缺席。官网 Key 分组历史中的无组记录同样参与失效时间计算，因此 A → 无组 → A 后不会重新采用第一次 A 组的目录或探活。

实际 Key 目录扫描确认临时中断时，在 `maintenance_state` 写入 `beichen_catalog_grace/<credential_id>`，保存凭据修订、分组、失败时间和进入宽限前的成功时间。同一身份的目录成功时间或型号 `last_seen_at` 满 72 小时即失去宽限。官网目录单独发现分组变化时，`beichen_website_group/<credential_id>` 记录凭据修订、目标分组和变化时间。同一修订及分组的目录、探活和报价据此判断证据的有效起点。未声明分页结束的非空有效响应证明目录授权恢复，只刷新见到的型号，保留 `catalog_complete_at` 和已有宽限。解除目录拒绝时，未见到的旧型号写入 `missing`，初始值 0 表示等待再次见到，不计为完整扫描缺席。无分页证据的空清单不能解除拒绝。`beichen_catalog_shrink/<credential_id>` 记录完整扫描发现的型号缺席。完整扫描确认缺席一次即失去当前资格，三次后目录行转为 `inactive`。部分清单明确再见到某型号时，清除该型号的缺席记录。

探活先预留当天和当批次数，收到可确认的观测后保存状态、用量、终态及适用的上游 `retry_at`，再按线路分别提交最近结果。单条写入故障后，其他线路可继续派发和保存。任务约 5 秒后补写失败的最近结果。写入前在凭据锁内复核 Key 版本和分组证据，过期尝试只保留在历史。针对 HTTP 402、408、429 和 5xx 保存上游给出的未来截止时间，按当前 Key、证据边界、型号与协议取有效的最长截止时间。手动探活筛选时排除本轮开始前的 HTTP 402 及历史 401/403 等待，保留原尝试记录和本轮新收到的等待。冷却等待不写最近结果。失败保留当前 Key 与分组下的 `last_passed_at`，成功时推进到本次派发时间。账户倍率表返回 402、429 或带 `Retry-After` 的暂时错误时，本轮 billing 不推进 `last_success`，保留上次倍率，`last_error` 记录 `rate_limited` 或 `budget_exhausted`，`next_attempt` 取上游截止时间。

迁移 `0095_beichen_probe_terminal_results.sql` 增加终态 `terminal_result` 及分组证据 `evidence_since`、`group_id`。新探活的每次真实观测均写入终态，含有上游等待要求或后续即时重试的尝试也有独立结果。续跑按原任务开始时间及供应商、Key、型号和协议查找最新尝试。凭据版本、证据起点和分组一致且快照落后时可按原派发时间补写。分组拒绝标记中 `catalog_denied=true` 和旧版无线路来源的目录标记可作为整 Key 证据。`probe_routes` 仅记录对应型号和协议。

迁移 `0096_beichen_probe_route_health.sql` 给 `beichen_probe_usage` 增加可空的 `upstream_request_id`、`upstream_key_id`、`upstream_user_id` 和 `dispatched_at`。可信的单个规范响应 UUID 按北辰流水原样保存为 `client:<UUID>`。Key ID 取预留时与凭据版本相符的生效面板绑定，账号 ID 从该版本和 Key 的流水检查点读取。缺失或歧义时保留 NULL。`checked_at` 保留用于预算的预留时间，`dispatched_at` 在实际发出请求前写入，跨零点失败日按后者归属。

0096 只执行加列和创建函数的短事务，不建索引。部署提交后，在维护窗口分别执行两条 `CREATE INDEX CONCURRENTLY IF NOT EXISTS`。线路观测索引按供应商、凭据、型号、协议、凭据版本、证据起点和派发时间筛选，请求索引按供应商、上游 Key 和请求标识关联流水。索引名与完整语句记录在迁移文件注释和本分支的探活返工报告里。索引缺失不影响功能，只影响历史增长后的查询耗时。并发建索引失败会留下 `pg_index.indisvalid=false` 的无效索引；先检查该字段，执行 `DROP INDEX CONCURRENTLY` 删除无效索引后重建，再确认 `indisvalid=true`。

`beichen_probe_failed_three_days` 读取同一供应商、凭据、型号、协议、版本、证据起点和分组的尝试。按实际派发时间先排除通过日期及之前的记录，再查三个相邻的已结束失败日。本地等待、仅预留、取消、本地解密失败和证据不足的历史行均不参与。旧版带真实 HTTP 失败和 `retry_at` 的记录仍可参与。已满足三天的线路在下一次通过前维持降级，新版本或分组重新建立证据。判断“曾通过”时同时读最新快照与当前证据边界内的尝试成功行，兼容 0.30.4 在后续 404 中清空快照 `last_passed_at` 的历史。

迁移 `0048_beichen_website_directory.sql` 新增 `beichen_website_directories`，以 `provider_id` 为主键，外键指向供应商并随其删除。`platforms` 为 JSONB 数组，每项保存渠道编号与名称、渠道状态、平台、分组资料、型号原名、原始计价条件和采集时间。价格未知时保留 JSON `null`。一次完整采集原子替换快照并更新 `last_success`。部分解析失败或平台覆盖待核验时，按渠道和平台保留未重新核实的片段及原采集时间。分组可带 `observed_at` 和 `retained`，旧快照使用平台的采集时间。`beichen_crawl_runs.failures` 保存片段失败、沿用标记和各疑似缩水平台的确认记录。超时、授权失败或未返回可读型号时保留快照。`last_error` 记录可公开错误，`failure_count` 和 `next_attempt` 保存退避进度，自动重试间隔从 1 分钟逐步增加到 32 分钟。`lease_id` 和 `lease_until` 防止多实例重复执行和失效任务覆盖新快照。

型号和分组列表完整时，每个渠道下的平台独立确认缺席或缩水。连续三轮一致后采用本轮结果，已经确认下线的平台退出快照，仍待核验的平台保留上次数据。单模型报价格式错误时，本轮目录保留型号和分组并将其 `pricing` 存为 `null`，历史版本可供核对。单模型协议格式错误时，目录保留其报价与归属并省略协议字段。两类错误都记录在 `failures`，型号和分组完整时仍可推进覆盖确认。目录存在部分失败时保留上次 `last_success`。

北辰定时账单扫描、定向目录重扫及 `providercatalog` 共用每把 Key 的 `beichen_datasets.kind='billing'` 90 秒租约。应用在写入事务中校验租约和凭据版本。`kind='catalog'` 的 `last_success` 只随采纳的目录结果前进。新读到的型号立即写入。每个缺席型号在同一凭据版本的三次完整扫描中都缺席后，目录行才标记为停用。进度按型号保存在 `maintenance_state` 的 `beichen_catalog_shrink/<credential_uuid>`，部分扫描和读取失败保留此前已核实的次数。限流时写入 `next_attempt` 供目录任务共同退避。`kind='billing'` 的 `website_group_observation.key_billing_missing_fields` 可记录 Key 账单原始响应缺少的字段。

迁移 `0103_beichen_catalog_evidence_capacity.sql` 将 `maintenance_state.last_error` 从 `varchar(1000)` 扩为 `text`，防止多型号缺席或批量拒绝记录超过长度而回滚。明确的 `GROUP_NOT_ALLOWED` 写入 `maintenance_state` 的 `beichen_group_denial/<credential_uuid>`，按当前凭据版本和已知分组使用。其 JSON 保存 `credential_revision`、`group_id` 及目录拒绝标记，探活拒绝按协议和模型写入 `probe_routes`。成功读取目录清除目录标记，对应线路的核验单独清除自身标记。普通 HTTP 401/403 的目录鉴权失败按凭据版本保存在 `beichen_catalog_auth/<credential_uuid>`，成功扫描后清除。

教师覆盖、绑定重建和学生模型状态共用 Key 版本、分组变化时间、分组权限及目录采集时间校验。历史导入的 Key 条目可提供单模型的列出证据。判断型号缺席和重建绑定需要 `kind='catalog'` 有本凭据及当前分组的完整成功快照。目录、计费和 Key 核对在保存证据前取得按供应商划分的共享咨询事务锁，重建确认尝试取得同一把锁的排他模式。事务提交或回滚时自动释放锁。重建确认还持有供应商行锁，与别名、官网 Key 清单和凭据写入互斥。确认事务在提交前用新语句重读已提交的证据，出现锁冲突或证据变化时回滚本次全部绑定变更并返回 409。

`0050_beichen_crawl_runs.sql` 新增 `beichen_crawl_runs`，按 `provider_id` 只保留每个供应商最近一次后台抓取的摘要，外键随供应商删除。`started_at` 记录发起时间，`duration_ms` 记录读取与解析耗时，`platform_count`、`group_count`、`model_count` 记录本轮读到的数据，`expected_model_count` 记录原响应中可辨认的去重型号数。`failures` 是 JSONB 数组，包含渠道、能辨认的平台、字段位置和错误原因。结果在同一条数据库语句中随快照及退避状态更新，只有持有有效抓取租约的任务可以写入。部分结果的计数基于合并旧快照之前的本轮响应。

`0053_beichen_panel_accounts.sql` 以 `provider_id` 为主键记录北辰网页登录配置。邮箱、密码、访问 Token 和含 Cookie 名的续期凭证分别加密为 `bytea`，密文与供应商 ID、字段名绑定。`mode` 为 `password` 或 `token`，`status` 为 `none`、`active`、`expired` 或 `error`。

`created_by` 指向最近一次提交或清除凭证的教师，`updated_at` 记录最近一次状态写入。`last_verified_at` 记录最近一次成功验证时间，`expires_at` 保存已知的访问 Token 到期时间。连续失败次数和中文原因分别保存到 `failure_count` 与 `last_error`。验证或续期成功会清空失败状态。清除保留状态为 `none` 的空凭证记录，阻止旧的环境令牌及本机授权重新进入同步链路。已加载的版本交付会话可继续读取目录、价格及已核对的账单。

同一供应商的登录、续期和清除在同一数据库内按事务锁串行执行。并发请求用访问 Token 的密文版本标识所用会话，迟到的认证失败不会覆盖已经续期或替换的新会话。教师手动抓取与定时抓取共用 `beichen_website_directories` 的租约和 `beichen_crawl_runs` 的最近结果。

替换和清除凭据会生成新的 `session_generation`。官网目录、Key 清单及单 Key 的采价和用量任务在保存前复核会话代号及实际使用的令牌版本。旧会话结果会丢弃。新密码登录失败保留可用旧会话及原授权。Token 临时验证失败时保留最近成功时间和原令牌，`next_attempt` 给出再次验证时间。

官网目录与 Key 清单各自在保存事务中复核实际读取所用的会话版本。数据库登录锁定账号行并核对访问令牌密文。随版本交付的会话在当前服务进程内维护版本号。每次成功安装上游续期结果或显式替换令牌对时递增一次，包括只轮换续期令牌。上游续期失败和重试写入轮换文件沿用当前版本号。请求遇到 401 后如需重读，保存检查以重读实际使用的版本为准。交付会话的检查与提交共用续期锁，确保版本在这段时间内一致。

版本已更换时，仍持有有效租约的任务记录会话错误和退避进度。目录保留已存的平台、原始响应、报价历史和 `last_success`。Key 清单保留已存的条目、倍率历史和 `last_seen`，本轮状态记为 `unavailable`。

旧的学校本机授权由服务器随机生成。数据库仅保存 `local_grant_hash`、`local_granted_by` 和 `local_granted_at`。每个供应商保留一份授权，替换或清除网页登录配置会删除它。访问 Token 自动续期时保留授权。本机窗口保存的会话以系统用户目录下的加密文件持久化，由本机爬虫读取。

迁移 `0055_beichen_website_keys.sql` 中的 `beichen_website_key_sync` 按供应商保存最近成功时间、同步状态和租约。`beichen_website_keys` 按供应商和北辰 Key ID 保存名称、最多 10 字符的前缀、官网分组 ID 和名称、精确分组倍率、上游状态及创建时间。唯一匹配的行关联 `provider_credentials.id` 和学校凭据密文的 SHA-256 摘要。密文轮换后，旧的匹配在读取时失效。同一事务替换完整清单、更新同步时间并写入变化的分组倍率版本。失败更新保留已有清单和最近成功时间，并在 `maintenance_state` 的 `beichen_key_inventory/<provider_uuid>` 记录失败原因或身份冲突。

官网已停用的 Key 仍可保存唯一匹配关系，匹配后的 `enabled=false` 会使对应北辰线路停止派发。

迁移 `0072_beichen_channel_identity.sql` 给 `beichen_provision_channels` 增加 `registration_provider_id` 与渠道联合唯一约束。状态和成员关系的触发器为每个供应商下的渠道选出当前登记凭据。执行本版本的 0065 时，只有实际更新为停用的凭据会在 `maintenance_state` 留下退役标记。0072 将该标记和官网 Key ID `12098` 作为强证据保存到 `beichen_credential_retirements`。仅命中时间窗的记录标为 `pending_confirmation`。曾执行旧 0065 的数据库沿用已保存的证据，缺少强证据的历史候选需教师确认。0072 SQL 可重复执行，回填保留现有活动渠道登记。`beichen_cleared_panel_keys` 保存因重复归属而清除的冲突映射。后续官网 Key 编号在同一供应商内按事务锁独占登记，已保存的调用归属和回执版本继续按原记录读取。

多页清单以两次完整遍历结果为准，按 Key 编号核对集合、分组、状态与其他已读字段。任一遍历的分页校验失败且未在重读后恢复，或两次完整结果不一致时，记录 `unavailable` 和诊断，沿用上次已保存的清单和 `last_seen`。

迁移 `0056_beichen_website_key_rate_versions.sql` 新增官网 Key 倍率历史。`beichen_website_key_rate_versions` 的索引按供应商、北辰 Key ID 和版本序号倒序定位最新版本。分组 ID、名称、十进制倍率、高峰开关、倍率或时段有变化时，在刷新清单的同一事务内追加 `observed_at` 与 `changed=true`。首次观察的 `changed` 为 `false`。即使学校凭据尚未匹配、Key 从当前清单消失，已记录的官网倍率历史也能按原 Key ID 查阅。升级后首次成功同步会建立基线，已有当前清单在此之前仍可读取。

官网 Key 清单确认分组或基础倍率变动后，在 `beichen_multiplier_versions` 写入新的 `group_id`、`group_rate` 和 `observed_at`，并结束先前仍有效的报价和在途旧采价任务。基础倍率观察项的 `stale_at` 等于 `effective_at`。最新分组的网页报价和生效规则核对后，采价任务会写入可用于结算的版本。未知分组或停用 Key 的旧价失效。

迁移 `0051_beichen_billing_observations.sql` 在 `beichen_multiplier_versions` 保存当前 Key 的 `group_id`、`group_rate`、高峰开关、倍率及起止时间。版本的 `observed_at` 是首次采样时间，旧格式缺采样时间时记录本地读取时刻。迁移前的版本保留原生效时间，新增字段可为空。同步在核对 Key 版本及租约后，以数据库时刻作为新版本的 `effective_at`。相同计费规则重复读取只推进 `beichen_datasets.last_success`。分组或任一倍率规则变化时，报价快照与同一轮倍率版本关联。

对采用官网报价的渠道，计费同步遇到官网账户倍率表整表失败、缺组或单条损坏时，先按 Key 与分组证据判断能否回退。无冲突且 Key 分组、标准余额计费、默认倍率和高峰关闭均明确时可写 `group_rate`。同一分组任一 Key 出现账单倍率与默认值不同、分组号冲突或高峰冲突时，整组停止形成回退倍率。明确拒绝或证据冲突在最近的倍率版本写一次 `stale_at`，并写入无 `expires_at` 的失效快照。临时读取失败只记录 `last_error`，保留原快照和倍率直到其自身 `expires_at`；不写报价宽限，也不提前标记陈旧。成功恢复时重新开立版本，即使数值相同。原有版本的用量仍按此前保存的派发报价查询。

迁移 `0070_beichen_account_rate_source.sql` 给倍率版本增加可空的 `account_rate_source`，原约束对非空来源只允许 `key_billing` 与 `peak_enabled=false`。迁移 `0071_beichen_group_rate_source.sql` 按 `0070` 的约束定义定位旧来源约束并重建：来源为空时允许任意高峰状态（包括 `peak_enabled` 为空）；`key_billing` 必须明确 `peak_enabled=false`；数据库约束为兼容历史版本仍保留 `group_rate` 且高峰启动或关闭的来源，但当前采价只会在高峰明确关闭时新写 `group_rate`，高峰开启或未知只能保持待核，不能形成新的回退倍率。未知高峰状态不能标记为这两种来源，只能保留空来源并走既有非回退路径。来源变化时会开立新版本，报价快照引用对应版本；0070 之前的倍率版本来源为空，0071 升级会保留 0070 已写入的 `key_billing`。

迁移 `0059_beichen_billing_group_observation.sql` 在 `beichen_datasets` 的 `billing` 行增加 `website_group_observation`。计费同步与单 Key 核对在当前凭据版本与各自租约仍有效时共用该字段，按核对时间保存最新的分组状态。Key 清单确认分组后，即使报价和有效倍率获取失败也可保留分组元数据。身份或分组归属无法确认时可记录 `pending`。概览可采用同凭据的更新清单分组资料，原权限拒绝只随同一组保留。计费仍读取正式倍率版本及其报价快照。

`website_group_observation` 由 `billingGroupObservation` 编码。外层保存 `group_status`、`checked_at`、`credential_revision`、可选的 `website_key_id` 和当前分组字段；`billing_account_rate` 子对象保存 `group_id`、可选 `key_id`、`rate`、`source`、`key_checked_at`、`credential_revision` 和 `last_success`。首次成功计费前，Key 能力页可从该 Key 自己的 `website_group` 官网核对快照读取直接账户倍率；只有 30 分钟内且分组配对时展示，过期清除。只有官网表直接值和 `key_billing` 账户倍率需要子对象的 `credential_revision` 与当前数据集凭据修订一致，且 `last_success` 等于当前 `beichen_datasets.last_success`；`group_rate` 由匹配的当前倍率版本直接提供，不依赖该子对象。账户倍率证据轮次或修订不匹配时只隐藏账户倍率，不撤销报价；确认 Key 编号变化、同 Key 换组或无组时，失效当前倍率和报价，历史版本保留。没有对应 `key_id` 证据的 0070 个人倍率在首次确认绑定后重新采价。Key 身份刷新会合并上一轮 `billing_account_rate`；计费失败或没有有效来源时移除该子对象。`key_id` 只表示 `key_billing` 的原证据 Key。旧快照不满足绑定条件时不展示，当前 billing 成功轮次写入的官网直接表值优先。这里使用现有 JSON 子对象，`0071` 不新增列。

`confirmed_key_binding` 保存最近确认的 Key 与分组绑定，字段为 `key_id`、`group_id`、`checked_at`、`credential_revision`。`group_id=0` 表示明确无组，省略 `group_id` 表示已确认 Key 编号且分组未知。清单或网络失败保留最近确认绑定。同一 Key 省略分组时保留原绑定，新 Key 编号可独立更新绑定。单次独立的 Key 用量核对请求失败时，既有已核实报价仍可为 `current`。官网 Key 清单成功返回但缺少 `group_id` 时保留既有确认绑定，当前报价可能按清单核验规则失效。`applyBillingGroup` 对 JSON 子对象只在凭据修订匹配时采用，当前清单的较新绑定可以覆盖旧绑定；请求发出时记录 `checked_at`。`saveConfirmedKeyBinding` 在凭据锁内比较 Key 编号和分组，确认变更后撤销旧报价及在途账单租约。较早请求的结果与新绑定冲突时，释放任务租约并保留既有计费和用量结果。

迁移 `0052_beichen_key_usage.sql` 添加 `key_usage` 同步任务。迁移 `0054_beichen_key_website_evidence.sql` 增加 `website_key_id` 和 `website_group`。`beichen_key_observations` 以渠道凭据 ID 和密文摘要识别同一把 Key，保存官网身份、分组模型、目标倍率、是否预期含 Claude、抓取时间及最近错误。有效租约和凭据版本一致时才能提交。同组读取失败会保留上次成功内容并标记陈旧。确认切组后，上一组型号退出当前分组展示。迁移前的公开账号观测保留历史行，教师查询只采用有官网身份的 Key 数据。

`beichen_key_usage_days` 按 Key 和北京时间日期保存 `daily_usage`、`model_stats`、`unit` 和抓取时间。只有完整读完该 Key 该日的分页并核对每笔归属，才写入带 `website_key_id` 的新快照。`raw_website_pages` 加密保存完整响应字节，包括未知字段和可选的图像、视频字段。原价和实付以精确十进制相加，缺失值为 `null`，明确的零保持为零。

当该日所有流水的分组相同且均明确给出分组号时，`daily_usage.group_id` 记录该组。回退核验要求当前凭据密文摘要、官网 Key 编号和分组匹配，并用最近 30 分钟抓取的北京时间当天用量精确核对实付除以原价。

迁移 `0086_beichen_reconciliation_evidence.sql` 为 `beichen_daily_usage` 加入由来源生成的 `currency`。新旧 `source='export'` 都保存 `USD`。`csv` 继续使用手工日汇总的北辰余额单位。主键加入 `source`，同一渠道、账日和型号的官网导出与手工更正可同时保存。旧版已覆盖的原始金额只能从原 CSV 重新取得。迁移清除仍有官网导出证据的旧 `billing_checks` 人民币差额，并保留 `upstream_currency` 与 `upstream_actual_cost`。

迁移 `0091_beichen_page_rejections.sql` 新增 `beichen_page_rejections`，记录归档或回执页中无法解析的原始行。每条记录保存阶段、供应商、凭据、官网账号与 Key、行号、页内位置、稳定原因码、SHA-256 摘要、首次和最近发现时间、尝试次数、下次重试时间及解决时间。唯一键防止同一坏行重复累积。原因码包括 `invalid_row_json`、`invalid_row_identity`、`invalid_row_field`、`invalid_actual_cost` 和 `conflicting_cache_creation`。凭据与供应商外键均为 `ON DELETE RESTRICT`。

日对账、区间对账和账务诊断按北京时间账日及原官网 Key 选用已完整读取的长期归档，其次采用单 Key 日快照。历史归档核对账号、上游 Key ID 和学校渠道，检查点须达到次日零点。已结束的快照须在次日零点后抓取。手工 CSV 按型号更正，其他官网型号继续参加汇总。若多个官网 Key 使更正归属无法唯一确定，保留官网数据并将账日标为不完整。快照缺少足以重建总额的模型明细时保留已知型号，账日汇总金额为空。未被官网日账确认的逐笔导出作为补账展示，完整性仍取决于官网证据。

区间对账在同一个只读快照内计算两侧汇总、严格账日、未关联归档页和学校探活费用。归档分类按同一口径和复合归档行键计算，顺序为冲突、已定位校内调用、精确身份线索不全、仅有排查候选、缺字段或无校内证据。渠道、Key、型号和时间附近的候选只用于诊断。跨零点查询仍复核完整派发时间窗。可重叠的原因随行返回，按类别筛选后的分页游标绑定该类别。分类读取故障可回到原归档列表。自动结算状态用独立查询读取全部日期的本地队列，统计仍待核且尚无未完成任务的调用，状态查询出错时主报告可继续返回。

迁移 `0097_beichen_probe_expenses.sql` 为 `beichen_probe_usage` 增加可空的 `receipt_response_id`、`receipt_upstream_user_id`、`receipt_upstream_key_id`、`receipt_sent_at`、`receipt_finished_at`。官网账号和 Key 同时保存，必须能从原渠道修订的有效绑定和已核实官网账号取得。旧尝试保留空凭证。单线路测试和通用模型诊断标为 `manual_diagnostic`，批量探活日限额沿用原口径。新增响应号及按渠道、型号、时间查找的索引。迁移同时为 `beichen_call_receipts` 增加可空 `upstream_user_id` 和非空 `upstream_user_ambiguous`，按响应号、渠道、官网 Key、行号、型号和发生时间聚合原归档候选。只有一个账号时回填并清除歧义；多个账号时保持账号为空并标记歧义；缺少归档证据的历史行保持空。新回执写入时若归档已存在，从同一归档证据保存账号。若回执先到，归档事务在写页时幂等回填，探活扫描开始前再重试一次，覆盖回执与归档交错提交。最坏延迟到下一次探活扫描。

`beichen_probe_expenses` 使用归档行的 `(upstream_user_id,row_id)` 作主键和外键，`probe_id` 唯一并引用探活尝试。保存 `match_source=response_uuid`、`match_version=1`、确认时间与当时已知的实扣。官网行号只在原官网账号内唯一。正式回执是否占用同一行按校内渠道、原官网账号、官网 Key、型号、发生时间和行号判断，不要求两个响应号相同。跨渠道、跨 Key、型号或发生时间不同的同号行不构成占用。账号仍为空或标记歧义的回执只作为待核占用，不确认探活费用；扫描不会在多个账号中任选。学生响应号与探活响应号自身仍按全局唯一核对。后台锁住响应号后重查唯一性，再按约束幂等登记。探活响应登记、学生响应认领与回执结算共用响应号事务锁。存在同一身份下的学生调用、响应声明或正式回执冲突时隔离该笔。已核实归属从 `beichen_probe_expenses_current` 读取归档的当前实扣，官网更正随读侧反映，首次确认值保留。归属后来出现冲突时从当前学校费用移出，保留关联以供审计。费用只接收合法余额实扣，缺少金额保留空，Token 缺项不阻止归属。

渠道账日按渠道和日期计数，`covered_dates` 汇总各应同步渠道都已同步的日历日，`eligible_dates` 进一步要求关账、证据新鲜和金额可比。北辰证据中明确上报的总 Token 为 0 时保留为已知值，分项缺失仍标为部分回报。归档表缺少逐笔时，官网日快照依然可以给出各自观察到的笔数和 Token。

`beichen_key_usage_days` 的唯一约束包含凭据、密文摘要、日期和官网 Key ID。同一凭据和密文复用时，旧官网 Key 日账仍保留。日对账以“供应商、官网 Key、北京时间账日”为逻辑唯一键；同一官网 Key 即使被另一校内凭据再次刷新，也只选一份快照，历史完整且未陈旧的快照优先保留原凭据归属。已结束账日按快照记录的官网 Key 归属读取。当天快照仍核对当前凭据和抓取新鲜度。北辰 Key 或供应商的 DELETE 在同一事务内改为停用并保留原 ID、目录历史及线路关系，仍会校验已发布模型的最后可用线路。日快照、长期归档检查点和回执扫描进度的凭据外键使用 `ON DELETE RESTRICT`。

`beichen_usage_checkpoints.failed_at` 记录最近一次网页读取失败。轮询按「2 分钟内失败」排到最后，再按 `last_success` 从最久未成功排起，因此持续失败的渠道不会永久占据每轮开头；成功读取会清空该标记。进程停机导致的取消不是读取失败，不撤销 `caught_up`，恢复后从原分页续传。

归档先领取相应凭据和分页检查点的租约，再向官网发出请求。`beichen_usage_checkpoints` 的主键是凭据、官网 Key ID 和凭据修订时间。新修订开启自己的进度，旧修订保留 `confirmed_through`。已结束账日只查同原官网账号和 Key 的确认进度，当天要求当前修订读到末页且最近一轮无错误。可重试失败保存 `retry_at`，上游要求更晚重试时采用其时间。分页响应按行解析，单行金额、缓存冲突或字段格式错误只写入 `beichen_page_rejections`；同页合法行照常归档，回执匹配照常补记。存在未解决坏行时检查点保持 `caught_up=false`，`last_error` 使用 `archive_rejected_rows:<reason_code>`，下一轮从首页自动重查。坏行修复后对应记录写入 `resolved_at`，不再阻塞账日完整性。

`beichen_receipt_scan_progress` 按凭据保存本批目标、已匹配回执、下一页、上一页边界和补记队列。工作进程取得租约后才读取官网，租约到期可由另一进程接续并复核上一页。保存的会话指纹只用于确认读取来自同一会话。补记失败的回执可单独重试，调用回执的唯一约束保护已经入账的调用。

结束调用移动三层月桶时，若桶行缺失或 `pending_milli` 不足，会在同一事务内按可归属月账本和仍在途调用的预留重建该月桶，再重试一次。重建仍失败时该笔保持待核，`pricing_detail.ledger_retry_reason` 记录原因，下一轮自动恢复再次尝试。无法重建的历史归属会持续保留错误和待核预留，后台在账本数据恢复后重试。

学生项目与教师学生行的 `legacy_aggregate_gap` 是只读差额：`project_member_month_credit_buckets` 的已用总额减去 `monthly_usage_cube` 同月可归属金额。0015/0017 迁移删除的重复 Key 明细无法还原，正差额标为「历史汇总缺明细」，不改写桶、不清空明细、不参与扣款和待核判断。

`beichen_crawl_runs.raw_website_response` 保存最近一次可解析渠道响应的完整 JSON 字节。分组专属型号及报价在官网目录中带 `group_id`。采价成功时 `beichen_price_versions.group_id` 与同轮 `beichen_panel_snapshots.group_id` 和倍率版本对应。快照只供后台取证，教师接口返回归属和计费字段。

迁移 `0057_beichen_group_price_observations.sql` 按 `provider_id`、`group_id`、模型原名和 `observed_at` 保存官网报价版本。`pricing` 保留原始报价结构，`group_rules` 保存分组默认倍率 `rate_multiplier`、账户倍率 `account_rate_multiplier`、来源 `account_rate_source`、Key 编号 `account_rate_key_id` 和高峰规则，`unit` 固定为「元（北辰余额单位）」。目录租约仍有效时，同一事务写入抓取结果和新版本。同一分组和模型的报价或规则改变时新增版本，重复观察只刷新最近抓取结果。部分失败时只记录本轮核实的分组。官网 `GET /api/v1/groups/rates` 直接命中时保存账户倍率，来源和 Key 编号省略。成功读表但缺组时，只有该组仅有一把活跃 Key 且 Key 账单与最近 30 分钟完整用量通过核验，才保存 `key_billing` 和 Key 编号；Key 证据不足时，标准分组只在默认倍率有效且高峰明确关闭时保存 `group_rate`，且不带 Key 编号。同一分组有多把 Key 时，任一 Key 的账单倍率、分组号或高峰冲突优先于其他 Key 的 `key_billing` 或 `group_rate`，冲突组不发布新的回退倍率。账户倍率表整张读取失败、缺组或单条损坏时，无冲突分组可按上述条件形成回退，已有有效分组历史可独立写入；存在冲突时保留旧历史并阻止该组回退。`beichen_crawl_runs.account_rate_error`（接口 `last_run.account_rate_error`）在无冲突整表失败时记录「官网账户倍率表读取失败」，存在冲突时记录「北辰账户倍率证据冲突」及具体原因。`key_model_comparisons` 保存最近一轮按凭据查到的 `/v1/models` 对照，`key_model_error` 保存整批读取错误。

共用目录发布 `key_billing` 的前提是该组只有一把活跃 Key 且该 Key 通过回退核验；`group_rate` 是分组级来源，不要求单一 Key，也不保存个人 `account_rate_key_id`。官网目录未列出的分组继续使用既有 Key-only 路径，不写入共用 `group_rules` 的回退倍率。

单 Key 采价把账单与官网分组规则的吻合或冲突写入 `website_group_observation.billing_rate_evidence`。该观测绑定 Key 编号、分组和凭据版本。同组采价在事务内串行核对当前 Key 观测和近期官网目录的分组冲突。发现冲突的刷新记录待核并停止写入回退报价，保留历史账务记录。

迁移 `0058_beichen_usage_derived_prices.sql` 把 `source` 纳入分组报价观察的主键。官网抓取只追加 `source='website'`，历史流水证据为 `derived_from_usage`。Group 16 两条反推记录各来自 6 笔流水，取复核窗口结束时间 `2026-11-21 20:14 +08:00` 作为 `observed_at`。0.60× 保存为核对时观察到的倍率（测试样例）。输入和输出保存为每 Token 的基础元价，缓存单价缺省。

历史流水反推费率保存在分组观察中供核对，当前同步只发布符合报价要求的费率。已有 `beichen_price_versions` 反推历史保留来源、观察时间和生效时间供审计。派发报价只有反推价且无适用教师手动价时，结算以 `derived_price_requires_review` 进入待核。自动收口使用原派发报价中的正式费率或后续符合条件的唯一回执。

导师批准申请时，同一事务锁定项目、所属组织、待审 Key 与当月项目 bucket。更新 `project_month_credit_buckets.allocated_milli` 时，条件包含 `project_id` 和当前上海月份。任一步骤失败时，Key 状态、额度、成员关系和审核记录一起回滚。

迁移 0035 为北辰 HTTP 请求固定发件时的北辰 Key 数字编号与授权版本。网关收到北辰的 `X-Client-Request-ID` 后记录其 UUID。`beichen_receipt_response_claims` 记录编号的占用和冲突。`beichen_call_receipts` 保存精确匹配的上游流水行号、请求编号、模型、北辰实付金额、普通输入、输出和缓存读写，独立保留网关原始回包。补记、更新月桶和保存流水在一个事务内完成；流水号、请求编号和本地调用分别唯一。一个实际余额单位乘 100，流水金额已含北辰倍率。

## 10. 相比参考项目删除的结构

- 用户：删除第三方 SSO、权限位掩码、额度、余额、计费和软删除字段。
- 组织：删除 `code`，名称作为唯一的人类可读标识。
- 项目：删除 code、type、owner、预算及用量字段。
- 供应商：删除接口类型、超时、自定义 Header JSON；协议适配下沉到模型 binding。
- 模型：删除市场价格、智能路由和计费字段。
- API Key：删除 JSON allowlist、RPM、Token 限制；模型白名单规范化为关联表，新增月度 credit 额度。
- 全部删除：余额 billing、RPM/Token 限制、notification、soft-delete、internal usage/monitor 路由相关旧结构；新的 credit usage 表见上一节。

官方控制台的工作区路由名称仅用于前端导航，并与中文页面标题分离；该路由契约不增加数据库表、字段、索引、枚举或迁移。

官方控制台的页面动效、加载骨架、网络活动计数、提交中状态和启动时的 bootstrap single-flight 全部为浏览器内存 UI 状态，不写入 PostgreSQL 或 Redis；本功能不增加表、字段、索引、枚举、关系、事务或迁移。

### 缺终态调用的最终结算

未接入新策略的 `pending_review` 且 `beichen_review_reason='missing_terminal_usage'` 的调用，按 `COALESCE(finalized_at,created_at), id` 从早到晚处理。宽限期给迟到的上游终态和回执留出时间。每笔独立事务先锁学生，再锁调用并重新核对状态、原因和等待时间。已接管的记录按上文持久任务规则复核。

旧策略仅在内存中重建定价用量。保留已知缓存读、未命中和写入，缺失的输出计 0。Anthropic 普通输入与缓存分列，OpenAI 输入总数包含缓存。缓存分项冲突、计数互相矛盾等解析证据不完整时继续等待证据。缓存费率无法唯一确定或输入不足以确定价格档位时按 0 核销并留痕。原始计数与中断状态继续保留。按派发时价格和现有学生上限记账，调用、额度桶、月度汇总与轮次一起提交。零元与正额都落为 `charged/charged`，清空待核原因和预留。旧结算仍适用已有回执补差资格，受自动收口保护的账采用仅对账的迟到规则。

父缓存总量大于已确认时长子项时，剩余写入没有确认时长，两侧都有报价时按两种时长中较低的价格计价；只有一侧有报价且另一侧写入未确认时按缺价核销；某个时长被明确报为 0 次时排除该时长，全部写入按另一时长计价，另一时长缺报价则按缺价核销。数值矛盾、解析冲突等已知无法自动处理的记录会在 pricing_detail 标记 terminal_blocked，不再占用后台候选窗口；成功结算会清除 terminal_blocked 和 terminal_retry_epoch。单笔事务失败会回滚并写入约 55 秒重试退避，下一次 60 秒扫描重试；后续正常记录不会被它占满整批。批量上限只统计成功结清的笔数。
`pricing_detail` 追加 `terminal_missing=true`、`terminal_policy="known_only"`、`known_input_tokens`（含已知缓存）、`known_output_tokens`、`processed_at`（UTC）和 `priced`。Gemini 的已知输入包含工具提示计数，已知输出包含思考计数，总 Token 保留用于一致性核对。无法定价或没有可计费用量时 `priced=false`，`reason` 记录核销原因。历史报价和原始缓存证据随明细保留。
