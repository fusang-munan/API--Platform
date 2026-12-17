# Nebula 测试与故障排查

学校证书通知使用 `Lab backend TLS integration` 中的本地 SMTP 接收器验收。通过维护 HTTPS 提交单份已批准申请，验证邮件只含实际版本、入口和监听证书的指纹，重复请求和后端重建均不会再发。202 表示已处理公开请求；若尚未收信，请先检查收件箱和垃圾箱、学校发件地址、批准的版本及到期时间。勿重复使用注册、邀请或密码找回流程查询投递。

## 查询某一笔学生扣分

保存学校网关返回的 `X-Request-ID`，用发起调用的学生账号查询 `GET /api/v1/student/usage/calls/{request_id}`。404 时核对账号、请求编号和实际供应商；本人重复使用编号也会得到 404。收到 2xx 推理响应后仍可能暂时没有北辰流水，保留原编号稍后重查即可。一次超时也可能已入账，应先读同一编号的回执。金额为 `null` 表示该项尚无数字可核对。

执行 `go test ./internal/usage ./internal/api/http -run StudentCallReceipt -count=1` 检查回执、输入限制和匿名鉴权。配置隔离 PostgreSQL 后，`go test ./internal/usage -run TestBeichenLedgerPostgres -count=1 -v` 同时覆盖本人范围、编号歧义及精确金额。

## 学校网页能打开，维护用 HTTPS 握手失败

教师在模型页确认已发现的模型、当前倍率与启用权限，在项目中给学生分配额度、查看开销。维护者可从学校已核实的 HTTPS 入口读取收件公钥，随下一次 GitHub 自动部署交付加密的渠道 Key。学校的北辰网页会话在可信 HTTPS 教师页保存，点「测试抓取」即可核对服务器读取结果。

生产控制台应通过 Cloudflare Tunnel 的生产 HTTPS 入口匿名读取 `/teacher/providers`、`/student/api-keys`、网页引用的 JS/CSS 和 `/.well-known/nebula-release.txt`；具体主机名以生产部署配置为准。同样请求 `/api/v1/teacher/providers` 时，匿名应返回 401。页面返回 502 而 API 能访问时，检查前后端均已更新，且学校前端容器的静态服务正在 8082 监听。本机 `25555` 只用于 `http://127.0.0.1:25555/` 的浏览器验收，不能作为公网入口。

0.12.0 起实验室配置默认关闭单次证书邮件批准。后续获同意的通知可在发布时配置 `LAB_CERTIFICATE_NOTICE_REQUEST_SHA256` 和 `LAB_CERTIFICATE_NOTICE_EXPIRES_AT`，两项为空时通知路径返回 404。维护 HTTPS 和正常登录可以继续使用。

学校自动更新由校内程序执行。先访问 `/.well-known/nebula-release.txt`。0.10.3 起前端镜像会返回构建时的版本；旧镜像的网页回退规则会返回 HTML。该值只能用来识别镜像。HTTPS 的证书和受保护接口须另行检查。

0.10.2 的学校前端通过宿主机目录加载启动文件。若部署程序移动源码或该目录仅允许宿主用户读取，容器里的用户 10001 无法启动 Nginx。0.10.3 已把两个启动文件随镜像打包，并去掉这个目录挂载。在隔离的 Linux Docker 环境运行 `bash scripts/test-lab-port.sh`，可检查学校 Compose 的启动参数、镜像版本、同端口 HTTP 与 HTTPS、错误证书拒绝以及更换后端后的连接恢复。若版本已更新而仍收不到证书，还需区分校内后端证书卷、8443 监听与公网转发。

PR 中的 `Lab backend TLS integration` 在独立 Linux 环境启动真实迁移和后端程序，使用临时 PostgreSQL、Redis 和证书卷。它检查第一次启动时的证书文件权限、重建后的证书一致性、明文业务 API 返回 426 以及匿名 HTTPS 请求返回 401。

该测试也会在镜像内用运行用户执行 `nebula-retire-test-accounts --help`。若镜像构建报 `/out/nebula-retire-test-accounts` 缺失，核对 `scripts/test-lab-backend-tls.sh` 的预编译清单是否包含 `./cmd/retire-test-accounts`，再在独立 Linux Docker 环境运行 `bash scripts/test-lab-backend-tls.sh`。

## 入口安全与密钥轮换

1. 业务 API 使用生产 Cloudflare Tunnel 的 `https://` 入口，旧 SDK 出现 426 时改用该 HTTPS 地址，WebSocket 使用 `wss://`。本机 Compose 的 `25555` 只绑定 `127.0.0.1`，禁止通过 FRP、frpc 或端口转发到公网。本机前端到后端使用 `compose.local.yaml` 的固定代理地址和回环 Host，`X-Forwarded-Proto: http` 只在该固定来源、回环 Host 和 local/development/test 下放行。其他容器来源和非回环 Host 继续返回 426。
2. TLS 由外层代理处理时，在后端容器内注入 `HTTP_TRUSTED_PROXY_CIDRS`。生产 Compose 把 cloudflared 固定在 `edge` 的 `172.31.10.2`，Doppler 值必须是 `172.31.10.2/32`，部署脚本拒绝其他 CIDR 值，发布测试拒绝 mihomo 或额外代理网络。代理须删除客户端提供的协议标记并覆盖成自己观测的单个值。发布核验需同时覆盖已校验证书的 HTTPS 匿名 `/v1/models` 返回原生 401、公网明文业务入口拒绝，以及非代理连接伪造转发标记仍返回 426。
3. 收到 408 时，核对客户端从发送请求头到发完整正文所用的时间。收到 413 时核对原始字节数，包含 JSON、Base64 和 multipart 边界。收到 503 `request_spool_unavailable` 时检查后端临时目录权限、容量和并发上传量。Compose 后端 `/tmp` 固定为 256 MiB；实测 40 MiB 分块正文进入业务解析，超过 100 MiB 的请求返回 413。修改正文上限时必须同步核对临时卷和上层代理缓冲，不得用降低 100 MiB 默认值规避容量问题。
4. 如果邮件调试用途是本机演示，使用 `APP_ENV=local`、`SMTP_MODE=log`，再单独开启需要的验证码回显或日志项。服务器模式采用 SMTP 投递。SMTP 配置无效时，邮件相关操作返回依赖错误。会话状态密钥配置无效时，登录续期和邀请入口返回依赖错误，持有有效 Access Token 的访问仍按账号和会话状态校验。健康检查和独立的网关鉴权可继续使用。

轮换时把 pepper 理解为用来计算 API Key 校验值的服务器秘密。AES 密钥保护数据库里可恢复的供应商和学生密文。两个写入开关可独立启用。

1. 先保留两个现行变量 `API_KEY_HASH_PEPPER` 和 `PROVIDER_CREDENTIAL_ENCRYPTION_KEY`。通过密钥库注入 `API_KEY_HASH_PEPPER_NEXT` 和 `PROVIDER_CREDENTIAL_ENCRYPTION_KEY_NEXT`。两项 `*_WRITE_NEXT` 均维持 `false`。全部后端、目录 worker 和使用数据库的北辰命令先换成支持双读的版本。
2. 在隔离数据上分别验证旧与新 Key 的 `GET /v1/models`、旧学生密文回显、旧渠道登录及新密文读取。验证后，分别在需要切换的写入进程设置 `API_KEY_HASH_PEPPER_WRITE_NEXT=true` 或 `PROVIDER_CREDENTIAL_ENCRYPTION_KEY_WRITE_NEXT=true`。这两个开关都要求对应的现行值和 NEXT 值存在且有效。回退写入时将开关设回 `false`，保留两套读密钥。
3. 新签发、逐个重签和重新保存材料使用新写入密钥。确认客户可更新 Key 后，可消费 `POST /api/v1/student/api-keys/:api_key_id/regenerate` 生成替代值。该操作沿用原记录 ID 和历史账，旧客户端凭据会被替换。只有旧哈希的 Key 无法凭哈希换成新 pepper，客户仍需使用旧 Key 时继续保留旧 pepper。北辰凭据与官网授权关联涉及密文摘要，需走已有的渠道核对流程并确认目录、分组和账单读回。
4. 保留旧 AES 密钥，直至旧学生 Key、供应商凭据、北辰网页账户、采价授权和保留期内依赖旧密文的原始证据已处理并通过恢复验证。加密材料的批量重写需要同时核对密文摘要关联，属于独立的受控操作。验证全部旧 Key 客户迁移且无需旧数据解密后，才把 NEXT 提升为现行变量，并清空 NEXT、关掉对应的写入开关。恢复旧备份时使用同一时期的两套读密钥。

### 本机 Compose 25555 启动或登录失败

- 容器启动报 `Address already in use` 时，用 `docker compose -f compose.yaml -f compose.local.yaml config` 核对 `edge` 网络。后端先启动，使用 `172.30.10.3`。前端保留后端唯一信任的 `172.30.10.2/32`。查看有效配置时避免把凭据输出到日志。
- 首页能打开但同源登录返回 403 时，核对 25555 的 Nginx 生成配置是否保留了完整 Host（含 `:25555`）。`bash scripts/test-lab-port.sh` 会检查地址分配、代理请求头和 `/teacher/projects` 的直接访问。非回环 HTTP 和冒充 HTTPS 的业务请求应继续返回 426。
- 容器拒绝启动并提示 25555 通过 FRP 暴露时，先运行 `scripts/check-25555-local-only.sh` 查看具体配置。护栏会递归解析 `includes`；读到 25555 与 remote/TLS/代理语义、include 缺失/不可读/目录为空/循环，或检测到 frpc 进程但找不到可读配置时都会拒绝。删除映射和公网防火墙规则后重试；若配置不在默认路径，用 `LAB_FRPC_CONFIG` 显式指定。护栏回归命令是 `bash scripts/test-lab-public-entry-guard.sh`。`ssh -R`、`iptables DNAT` 和别的机器上的 `frps` 无法由本护栏检测，任何把 25555 暴露到公网的配置一律禁止。

### Doppler 凭据注入

`scripts/fetch-deploy-credentials.sh` 和 `scripts/fetch-production-configuration.sh` 都在第一行关闭 xtrace，通过标准输入把鉴权头交给 curl，再由不继承 Doppler token 的 Python 在内存校验响应并执行目标命令。目标命令只收到所需部署字段，其环境不含 Doppler token。curl 的参数与环境、响应内容和 Bash 跟踪均不承载凭据或 Base64 副本。`scripts/ci-deploy.sh` 也关闭 xtrace，直接经标准输入传递原始 token，远程进程不继承该变量。成功和失败路径都只输出通用原因；运行 `python scripts/test-doppler-credentials.py -v` 在 `bash -x` 下检查原值、Base64 和临时目录。

### 安全清理调用历史

数据库应用本版本迁移后，运行 `bash scripts/wipe-gateway-call-history.sh` 预览数据库名称、阻断计数和候选调用。确认目标与范围后，用同一目标显式传入 `--yes`。当 `blocked=t` 时先排查正在派发、待核队列、终态任务与额度月桶，清理会失败并回滚。脚本以账本精确金额核对所有月份，无法匹配的范围计入 `unbalanced_scopes`。独立本机 PostgreSQL 可用 `--local-postgres`，通过 `PGHOST`、`PGPORT`、`PGDATABASE`、`PGUSER` 指定回环测试库。

### 安全回归命令

```powershell
go test ./internal/config ./internal/infrastructure/crypto ./internal/infrastructure/mail -run 'Test.*(Security|AuthMail|Ingress|Rotat|LocalMail|Scoped)'
go test ./internal/api/http -run 'Test(SensitiveIngressRequiresHTTPS|AuthCacheControlAndScopedKeys|ControlBodyTotalDeadline)'
go test ./internal/api/http -run 'TestAuth(LoginAudit|ChallengeAndPasswordReset|RegisterAndTeacherInvitation)HTTPPostgres' -count=1
go test ./internal/dataplane -run 'Test(GatewayBodyLimitsAndLegacyKeyPostgres|GatewayLargeBodySpoolKeepsLimitAndCleansUp|GeminiRejectsQueryAPIKeyBeforeAuthentication)' -count=1
python scripts/test-doppler-credentials.py
bash scripts/test-database-role.sh
bash scripts/test-lab-public-entry-guard.sh
```

PostgreSQL 用例使用 `NEBULA_TEST_POSTGRES` 指定的独立本机测试库。认证审计用例同时要求隔离的 `NEBULA_TEST_REDIS`。角色脚本回归使用同一台独立 PostgreSQL 的 `PGHOST`、`PGPORT`、`PGDATABASE` 和 `PGUSER`，创建随机角色并验证现有行数不变、运行角色可读写业务表、不能建表且不能修改迁移历史。清理脚本 SQL 回归用同样的环境运行 `bash scripts/test-wipe-gateway-call-history.sh`，验证预览、在途、待核、额度差额及显式后的限定删除。

## 登录页星轨夜视觉验证

0.8.6 根据用户要求将代码绘制的 Logo 替换为内置 imagegen 生成的几何 N 字标素材 `nebula-n-generated.png`，不使用手绘 SVG。所有入口统一引用其 PNG 尺寸衍生图（页面 128px、favicon 32/192px、Apple 180px），仅缩放导出，不重新绘制图形。验证所有图片返回 image/png，32px 下仍可辨识，页面不再引用 nebula-star.svg。上一版移除的英文引导标签保持删除。原图和生成提示词保留在仓库，可据此追溯素材来源。

0.8.6 验证：类型检查、生产构建、四种屏宽、模拟登录和身份选择、星球动画、减少动态效果及 PNG 图标响应检查通过。前端发布镜像为 `nebula-api-frontend:0.8.6`。

0.8.5 移除登录卡片的英文引导标签；新品牌源文件为 `frontend/public/assets/brand/nebula-star.svg`，使用雪青紫星核、倾斜轨道与卫星光点。登录、其他认证页、会话加载页和控制台使用同一 SVG，浏览器提供同源 SVG、32px PNG fallback 和 180px Apple 图标。验证登录页不含 `YOUR NEXT CHAPTER`，所有品牌图片成功加载，HTML 图标链接指向新素材且返回正确 MIME 类型；新文件名避免沿用旧 favicon 缓存。SVG 缩小至 16/32px 时应仍可识别星核与轨道。

0.8.5 验证结果：类型检查、生产镜像构建、四种屏宽布局、模拟登录交互、星球动画及减少动态效果检查通过；新 SVG/PNG/Apple 图标均返回 200 和正确 MIME，注册页品牌素材加载通过。前端单独更新为 `nebula-api-frontend:0.8.5`。32px 和 180px PNG 由同一 SVG 通过 Chromium 按目标尺寸透明截图导出。

0.8.4 登录页移除治理标语、功能标签及页脚文案，品牌图形使用与 favicon 相同的高清素材。`LoginPlanet.vue` 通过 CSS 实现球面转动、光晕呼吸、星环倾斜与光点公转；无需动画依赖和逐帧 JavaScript。浏览器已确认动画前后球面 transform 与光点 offset-distance 变化；减少动态效果模式下所有星球动画停止。品牌图片加载成功且 src 为 `/assets/brand/favicon-512.png`，移除的文案不再出现在页面。类型检查、生产构建和四种宽度的布局与模拟交互检查通过，前端单独发布为 `nebula-api-frontend:0.8.4`。

登录页使用独立 `frontend/src/components/LoginShell.vue`，保留邮箱密码、密码显隐、多身份选择和原有认证调用。在 frontend 执行 `npm run build` 与 `npm run test`；浏览器检查 1440px、768px、390px 和 320px 宽度，确认无横向溢出、表单与文档入口可用、键盘焦点清晰。启用 `prefers-reduced-motion: reduce` 时不播放星光与入场动画。不使用真实账号测试。

0.8.3 验证：类型检查及 Docker 生产构建通过；上述四种宽度无横向溢出，模拟 API 下密码显隐、三身份展示、返回登录、减少动画及无 JavaScript 运行错误检查通过。截图保存在 `docs/reports/login-night/`。前端单独更新到 `nebula-api-frontend:0.8.3`。

若登录页仍显示旧样式，检查页面加载的带 hash JS/CSS 是否与最新 frontend/dist/index.html 一致，并重新部署前端静态产物。若其他认证页发生视觉变化，检查是否误将独立 LoginShell 用于其他页面；公共 AuthShell 保留原有用途。此变更不涉及 API 或数据库契约。

认证前端回归覆盖旧服务端通过 `/me` 补充可用身份、并发刷新、跨标签页切换账号或身份，以及依赖故障后的退出与注册提示。本机若出现 Vue 类型缓存 `EACCES`，从当前用户可写的前端目录运行类型检查和构建。

### 认证、项目导师与实时连接

对原 HTTP 路由运行回归时，`NEBULA_TEST_POSTGRES` 指向本机独立测试库，`NEBULA_TEST_REDIS` 指向明确提供的隔离 Redis 实例。用例只使用自建测试账号、项目和短期凭证。

```powershell
go test -p 1 ./internal/api/http ./internal/infrastructure/db ./cmd/server -run 'Test(Auth.*HTTPPostgres|MentorProjectAuthorizationHTTPPostgres|MigrationChecksumsPostgres|SchoolFrontend)$' -count=1 -v
go test -p 1 ./internal/api/http -run '^TestAuthEventsPermissionDeadlineHTTPPostgres$' -count=2 -v
go test ./internal/controlplane -run 'TestBootstrapTestAccounts(CreatesMissingUser|LeavesMatchingExistingUserUnchanged)$' -count=1
cd frontend
npm run test -- src/api/client.test.ts src/store/auth.test.ts src/views/auth/authFlows.test.ts src/router/index.test.ts
```

- 学生兼任导师后看不到原学生项目的调用时，检查该人是否仍具备项目所在组织关系和活跃导师档案，并核对 `project_mentor_assignments`。历史审批和旧版直接指派可在迁移用的夹具中对照，回归同时验证教师读取和学生原 Key 继续可用。
- 刷新返回 `409 REFRESH_IN_PROGRESS` 表示首个轮换仍在进行，客户端可等待成功的 Cookie 生效。写出 200 前，Redis 同时写入完成标记并清除进行中标记。回归在客户端完整读到 200、首个请求尚未退出时立即重放旧凭证，检查 401 以及继任 access 和 refresh 已被撤销。若重放仍返回 409，核对 Redis 轮换代码的部署版本。若刷新返回 503，检查该请求日志和就绪探针。
- 邀请邮件应打开学校 HTTPS 的 `/activate-teacher`，激活请求返回 `201`。密码修改完成后，旧令牌和旧登录挑战会被拒绝。若密码写入以前数据库失败，已消费的改密验证码需重新申请。若注册页面收到 `201` 后自动登录暂时失败，页面会确认账号已创建并进入登录页。
- 浏览器事件流到期会重连。服务端默认每 12 秒复核权限，配置更长时仍限制在 12 秒。Redis 等待和权限查询合用 2 秒余量。停用账号或身份、改密和退出后，从撤权到连接关闭必须不超过 15 秒。回归在原 `/api/v1/events` 收到心跳后撤权，分别用默认设置和 15 秒配置重复测量到服务端关闭的耗时。若超时，核对部署版本、`SSE_HEARTBEAT_SECONDS`、Redis 与 PostgreSQL 的响应耗时。
- 手工执行 SQL 的业务夹具停在 `0077`。 `TestMigrationChecksumsPostgres` 单独用正式迁移器从旧记录升级到 `0078`，覆盖历史校验值回填、重复运行、非法校验值及记录篡改拒绝。

## 1. 文档职责

本文档用于统一测试入口和支持排查口径，避免通过反复问答才能定位常见问题。新增、修改或删除任何功能时，必须在同一 Task 更新：

- 相关测试范围和验证命令；
- 用户可观察到的失败现象；
- 已知根因；
- 解决方案；
- 从低成本到高成本的排查步骤。

本文档不得记录真实邮箱验证码、JWT、refresh token、API Key、供应商凭据、加密密钥、数据库 DSN 或用户隐私数据。日志和工单只允许使用 request ID、资源 ID、Key prefix 和脱敏邮箱。

## 2. 标准验证流程

### 教师项目、额度与邀请回归

将 `NEBULA_TEST_POSTGRES` 指向独占的本机 PostgreSQL 测试库，将 `NEBULA_TEST_REDIS` 指向只供本次测试的本机 Redis。回归使用模拟邮件和临时数据库 schema，覆盖项目资料与额度一起回滚、两位教师的旧版本冲突、成员调额和移除导师并发、跨月拒绝、历史缺账部分返回、停用学生分配、导师审批前权限复核，以及 `0084_teacher_invitation_lease.sql` 的旧数据升级和邮箱释放。

```powershell
go test -p 1 ./internal/api/http ./internal/usage -run 'Test(Teacher(AtomicProjectAndBudget|HistoricalProjectReports|MemberQuotaAndMentorRemoval|OrganizationAndMentorApplicationScope|InvitationLease)|ProjectPendingReviewCreditsHTTPPostgres|ProjectUsageIncludesMemberPendingCredits|BeichenLedgerPostgres)' -count=1
cd frontend
npm run typecheck
npm test -- TeacherProjectQuotaDialog TeacherProjectSpend schoolBillingFlow
npm run build
```

1. 在「项目管理」保留一个编辑弹窗，由另一教师更新同一项目。旧弹窗会保留草稿并提示读取最新资料。使用新版本核对后重试。项目额度不足返回最低可写积分，资料与已记账额度仍可从原入口核对。
2. 成员调额返回账月冲突时，切换到北京时间本月，核对成员原额度后重试。预算下限包含零额度成员的历史补扣、小数余数和预留。
3. 监控提示部分项目读取失败时，核对 `meta.errors` 的项目编号和所选账月。成功项目仍可查看，学生小计只覆盖已读项目。打开详情后编辑搜索词并切换窗口焦点，查询范围在点击「查询」后生效。加载和失败时不会同时显示无数据。
4. 待核笔数与未匹配回执笔数不同属于可核对的两项统计。核对正式待核状态、调用账月和 Token 总量，空 Token 总量显示未知。历史分配须核对当月月桶和加入时间，当前停用状态仍可在历史行查看。
5. 导师审批返回状态冲突时，检查导师档案、组织、目标项目及其组织内的现有指派。若仍需初次纳入该组织，由教师完成首次项目指派。教师邀请重发后旧邮件链接会失效，邮件失败或到期可从原入口重发，也可用同邮箱走学生验证码注册。

项目回执显示 10 积分待核、监控只显示 0.010 时，用同一个调用编号核对 `gateway_calls.unresolved_credit_milli`、项目及成员的 `pending_review_credits`、两类预留和 `spendable`。`unresolved_credit_milli` 保存整积分，月桶 `pending_milli` 保存千分之一积分。定向用例验证历史回填、零预留待核、调额拒绝与允许的边界，以及释放后额度恢复。

项目显示 10.000 积分而成员详情只显示待核状态时，先核对同一项目及账月响应中的 `members[].pending_review_credits` 和 `members[].keys[].pending_review_credits`，再核对教师详情与导师成员卡片是否渲染各自字段。待核状态为真且金额为 `"0.000"` 时应显示零积分，旧响应缺少金额时应显示未知。切换历史月后核对当月预留。上述三个前端测试文件与定向 Go 用例覆盖金额、Key 归属、旧账回填，以及 11.450 被拒绝和 11.451 可保存。

在 390 和 520 像素宽度检查项目金额、筛选和小环图。在筛选器按 Enter 后核对查询范围，从项目、成员和学生入口打开详情再用 Escape 关闭，焦点应回到打开按钮。项目详情可查看模型图例和两类预留，长表在自己的区域滚动。零额模型核对 `free_models[].calls`，未知的北辰实扣查逐笔证据。学生月度小计缺项目时，先核对 `meta.errors` 和已应用的筛选，再刷新同一范围。

导师只在甲组织有独立指派时，访问乙组织的项目列表、申请乙组织项目和读取其项目用量必须返回 `409 MENTOR_NOT_IN_ORGANIZATION`，响应不带 `data` 或目标组织、项目标识。运行 `TestTeacherOrganizationAndMentorApplicationScopeHTTPPostgres` 覆盖三条原 HTTP 路径。若返回 `404`，检查三个入口是否都经过组织级指派判定。已有组织资格但未负责具体项目仍应为 `404`。

### 教师弹窗减少动态效果回归

若开启系统「减少动态效果」后弹窗从屏幕中央向右下方溢出，先在浏览器检查弹窗的四条边，再查看 `styles-additions.css` 对应的媒体规则。共用样式把弹窗左上角放在屏幕中央，再向上、向左各移动弹窗尺寸的一半。减少动态效果时，共用规则要保留这段静态位移，只让透明度随时间变化。

在已安装 Chrome 和 Python Playwright 的机器上，从仓库根目录执行以下命令。脚本加载本地构建，使用模拟的教师会话与接口数据。

```powershell
npm --prefix frontend run build
python -B -u .\frontend\tests\reduced-motion-dialogs.py
```

检查项目监控详情、成员详情和渠道切换向导在 1280×900 及各自窄屏下的实际边界。两种动态效果偏好都要能用键盘进入弹窗、在弹窗内循环切换焦点、按 Escape 返回打开按钮。项目详情下方的零额记录和渠道表单末尾的保存按钮应能滚到视口内。

### 模型绑定、目录重置与倍率回归

设置 `NEBULA_TEST_POSTGRES` 指向独占的本机测试库后，从仓库根目录执行以下命令。HTTP 测试使用原教师、学生和网关入口，上游目录由回环测试服务提供。

```powershell
go test ./internal/api/http -count=1 -run 'Test(TeacherModelBindingSave|OrdinaryCatalogResetKeepsModelHistory|TeacherModelMultiplier|TeacherModelEnableValidatesStoredMultiplier)HTTPPostgres$' -v
npm --prefix frontend run test -- src/views/teacher/TeacherModels.test.ts
```

- 保存路由失败后，从模型详情核对该批的各协议和原线路状态。测试在第二个协议写入时制造失败，要求原线路保持启用且新线路整批回滚。并发换线和同协议并发停用各只允许一个请求成功。遇到 `409 INVALID_STATE_TRANSITION`，刷新模型详情后按当前线路重试。
- 重置后，在教师模型列表核对已消失型号状态，并在教师项目用量、学生月用量按相同账月核对型号和金额。测试覆盖存在与不存在历史调用的模型、其他供应商仍有可用线路、显式空目录及上游错误，并在数据库写入失败时校验本次目录回滚。
- 原倍率直接启用要用四个值核对。`0.001` 和 `1.251` 必须返回 `409 MODEL_NOT_READY`，数据库保持 `inactive` 并保留毫单位 `1`、`1251`；`0.01` 和 `1.25` 返回 `200`，分别保存 `10`、`1250`。页面在启用步骤直接显示原因和倍率输入，修正后无需刷新即可启用。测试还通过原网关入口完成真实调用，调用行的 `multiplier_milli`、`credit_milli` 和结算状态分别与新倍率一致。迁移前已经启用的同类旧值会在 `0087` 中停用，历史明细、授权和审计不删除。

自定义独占库名不在测试工具默认白名单时，可用 `go test -overlay` 在临时副本中只增加该库名；仓库内的生产代码和测试白名单仍保持原状。库名、版本和临时覆盖路径都应写入本次验收记录。

### 2.1 静态与单元验证

```powershell
go generate ./internal/infrastructure/db/ent
go test ./...
go vet ./...
cd frontend
npm run typecheck
npm run test
npm run build
```

当前自动化测试覆盖：

- 模型倍率解析、项目/Key 月度 credit 聚合、调用日志与输入监控 DTO；新增 PostgreSQL migration、额度门禁、失败返还和权限集成测试应在发布前执行。

### 限额、调用日志与输入监控

- 学生 `/student/usage`、导师项目用量、老师项目花费必须通过真实 HTTP JSON envelope 验证 snake_case 字段，禁止只构造前端对象。Go usage DTO 缺少 `json` tag 时，接口会返回 `ID/Quota/Models`，前端按 `id/quota/models` 读取后表现为空白或 `undefined.map`。
- 模型广场使用 `raw_entry.student_offers` 展示学校参考积分价。导师修改已有倍率时要求 `multiplier_change_reason`，首次设置默认倍率时可省略原因。Key 审批和成员调额复核项目预算、导师上限及账务承诺。
- 老师模型向导只通过顶部节点导航：填写模型 ID 和名称后第二节点解锁，第一步不显示“下一步”。进入第二步必须立即显示一次“一键填充”询问；选择否后保留描述、类别、文本模态、128K/128K/4K 容量和 1.00x 倍率默认值。选择是时模型 ID 与上游模型名默认来自第一步；Probe 必须自动请求 `/v1/models`，将真实 description、tags、model type、endpoint types 和按优先级推断的容量写回第二步，成功后关闭子弹窗且不渲染响应 body。Binding 加号和编辑按钮必须打开 Portal 居中弹窗。
- 导师批准的测试验证项目月 bucket 更新同时绑定 `project_id` 与当前上海月份。SQL 参数数量不一致时 pgx 拒绝执行并回滚。接口返回的 `request_id` 可用于定位该事务的错误。
- 调用日志无数据时先区分真实空集和渲染失败：检查 `/mentor/call-logs` 的 `items`，再通过 fake upstream 发一笔测试调用，确认 `gateway_calls`、`monthly_usage_cube` 和适用协议的 `monitored_inputs` 同时更新。
- 生产 Playwright E2E 仅使用专用测试身份与测试 Key；凭据不得写入源码、报告或截图。额度/倍率写操作只针对专用测试资源，并保留永久审计。
- 导师项目详情的视觉验收必须检查：两张环图都有可见颜色图例；额度分配按成员的全部 Key 额度之和分段；成员明细采用横向卡片，每成员一张，左侧为成员身份，中间纵向排列多个 Key 的额度轨道/已用填充/右侧百分比，右侧显示该成员的 0x 免费模型请求次数表并保留 Key 状态；逐模型验证所有成员 `free_models.calls` 之和等于项目顶层 `free_models.calls`；窄屏应依次降为两列和单列。老师项目花费必须是按项目分行的表格，行内提供 mini-donut，展开后显示按模型拆分且带可见图例的大图。学生个人用量的每个 Key 环图也必须有可见模型/剩余额度图例。
- 所有 `CreditDonut` 环图的 tooltip 必须限制在各自图表视区内；将鼠标移至左右边缘扇区时，文本不得落到图表容器外而被父级裁切。该规则同时覆盖导师项目额度分配/实际开销、老师项目花费和学生个人用量图。
- 导师调用日志和输入监控的资源筛选必须为同一套级联下拉：项目仅列负责项目；选择项目后成员、Key、模型按项目收窄；选择成员后 Key、模型继续收窄；选择 Key 后模型按白名单收窄；修改上级必须清空全部下级；任一下级为空表示当前上级范围内全部。关键词和日期时间不是枚举，分别保留文本框与日期时间控件。验证只有 0x 调用的已撤销 Key 仍可作为当月筛选项。

- 测试范围：模型倍率定点解析、上海时区月桶、Key/项目额度门禁、供应商故障切换、调用状态结算、日志分页、导师项目范围和提示词访问审计。
- 正常路径：请求解析模型后创建 pending call，成功结算 charged 与月度聚合；提示词仅在 charged/outcome_unknown 后可见。
- 权限/安全边界：老师只看项目按模型聚合，导师只看当前负责项目的调用日志和输入监控；完整提示词读取必须先成功写访问审计。
- 并发或事务边界：项目月桶和 Key 月桶必须在固定锁序下条件更新；重复 finalize/recovery 不得重复计费；撤销与 reserve 使用同一事务规则。
- 常见现象：额度耗尽返回 `429`；日志出现 `outcome_unknown`；输入监控列表无全文。
- 根因：Key/项目月桶已达到额度、客户端在上游发送后中断、或输入文本仍需点击详情读取。
- 解决方案：等待北京时间下月刷新或使用 0 倍率模型；按 request ID 检查调用尝试；在导师项目范围内打开详情。
- 排查命令或观察点：`go test ./...`、`go vet ./...`、`cd frontend; npm run typecheck`；查看 `gateway_calls`、`gateway_call_attempts` 的脱敏状态和 `monthly_usage_cube` 聚合。
- 不得记录的敏感信息：完整 API Key、供应商凭据、数据库 DSN、refresh token、JWT、提示词原文和上游原始响应 body。

#### 导师调用审查页面

- 症状与根因：页面曾重复显示标题，长提示词撑高表格，成功结果回退成英文和通用图标。筛选编辑值与已查询条件共用时，自动刷新可能提前应用草稿，加载更多也可能将新条件与旧游标混用；较早返回的请求还可能覆盖新结果，列表成功刷新又会抹掉筛选校验错误。响应缺少 `items`、项目返回非数组或成员/Key/模型结构异常时，旧实现会静默显示空数据。
- 处理与排查：公共页头保留标题；提示词默认截断并可展开、复制，结果按状态显示中文、颜色和图标。新查询仅在响应结构校验通过后切换已应用条件和列表；异常时保留旧记录、旧游标，避免加载更多混用条件。30 秒刷新和加载更多沿用已应用条件，忽略过期响应。成功返回空 `items` 才显示「暂无调用任务」，读取失败时不显示空状态。筛选校验、筛选项、列表和详情错误分别保存；只有对应来源成功才清除该来源错误。响应结构不符合预期时显示错误并保留已有记录，个别异常行或筛选项跳过时显示数量。重置会重新读取项目选项。结果不符合预期时，先检查是否点击「查询」、请求使用的筛选和游标、响应 `items` 结构，以及是否有较早请求晚于新请求返回。
- 时间与兼容：今天从本地零点到次日零点，近 7 天包含今天及前 6 个自然日；结束时间不包含在范围内。导师轮次列表的时间筛选、排序和游标统一使用页面展示的轮次时间；历史快照不得被重建后的当前时间误纳入「今天」。项目筛选逐级收窄，部分项目加载失败或旧记录字段缺失时仍应显示其他可用数据并提示。列表保留原有提示词字段；记录缺少全文时，展开或复制会读取详情并遵循原有授权与审计。
- 测试范围：带参数进入、级联选项、查询和刷新异常保留旧数据、首次异常不显示空状态、重置重读选项、结构异常回退、错误来源隔离、历史记录时间筛选与游标、分页和 30 秒刷新使用已应用条件、请求竞态、跨年日期、展开复制及重置。宽窄屏、键盘操作和读屏效果需在独立测试环境另行验收，不记录提示词原文。

```powershell
cd frontend
npm run typecheck
npm run test -- src/views/mentor/MentorCallReview.test.ts
```

设置隔离的本机 `NEBULA_TEST_POSTGRES` 后，在仓库根目录核对历史时间口径和轮次权限：

```powershell
go test ./internal/usage -run 'TestMentorCallTurnsFiltersAndPagesByDisplayedHistoryTimePostgres|TestGatewayTurnScopeLegacyCompatibilityPostgres' -count=1 -v
go test ./internal/api/http -run TestMentorTurnScopeAndPromptAuditHTTPPostgres -count=1 -v
```

#### 导师轮次归属与提示词审计

将 `NEBULA_TEST_POSTGRES` 指向独占的本机 PostgreSQL 测试库后，在仓库根目录运行以下命令。网关用例使用假上游，导师用例在临时 schema 中先写入旧版串组、保留期清理和单行异常数据，再执行 0088、0089 和 0090。

```powershell
go test -p 1 ./internal/dataplane ./internal/api/http ./internal/usage -run 'TestGatewayClientTurnCorrelationScopePostgres|TestMentorTurnScopeAndPromptAuditHTTPPostgres|TestResolveTurn' -count=1 -v
go test ./internal/usage -count=1 -run 'TestGatewayTurnScopeLegacyCompatibilityPostgres|TestBeichenLedgerPostgres/external-receipts' -v
go test ./internal/infrastructure/db -count=1 -run 'TestGatewayTurnScopeFaultIsolatesOneAggregatePostgres' -v
go test ./internal/beichen -count=1 -run '^(TestReceiptSweepPostgresG3|TestArchiveUsageOrdersHealthyChannelsFirstPostgres|TestReconciliationUsesVerifiedArchiveWithoutRecentSnapshot|TestCatalogQualityAliasCRUDAndRebindPostgres|TestRebind(RestoresOnlyTheSelectedSchoolModel|RequiresCurrentKeyCatalog|RejectsGroupVersionChange)Postgres)$' -v
```

相同客户端关联值应在不同归属下生成各自的轮次，同一归属的工具续轮应留在原轮次。导师在自己负责的项目内能打开正确的旧轮次。跨项目的列表筛选返回 `403`，跨项目的轮次、调用和输入详情返回 `404`。审计写入失败时，列表和详情应返回 `500`，响应里没有提示词。保留期清理后的轮次应返回 `history_read_only: true`、`history_scope_unknown: true`、原积分和原提示词，同时 `linked_call_count` 与实际调用明细数一致。

同一用例还使用教师令牌读取 `GET /api/v1/teacher/usage/students/{user_id}?month=<当月>`。即使两条历史轮次的 `started_at` 已在一年前，`historical_turns` 仍必须同时包含 1.250/15 Token 和 2.500/30 Token 两行，提示词全文可见，并与当月账单汇总并列返回，同时写入 `teacher_history` 审计；同月 `GET /api/v1/teacher/usage/students/{user_id}/calls` 按 Key 和模型返回现存调用，并包含仍保留的那一笔历史调用。教师访问导师轮次接口、导师访问教师详情与教师逐笔接口、学生访问教师详情与教师逐笔接口分别返回预期的 403。

如果外部回执、归档补账或换 Key 后的旧调用更新返回 `gateway_calls_turn_scope_fkey`，先确认已应用 0089。兼容迁移应只清空失效的 `gateway_calls.turn_id`，匹配的 `gateway_call_turns` 行和调用金额保持不变。不要手工改账或删回执来绕过约束。若详情中的调用与项目对不上，按 `turn_id` 对比 `gateway_calls` 和 `gateway_call_turns` 的 `project_id`、`user_id`、`api_key_id`。如果导师在有效指派内仍收到 `500`，用响应的 `request_id` 定位日志，再核对 `prompt_access_audits` 的写入状态和对应审计条数。

单行迁移故障用 `TestGatewayTurnScopeFaultIsolatesOneAggregatePostgres` 复现：一条金额为 `9223372036854775807` 的历史调用与一条正常调用共处一轮，迁移必须退出成功；正常轮次应重算到 `2.500`，异常轮次保留原值并写入 `gateway_call_turn_scope_faults`，`evidence->>'credit_milli'` 应等于 `9223372036854777057`。同一测试再次调用迁移器，故障行仍只有一条。

- API Key 合法/非法状态迁移及驳回、撤销原因规则；
- bcrypt、JWT audience/issuer、API Key HMAC、AES-GCM 防篡改；
- 标准网关路由与旧路由拒绝；
- 控制面完整路由注册，以及不存在 DELETE 和旧网关前缀；
- 供应商 URL 拼接、公开模型 ID 到上游模型名重写；
- JSON/multipart body 重放、文件内容保真和请求大小限制；
- Adapter 协议隔离，以及 Images/Audio/Videos/Realtime/Moderations 的 route-to-adapter 映射；
- Codex Responses HTTP/compact/WebSocket 的未知字段、加密 compaction item、prompt cache、service tier、`OpenAI-Beta` 与 model 改写保真；
- Realtime client secret 的 `session.model`、WebRTC calls multipart `session.model` 改写和 SDP 保真；
- Video resource 创建后的 Redis binding 关联，以及查询、content、remix 返回同一上游；
- 控制面结构化错误码到 HTTP 状态码映射；
- 安全配置长度、加密主密钥、开发 Cookie 行为，以及固定测试账号 Secret 的成套解析和角色校验。
- 前端类型检查、生产构建、关键 API client 行为，以及初次加载/刷新状态分离、并发请求计数、相同操作去重和可访问骨架渲染。
- 生产 Dockerfile 的 BuildKit 契约：部署显式启用 BuildKit，`go mod download` 使用持久化 module cache，Go 二进制的串行编译同时使用 module cache 和 build cache。
- 导师候选游标编解码、学生新模型元数据校验与并发复用规则、nullable 模型字段三态解析、老师驳回进度映射、模型 ID 去重和 1–100 数量校验。

### 2.2 本地依赖检查

```powershell
go version
docker version
docker compose version
doppler --version
doppler configure get project --plain
.\scripts\compose.ps1 config --quiet
```

PostgreSQL 和 Redis 按设计不映射宿主机端口，不能再用 `Test-NetConnection localhost -Port 5432/6379` 判断它们。使用 `.\scripts\compose.ps1 ps` 查看容器健康状态，并通过 backend readiness 统一判断依赖。

#### 本机启用测试账号

先确认 Compose 指向隔离数据库，将 `ALLOW_TEST_ACCOUNT_BOOTSTRAP` 明确设为 `1`，再给需要的学生和导师槽位各填写完整的 `NAME`、`EMAIL`、`PASSWORD`。仅设置 `APP_ENV=local` 或 `test` 会忽略这些槽位并输出脱敏警告。共享 Compose 不传测试变量，Windows 的 `scripts/compose.ps1` 和 Linux 的 `scripts/compose-local.sh` 只在开关为 `1` 时叠加 `compose.test-accounts.yaml`。Linux 可用 `scripts/init-local-env.sh` 初始化样例，该脚本默认写 `ALLOW_TEST_ACCOUNT_BOOTSTRAP=0`。已有同邮箱的学生或导师账号保留原来的状态和密码。仓库中依赖样例账号的 Shell 联调脚本只用于隔离环境。

### 2.3 数据库初始化

```powershell
.\scripts\compose.ps1 up -d --build
```

该命令使用 Doppler `nebula-api/dev_personal` 的真实配置，创建/更新 Docker 命名卷中的本地数据库结构。启动脚本拒绝外部数据库 host，防止把生产 DSN 带入本地迁移。

### 2.4 Docker 验证

```powershell
.\scripts\compose.ps1 ps
.\scripts\compose.ps1 images
Invoke-RestMethod http://127.0.0.1:8080/health/live
Invoke-RestMethod http://127.0.0.1:8080/health/ready
.\scripts\compose.ps1 logs --tail 100 backend
```

本地 Compose 的 `postgres`、`redis`、`backend`、`maintenance` 应为 healthy，`frontend` 应在运行，`migrate` 应为 exited (0)。生产环境另有 `provider-catalog`、`cloudflared` 两个常驻进程。学校后端还要完成维护 HTTPS 握手才会标为 healthy。健康响应只公开依赖状态和发布标识。

### 2.5 生产部署验证

从发布日志核对源码包校验、镜像构建、恢复点、迁移退出码和本地及公网就绪检查。服务器端可用以下命令只读核对。

```bash
cd /opt/nebula-api
export NEBULA_VERSION="$(tr -d '\r\n' < VERSION)"
readlink -f /opt/nebula-api
docker compose --project-name nebula-api --file compose.production.yaml ps
curl --noproxy '*' --fail http://127.0.0.1:8080/health/ready
curl --noproxy '*' --fail --proto '=https' https://api.lyn91r.cn/health/ready
```

内外两次应返回 HTTP 200，`checks.schema` 为 `ok`，`release` 都与本次发布目录名一致。Tunnel 的连接日志只能确认已连接 Cloudflare。发布验证对同一公网 HTTPS 源再请求不带 Key 的 `/v1/models`，必须收到 `401`、`type=authentication_error`、`code=invalid_api_key` 和非空消息；`5xx`、`200`、错误 JSON、重定向或证书错误都会让发布失败。

Vercel 项目必须将 Root Directory 设置为 `frontend`。前端部署完成后，直接请求 history 路由应返回控制台 HTML，而不是 Vercel 404：

```powershell
(Invoke-WebRequest -UseBasicParsing https://www.lyn91r.cn/login).StatusCode
(Invoke-WebRequest -UseBasicParsing https://www.lyn91r.cn/teacher/key-reviews).StatusCode
```

两项均应返回 `200`，随后由 Vue Router 和认证守卫决定页面内容及登录跳转。

#### 安全收口旧测试账号

旧版本在启动时按环境变量创建账号。生产 Compose 现已固定为 `APP_ENV=production`，生产部署也取消了测试槽位。直接运行后端时，`APP_ENV` 或 `ENV` 任一设置为 `production` 或 `prd` 都会禁止测试账号创建，优先于显式测试开关。部署新代码停止创建源，存量账号需要在服务器逐个核实和停用。

1. 先发布含停用命令的镜像并确认健康检查和 0102 迁移通过。管理员在服务器侧核实旧槽位使用的邮箱，仅记录必要的标识，再清理 Doppler `nebula-api/prd`、学校实例 `.env.local` 及启动器中遗留的 `TEST_STUDENT_*`、`TEST_MENTOR_*`、`ALLOW_TEST_ACCOUNT_BOOTSTRAP`。学校实例沿用经核实的入口配置。重启后检查就绪，确认测试账号没有新增、旧账号状态没有恢复。若直接启动的后端仍收到旧测试变量，日志会报 `test account bootstrap configuration ignored in this environment`。
2. 按[发布与恢复](#发布与恢复)先保存可用的 PostgreSQL 恢复点。在部署目录建立受权限保护的盘点报告。先用精确邮箱确认 UUID，也可直接提供已核实的 UUID。默认模式用只读事务，报告包含账号与档案状态、每张相关表的行数、当前 Key 和模型授权记录、待审申请以及受影响项目。邮箱按登录规则去空格和忽略大小写后精确比较。若数据库返回找不到账号，核对服务器实例和完整邮箱。姓名只用于人工确认。
3. 对 `project_handoff` 中仍启用的项目，核对 `other_active_mentors`。多账号退役时要按整个目标集合核实替代人。可先用「项目管理 → 添加项目导师」指派一位有效导师，再把真实学生的待审 Key 和模型申请显式改派。若项目已无合资格导师，教师可带原因处理已提交的 Key 和模型申请。新申请仍需要有效项目导师，Key 初审需有独立于申请人的导师。教师可授予符合条件的真实学生导师身份，再给该项目添加指派。历史审核人保留在申请详情和改派审计内。
4. 逐个用确认后的 UUID 执行 `--apply`，保存 JSON 报告。默认命令在任一启用项目将失去最后一位有效导师时拒绝执行。`projects_without_mentor_after_retirement` 会先列出项目；优先补指派接手导师。只有明确接受暂时无法接收新 Key 和模型申请时才可加 `--force`，报告和审计都会保存这个项目集合。操作停用用户、学生档案和导师档案，递增 `auth_version`（服务校验会话时使用的版本号）并写入停用审计。现有登录挑战、访问令牌和刷新会话随即失效，SSE 在下次权限检查时断开。Redis 条目按原期限到期。网关拒绝该账号的 Key 发起新调用，旧调用可按原归属结算。原 Key、指派、申请、授权、账月额度和调用审计保留。查看 `open_records` 及 `quota_adjustments` 可核对活动 Key、未撤销授权，以及操作者、成员和名下 Key 三个维度的调额审计。需要额外撤销凭据、终结待办或调整额度时，按原业务状态规则操作，并保留已扣、在途和待核金额。
5. 再执行同一 UUID 的只读盘点，核对 `after.status` 和已有档案为 `disabled`、历史引用数量仍可解释、停用审计已增加一条。重复执行 `--apply` 应返回 `changed: false`，会话版本和审计数量保持一致。在教师项目导师候选、学生申请下拉框和待审队列复核结果，并使用真实教师账号查看历史申请和账单。若盘点失败显示缺少数据库结构，先核对容器版本和正式迁移。遇到提交结果未知时，先查账号状态及审计再重跑。

Cloudflare 生产部署的示例命令如下。学校服务器可在其部署目录把 `compose` 数组替换为 `compose=(bash scripts/compose-local.sh)`，命令从当前运行容器读取数据库连接。

```bash
cd /opt/nebula-api
export NEBULA_VERSION="$(tr -d '\r\n' < VERSION)"
compose=(docker compose --project-name nebula-api --file compose.production.yaml)
umask 077
"${compose[@]}" exec -T backend /app/nebula-retire-test-accounts --email "$confirmed_email" > retirement-preview.json
"${compose[@]}" exec -T backend /app/nebula-retire-test-accounts --user-id "$confirmed_uuid" --apply > retirement-apply.json
"${compose[@]}" exec -T backend /app/nebula-retire-test-accounts --user-id "$confirmed_uuid" --dry-run > retirement-check.json
```

`confirmed_email` 和 `confirmed_uuid` 由管理员在执行各步前按盘点结果设置。默认报告中的 `references` 汇总指向用户的外键及主要间接记录。同一张表的一行即使多次引用该用户，也只计一次。`project_handoff` 单独统计对其他学生的明确待审指派，也列出该导师的项目指派供核对。
`quota_adjustments` 同时显示该账号作为操作者、成员和名下 Key 三个维度的调额审计数量。若 `projects_without_mentor_after_retirement` 非空，先补指派导师后重跑。明确决定接受新申请暂时受阻时，才在 `--apply` 后追加 `--force`，并保存包含 `forced: true` 和项目列表的报告。执行报告的项目列表来自加锁停用事务的返回值，两位导师并发停用时以事务实际看到的最后导师状态为准。目标导师档案已非有效状态时按 `changed: false` 返回。

**可选 0101。** 若此次只处理仓库本地样例，可在逐个盘点后显式执行 0101。它要求邮箱和姓名严格成对匹配 `student@megaflow / Test Student`、`mentor@megaflow / Test Mentor`，且用户为学生角色并具备对应的本地档案形态。导师样例要求导师档案有授予时间且无教师授予人。若样例是某个启用项目唯一导师，0101 会按同一安全条件拒绝，先补指派接手导师或改用带明确警告的精确命令。含其他邮箱、相似姓名或档案形态不符的测试账号由精确 UUID 命令处理。标准迁移器只建 0102 审计设施，0101 放在可选目录，零匹配时数据零变更。以下数据库命令由具备运维权限的管理员执行。

```bash
psql_in_db() {
  "${compose[@]}" exec -T postgres sh -c \
    'exec psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" "$@"' _ "$@"
}
psql_in_db --single-transaction -f - < internal/infrastructure/db/optional_migrations/0101_retire_local_test_accounts.sql
```

**回滚单个账号。** 从 `retirement-apply.json` 取 `before.id` 和 `audit_auth_version`，可选 0101 则使用其返回的 `user_id` 和 `audit_auth_version`。设定 `confirmed_uuid` 和 `retired_version` 后执行恢复。若账号或此次变更的档案后来又被修改，恢复会停止并提示核对。成功后重新运行只读盘点。恢复会继续递增会话版本，旧会话仍无效。恢复账号资格可能重新启用仍在有效状态的项目指派、Key 或授权，执行前请复核这些权限。既有的审批改派按审批流程单独处理。

```bash
psql_in_db --single-transaction -v user_id="$confirmed_uuid" -v auth_version="$retired_version" -f - <<'SQL'
SELECT restore_test_account_retirement(:'user_id'::uuid, :'auth_version'::bigint);
SQL
```

**隔离回归。** `NEBULA_TEST_POSTGRES` 指向专用本地测试库，HTTP 测试另外设置独占的 `NEBULA_TEST_REDIS`。用例覆盖生产变量优先级、停用前后引用、重复执行、恢复冲突、0101 严格匹配、失效会话、候选过滤和单导师项目的接续。

```bash
go test ./internal/config ./internal/controlplane ./scripts -run 'Test(Load.*BootstrapTestAccounts|BootstrapTestAccounts|AccountsOnlyLoadExplicitLocalOptIn)'
go test ./cmd/server ./cmd/retire-test-accounts ./internal/infrastructure/db ./internal/api/http -run 'Test(BackendTestAccountBootstrap|RetirementCommand|OptionalTestAccountRetirement|RetiredTestAccount)' -v
cd frontend && npm run typecheck && npm test -- projectAccessFlow
```

### 发布与恢复

生产服务器的 `/opt/nebula-api-releases` 保存上传暂存、发布目录、事务记录和恢复点。运行入口仍是 `/opt/nebula-api`，Compose 项目仍为 `nebula-api`。首次接管旧的实体目录需要 Linux 的同一文件系统原子交换能力。交换失败时脚本退出，旧目录继续可访问。新镜像构建成功后才停止旧应用。每次发布使用带提交及随机后缀的镜像标签，保留旧容器使用的镜像版本。

1. 查看 `/opt/nebula-api-releases/pending` 和其中发布标识对应的 `transactions/<发布标识>/phase`。上传、校验或构建失败发生在停止旧应用前。正常退出失败会触发恢复，连接掉线或进程被强制杀死后可以重跑恢复。
2. `prepared` 阶段或数据库迁移清单与恢复点一致时，恢复程序切回原目录并用已保留的镜像启动旧应用。恢复完成后清除 `pending`。保留的版本目录、恢复点和镜像由维护者确认用途与保留期限后再清理。
3. 看到 `Database recovery required` 时，核对恢复点中的 `schema-versions.txt` 与事务记录中的 `schema-versions-observed.txt`。部分迁移可能已经提交。在有最新业务写入时先保存新的保护性副本，确认可能丢失的时间段和恢复目标。应用保持停机，直到数据库恢复或经核验的向前修复可用。
4. 只有变更负责人事先核对过新数据库与确切上一版镜像的兼容性，才在 Doppler `nebula-api/prd` 设置 `NEBULA_ROLLBACK_COMPATIBLE_COMMIT` 为该次发布的完整 Git 提交号。该选择只适用于已经确认成功退出的迁移。旧应用可自动恢复，数据库仍使用已升级的结构。配置及加密密钥的更换应另行发布，否则旧镜像重建后也会读到当前配置。

通过已获授权的方式注入 Doppler 凭据后，可从这次失败的发布目录执行恢复。下列命令中的 `release_id` 取自 `pending`。请先核对备份并处理上述数据库状态。

```bash
store=/opt/nebula-api-releases
read -r release_id < "$store/pending"
cd "$store/releases/$release_id"
bash scripts/fetch-production-configuration.sh bash scripts/deploy.sh recover
```

生产恢复点自动保留在 `restore-points/<发布标识>`。脚本在停止应用写入后用运行容器里已有的配置转储 PostgreSQL，完整读取转储以检测损坏，再保存并核验 Redis 的 RDB 文件。RDB 是 Redis 键值的快照。运行中的数据库容器和发布配置须指向同一个数据库和账号，凭据也须一致。若失败信息提示数据库目标不一致，先核对获授权的配置版本。对外独立保存的加密副本、密钥库版本和真实接管授权都由运维保管。

学校更新前，先停止接收新调用并让其他写入任务暂停。确认数据库和 Redis 仍在运行。用下面的命令生成含学校证书、私钥和北辰配置收件密钥的恢复点，`SCHOOL_RESTORE_POINT` 指校方批准的绝对路径。

```bash
bash scripts/compose-local.sh stop -t 40 frontend backend maintenance
bash scripts/backup-release.sh create "$SCHOOL_RESTORE_POINT" school -- bash scripts/compose-local.sh
bash scripts/backup-release.sh verify "$SCHOOL_RESTORE_POINT"
```

演练时输入恢复点和宿主机已安装的相同 PostgreSQL 主版本、Redis 镜像名或镜像 ID。学校恢复点再提供本机已安装的旧后端镜像作为证书卷归档工具。脚本使用新的 `nebula-recovery-*` 容器与卷，在隔离网络中载入数据库并核对迁移清单，验证 Redis 持久化文件，学校演练还会检查证书私钥的所有人和权限。

```bash
bash scripts/backup-release.sh verify "$RESTORE_POINT"
bash scripts/restore-release.sh "$RESTORE_POINT" "$POSTGRES_IMAGE" "$REDIS_IMAGE"
# 学校演练
bash scripts/restore-release.sh "$SCHOOL_RESTORE_POINT" "$POSTGRES_IMAGE" "$REDIS_IMAGE" "$BACKEND_IMAGE"
```

真实恢复的顺序是先核验隔离演练，再由运维确定要接管的时间点，准备安全的 PostgreSQL、Redis 和学校证书卷目标。通过已批准的密钥库恢复同一时期的 `PROVIDER_CREDENTIAL_ENCRYPTION_KEY`、`API_KEY_HASH_PEPPER` 和认证配置。核对数据库迁移清单与抽样账单、应用对凭据的解密、学校证书指纹及 HTTPS、Redis 会话状态和正式域名。按审批完成数据目标切换后再对外恢复业务。隔离演练使用临时数据库身份，真实接管所需的角色、凭据和远端存储配置应由运维提供。

### 发布、迁移与停机回归

```bash
bash scripts/test-production-release.sh
bash scripts/test-repair-call-turns-wrapper.sh
python3 scripts/test-release-public-probe.py
go test ./scripts ./cmd/server ./internal/api/http ./internal/dataplane
go test ./internal/infrastructure/db ./internal/usage -run 'TestConcurrentMigrations|TestMigrationChecksums|TestMaintenance|TestRepairCallTurns' -count=1 -v
```

最后一条命令需要指向一次性本机 PostgreSQL 的 `NEBULA_TEST_POSTGRES`，关键信息是可核验的 0078 校验值、同一会话执行迁移、超过一批的清理与外键保护、独立的维护状态和带数据的修复预览。Shell 模拟覆盖上传中断、损坏包、备份失败、迁移失败、错误证书、公网目标及业务路由 5xx，以及切换途中进程被终止后的恢复。`test-release-public-probe.py` 使用真实证书验证的本地 HTTPS，确认标准 401 放行，503、畸形 401 和 200 均拒绝。学校真实容器环境另可运行 `bash scripts/test-lab-backend-tls.sh`。

配置已改但自动任务行为不变时，核对 Doppler、`compose.production.yaml` 和后台实例的有效配置。北辰自动收口主要检查 `NEBULA_BEICHEN_PENDING_CLOSE_AFTER` 与 `NEBULA_TERMINAL_PENDING_POLICY`。推荐分项扣款检查 `NEBULA_PENDING_AUTO_SETTLE`，探活检查 `BEICHEN_PROBES_ENABLED` 与 `BEICHEN_PROBE_DAILY_LIMIT`。每日探活上限也作用于手动探活。只核对配置名称和非敏感开关。

收到 `shutdown timed out` 时，从日志确认未结束的请求数与后台任务名。前 20 秒允许已开始的任务收尾，后端在 30 秒时结束等待并返回失败。若维护容器一直不健康，读取 `maintenance_state` 的 `credit-maintenance-recovery` 和 `credit-maintenance-hourly` 各自的 `last_success_at`、`last_error`。手工重算历史轮次前先核验恢复点，暂停调用和维护写入，再使用 `bash scripts/repair-call-turns.sh --dry-run` 核对将修改的范围。包装器只接受 `--dry-run` 或不带参数；未知参数、拼写错误、重复参数和附带额外参数会以状态 2 退出，且不会启动 Docker。

### 2.6 首期业务验收

1. 学生和导师分别完成验证码注册，老师由 bootstrap 或邀请激活。
2. 老师创建组织和项目，并将导师加入组织。
3. 导师申请项目，老师批准。
4. 学生填写组织、项目和 Key 名称，单独提交 Key 申请。
5. 负责该项目的导师批准后，状态从 `pending_mentor` 变为 `approved`。
6. 核对该项目的当月额度分配和审批审计。
7. 确认学生已自动加入组织和项目。
8. 学生首次领取，取得一次性明文并转为 `active`；重复领取必须失败。
9. 先确认新 Key 的网关目录为空。选择项目和导师提交模型申请，批准后用假上游验证原 Key 可调用。导师撤权后复查两种目录、直接调用及已连接客户端。
10. 导师撤销 Key，后续网关调用必须失败，但学生成员关系保留。

### 2.7 控制台人工验收

1. 分别用学生、导师、老师账号登录，确认默认落点、侧栏权限、手机导航抽屉和退出登录。导师从「申请与密钥」点击「项目管理」后应保留工作台并显示项目列表或明确空状态。
2. 学生选择组织后确认停用/无导师项目可见但禁选；切换组织确认会清空后续草稿。
3. 学生在没有生效 Key 时从模型广场选择模型、项目和导师。切换项目后核对导师选择已清空，提交后进入「我的模型申请」查看待审状态。Key 申请填写组织、项目和名称。
4. 负责导师分别批准无模型的 Key 申请和独立模型申请。对照项目授权、导师上限和项目分配，并验证带原因的驳回。导师在「学生申请与审计」核对改派与审核记录。
5. 学生观察 SSE 状态变化。状态刷新更新列表或已打开的审核详情。主动打开「查看密钥」后核对两种协议的路径和认证头。验证复制失败可手动复制，关闭、会话失效、收到重置通知后旧密钥退出视图。
6. 直接使用旧客户端的两条 Key 模型写请求，验证 HTTP 410。用学生目录的 `allowed_projects[]` 核对已允许项目，再对照本人 Key 的模型列表。
7. 老师验证导师候选搜索分页、组织/项目启停、凭据独立替换、模型 nullable 数值和 Binding 编辑。
8. 缩窄至 375px 宽度，仅用键盘完成申请、查看审核、展开白名单和关闭弹窗。核对 Tab 焦点顺序、Enter 或空格激活、Escape 关闭后返回触发按钮。开启减少动态效果后核对加载文字、禁用态和错误信息。
9. 对每个角色依次打开所有侧栏页面。GET 期间核对顶部加载进度和数据骨架。复杂列表加载与确认为空分开展示，刷新保留已读取内容。提交过程中应显示进度并防止重复提交。

## 3. 常见问题矩阵

### 学生 Key 生命周期与网关权限

在独占的本机 PostgreSQL 测试库设置 `NEBULA_TEST_POSTGRES` 后执行以下用例。前端在 `frontend` 运行 `npm test -- StudentKeys keyStatusEvents`。

```powershell
go test -p 1 ./internal/dataplane ./internal/infrastructure/db ./internal/usage -run 'Test(KeyLifecycle|KeyGatewayAccess|KeyResponsesBeforeFirstFrame|KeyVideoResourceOwnership|KeyDeactivationReleasesUnsent|KeyLifecycleMigration|GatewayQuota)Postgres|TestWebSocketAccessHighFrequencyUsesPeriodicChecks' -count=1 -v
```

用例在真实 PostgreSQL 注入第二次写入失败并重试，验证并发重置、撤回与审批互斥、旧同名 Key 迁移、零和小数余额、停用释放未派发预留、长连接限时收回和跨 Key 视频拒绝。Responses 在发送首帧前分别经历停用、重置和身份停用，三种情况都等待 1008 policy close；remix 返回的新视频 ID 由创建 Key 登记，其他 Key 仍为 404。高频用例模拟 80,000 次普通帧的权限检查，查库次数只随时间增加。WebSocket 每秒核对权限，已认证普通帧最长约两秒失效。新生成另在预留和派发时校验。

旧 Key 可调用但详情缺少明文时，先确认本人项目访问资格。历史记录可能没有密文或密文与哈希不符，可在详情确认重置后更新客户端。显示余额异常时，对照列表和详情的 `available_effective` 与项目成员额度，零值代表当前确实没有付费额度。排查停用后连接仍存活时，记录账号、学生身份、项目、模型授权和状态变更时间，再核对连接关闭码。长期仍能发出普通帧时，检查网关是否已升级到包含周期鉴权的版本。

### 学生 Key 模型授权

用 `npm test -- StudentModels StudentKeys protocolConsistency` 核对失败重试、跨项目授权、服务端报价、两类申请、明文隔离及协议说明。用 `go test ./internal/controlplane -run 'TestTeacherModelReadKeepsPendingModelUnpublishedPostgres|TestOrdinaryCatalogRefreshKeepsTeacherDisabledAndPinnedBindingsPostgres'` 核对 GET 保持待配置、后台扫描保留既有绑定。

当已授权模型的某个协议无法使用时，先在本人 Key 详情核对 `access_active`，再检查 `available_protocols`、`callable_protocols` 和报价。目录或探活失败会降低派发可用性，授予仍可从项目范围核对。

同一模型只有部分协议可用时，在网关目录核对协议及失败原因。已授权模型通过不匹配的协议访问时，可返回 `protocol_mismatch`。若停用渠道返回 `MODEL_ROUTING_REQUIRED`，按 `details.model_ids` 为这些模型配置可用备用线路后再试。

若上游报告的型号和派发名仅大小写不同，核对账本的 `upstream_model_name`、`beichen_dispatch_model` 和 `beichen_price_at`。前两个字段分别用于查看实际派发名和原目录计价名。按派发时间查询不同拼写时应得到同一报价版本。有实际模型差异的请求仍需待核。

```powershell
go test -p 1 ./internal/api/http -run '^TestProviderCredentialDeactivateProtectsLastUsableRouteHTTPPostgres$' -count=1
go test -p 1 ./internal/dataplane -run '^TestStudentKeyModelAuthorizationPostgres$' -count=1
go test -p 1 ./internal/dataplane -run '^TestBeichen(ReportedModelCaseUsesDispatchQuote|GeminiIncompleteGenerationStaysPending)Postgres$' -count=1
go test -p 1 ./internal/usage -run '^TestBeichenConditionalSnapshotAndSchoolPriceMatchModelCasePostgres$' -count=1
npm --prefix frontend test -- StudentModels
```

在隔离的本机 PostgreSQL 上运行 `go test -p 1 ./internal/dataplane ./internal/beichen -run 'Test(StudentKeyModelAuthorization|BeichenBatchQualificationContinuesPastTwoUnpricedModels|ConfirmedPriceScopeKeepsUnconfirmedKeyAndAutomaticallyPricesFutureKey|TeacherPricePublishFailureKeepsDispatchTimePrice|RebindRestoresOnlyTheSelectedSchoolModel)Postgres' -count=1`。关注普通 401 和分组拒绝、过期目录、缺价 Gemini 不影响有价模型、项目停用后原授权仍可查看、旧绑定凭据可读取、最后线路保护。调价回归模拟提交后发布时间更新失败，通过实际结算核对提交前派发沿用旧价、到点后派发自动按新价入账。前端运行 `npm test -- StudentModels BeichenSchoolModels BeichenPriceDrawer groupPriceRows`。

用 `go test ./internal/dataplane -run 'TestGatewayOnlyAdvancesToBackupWhenReplayIsSafe|TestUpstreamRetryAfterDateAndSeconds'` 核对首选连接失败后自动切线、限流等候和已派发时的错误保留。测试使用模拟上游。

设置 `NEBULA_TEST_POSTGRES` 为独占的本机测试库，使用假密钥及回环模拟上游。

```powershell
go test -p 1 ./internal/dataplane ./internal/infrastructure/db ./internal/usage -run 'Test(ProjectAccessReviewHTTP|StudentKeyApplicationWithoutModels|StudentKeyModelAuthorization|StudentProjectModelAccessMigration|ModelApplicationDualIdentityMigration|KeyGatewayAccess|KeyVideoResourceOwnership|GatewayQuota)Postgres' -count=1 -v
```

测试覆盖同账号以学生身份选择本人提交模型申请、以项目导师身份转交和接手、审批、双方身份审计，以及本人领取的 Key 列出模型并调用模拟上游。还覆盖项目隔离、Key 自审限制、零上限及项目导师调额、基础角色为项目导师的双身份成员用量、同项目多 Key 继承、撤权和审计回滚。迁移反例核对同账号审批缺少学生项目成员关系或缺少项目导师指派时均返回 `23514` 并保留待审状态；分步写入反例先保存审核人、再删除资格、最后只更新 `status` 和 `reviewed_at`，两种缺失同样被终态触发器拒绝。历史审批和审计身份保留为空，旧记录可读，同账号审批须使用指定项目导师身份。

模型申请提示缺少成员资格时，核对申请学生和目标项目的 `project_members` 关系及学生档案状态。学生可先由独立项目导师审批 Key 入项。学生弹窗看不到本人时，核对是否请求了 `purpose=model`，以及该项目的 `active_project_mentors` 中是否包含本人。用项目导师身份打开自己的待审模型申请，当前审核人为其他项目导师时，先从「接手项目导师」选本人并填写改派原因。审批后在模型历史和权限审计核对「本人以项目导师身份审批」。改派列表缺失时，核对申请项目 ID 与项目导师指派，并使用「重新读取资料」刷新。

在「额度与授权」的本人行点击「查看模型授权」。调额和直接授权由其他项目导师处理。没有其他项目导师时，联系导师从「项目管理」使用兜底权限。可在隔离测试库运行 `go test -p 1 ./internal/dataplane ./internal/infrastructure/db -run 'Test(ProjectAccessReviewHTTP|ModelApplicationDualIdentityMigration)Postgres' -count=1 -v` 核对范围、约束和身份，再运行 `npm --prefix frontend test -- projectAccessFlow StudentModels StudentKeys TeacherProjectQuotaDialog` 核对弹窗、文案、历史和成员行。

升级演练先停止测试实例的旧版授权写入，使用独立数据库运行 `cmd/migrate`。用教师 `legacy-model-grants` 对照每条旧关联的分类，检查数据库中的隔离对象及当前项目授权。重新执行迁移后核对行数和授权范围。若回填范围异常，暂停发布并复核原记录、成员关系和 `multiple_live_keys` 分类。恢复演练需保全新审批与撤权审计，并继续保持学生旧写入口关闭。

- 模型显示维护中时，核对模型状态、供应商、凭据、目录条目和最近探活结果。
- 用同一把 Key 分别请求 `GET /v1/models` 和 `GET /v1/models?include_unavailable=1`。前者是客户端默认目录，后者可核对维护中的授权。
- 并行运行全量 PostgreSQL 用例时，如果出现 `citext` 类型不存在或 `pg_extension_name_index` 冲突，先在隔离测试库的 `public` schema 执行 `CREATE EXTENSION IF NOT EXISTS citext WITH SCHEMA public`，并以相同方式启用 `pg_trgm` 和 `pgcrypto`。再运行 `go test ./...`。

### 北辰接入验收

0.29.0 渠道回归需设置 `NEBULA_CHANNEL_TEST_POSTGRES`，指向隔离的本机 `nebula_test_*` 数据库。迁移包验证 0071 升到 0072 后的独立渠道登记、旧 Gemini 恢复和官网 Key 归属。从仓库根目录运行以下命令，使用 Go 的测试覆盖文件载入官网身份核对用例。

```powershell
go test -p 1 -overlay internal/infrastructure/db/migrations/testdata/beichen_channel_tests.overlay.json ./internal/beichen ./internal/infrastructure/db/migrations -run 'TestBeichen(Channel|TeacherPanel|IndependentChannel|Restores|UpgradeChain)' -count=1
go test ./internal/dataplane ./internal/usage -run 'TestBeichenGemini' -count=1
```

若教师登记或更换 Key 被拒绝，先检查可信 HTTPS 入口，再核对活动渠道登记和官网 Key 归属。收到 Gemini 归属待确认时，核实原凭据后在恢复请求中传入 `confirm_retired_channel`。若原生目录或探活已确认而仍只有兼容线路，检查教师是否完成显式绑定。定时扫描只更新候选和线路状态。

历史升级用例出现 `42883` 并提示缺少 `beichen_dispatch_quote_at` 时，检查夹具是否在单独验证 0072 重放和回填后继续执行当前迁移。现行派发使用 0083 引入的报价函数。使用上述隔离库运行 `go test ./internal/infrastructure/db/migrations -run '^TestBeichenUpgradeChainBackfilledGeminiShape$' -count=1 -v`，核对历史凭据、原账单记录和实际派发倍率。

官网停用的 Key 有唯一有效身份证据时，清单保留 `credential_id` 并返回 `enabled=false`。若缓存中的凭据摘要已失配，读接口保留停用状态并清除过期归属。上面的测试覆盖文件通过 `TestBeichenChannelWebsiteEvidence` 分别核对这两种证据。

运行 `go test -p 1 ./internal/infrastructure/db/migrations ./internal/beichen ./internal/controlplane -run 'Test(BeichenUpgradeChain|AccountRateConflictBlocks|PeerKeyConflict|RebindRestoresOnly|ScheduledBeichenMaterialization|GeminiCatalogMaterialization)' -count=1 -v` 复查回归。用例覆盖 0065 未改动的凭据经 0067 回填后仍需确认、0072 原 SQL 重放、账单缺分组号仍识别倍率冲突、两把 Key 顺序采价和 401/403 后旧重绑令牌失效。`NEBULA_TEST_POSTGRES` 支持白名单内的本机 `nebula_test_integration` 与 `nebula_test_rev_integration`。已配置却不合规的目录集成测试连接会报错。

1. 在隔离的本机 PostgreSQL 测试库运行 `go test ./...`。将 `NEBULA_TEST_POSTGRES` 设为回环地址上的白名单库（如 `nebula_test`），使用 `nebula_qa` 角色和 `sslmode=disable`，以运行控制面目录集成测试。渠道迁移和登录审计分别使用 `NEBULA_CHANNEL_TEST_POSTGRES` 与 `NEBULA_TEST_REDIS` 指定的独立测试服务。前端运行 `npm run typecheck`、`npm run test` 和 `npm run build`。
2. 从已核实的学校 HTTPS 入口核对镜像版本与收件公钥。教师页应直接显示同一模型的首选倍率和启用状态。目录有模型但暂缺倍率时要显示待同步。核对价格时查看同一把北辰 Key 的分组、基础输入输出价、缓存价格、倍率和适用时段。
3. 校方准备好真实验收后，使用同一把学生 Key，四条渠道各发一笔短文本请求。依次记录学生可用额、学校请求编号、上游响应编号，以及北辰官网使用明细的数字 Key ID、模型、用量和实扣。收到响应但账单尚未出现时保留待核，继续读取相同编号。
4. 校内扣分应等于该次基础积分乘发件时的学校系数。把北辰实扣乘 100 换为积分后，再与校内扣分相减。此差额可为正或负。缺价格的调用可能靠官方流水补记，验证时也要记录基础积分来源。
5. 后台目录、价格及流水均报超时时检查学校后端的 `HTTPS_PROXY`、`NO_PROXY` 和北辰官网授权状态。若提示官网要求额外登录验证，学校的网页登录仍待授权。在个人浏览器打开北辰官网只会影响该浏览器的登录状态。核对后台读取是否恢复时，从「北辰对账 → 近期逐笔对账」查看网页报价及逐笔流水成功时间。
6. 项目已经扣分但所选日期没有逐笔记录时，先核对北京日期和网页读取进度。最后成功读取一页和已读到末页分别反映最近活动和完整进度。没有成功时间时，空列表只能说明学校尚未归档该日流水。账单已有记录而学校扣分栏待核时，可在「项目监控」核对该学生的调用。使用隔离的本机测试库运行 `go test ./internal/beichen -run TestReceiptSweepPostgresG3 -count=1`，覆盖上游更正金额、同一时间分页、实扣为零和无法确认归属的记录。

### 北辰教师端用量、定价与对账

#### 教师模型页诊断总览

旧版可能把官网目录过期、渠道待比对和部分型号缺价平铺成多条「待核对」。现在 `/teacher/models` 默认只显示总览。展开后查看每个渠道的状态、按型号去重后的影响数和最近成功记录。官网目录或会话的共同故障只列一次，标出受影响渠道。已确认的型号差异、独立报错和实际绑定问题仍可在相应渠道下核对。

1. 展开「诊断信息」。渠道既有人工项也有后台项时，总览将该渠道计入「需要处理」，渠道下仍可看到「后台自动处理中」的条数。页面会读取已启动或已结束任务的最近探活结果，包含尚未发布的目录型号。绑定观测和单独读取的结果按渠道、型号和协议合并，协议拒绝等持续失败留在人工区。暂时错误且有续跑证据时显示在后台区。最近结果接口最多返回 100 条线路证据。若只看到部分结果，影响数写作「至少」或「待核实」，同时保留例如 0/6 的通过覆盖。
2. 官网目录和渠道目录的单边型号在差异项中逐条列出。目录比对缺少清单时显示证据待核实。会话续期失败和到期归为同一条，保留原错误、官网目录最近成功时间和重新授权入口。目录仅等待后台同步时可展开阅读证据，查看入口留给有具体检查目标的事项。
3. 报价只有部分覆盖时，检查覆盖数、缺价型号和原错误。线路缺少可用的报价明细时，可从已发布型号的缺价原因打开「查看型号详情」。同一型号在不同渠道的绑定故障各归对应线路。「查看绑定维护」会打开原入口，变更前仍需预览并确认。
4. 等待一次约 60 秒的页面刷新，核对状态和计数是否随已保存的证据更新。「重新读取模型」也可立即重查。探活读取暂时失败时，诊断保留先前已读到的观测，并显示本次读取错误。成功时间标明来源，数据集时间为空时取有效的渠道凭据记录。核对探活问题时，每条型号和协议观测都标出自己的北京时间，缺少时间记录时显示待核实。排队期间，若线路仅因 HTTP 429 这类暂时失败无法派发，可在后台区核对。分组或凭据等独立故障仍需查看相应问题。

在 `frontend` 运行 `npm run test -- BeichenSchoolModels beichenDiagnostics`，核对上述归类、渲染和定时刷新。构建后运行 `python tests/beichen-model-groups.py --dist dist`。浏览器使用模拟响应复核原有键盘操作、排队中无法派发的 429 线路、五条未发布型号探活失败及各自时间，以及默认入口在 320、360、375 和 1280 像素下的混合计数、单行布局、完整可访问名称和空字段。

#### 教师模型报表与学生账本的笔数

1. 比较相同学生、项目、Key 和北辰范围时，先确认两边都包含同一批仍可查询的调用。教师模型报表用北京时间的派发时间选区间，学生账本和教师「学生用量」用受理账月。月末受理、次月零点派发时，分别查看教师模型报表的次月和学生账本的原账月。
2. 教师模型报表的旧 `calls` 等于 `dispatched_calls`。含待核账和失败后释放的已派发调用。对照学生账本的 `calls` 时读取教师的 `settled_calls`。例如 127 笔派发中有 5 笔上游失败后释放，已结算为 122 笔。
3. 金额为零时同时核对 `zero_cost_calls`、`token_missing_calls` 和 `pending_review_calls`。它们分别记录零额结算、没有可用 Token 计数、尚待核实的账。待核笔数大于零时，`pending_review_credits` 仍可能为零。Token 部分可用时结合 `completeness` 和 `tokens_missing` 检查已知分项。无北辰精确扣分的已结算旧行应按 `credit_milli × 0.001` 计入；400 千分积分对应 0.400。
4. 某型号用量显示为横线或 0 时，查看报表中 `model_key`、`school_model_id` 和 `upstream_models`。已保存的校内 UUID 在换绑、停用后仍指向同一归组。只有 `identity_sources=["upstream_name"]` 的历史行还缺少校内身份，核对当时供应商和渠道的明确别名，确认拼写确实指向同一个校内型号后再配置。不同版本或不同已存校内 UUID 各自核对。无 UUID、无别名时，不同渠道的同名调用应各自有包含 `credential_id` 的 `model_key`，确认前不合并。

设置隔离的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test -p 1 ./internal/beichen -run 'TestModelUsage(SettlementAndLedger|Identity|FallbackSeparatesChannels|Completeness|LegacySettlement)Postgres' -count=1 -v`。用例核对 127/122、待核释放前后、零额和缺失 Token、8 个现行型号的夹具积分和 Token、点号与连字符、渠道别名优先级、换绑和停用历史、旧账 400 千分积分，以及跨渠道同名旧调用分别成行，还覆盖北京时间跨月。运行 `go test ./internal/api/http -run TestModelUsageHandlerDefaultsToAllAndReturnsEnvelope -count=1` 核对返回字段和旧字段兼容性。

#### 教师概览与对账排查

教师页若显示「目录待复核」，从「型号详情」核对实际绑定线路的 Key、分组、目录和探活。正常目录超过 30 分钟需重新读取。最近扫描失败时，按同一 Key、同一分组及 72 小时宽限判断覆盖。早于换组的证据立即失效。同步所选渠道后，报价和探活分别随各自证据恢复。官网清单待刷新取决于清单时效及校内已启用 Key 是否有匹配，官网仍启用的未匹配 Key 单列。

学生 Key 页、教师模型页和教师供应商概览同时读取失败时，记录页面请求编号并在后端日志中按编号定位。`SQLSTATE 22P02` 且原因为 `invalid input syntax for type json` 时，检查部署是否已应用 `0094_beichen_try_json.sql`。旧查询直接将共享的 `maintenance_state.last_error` 转成 JSON，PostgreSQL 可能在按名称筛选前解析待核结算的 `item_retry` 等状态文本。0094 提供安全解析，原有任务状态可照常保留。可在部署日志核对 0094，再重新打开三个页面。底层原因按请求编号在服务日志中查询。

将 `NEBULA_TEST_POSTGRES` 指向独占的本机测试库，运行 `go test ./internal/infrastructure/db ./internal/dataplane -run 'TestBeichenTryJSONMigrationPostgres|TestBeichenCapabilitiesAndGatewayPostgres' -count=1 -v`。回归覆盖普通状态文本和损坏证据共存时的学生 Key、学生模型目录、教师能力目录和概览，核对有效认证、分组拒绝和目录缩减证据仍生效，以及部分模型读取成功和全部失败时的响应。

设置 `NEBULA_TEST_POSTGRES` 后执行 `go test ./internal/beichen ./internal/dataplane -run 'TestBeichenTeacherCoveragePostgres|TestBeichenOverviewRetiredCatalogPostgres|TestBeichenCapabilitiesAndGatewayPostgres' -count=1`。前端执行 `npm run test -- BeichenSchoolModels TeacherModels BeichenPriceDrawer`。回归覆盖 G3 / GM1 六个型号、绑定 Key 去重、原始上游名和校内别名、条件价、换组及目录过期、能力不可读和作废型号历史用量入口。

「北辰对账」下一页若返回 503，可用「重试本页」重新请求同一页。返回 400 时检查页标所属的供应商、账期、视图及严格入选日期，再点「从第一页刷新」同时重读汇总和归档。当前截止固定在北京时间次日 00:00，跨零点会使旧页标失效。

供应商管理直接打开所选北辰的对账。看到两侧 Token 或笔数不同，先在「范围与覆盖」核对日期、已同步的渠道账日和已核实关联笔数。严格视图对齐入选日期及金额条件，两侧仍按各自记录汇总。金额区显示「差额不可比」时，核对缺失账日、原币实扣和账单覆盖。只有日汇总的记录可能无逐笔证据，未关联归档数也只反映已保存的流水。

「供应商设置」默认收起。选中北辰后可打开网页登录、渠道切换向导、模型别名及校方工作区。从「查看模型」进入该供应商的模型管理，在「诊断信息」查看官网 Key 清单、当前目录差异和最近抓取记录。设置状态或某页流水读取失败时，可使用对应重试。若逐笔读取遇到身份或权限错误，页面会撤下旧逐笔内容。

在 `frontend` 执行 `npm run test -- TeacherProviders TeacherModels BeichenReconcile BeichenRecentReceipts BeichenLoginPanel BeichenSchoolModels BeichenWebsiteKeys schoolBillingFlow`。用例覆盖单个及多个供应商、对账顺序、严格视图空态、明确的零与缺项、混币、坏行、过期请求和翻页重试，以及模型管理跳转、设置确认、返焦和角色约束。浏览器检查可将窗口缩至 375 像素，使用 Tab、Enter、Escape 走查供应商选择、设置及弹窗，确认关闭时回到触发按钮。逐笔表可在表格区域内横向滚动。

采价配置变更后，若停用渠道又导致后续账日缺同步，检查是否应用迁移 `0067`。在本机隔离测试库对照 `provider_credentials.retired_at` 和 `updated_at`，确认改采价配置只更新版本时间，停用当天继续计入覆盖要求。执行 `go test -p 1 ./internal/beichen -run 'Test(ReconciliationUnmatchedCursorPostgres|ReconciliationRetiredCredentialStopsExpectedDaysPostgres|SaveCredentialRetiredAtPostgres|ReconciliationPostgresVerifiedCallsRequireUnconflictedReceipt)$' -count=1` 可复查分页和停用行为。进入 `frontend` 执行 `npm run test -- --run BeichenReconcile`，复查账期切换、失败重试和严格视图的加载、错误及空态。

#### 官网目录模型数少于网页渠道页

打开「模型管理 → 北辰」，在「诊断信息 → 官网目录与差异」检查最近完整读取时间，在「型号详情」核对具体线路。收到官网错误时，页面会保留已存的型号并提示待更新。官网有 Claude 但接替 Key 的目录没有时，核查该行的平台、分组和 CC1 新 Key，再选择所需渠道同步。同步成功后仍为零时，核对新 Key 的上游权限、分组和模型原名。出现多个近似名称时，可为正确的上游名称配置教师别名。

配置隔离的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test ./internal/beichen -run 'TestBeichenWebsiteDirectoryPostgres|TestBeichenDirectoryNameMatching|TestBeichenPanelPricesMatchEquivalentKeySpelling' -count=1 -v`。测试仅用构造数据和假上游，覆盖多平台完整入库、空列表、空价格、名称变体和教师别名、仅官网型号、换 Key 后重新匹配、部分更新、失败保留和退避。运行 `npm test -- BeichenSchoolModels TeacherProviders` 检查教师页显示和指定 Key 重扫。

从仓库根目录运行 `go run ./cmd/beichen-crawl --fixture ./internal/beichen/testdata/website-directory.json`。构造样本应读到 9 个平台、20 个去重型号和 5 个分组。可给 `--fixture` 传入完整的官网响应对象或其中的渠道数组。JSON 输出中的 `complete` 为 `true` 时，`model_count` 和 `expected_model_count` 一致，且 `failures` 为空。每个型号的 `sources` 保留各平台和分组。`price_complete` 表示报价包含所声明计价方式所需的价格字段，固定图像按次报价也可完整。明示零单价按数字处理，空白、`null` 和未列出的字段在 `missing_price_fields` 中逐项显示。附带费用被忽略时，`ignored_fields` 给出字段名。

遇到 OpenAI 长上下文报价显示格式无效时，用 `go run ./cmd/beichen-crawl --fixture ./internal/beichen/testdata/website-pricing-2026-11-21.json` 离线复查。旧解析会拒绝 `tier_label` 及输入、输出、缓存读写的四个档位倍率。运行 `go test ./internal/usage ./internal/beichen -run 'Test(BeichenMultiplierTier|BeichenDirectoryFixedNonTokenQuote|BeichenCrawlRealPriceFixture|BeichenCrawlPriceHistoryAndKeyModelsPostgres)' -count=1 -v`，验证 35 个型号、499,999 和 500,000 的计价边界、分组不同价、重复抓取及价格或规则变更。PostgreSQL 用例使用 `NEBULA_TEST_POSTGRES` 指定的隔离测试库。

浏览器价格弹层从 `channels/available` 的 `supported_models[].pricing` 读取，悬停和切换型号不会请求另一份价表。价格结构中的缓存 1h/12h、图片、视频单价、分档和推理强度倍率按发布值保留。遇到 Key 只列出少数型号时，查看「Key 实际型号核对」中的分组 ID 和错误。只有该 Key 的 `GET /v1/models` 返回成功且匹配其当前分组时，才计入匹配。HTTP 403 或分组待核实时，确认支持目录读取的 Key 与目标分组已经匹配，再刷新官网目录。

网页通过 `GET /api/v1/groups/rates` 在分组默认倍率之外显示当前账号的倍率。该端点只返回分组 ID 和倍率，不提供来源或 Key 编号；目录分组直接命中时省略 `account_rate_source` 和 `account_rate_key_id`。核对分组报价时同时比较默认倍率、账户倍率和有效倍率。该请求整张失败、缺少当前分组或只有其他分组单条损坏时，会继续检查当前分组下每把 Key 的账单证据；无冲突且标准余额计费、默认倍率有效、高峰明确关闭时可以回退，有冲突时保持待核并保留冲突原因。返回 402、429 或带 `Retry-After` 的暂时错误时不采用回退：本轮保持 `stale`，保留上次成功时间与倍率，`billing.last_error` 记录 `rate_limited` 或 `budget_exhausted`，`next_attempt` 取上游截止时间，等待期内不重复请求。`website_directory.last_run.account_rate_error` 在无冲突整表失败时记录「官网账户倍率表读取失败」，有冲突时记录「北辰账户倍率证据冲突」及具体原因。回归用例分别改变默认倍率、价格和个人倍率，并验证失败前后不会产生虚假的历史版本。

CC1 的账单提示「北辰官网账户倍率未核实」时，先区分无证据和证据冲突。`官网账户倍率表读取失败` 表示整张表失败，但仍要继续检查当前 Key 账单是否给出与分组默认不同的明确倍率；没有冲突时可按分组默认值回退，有冲突时整组待核。响应成功但缺少当前分组、账单 404 或账单没有有效倍率同样属于无账户证据，不代表可以忽略其他 Key 已给出的冲突。同一分组多把 Key 冲突时，`account_rate_error` 必须保留「北辰账户倍率证据冲突」原因。

Key 账单回退要求同一把活跃 Key、同一分组、账单分组号和 Key 编号明确、账单默认倍率与官网一致、高峰状态明确关闭、账单样本仍有效，并与最近 30 分钟抓取的北京时间当天同 Key 同组完整用量精确匹配。完整用量需有请求，实付除以原价的比值必须等于账单生效倍率。共用官网目录只有该组仅有一把活跃 Key 时才能发布 `key_billing`。`Key 账单读取失败（HTTP 404）` 表示接口未找到；`Key 账单缺少分组号（group_id 未提供或为 0）` 表示标准账单未提供回退所需的独立分组证据。分组号、Key 编号、默认倍率、高峰状态或采样时间不符时，页面指出对应校验项。用量不足时可在教师页点「核对这个 Key」刷新官网用量后再同步。这些 Key 账单错误只有在 `group_rate` 也无法形成时才可能进入 `billing.last_error`；`group_rate` 成功时，缺少 Key 账单证据也可以完成同步。Key 账单或型号清单返回 `GROUP_NOT_ALLOWED` 时，分组状态为 `not_allowed`，当前报价失效。

Key 证据不足时，只有标准余额计费、分组默认倍率有效且高峰明确关闭的分组才发布 `group_rate`。`account_rate_multiplier` 取默认倍率，`effective_multiplier` 保持同一值，`group_rate` 不带个人 Key 编号。高峰开启或状态未知时不得回退，新报价待核。整表读取失败不会自动阻止所有分组：无冲突分组仍可判断回退，冲突优先阻断。同一分组只要任一 Key 出现账单倍率与默认不同且未通过同 Key、同组用量核验、账单分组号冲突或高峰冲突，其他 Key 的 Key 账单或分组默认值都不能覆盖该冲突。目录摘要出现「部分北辰渠道的账户倍率未核实」时，说明至少一个已检查渠道既没有 Key 账单证据，也不满足 `group_rate` 条件；出现「北辰账户倍率证据冲突」时，按冲突 Key 的账单倍率、分组号和高峰状态排查。

常规采价每 10 分钟续采。Claude 官网与 Key 型号仅在双向唯一时换写，精确匹配优先。GM1 示例的个人倍率 `0.08×` 需经近 30 分钟抓取的当日用量核实，缺少用量或实付比值不符时保持待核。使用隔离 PostgreSQL 运行 `go test ./internal/beichen -run 'Test(GM1PersonalBillingRate|BillingSyncMatchesUniqueClaudeKeySpelling)' -count=1`。

在隔离的本机 PostgreSQL 上，运行 `go test ./internal/beichen ./internal/infrastructure/db -run 'TestWebsiteKeyBillingAccountRates|TestCrawlAccountRateGroupConflictPriority|TestKeyCapabilityAccountRateEvidence|TestBeichenAccountRateKeyIdentityPostgres|TestBeichenDirectAccountRateFreshnessPostgres|TestBeichenPersonalQuoteAfterGroupMovePostgres|TestBeichenPersonalQuoteAfterGroupRemovedPostgres|TestBeichenAgedDirectKeySnapshotPostgres|TestBeichenCC1AccountRateFallbackPostgres|TestBeichenBillingGroupRefreshPostgres|TestBeichenMigration0070AccountRateSource|TestBeichenMigration0071GroupRateSource' -count=1`。覆盖交付会话、官网账户倍率优先、目录直接值不产生 Key 编号、Key 能力旧证据清理、同 Key 用量刷新不丢倍率、Key 编号变化或同 Key 换组/无组后旧个人倍率和报价失效、证据修订不匹配只隐藏账户倍率、当前官网直接表值覆盖旧 Key 快照、有效高峰下的直接表值、Key-only 未标注倍率不冒充官网表值、表缺组时的 Key 账单回退、单活跃 Key 限制、近 30 分钟完整用量、`group_rate` 高峰关闭、同组一冲突一可回退、同组两冲突和无冲突回退、整表失败按分组判断、官网未列组 Key-only 路径、拒绝原因入库、有效报价恢复与失效、0070 从 0069 升级，以及 0071 保留已有 `key_billing`、允许高峰关闭的 `group_rate`、拒绝高峰开启或未知高峰和未知来源。测试夹具中的 CC1 0.60、1.2 只用于验证倍率分支，不代表线上报价或资金结果。

Key 卡片显示旧个人倍率、错误 Key 编号或旧直接表值时，检查 `beichen_datasets.website_group_observation` 的 `billing_account_rate`。首次成功计费前，Key 卡片可显示该 Key 30 分钟内且分组配对的官网直读值；过期后清除。`credential_revision` 和 `last_success` 必须与当前 billing 数据集一致；`key_id` 必须对应当前 `website_key_id` 和官网清单中的 Key。仅证据轮次或修订不匹配时，只隐藏账户倍率，不单独撤销报价；确认 Key 编号变化、同 Key 换组或无组时，失效旧倍率和报价，历史版本仍保留。Key 清单省略分组时，一旦匹配到新 Key 编号，旧报价就会退出当前计价。在途任务提交时校验凭据修订、租约和按请求时间排序的 `confirmed_key_binding`。独立回归 `go test ./internal/beichen ./internal/infrastructure/db -run '^TestIndependentReview' -count=1 -v` 覆盖旧请求延迟返回、用量刷新换组或换号、明确拒绝分组权限、高峰报价和迁移保留其他约束。旧快照失效时只采用当前 billing 成功轮次写入的官网直接表值，该值不产生 Key 编号；Key-only 倍率也不冒充官网直接表值。`group_rate` 不依赖该子对象，直接从匹配的当前倍率版本读取。

若北辰有价而教师页显示缺价，运行 `go run ./cmd/beichen-crawl --fixture ./internal/beichen/testdata/website-price-details.json`。以 `sources[].price_complete` 确认官网报价，在 `base_token_prices_per_million` 查每百万 Token 的原价。`cache_write_price` 是 5 分钟缓存写入价，`cache_write_1h_price` 是 1 小时缓存写入价，`cache_read_price` 是缓存读取价。Claude 的 1 小时价为 `null`，对应未列单价。官网分组与 Key 分组不同时，到当前模型的「型号详情」核对两个分组号。运行 `go test ./internal/beichen -run TestBeichenWebsitePriceDetails -count=1 -v` 与 `npm test -- BeichenSchoolModels` 验收原价、同组匹配和教师页展示。

当前分组型号显示缺价时，先核实 Key 的分组和实际型号清单，再查看同一轮官网目录的活跃条目。采价先用同平台的一致基础价，再尝试其他平台。若 `prices.last_error` 包含「北辰同轮官网基础价冲突」，对照所列型号的输入、输出、缓存、分档和推理强度倍率。缓存写入单价缺失与显式 0 会产生不同的结算结果。「反推价，待核对」来源于历史流水，仅供审计。

使用隔离 PostgreSQL 运行 `go test ./internal/beichen -run 'Test(BeichenGM1SharedBasePriceSettlementPostgres|BeichenDerivedPricesPostgres|WebsiteGroupMissingModelPrices|WebsiteSampleCacheWriteTermsConflict)$' -count=1 -v`，核对本组有价优先、同平台与跨平台回退、冲突或损坏价阻断、GM1 以 0.08 倍结算，以及官网未列出当前分组时的回退。

若 Key 清单有 group 5 而渠道目录未列出该组，核对计费或型号清单的错误码。明确返回 `GROUP_NOT_ALLOWED` 时，模型行和 Key 卡片应显示「账号无 group 5 权限」，并保留分组名和倍率。Key 清单匹配成功但未绑定分组时显示「Key 分组不存在」，缺少归属证据时显示「分组待同步」。计费倍率已核实、官方价表缺失且没有适用流水证据的模型显示「官方价表缺失」。

0.23.1 的 `0059` 只添加字段，历史的「北辰面板找不到当前 Key 分组」仍可能留在 Key 核对和价格同步错误中。即使 `datasets[]` 已有 `not_allowed`，旧卡片也会直接读取独立保存的错误。排查时通过教师概览 GET 对照相同 `credential_id` 的 `datasets[]` 中 `kind=billing` 的 `group_status` 与 `key_capabilities[]` 的分组。概览响应带 `Cache-Control: private, no-store`，且数据库缺少 `0059` 的字段时概览读取会失败。字段已存在但没有本轮观测时，等待同步或核对该 Key 后可见新的分组状态。

在隔离测试库运行 `go test ./internal/beichen -run 'TestBeichen(GroupDenialError|BillingGroupDenialPostgres|WebsiteCC2KeyUsagePostgres|DerivedPricesPostgres)$' -count=1 -v`。在 `frontend` 下运行 `npm run test -- BeichenKeyCapabilities BeichenSchoolModels`，覆盖旧错误、三个异常状态、G3 的倍率和模型、CC2 的倍率核对。测试使用预设响应。

用 `go test ./cmd/beichen-crawl ./internal/beichen -run 'Test(BeichenCrawl|CrawlCommand|BeichenWebsiteDirectoryPostgres)' -count=1 -v` 复查退出码、完整计数、单平台损坏、空价与零价、教师别名和抓取记录入库。看到 `complete=false` 时，用 `failures[].path` 和 `reason` 定位错误。网页不可读时教师页上次抓取可显示 0，先前已保存的目录仍可用于查看。需要核对 Key 时加 `--match-db` 并设置 `DATABASE_URL`，`key_matching=not_checked` 表示本轮没有执行这项核对。`key_matching=failed` 时查看 `key_match_error`。

倍率表单独返回 401 或 403 时，先确认官网目录和 Key 清单都能读到当前分组，再检查 Key 账单和近期实付。回退失败时，查看 `billing.last_error` 中的表接口状态码和具体原因。若 `failures[].reason` 指向单模型的 `pricing`，该模型的当前官网报价缺失。若指向 `supported_protocols`，该模型可使用平台默认协议并继续采价。使用隔离 PostgreSQL 执行以下回归，验证串组和异常报价拦截，以及其他模型跨过旧报价的 20 分钟到期点后仍可结算。

```powershell
go test ./internal/beichen -run 'TestBeichen(RateTableAuthFallbackPostgres|WebsiteModelFaultIsolationPostgres|CrawlScopedFaultsKeepBillingGuards|CrawlModelProtocolDecoding)$' -count=1 -v
```

#### 北辰网页登录、续期或抓取失败

本机窗口和爬虫可运行 `go test ./internal/beichen ./cmd/beichen-session ./cmd/beichen-crawl -run 'Test(LocalLogin|LoginWindow|CrawlCommand)' -count=1 -v`。本地假服务覆盖密码成功与拒绝、验证码、过期自动续期、并发 401、加密与文件权限、窗口关闭、以及抓取失败项。学校数据库路径可在隔离 PostgreSQL 运行 `go test ./internal/beichen ./internal/api/http -run TestBeichenPanelAccount -count=1 -v`。教师登录面板用 `npm test -- BeichenLoginPanel` 核对登录后的保存提示和测试抓取摘要。

| 现象 | 检查与处理 |
|---|---|
| 页面提示网页 Token 已过期 | 在北辰官网重新登录，更新已保存的网页 Token 后点「验证」 |
| 密码模式提示需要人工验证或登录被拒 | 核对账号，在浏览器完成北辰要求的验证。有可用网页 Token 时可切换到 Token 模式 |
| 登录状态显示读写或加解密失败 | 在目标数据库运行显式迁移，核对进程使用同一数据库和凭据加密密钥 |
| 平台或模型数为 0 | 查看最近抓取时间、失败计数和最后一次验证状态，核对网页账号对北辰渠道的权限 |
| 本机登录窗口未打开 | 检查 Windows 默认浏览器，再运行 `go run ./cmd/beichen-session login --window` |
| 本机会话文件读写失败 | 在 PowerShell 运行 `icacls "$env:LOCALAPPDATA\Nebula\beichen-session.json"` 和 `icacls "$env:LOCALAPPDATA\Nebula\beichen-session.key"`，核对当前账号是唯一的授权主体。会话文件损坏时可重新登录覆盖 |
| 本机提示重新登录 | 打开本机登录窗口，重新登录后点「测试抓取」。北辰未发续期凭证时，Token 到期需再次登录 |
| 窗口显示部分抓取失败 | 按失败项中的平台、字段位置和原因核对北辰渠道页。窗口仍会显示本轮可读的平台及去重模型数 |
| 清除网页登录后所有渠道报价都提示「请先配置北辰网页账号或 Token」 | 清除登录会保留一条空记录，用来阻止旧的环境令牌或旧会话复活；随版本交付的学校网页会话仍应继续读取官网价。先核对教师接口 `GET /api/v1/teacher/providers/{provider_id}/beichen/account` 的 `web_session_configured=true` 和 `session_release_sha256`，确认已加载本轮交付文件，再刷新官网 Key 与同步北辰数据。仍失败时查看同一把 Key 的错误和「型号详情」里的分组 |
| 学生 Key 页提示 `query API key model availability` | 学生报价快照读取失败时，后台重试基础线路可用性。批量读取失败后逐个重试，至少一个模型成功才返回部分结果。全部失败时页面显示请求编号，按编号核对后端日志、0094 迁移和北辰报价快照 |

设置隔离的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test ./internal/beichen -run '^Test(ReviewCleared|ClearedPanelAccount)' -count=1 -v`。用模拟学校会话核对清除后的定时目录、Key 清单、渠道发现、逐 Key 采价、账单归属和旧凭据拦截。

#### 核对北辰官网 Key 清单

设置隔离的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test ./internal/beichen -run TestBeichenWebsiteKeysPostgres -count=1 -v`，前端运行 `npm test -- BeichenWebsiteKeys`。构造样例覆盖「cc不满血」从旧倍率 0.15 更新到 `[CC2]ClaudeCode高智` 的 0.6、哈吉米 0.3、国模 GM1、分组信息缺失、已停用 Key、重复抓取、旧采价任务作废和 HTTP 401。测试服务器仅接收已登录网页所需的 GET 请求。

进入「模型管理 → 北辰 → 诊断信息 → 官网 Key 清单」，点「刷新官网 Key」并核对最近成功读取时间。出现「匹配不唯一」时复核官网的 Key 前缀和学校渠道的对应关系。出现「待核实」时查看北辰密钥页的分组及渠道目录的倍率字段。会话过期时从诊断进入「供应商设置」，打开「网页登录」恢复授权，再返回刷新清单。

运行 `go run ./cmd/beichen-crawl --keys`，核对 `keys[].group_id`、`group`、`rate`、`peak` 与北辰密钥页，同时查看 `group_check` 和同组 `models`。`missing_group` 表示目录未列出分组，`no_models` 表示目录列出分组但没有型号，两者显示「该分组未分配模型」。目录的分组或型号无法完整解析时，空列表显示 `unverified`。只有报价无法解析时，仍可判断模型归属，并保留报价失败及原有非零退出码。

同一次 `--keys` 输出还包含 `actual_models`、`actual_model_count` 与对照字段 `matched`、`only_key`、`only_group`。先看 `model_check`，只有 `empty` 确认这把 Key 的接口返回 0 个型号。`unverified` 时检查官网是否只返回遮盖后的 Key，`unavailable` 时查看 `model_message` 中的 HTTP 状态或格式错误。官网分组缺失时仍会请求该把 Key 的模型清单。学校凭据已配置时，可以用 `--compare-models` 查看学校渠道的独立对照结果。

用 `go test ./cmd/beichen-crawl ./internal/beichen -run 'Test(CrawlCommand|BeichenCrawlWebsiteKey)' -count=1 -v` 验证分页、脱敏、同组去重、部分解析及显式保存。配置隔离的 `NEBULA_TEST_POSTGRES` 后，该命令也覆盖定时到期刷新、基础倍率和高峰倍率分别变更、重复读数去重，以及分页失败保留上次数据。`changed_at` 为空时，检查教师清单的 `observed_at` 是否已有首个版本。`last_seen` 长时间未更新时，检查同步状态、北辰网页登录授权和数据库迁移 `0056`。

#### 核对北辰扫描完整性

设置隔离的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test ./internal/beichen ./internal/catalog ./internal/controlplane -run TestBeichenScanRobustness -count=1 -v`。模拟上游覆盖游标和 Link、分页总数变化、第 2 页失败、HTTP 429、超时、旧轮次晚写、官网省略平台、遮罩证据不足及 Key 身份冲突。`go test ./cmd/server -run TestBeichenProvisionPostgres -count=1 -v` 核对已归档凭据的部署升级。

同一命令还覆盖官网平台交错缺席七轮、坏报价下缺席四轮、101 条 Key 等量增删后的分页漂移，以及旧会话目录响应晚于新会话 Key 清单入库。

设置隔离的本机 `NEBULA_TEST_POSTGRES` 后，运行 `go test ./internal/beichen -run 'Test(WebsiteSnapshotSessionVersionPostgres|CapturedWebSession)' -count=1 -v`。测试暂停目录和 Key 清单的旧请求，覆盖版本交付会话替换、清除教师网页登录后的交付会话续期、数据库网页登录替换。它还核对旧结果被丢弃、新会话可再次保存、刷新失败、轮换文件写入重试和并发 401 共用一次续期。

三路部署配置使用 `scripts/seal-beichen.ps1 -SkipGemini` 加密。如果提示缺少渠道，核对 CC1、GM1 和 G3 是否都已填入且 Key 各自唯一。运行 `go test ./internal/infrastructure/schoolseal ./cmd/seal-beichen -count=1` 核对三路密文往返、旧四路密文读取及证书校验。

- Key 完整清单成功返回且某型号缺席时，检查该型号是否已退出当前覆盖。缺席进度按型号保存在 `maintenance_state` 的 `beichen_catalog_shrink/<credential_id>`，同一 Key 修订下三次完整扫描都缺席后停用目录行。部分清单和读取失败保留已有次数，重新发现该型号时清除它的缺席进度。HTTP 429 和单次请求超时按剩余时限最多重试一次。超过 2 秒的 `Retry-After` 留待下一轮处理。
- 同一页 Key 型号清单或同一官网分组数组里出现重复型号时，本轮证据视为有歧义：每个 Key 和全局状态都保持待核对，`beichen-crawl --compare-models` 以非零退出并给出 `complete=false`。不要把它当作重复项忽略，正常跨页分页和大小写不敏感匹配仍按原规则处理。
- 若官网目录缺少平台或分组，检查 `website_directory.last_run.failures` 及 `website_directory.groups` 中的采集时间和 `retained`。缺席或缩水的平台各需要三个连续一致的完整型号及分组观察。报价错误仍记录在本轮失败项中，清单完整时可以累计确认。平台确认下线后从快照移除，其他待核验平台继续沿用。整页没有可读型号时保留快照并记录读取失败。`beichen-crawl --match-db` 可查询对照结果，确认轮数由持久化抓取推进。
- 如果官网 Key 清单未更新，先用 `last_seen` 找最近一次完整成功，再查 `failed_page` 与 `last_error`。多页清单完整复读一次，两次结果一致才更新。如果翻页时一删一增导致结果不同，页面保留旧清单并提示待核验，等上游清单稳定后可再点「刷新官网 Key」。`match_issues` 用于区分遮罩或归属证据不足、同强度候选、多个校内渠道认领同一官网 Key。
- 如果目录或 Key 清单提示「北辰网页会话已更换」，说明本轮完成读取时使用的会话已经被续期或替换。目录可核对 `website_directory.last_run.failures` 的 `path=session` 与 `last_success`。Key 清单显示 `unavailable`，可核对 `last_error` 和 `last_seen`。两处都保留上次成功数据，当前扫描结束后可分别点「测试抓取」和「刷新官网 Key」。
- 如果日用量只更新了部分日期，检查 `kind=key_usage` 的 `last_error` 和 Key 用量错误。错误附带失败账日、页码及该日旧快照时间。单日 100 页和 16 MiB 的读取上限、途中失败或总数变化都不会提交当日半份数据。账单缺字段时查 `kind=billing` 的 `website_group_observation.key_billing_missing_fields`，有效价表仍以 `kind=prices` 的状态为准。

#### 改分组后仍显示旧倍率或缺报价

旧模型页的定向重扫只读模型清单，旧概览的分组取自上次采价或预配映射。新版在「用指定 Key 重扫」后读取当前 Key 账单。查看「Key 分组与倍率」中的生效倍率、分组与上次成功时间。若显示「倍率已陈旧」，查看该行的账单错误并重扫。第三次连续失败会同时写入服务告警。待核的跟随价调用可由通过校验的北辰回执补记。

行内出现「分组报价需核对」时，对照「官网分组 X 价」与「Key 分组 Y 价」及各自倍率。显示「Key 分组不含该模型」时，可在北辰为该 Key 选对应分组，或从供应商管理换用对应 Key，再重扫该 Key。

设置隔离的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test ./internal/beichen -run TestBeichenBillingGroupRefreshPostgres -count=1 -v`。构造数据覆盖 0.15 到 0.6 的切换、同平台不同分组单价、迟到的旧调用、仅高峰规则变更、官网读取失败、过期账单响应和连续失败告警。教师页运行 `npm test -- BeichenSchoolModels` 核对倍率与分组差异。

#### 重建预览过期或绑定 Key 无分组权限

- 换组后确认旧预览应返回 409，并提示重新预览。对照教师概览的 `bound_catalog_pending`、`ready_count` 与新预览的 `evidence_versions`。同步持有事务锁时确认同样返回 409。测试使用数据库触发器，在确认已读取分组证据、即将插入 Responses 绑定时暂停，由另一连接提交从分组 10 到 12 的变化。恢复确认后应返回冲突，数据库中的 Responses 绑定数量应为 0。
- 重扫明确返回 `GROUP_NOT_ALLOWED` 时，核对 `bound_routes[].group_status=not_allowed`、`binding_issue.code=group_not_allowed` 和教师行的恢复权限提示。恢复该 Key 的权限后重扫。成功扫描会清除目录拒绝，新读到的型号立即入库。旧型号在三轮完整扫描中都缺席才失去目录证据。若仅 GM1 备用线路换组，仍就绪的 G3 继续显示可用及报价。两把 Key 都已绑定时，预期 Key 覆盖为 `1/2`。
- 在隔离测试库运行 `go test ./internal/beichen ./internal/dataplane -run 'Test(RebindRejectsGroupVersionChange|KeyCatalogGroupDenialRecovery|CatalogQualityAliasCRUDAndRebind|BeichenTeacherCoverage|StudentKeyModelAuthorization)Postgres' -count=1`，并在 `frontend` 运行 `npm test -- BeichenSchoolModels`。日志回归检查成功事件的操作人、供应商和变更数量，以及预览令牌和变更明细是否已移除。

#### 核对一把 Key 的实际用量和分组

进入「模型管理 → 北辰 → Key 实际能力」，按渠道名找到对应 Key，点击「核对这个 Key」。可在弹层填写目标分组倍率，再点「开始核对」。官网分组名和倍率来自登录后的 Key 清单与可用渠道。切组当日的账单实付比值可包含切换前用量。用量显示陈旧时，查看具体账日的抓取错误。官网拒绝授权时先在「北辰网页登录」验证会话。若返回的流水属于另一把 Key 或分页缺失，保留上次核实数据，检查网页的 Key ID 和日期筛选后重试。

使用隔离的本机 PostgreSQL，运行 `go test ./internal/beichen -run 'TestWebsiteCC2GroupCatalog|TestBeichenWebsiteCC2KeyUsagePostgres|TestWebsiteUsageMoneyAndEmptyFields' -count=1 -v`。构造数据覆盖四把 Key、0.3× 与 0.6× 两个 Claude 分组、GM1、同名模型跨组异价、USD 实付、显式零、缺失和可选图像及视频字段。测试还核对两份原始 JSON、账号级 0.16× 旧数据隔离、错误 Key 流水拒绝与陈旧标记。CC2 fixture 的型号和单价用于验收，需要使用获准的真实网页会话确认官网清单与价格。前端运行 `npm test -- BeichenKeyCapabilities BeichenSchoolModels BeichenReconcile` 核对页面。

#### 探活与目录差异

供应商和扫描回归使用本机模拟上游。将 `NEBULA_TEST_POSTGRES` 指向独占的本机 PostgreSQL 测试库 `nebula_test_rev_c1`，再从项目根目录串行运行下方命令。

```powershell
go test -p 1 ./internal/infrastructure/db -count=1
go test -p 1 ./internal/api/http ./internal/controlplane ./internal/catalog ./internal/usage -run 'Test(ProviderWritesWithNewCredential|ProviderHostAndCredentialBatch|ProviderCredentialDelete|ProviderCatalogWorker|CatalogDifferenceRejectsDuplicateModels|BillingAccountRateLimitKeepsLastSuccess|BeichenPostgresDailyComparison|BeichenScanRobustness|BeichenModelSnapshot|MaintenanceHealthRequiresIndependentFreshCycles)' -count=1
go test -p 1 ./internal/beichen -run 'Test(Review|BeichenPanelAccount|CapturedWebSession|WebsiteSnapshotSessionVersion|BeichenProbe|BeichenWebsiteKeys|BillingSyncReadsKeyCatalog|ReceiptSweep|ReconciliationUsesVerifiedArchive|BeichenScanRobustness)' -count=1
```

在 `frontend` 运行 `npm test -- --run BeichenWebsiteKeys BeichenSchoolModels TeacherProviders`。重点查看更新地址时模拟新主机收到的 Key、批量失败后的原目录、并发删除结果、切组后是否重新探活，以及 Key 清单的上次成功时间和失败页码。

| 症状 | 原因与检查 |
| --- | --- |
| 更改供应商地址被拒绝 | 检查所有保留 Key 是否同时提供新密钥。符合条件后重试整个表单，成功返回才会保存地址、Key 和目录。 |
| 目录仍显示上次记录 | 核对 `last_success`、`last_error` 和 `next_attempt`。普通供应商查看 `provider_catalog_retries`。Key 清单的 `failed_page` 指出读取失败的位置。 |
| 探活显示本轮未完成 | 在「读取与维护」查看错误代码与下次尝试时间。`sweep_limit_reached` 表示下一批仍在排队，通常约 5 秒后继续可派发线路。`budget_exhausted` 等待北京时间零点。 |
| 充值后仍缺价、拒绝或报 `no_token_protocols` | 旧页面可能跳过同步，旧目录拒绝也可能因上游未给分页结束标记而残留。确认已应用迁移 0103，点击「刷新探测」，按顺序核对官网 Key 清单、各 Key 目录和报价的时间，再看探活结果。非空清单解除目录拒绝，无效行不推进下架计数，单个异常平台不影响其他已核实分组。线路拒绝须对应协议探活通过。仍失败时检查官网停用、分组、实际 401/403、日预算及 408、429、5xx 等待。设置隔离库 `NEBULA_TEST_POSTGRES` 后执行 `go test ./internal/beichen -run "TestManualRecoveryAfterCatalogAndProbeDenialPostgres|TestBeichenProbeRetryAfterByRoutePostgres" -count=1`，在 frontend 执行 `npm run test -- BeichenSchoolModels`。 |
| 探活因写入故障待续跑 | 核对 `probe_run.error_code=incomplete`、`next_attempt` 及 `beichen_probe_usage` 终态和分组证据。证据仍匹配时按原派发时间补写，分组变化后按当前线路重新探活。 |
| 点「立即探活」后时间仍未更新 | 先看教师探活 GET 的 `run` 与 `next_attempt`，再按 Key、型号、协议核对 `results[].checked_at` 和 `detail.retry_at`。冷却和日预算等待保持原时间。真实派发后，页面通过进度完成或概览轮询读取新结果。若该线路与现有分组证据不同，核对是否刚发生换 Key 或换组。 |
| 单线路失败但模型仍可用 | 对照最近的 `status_code`、`error_code` 和当前证据的 `last_passed_at`。连续三个已结束的北京时间日期都至少有一次真实失败且当天无通过时，才因探活降级。探活 401/403 或真实网关拒绝立即阻断该线路。整把 Key 无权限时，查目录级拒绝、官网停用或分组权限变化。 |
| 官网目录有型号但仍待对比 | 核对 Key 当前分组及 `catalog_complete_at`。官网分组有歧义、仅收到部分型号或疑似缩水等待确认时保留待核对。 |
| 独立账单正在重扫 | 对照 `beichen_usage_checkpoints.confirmed_through`、当前页和 `last_error`。已确认的历史账日仍可参与对账，逐笔回执可从持久化页码继续处理。 |

探活专用客户端拨号与 TLS 握手各为 10 秒，等响应头为 25 秒，单次请求上限为 30 秒。官网与面板读取仍按原时限。Gemini 一令牌探活允许只有 `MAX_TOKENS` 终态的有效候选，缺候选、缺终态或错误响应仍失败。换 Key、换组后首探只按当前证据排序。

在隔离的本机测试库运行 `go test ./internal/beichen -run 'Test(ManualProbe|BeichenProbe|Probe|GatewayRejection|PersistentGatewayRejection|KeyRotationDoesNotReuse|UpgradeUsesAttemptSuccess|LocalUnreadableKey|BindingRouteBlocksConfirmedBeichenFailures|CatalogAuthFailureBlocksGateway|GroupDenialExpires)' -count=1`。用例覆盖强制刷新时间、33 条无冷却线路续跑、33 个持续 401 线路两批各复测一次、换 Key 后旧请求迟到不冒充新 Key 已复测、线路级截止、首次派发优先、独立写入和补写、换组、三日降级和恢复、预算及上海零点、真实派发跨零点归日、网关拒绝后的失败复测、旧快照丢通过记录、坏 Key 首次和续跑诊断、可信回执头和身份快照。运行 `go test ./internal/dataplane -run TestBeichenStudentOfferFollowsGatewayFailoverPostgres -count=1` 核对首选宽限线路不抢占健康备线参考价。运行 `go test ./internal/infrastructure/db -run TestProbeRouteHealthMigration0096MetadataOnlyPostgres -count=1` 核对迁移不建索引、保留 2 万行数据并创建函数。运行 `go test ./internal/api/http -run TestBeichenStudentOffersAcrossRolesPostgres -count=1` 核对学生目录和教师概览中的参考价。前端运行 `npm run typecheck` 和 `npm test -- BeichenSchoolModels TeacherProviders`。

0096 提交后如历史表已较大，维护人员使用迁移文件注释中的两条 `CREATE INDEX CONCURRENTLY` 分别补建线路观测索引和上游请求索引。先核对索引名不存在，再在可回滚窗口执行；任一索引失败可单独重试，不修改业务数据。失败后查询 `pg_index.indisvalid`，对无效索引执行 `DROP INDEX CONCURRENTLY`，再重建并确认 `indisvalid=true`。索引未建时功能可用，历史量增长后逐步变慢。

若探活预算与实际派发数不符，在隔离库运行 `go test ./internal/beichen -run '^TestProbeBudgetExcludesLocalFailuresAndManualDiagnosticsPostgres$' -count=1 -v`。批量任务记录的实际派发计入日预算。本地 Key 读取失败和单独记录的手动诊断从日预算排除。

某个 Key 收到 402 和等待要求时，可运行 `go test ./internal/beichen -run '^TestReviewProbeBackoffContinuesHealthyKeyPostgres$' -count=1 -v`。隔离用例核对已收到的 402 有独立记录，另一把 Key 能写入 200，延迟线路在截止时间前不重复派发。

上线验收从教师「模型管理 → 北辰 → 诊断信息 → 读取与维护 → 立即探活」和供应商维护的「重新探活」分别提交。对照页面的最近时间、查询接口的线路时间和既有预算。用真实环境核对响应头与北辰流水关联时，应先按供应商、Key、上游请求标识查唯一匹配，冲突或缺项保留待核。

- 「待探活」时先核对该 Key 是否启用、目录是否已同步，以及模型是否登记了可限制为 1 个输出 Token 的生成协议。检查 `BEICHEN_PROBES_ENABLED` 后可点「立即探活」，再用教师探活 GET 查看状态、错误代码及 HTTP 状态。北辰若拒绝 1 Token 限制，失败结果会保留，方便核实当前协议及其参数要求。
- 已发布型号出现在「暂不可使用」时，先查看型号主行原因，再用「型号详情」核对同一线路的目录、报价和探活。目录差异显示「待核对」时，在模型页的诊断中核实网页登录授权和渠道分组。缺价时可从型号详情定价，或从诊断主动同步数据。

用 `go test ./internal/usage -run 'TestBeichenTokenQuoteBlocker|TestEvaluateBeichenConditional' -count=1` 验证空计价模式、非 Token 报价、分档缺价及结算。为本机测试库设置 `NEBULA_TEST_POSTGRES` 后，上面的启用测试还会核对概览、单个启用和批量启用的报价提示是否一致，以及线路不可用时是否优先显示线路原因。`go test ./internal/api/http -run '^TestBeichenBatchProbeDiagnosticsKeepSingleRouteCodesHTTPPostgres$' -count=1` 通过原 HTTP 入口核对探活 404 的单个、批量和概览诊断；消息必须包含“探活失败”和 HTTP 状态，批量返回 `probe_failed`，详情保留 `model_probe_404`、`endpoint_unsupported`，同批下一项仍使用自己的结果。

#### 教师目录的校内模型身份

新 Key 已匹配且报价和探活正常，启用仍返回 `route_not_ready` 时，核对教师概览的 `school_model_id`、`preferred_routes`、`bound_routes` 与 `blockers`。同名的 `inactive` 历史目标可能使旧版误判为多目标。修复后，缺少校内关联或仍指向历史目标的候选可接入唯一已确认的当前 UUID。预览应显示同一把 Key 的可用协议，启用后在 `bound_routes` 核对每条协议和原 UUID。没有现有绑定时，可直接使用启用操作，重建绑定预览主要核对已有线路。

概览显示 `model_catalog.source=both`、`catalog_keys.state=listed` 且已有官网目录，但启用仍返回 `no_candidate` 时，查询该行的 `provider_model_catalog.catalog_source`。旧读取只接受 `key`，若生产行为 `both`，整条候选记录会从启用预览消失。修复后 `key|both` 统一作为 Key 载体，`both` 仍必须通过 Key 目录新鲜度、分组和探活检查；`website` 仍要求已有活动绑定。目录、定价、线路能力、探活和发布协议使用同一读取口径。

`catalog_source` 已确认为 `both` 且 Key 目录、价格和探活都正常，启用仍为 `no_candidate` 时，检查 `upstream_model_aliases.school_model` 是否指向不存在的 `models.model_id`。旧读取只按 `COALESCE(alias.school_model, upstream_model)` 解析，别名失效会同时丢掉别名和上游名两个有效路径。修复后别名目标存在时优先，目标不存在时回退上游名；别名与上游名指向两个不同的活跃或待配置模型时返回 `multi_school`。概览的两个目标行都显示该阻断并关闭启用，单模型或批量即使提交 alias UUID 也不会写入绑定或审计，必须先修正映射。`no_candidate` 的 `error.details` 或批量 `skipped[].details` 提供目录、目标、候选计数，以及 `north_ready`、`ambiguous`、`catalog_blocked`、`foreign_active`、`multiplier_set`、`writes`、`routes` 计划状态。

设置独立的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test ./internal/beichen -run '^TestEnableModel(FirstConnect.*|RetiredSameName.*|MultipleLiveTargets|PrioritizesAuthFailure)Postgres$' -count=1 -v`。用例覆盖一把 Gemini Key 的两个协议、确认报价、成功探活、未关联或旧目标关联、按名称和 UUID 启用、重复启用，以及多目标、多候选、跨 Key 拼协议、缺价和缺少校内倍率时的阻断。查看单个响应的 `error.details.code`、批量的 `skipped[].code` 或教师概览的 `blockers` 定位具体原因。多个活跃校内目标拆成两行时，两行的阻断码和提示均与单模型、批量一致，均为 `multi_school`。

运行 `go test ./internal/beichen -run '^(TestEnableModelCatalogSourceBoth|TestActivationCatalogSourceNeedsKeyEvidence|TestActivationCatalogSourceWebsiteOnlyNeedsBinding)Postgres$' -count=1 -v` 验证 `both`。生产形状使用组 `31`、倍率 `0.5`、确认价格、两种协议探活成功和唯一当前校内目标；同时覆盖 Key 目录过期、分组拒绝与 `website` 无绑定。

运行 `go test ./internal/beichen -run '^(TestEnableModel(StaleCandidateFallsBackToUniqueSelectableTarget|MissingAliasFallsBackToUpstream|AliasAndUpstreamDifferentLiveTargets|AliasAndUpstreamSameKeyUsesCanonicalName|ValidAliasTakesPriority)|TestActivationNoCandidateDiagnostics|TestDefaultRoutesUniqueNilCandidateUsesFallback|TestActivationFallbackDiagnosticsExcludeDirectMatches|TestSelectActivationRouteCanonicalAndAmbiguity)Postgres?$' -count=1 -v` 验证别名路径、唯一目标回退和诊断计数。用例覆盖旧 UUID 与空 UUID 候选在唯一目标下回退、`hasActivationMapping=false`、website-only 拒绝回退、active 与 pending 两种冲突目标、概览两行关闭启用、按 alias UUID 仍阻断、规范上游名选择、同协议重复候选、不同 Key 歧义、无绑定或审计写入，以及 direct 与 fallback 混合时的计数。

测试中刚写入的 Key 目录被判为陈旧时，核对目录观测时间是否早于凭据版本或分组变更。构造当前目录的测试数据使用 PostgreSQL 时钟，避免 Windows 上应用与数据库的时钟精度差异影响时间先后。

启用成功替换了一条 active 旧线路的 Key 时，先查原 Key 的 `beichen_catalog_auth` 和绑定协议探活。当前凭据版本被 401/403 拒绝属于认证失败，不能由首接候选自动修复。单个启用应返回提示显式重绑的 400，批量应返回 `route_not_ready`，模型、绑定和审计均不应变化。停用或退役 Key 可按唯一候选修复。只有一个已停用校内目标时，教师显式启用仍可修复其已有绑定。运行 `go test ./internal/beichen -run '^TestEnableModel(DoesNotAutoRepairAuthFailedActiveRoute|DoesNotPublishCredentialCatalogAuthFailure|RepairsInactiveOrRetiredAuthFailedRoute|KeepsHealthyExistingRoute)Postgres$' -count=1 -v` 核对 401、403、目录认证标记、停用、退役和健康旧线路。运行 `go test ./internal/dataplane -run '^TestBeichenTeacherEnablesDiscoveredModelForStudent$' -count=1` 核对改名和轮换 Key 后仍沿用原 UUID。

批量启用里第一个上游名称（陈旧别名）返回 `route_not_ready` / `no_candidate`，随后同一个校内模型的 UUID 却返回 `duplicate_school_model`、成功数为 0，单独提交该 UUID 又能修复时，先看第一项的 `skipped[].details.writes`。旧逻辑只要模型已发布并存在活动绑定就直接返回 `already_active`，即使计划为 `no_candidate`、待写 0 条，也会占用本批的校内去重位。现在单个与批量共用同一判断：计划有待写或阻断时如实报阻断，只有计划就绪或线路仍由当前网站目录支撑时才返回 `already_active`；去重位只在事务提交成功或确认已启用后占用。运行 `go test ./internal/beichen -run '^(TestEnableModelsBatchRepairsAfterStaleAliasSkipPostgres|TestEnableModelRepairsPublishedUnreachableBindingsPostgres)$' -count=1 -v` 核对第二项修复两条绑定、绑定 ID 与审计保持不变。

已发布模型再次启用返回 400 或批量 `route_not_ready`、提示「原绑定线路尚未就绪」，而不是 `already_active` 时，查该绑定 Key 的 `beichen_datasets`（`kind='catalog'` 的 `last_success` 是否超过 30 分钟或存在 `last_error`）以及 `provider_model_catalog.catalog_source`。Key 证据过期且没有当前网站目录条目支撑的线路不再算已启用；`catalog_source='website'` 的已发布旧绑定只在没有可接替当前 Key 时返回 `already_active`，存在可接替 Key 时按下一条修复。名称与 UUID 两种查询共用同一加载路径。运行 `go test ./internal/beichen -run '^(TestEnableRequiresCurrentKeyCatalogPostgres|TestEnableWebsiteOnlyPublishedRouteIsAlreadyActivePostgres)$' -count=1 -v`，用例覆盖按名称和 UUID 重复启用都返回 `already_active`、不写绑定和审计，以及 Key 证据过期仍阻断。

网站目录豁免还要求该型号当前没有任何 Key 目录可接替。存在可接替的当前 Key 时，名称查询只报 `route_not_ready` / `no_candidate` 且不占批量去重位，随后同一校内 UUID 按 Key 候选修复两条绑定并保留原 ID 与优先级；运行 `go test ./internal/beichen -run '^TestEnableModelsBatchRepairsRepairableWebsiteRoutePostgres$' -count=1 -v` 核对。

教师概览的同上游型号必须按校内模型分别显示。设置隔离的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test -p 1 ./internal/beichen -run TestBeichenTeacherCoveragePostgres -count=1 -v`。用例构造 8 个目录行，断言每行都有非空且唯一的 `school_model_id`；其中同一上游名绑定两个校内模型时返回两行，两个 UUID 不同，专属 `preferred_routes` 不混入另一校内模型。两行都必须得到官网和 Key 目录证据，状态均为 `key_listed` 而不是 `published_unavailable`；各自只保留 CC1 或 G3 的 `catalog_keys` 和 `credential_ids`，不再出现两行共享全部 Key 的宽范围结果。其余 6 个现行型号的计数、价格、Key 覆盖和分组继续由同一用例核对。

在 `frontend` 下运行 `npm test -- BeichenSchoolModels BeichenModelUsageDrawer`。现有用例核对目录按 `school_model_id` 精确取用同名上游的校内费用，也核对旧响应缺少该字段时使用校内名称和唯一线路回退，无法唯一确认时显示待确认。字段是新增的可空属性，旧接口响应仍可消费。

首接时报绑定冲突时，检查该校内模型、北辰供应商和协议是否已有 `inactive` 绑定。运行 `go test -p 1 ./internal/beichen -run '^TestEnableModelRestoresInactiveProtocolSlotsPostgres$' -count=1`，核对两个协议均可用新 Key 恢复，并沿用原绑定 ID 和优先级。

缺价时同时核对发布状态、`price_blocker` 和可用性。已发布且没有可用报价的型号显示 `unavailable`，未发布缺价显示 `not_published`。Claude 报价刷新失败时，先检查当前 Key、分组、倍率版本以及常规报价的 20 分钟有效期；刷新失败只影响待刷新提示，过期报价不会用于派发或结算。运行 `go test -p 1 ./internal/beichen -run '^TestOverview(StudentPriceDiagnostics|ClaudeQuoteRenewal)Postgres$' -count=1`，复查常规续期、过期和学生价。基础单价每百万 Token 1 元时，乘渠道倍率 0.5 和学校系数 1.10 后为每百万 Token 55 积分。

发布状态和就绪绑定分开判断。已发布型号即使 `ready_count=0`，只要报价状态为 `missing` 或 `derived` 且没有手动价、可计算条件价或有价备用，也应显示 `availability=unavailable`，同时 `published=true`、`blockers[].code=price_missing`。手动价、条件价或有价备用均不应被判为不可用；未发布缺价仍为 `not_published`。运行 `go test -p 1 ./internal/beichen -run '^TestOverview(StudentPriceDiagnostics|ClaudeQuoteRenewal)Postgres$' -count=1` 复查概况，运行 `go test -p 1 ./internal/dataplane -run '^TestBeichenCapabilitiesAndGatewayPostgres$' -count=1` 复查能力接口。

教师页用同一条已发布线路的 B2 证据区分「可使用」和「暂不可使用」。型号意外移组时，先在 `student_offer_routes[]` 核对该线路的派发、探活、报价和原因，再对照官网 Key 清单与上次读取时间。仅高档报价可在「查看档位」确认适用范围。续期错误在诊断显示，当前参考报价以线路证据和有效期为准。官网 Key 清单读取失败时可在清单内重新读取，成功前将该来源标为未知，并保留可查看的上次记录。用量失败可在用量区重试。

在 `frontend` 运行 `npm test -- BeichenSchoolModels BeichenWebsiteKeys schoolBillingFlow`，核对探活和报价分散在不同线路、健康手动零价、仅高档、已作废、缺证旧响应、跨协议备用、换组、分组搜索、局部失败及只读路径。运行 `npm run typecheck`、`npm run build` 后，可用本机 Playwright 和 Chrome 执行 `python tests/beichen-model-groups.py --dist dist`。脚本使用模拟接口，在窄屏和桌面通过 Tab、Enter、Space、Escape 检查分组、诊断、定价和批量预览、弹窗返焦、空态和读取权限。验收时首屏应只显示分组结论、必要状态和当前操作，官网、线路及报价细节按需打开。

窄屏展开官网 Key 清单时，按 Tab 聚焦清单表格，再按方向键横向滚动表格。页面宽度应保持在视口内。若打开计价或批量确认时弹窗右下角被裁切，用上述浏览器脚本分别检查正常动效和减少动态效果，核对 `styles-additions.css` 的减少动态效果规则保留了共用弹窗的静态居中位移。

教师页金额或启用反馈异常时，在 `frontend` 运行 `npm test -- BeichenSchoolModels BeichenKeyCapabilities`。用例核对 Key 清单与账日记录分开计数、金额显示元及原币、一键启用的跳过和失败分类，以及单项和批量 `no_candidate` 的诊断计数。浏览器复查 390、520、1024 和 1280 像素宽度下的状态列、报价表和档位弹窗，窄屏的宽表在容器内横向滚动。

纯文本模型探活通过后仍显示「官网报价格式无效」或「非 Token 计价」时，先看 `price_blocker.message` 的字段名。旧解析会拒绝空字符串，并把非 Token 字段的零值当作有费用。运行 `go test ./internal/beichen -run 'TestPanelMixedPriceFixture|TestPanelMixedPricesActivationAndSettlementPostgres' -count=1 -v`，用构造的面板 JSON 和隔离的本机数据库复查。测试覆盖 gpt-6.1-sol 的固定价、gpt-6.2-sol 的两个 Token 档位、缺价档的提示与待核账、两种启用入口及扣分明细中被忽略的字段。

#### 作废渠道的历史型号

在「模型管理」切到顶层「已作废」并打开历史用量，再浏览当前的两组确认历史型号已经移出。若仍出现在当前目录，核对教师概览的 `model_catalog[].retired`、渠道状态和绑定状态。换 Key 后仍有指向旧 Key 的发布绑定时，在「暂不可使用」查看原因，并通过渠道切换向导核对接替 Key。官网 Key 清单里的「未匹配校内 Key（官网仍启用）」对应 `match_status=unmatched` 和 `status=active`。

在 frontend 下运行 `npm test -- BeichenSchoolModels BeichenWebsiteKeys BeichenPriceDrawer TeacherProviders`，核对启用 Key 计数、作废行显示范围和只读操作、刷新后旧定价与批量操作的拦截、真实异常、官网清单和缺价概况。设置隔离的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test ./internal/beichen -run 'TestBeichenOverviewRetiredCatalogPostgres|TestCredentialSwitchLifecyclePostgres' -count=1`，核对历史目录和绑定、同时存在启用和停用绑定的型号、仍需迁移的启用绑定、陈旧目录，以及同一型号重新列入启用 Key 目录时的概览。

后端使用隔离的本机 PostgreSQL。新建的测试库需在 `public` 安装 `citext`、`pg_trgm` 和 `pgcrypto`。全量测试的网关用例可使用下列本机端口。

验证 0.23.0 的迁移和北辰回归时，在同一测试库运行下列命令。迁移测试从 0051 升级并重复执行，检查分组报价回填和旧账保留。对账测试核实历史归档、人工更正、无记录的零用量日和缺账金额。报价测试用模拟网页触发 401，检查各渠道共享一次续期。渠道切换测试确认网页用量同步后会生成线路迁移预览。

```powershell
go test ./internal/infrastructure/db -run TestBeichenMigrationFrom0051PreservesPriceAndUsage -count=1
go test ./internal/beichen -run 'TestReconciliationUsesVerifiedArchiveWithoutRecentSnapshot|TestBeichenBillingDiagnosticsPostgres|TestScheduledWebsitePricesPostgres|TestCredentialSwitchLifecyclePostgres' -count=1
```

若历史账日显示缺账，在测试库核对归档检查点的账号、Key ID 和 `last_success`。完整归档要求读到该北京时间账日结束后，且分页已读完。若旧数据来自公开账号级用量，仍可查询历史行，教师对账从已核对的官网流水或人工导入读取。

```powershell
$env:NEBULA_TEST_POSTGRES = 'postgres://nebula_test@127.0.0.1:55841/nebula_test?sslmode=disable'
go test ./internal/usage -run TestBeichenLedgerPostgres -count=1 -v
go test ./internal/beichen -run 'TestEnableModelsBatch|TestModelUsagePostgresRangeAndAttribution|TestReportsPostgresModelsStudentsKeysAndReconciliation' -count=1 -v
go test ./internal/api/http -run 'TestRegistersControlPlaneAndGatewayRoutes|TestBeichen' -count=1 -v
go test ./...
```

第一条覆盖跟随官网、手动价、回执补记和调价不追溯；第二条覆盖批量启用、北京时间区间边界、成员与 Key 聚合以及本地/北辰 FULL JOIN；最后一条覆盖全部路由和鉴权。前端运行 `npm run typecheck`、`npm test` 和 `npm run build`，其中 `BeichenSchoolModels.test.ts`、`BeichenPriceDrawer.test.ts`、`BeichenReconcile.test.ts`、`TeacherProjectQuotaDialog.test.ts` 和 `schoolBillingFlow.test.ts` 直接覆盖本次页面。

人工验收按以下顺序：

1. 模型页的官网标准价和学生实际价都以积分显示，北辰原价在弱化小字中；四个字段（输入、输出、缓存读取、缓存写入）对齐，不再出现整段长句。切换当天/本月/总计后，每个模型的积分和 Token 与数据库一致，用量抽屉总量等于各模型之和。
2. 一键启用先显示“将启用/跳过”数量和原因。用模拟目录和报价核对两种情况。各档都有输入、输出单价的纯 Token 报价可以启用。某档缺价时，启用按钮旁和「查看档位」都应指出具体档位和缺少的单价。
3. 手动价保存后，四个 Key 的学生基础价一致；新发起的调用写入 `beichen_base_source='teacher_manual_price'`，学生实扣等于基础价乘 1.10；恢复跟随官网后，后续调用回到官网报价。保存前已经发出的调用不应改变。
4. 学生额度弹窗在 1440、1024、768、375 宽度都没有横向滚动；学生额度不能低于“已用 + 待核”，超过项目可分配额度时显示服务器错误；导师和历史月份只读；切换弹窗月份不触发项目页重新加载。
5. 北辰对账的学生已扣按“积分 ÷ 100”显示，北辰实扣按 `billed_upstream_micros ÷ 1,000,000` 显示；差额为前者减后者。北辰尚未回传实扣的模型显示“—”，不能显示 0。仅本地或仅北辰存在的模型必须出现在明细中并高亮。

常见问题：

- 手动价看起来没有生效：先用 `SELECT beichen_price_at(credential_id, model, sent_at) FROM gateway_calls WHERE id=...` 核对发件时刻。价格版本在 `effective_at` 之后才生效，调价不会追溯更早的调用。
- 探活已通过但模型因报价无法启用时，查看启用按钮旁的原因或「查看档位」。如果某档缺价，核对该档的输入、输出单价后重新同步。按次、图像、视频等报价需使用可用的手动 Token 价，才可按当前 Token 计价方式启用。
- 对账差额异常大：先看北辰实扣是否为未知、当天账单是否已同步、模型是否只有本地或只有北辰记录。缺失实扣时页面显示“—”，不会把未知当作零；差额仅供参考。
- 学生额度保存返回 `PROJECT_QUOTA_ALLOCATION_EXCEEDED`：该学生增加后的总额超过项目月额度。先减少其他成员额度或提高项目额度，不能靠前端绕过。
- 手动价出现 100 倍偏差：检查是否把“积分/百万 Token”又乘了一次 1,000,000。HTTP 新接口接收十进制积分字符串，服务端统一缩放；不要在浏览器里预先缩放。

### 北辰仪表盘与本地账本报表

执行 `go test ./cmd/beichen-report ./internal/beichen -run TestDashboard -count=1 -v`，验证日期与粒度、Key 过滤、翻页、空数据、401、金额差额和报告保存。设置 `NEBULA_TEST_POSTGRES` 为隔离的本机测试库，可同时验证按北京时间日期、模型和 Key 的对账，以及无回执、待核账和一侧缺记录。全量检查执行 `go build ./...` 和 `go test ./...`。

待核账审计报告出现 `unknown` 时，先看 `missing` 和 `note`，再核对协议的计数口径、原始输入输出总量、缓存计数，以及可产生费用的分项在派发时刻的报价。报告中的金额零值需结合分类阅读。运行 `go test ./internal/usage/pendingaudit -count=1 -v`，在无数据库连接的情况下复查协议拆分、缺项、金额区间、推荐比例和自动结算阈值。

旧标签页若仍有待核按钮，刷新后查看「供应商管理 → 北辰对账」。合法教师会话向两条旧 POST 提交任何旧格式均得到 410 和 `private, no-store`。从隔离库验证前后调用、预留、三层账月余额、回执、归档及任务审计一致。若仍得到旧版业务响应，核对请求实际到达的后端实例以及回滚目标的路由保护。未关联流水翻页继续通过教师 GET 读取。

- 网页提示会话过期时，先用本机登录窗口更新会话，再运行 `go run ./cmd/beichen-report --range 7d`。
- 平台卡片的请求差额在 `platforms.account_minus_platforms`，四把 Key 的差额在 `key_reconciliation.account_minus_sum`。实际金额和 Token 的差额另有字段。
- `--reconcile` 用 `DATABASE_URL` 连接本机数据库。如果北辰供应商无法唯一确认，加 `--provider <供应商UUID>`。对账行里的 `null` 表示证据缺项，具体查看 `missing_reasons`。[对账字段说明](reports/beichen-crawl-stability.md)

### 北辰 Token 缺项与逐笔差额

旧版网关会把含部分计数的调用标为 `missing`，旧报表会跳过其中保存的分项。调用数和已扣积分来自账务记录，因而可能同时出现。使用教师调用对账接口，按同一账日核对每行的原始计数、`usage_state` 与 `missing_token_reasons`。Chat 流式用量取上游使用量事件。Responses 流式和 WebSocket 使用对应响应的终止用量。Anthropic 的输入取自开始事件，输出只采信后续累计或终态；开始帧的零不作为最终输出。Gemini 原生生成回报没有独立的缓存写入分项，缺少缓存命中时保留未知。

逐笔核对时用 `base_difference_credits` 比较基础积分与回执实扣，用 `difference_credits` 单独核对独立计价与实扣。学校系数与额度封顶可以另用 `school_multiplier`、`student_credits`、`school_absorbed_credits` 复核。存在差额时结合本地和回执 Token、价格档位、渠道倍率版本、推理强度和缓存费率核对。日账缺失时查看逐笔证据，区间利润保持未知。

在上述本机测试库运行 `go test ./internal/dataplane -run 'TestBeichenUsageProtocolMatrix|TestBeichenPostgresGatewayReconciliation' -count=1 -v`。假上游的 41 笔调用覆盖完整用量、缺缓存明细及缺用量，且检验逐笔回执补记、回执重放和差额精度。完整检查使用 `go build ./...` 与 `go test ./...`。

### 北辰回执补记与恢复队列

#### 官网 CSV 和历史账日

- 导入明细后有 USD 实扣而人民币差额为空时，核对 `beichen_daily_usage.currency` 与对账的 `upstream.unit`。诊断应返回 USD 原额，`upstream_credits` 和 `diff_credits` 应为空。本机回归用自造 CSV 和金额，汇率缺失时保持原币。
- 单型号更正后，按日期和渠道核对手工型号以及其他官网型号。如果快照未列全模型，核对 `coverage.missing_days`，账日的更正合计保持未知。
- 停用或换 Key 后，在「北辰对账」或「按日对账」核对官网 Key 编号。检查快照的 `website_key_id` 及旧检查点的账号、`upstream_key_id`、修订时间和 `confirmed_through`。旧数据若在升级前已被覆盖或级联删除，需要取得原账单证据。
- 未关联流水有多个候选时，核对派发固定的官网 Key、型号、响应号和时间窗。缺少唯一证据的调用保持待核。

在独占的本机 PostgreSQL 17.12（本次为 `nebula_test_hjc1`）设置 `NEBULA_TEST_POSTGRES` 后运行以下回归。检查 0086 与 0091 迁移、旧 USD 诊断清除、两模型更正、换 Key、停止级联、唯一认领、新旧账目积分合计和坏行隔离。

```powershell
go test -p 1 ./internal/beichen ./internal/api/http ./internal/infrastructure/db -run 'Test(Reconciliation|UpstreamArchiveIsolatesMalformedRowsPostgres|UpstreamUsageWithoutSchoolCallsPostgres|ReceiptSweepPostgresG3|Beichen(BillingDiagnosticsPostgres|DiagnosticsHandler|ProviderDeletesRetainReconciliationEvidenceHTTPPostgres|ReconciliationEvidenceMigrationPostgres))' -count=1
```

前端在 `frontend` 运行 `npm test -- BeichenReconcile TeacherBeichenDialog`，核对 USD 原额、历史 Key 编号和禁用跨币种金额对比。

本次复核的固定断言：纯 CSV 为 3.5346 USD；再加入 0.25 北辰余额单位后，请求数 4、`mixed_units=true`、`actual_cost` 与 `actual_yuan` 均为 `null`，分项仍为 USD 3.5346 和 CNY 0.25。同一官网 Key 81/42 的 1 笔 0.75 在另一校内凭据刷新同日账后仍为 1 笔 0.75；同 Key 的两份相同手工导入也只保留 1 笔 0.90。含 1 条 `actual_cost="malformed"` 和 2 条合法流水的页面，合法行写入 2 条，坏行原因码为 `invalid_actual_cost`；再次刷新后坏行修复，3 条均入库且拒绝记录写入 `resolved_at`。

#### 区间对账的 Token、账日与逐笔覆盖

| 现象 | 本地排查 |
| --- | --- |
| 两侧 Token 或笔数不同 | 保存同一次 GET 的顶层与 `comparable_only`。先核对 `days_present/days_expected`、`covered_dates`、`eligible_dates` 和 `excluded_days`。再按各自的来源及 `requests`、`completeness` 查看有哪些证据入选。金额差额由 `money.margin_available` 单独说明。 |
| Token 显示为 0 或未知 | 同时查看该侧 `completeness`，确认是完整零、部分已知小计还是缺失占位。对照逐笔的可空分项。`tokens_missing` 已计入本地 `tokens`，`charged_tokens_missing_calls` 的单位为笔。 |
| 严格视图为空或列表没有待关联流水 | 查看 `eligible_dates` 与 `comparable_only`。归档列表的 `unmatched_total` 只反映指定口径的归档候选。官网快照的汇总证据与 `verified_matched_calls`、`verified_matched_complete_token_calls` 各有范围。 |
| 翻页失败 | 临时失败用原游标重试。若返回 400，使用「从第一页刷新」重新读取当前账日和口径的汇总与归档。 |

在独占的本机 PostgreSQL 测试库设置 `NEBULA_TEST_POSTGRES` 后运行以下命令。HTTP 测试走真实教师路由，使用合成归档、官网日快照和带两条派发尝试的本地调用，核对两种视图、来源、零与缺项、关联、只读事务、权限和失效游标。服务测试另验证两侧笔数不同的严格账日、跨北京时间零点、停用及换 Key、选源和原币金额，以及归档游标重试。

```powershell
go test -p 1 ./internal/beichen ./internal/api/http -run 'Test(Reconciliation|UpstreamArchiveIsolatesMalformedRowsPostgres|BeichenReconciliationReadContractHTTPPostgres|UsageReportHandlers)' -count=1 -v
```

在 `frontend` 运行 `npm test -- BeichenReconcile` 验证对账页面显示的两侧数字、金额空值、严格视图和归档分页。

#### 未关联流水与学校探活费用

| 现象 | 根因与排查 |
| --- | --- |
| 校内待结算为 0，北辰仍有流水待对账 | 前一数字按当前供应商的 `gateway_calls.beichen_state=pending_review` 读取，后一数字按所选账日的北辰归档读取。核对 `pending_settlement.pending_calls`、`awaiting_enrollment_calls` 和 `unmatched_total`。展开类别查看已有校内证据、冲突或仅有候选的行。 |
| 逐笔已有北辰实扣，差额仍待核 | 查看 `reason_codes` 和 `school_status`。已定位的校内调用可先核对实际学生扣分和封顶前基础积分。正式差额仍须具备核实的学生回执和两侧实扣。金额缺失、格式异常或单位不可用只影响该行。 |
| 学校探活未计入费用 | 核对该尝试是否使用已保存的北辰渠道 Key，以及派发时官网账号、Key、请求号、原型号和时间是否完整。查看未关联分类中的冲突、待匹配及疑似探活原因。历史尝试通常缺少逐笔凭证。后续归档抵达后由后台再核对。 |
| 自动收口状态暂不可读 | 查看 `pending_settlement.state`。返回 `unavailable` 时，先核对本地任务表与 `maintenance_state` 的查询是否可用，再刷新对账。原归档和两侧汇总仍可查看。 |
| 换绑账号后探活费用仍待归属 | 核对探活保存的原官网账号和 Key，以及旧学生回执响应号对应的归档账号。官网行号只在原账号内唯一；同渠道其他账号的同号回执不应挡住本次探活。若响应号本身相同，则作为真实冲突隔离。 |
| 逐笔诊断故障后差额全部待核 | 这是保守降级。核对日志和 `beichen_probe_receipt_candidates` 等只读依赖，恢复后刷新。降级页保留北辰实扣及已知校内账务，`matched=false` 且不生成正式差额。 |

**隔离验证。** 在独占的本机 PostgreSQL 测试库设置 `NEBULA_TEST_POSTGRES` 后执行下列定向用例。使用合成账单和模拟探活，验证五类计数、日期和类别筛选、跨北京时间零点的调用、原始封顶价格、真实零、坏金额隔离、状态读取降级、探活重复匹配与官网更正、学生账桶不受探活影响。

```powershell
go test ./internal/beichen ./internal/api/http -run 'Test(ArchivedEvidenceCategoriesAndAmountsPostgres|ArchivedReceiptAccountScopedConflictAndFallbackPostgres|ArchivedReceiptKeepsSameNumberOnAnotherChannelPostgres|ReceiptAccountAmbiguousStaysUnboundPostgres|ReceiptAccountBackfillRetriesOnNextScanPostgres|ReboundWebsiteAccountDoesNotBlockProbeExpensePostgres|SameAccountReceiptOccupiesProbeRowPostgres|SchoolProbeExpensesPostgres|ReceiptSweepPostgresG3|BeichenReconciliationReadContractHTTPPostgres)' -count=1 -v
```

在 `frontend` 运行 `npm run typecheck` 与 `npm test -- BeichenReconcile BeichenRecentReceipts`，核对类别筛选、已扣与待入账提示、学校探活费用、状态降级，以及金额与 Token、模型与渠道明细默认展开。近期逐笔对账和未关联流水保持收起。

跨日合成用例若在写入时间时返回 `42P08`，核对同一 SQL 参数在时间加法中的类型是否为 `timestamptz`，并检查参数编号是否与实参一致。运行 `go test ./internal/beichen -run '^TestArchivedEvidenceCategoriesAndAmountsPostgres$' -count=1 -v`，复验跨日匹配、分类合计及逐笔金额。

合成分支还逐笔核对降级页保留的已扣积分、基础积分、倍率和待入账状态；换绑新账号探活的 0.04 余额单位实扣；同账号不同响应号仍被旧回执占用的行不会进入探活费用。31 行用例先通过真实回执写入生成空账号，再由归档事务回填并验证探活费用为零。另一用例确认同号回执在 Gemini、当前归档在 G3 时保留校内 2 积分。双账号候选用例确认回执账号保持空、歧义标记可见且探活不登记；交错提交用例确认下一次探活扫描可幂等补齐账号。探活金额断言读取首次确认值与当前值，并分别把两列置空确认断言会失败。倍率字段保持原始字符串精度，并由 G3 档案回归核对 1.10。

**需线上数据验证。** 在授权的只读脱敏快照中，沿原账日口径核对存量未关联流水的实际类别分布、官网是否对各探测协议回传可关联响应号、Key 或账号切换记录，以及暂停开关和后台心跳。合成测试可证明处理规则，不能给出线上 1,534 笔的构成。

#### 回执补记

在隔离库设置 `NEBULA_TEST_POSTGRES` 后，运行以下定向回归。并发调价测试在发布事务暂停时登记派发，提交后才结算。档位与手动价用例校验派发报价、差额和重复回执。恢复用例核对三层月桶的整数进位与余数，以及导师轮次的结束时间。

```powershell
go test -p 1 -count=1 ./internal/usage ./internal/beichen ./internal/api/http -run 'TestBeichen(DispatchKeepsCommittedPrice|TieredReceiptSupplement|TrialMatchesDispatchQuote|ManualGapReceiptUsesDispatchFollowQuote)Postgres|TestRecoverExpired(RebuildsMissingBucket|FinishesUndispatchedTurn)Postgres|TestTeacherPricePublishFailureKeepsDispatchTimePricePostgres|TestComparisonTrialMatchesConditionalChargePostgres|TestStudentUsageEffectiveBalanceHTTPPostgres|TestTeacherStudentUsageUnattributedReceiptHTTPPostgres'
```

调价窗口内出现晚到调用按新价扣款时，核对 `gateway_calls.beichen_dispatch_quote` 保存的校内版本和倍率。原按发送时间回查的方式会读到随后提交的更新，派发登记现在直接保存当时可见的生效版本。缺桶重建后与明细有整数档差额时，对同账月的 `monthly_usage_cube` 求和 `charged_milli + charged_milli_remainder`，再与项目、成员、Key 月桶核对。未派发恢复后缺少轮次结束时间时，检查原 `turn_id`、`call_index` 及调用 `finalized_at`。

回执补记失败、封顶金额跳到上限或零额笔数不回落时，先在隔离库运行 `go test ./internal/usage -run 'TestBeichen(SchoolReceiptSupplement|ZeroChargeReceiptRecounts|ReceiptMissingRateNeverCaps|TieredReceiptSupplement|RecoverExpiredContinuesPastBadRow|LegacyDispatchReleasesReserve|MixedCacheWritePricing)Postgres|TestTerminalPendingGeminiReasoningPostgres' -count=1 -v`。这些用例按问题编号覆盖 1.10 缓存写补记、零额补记后的次数迁移、缺费率不按封顶扣款、纯档位回执、坏恢复行后续继续、普通线路失败释放北辰预留、Gemini 思考与工具计数，以及两种缓存时长的分档计价。

- 学校渠道 1.10 下补记回滚：旧代码把 `credits_booked` 写成 `actual_cost*100`，与 `base_credits*school_multiplier` 约束冲突。现在回执行先以未应用状态保存证据，入账后按调用实际学生扣分回写 `credits_booked`、基础积分、学校系数和封顶。
- 补记金额等于额度封顶：历史封顶调用的缓存写缺价使基础价为空，`LEAST(NULL,cap)` 会返回封顶。现在缺任一必需费率就不补记，保留原扣款与 `applied=false` 证据，绝不把封顶当差额。
- 零额调用补记后仍计入零额：补记只加积分未改 `charged_count/zero_cost_count`。现在首次扣款为 0 的调用在补记成功后移出零额统计。
- 纯档位回执金额或教师试算与账本不符时，先核对派发时的渠道倍率和学校系数。首扣与补记走同一条件报价器，基础积分乘渠道倍率一次，教师试算和实际扣分再乘学校系数。
- 手动价缺缓存费率时，按派发快照中的官网报价重算整笔。首扣走官网价后补记继续沿用官网价，补记依据记录于 `pricing_detail.receipt_quote_source`。
- Anthropic 同时上报 5 分钟与 1 小时正写入时被零元核销：现在两侧都有费率时分别计价，只有一侧费率时保留 `unknown_cache_ttl` 待核。
- 恢复队列停在一笔坏行：`RecoverExpired` 改为逐笔独立事务、逐行记录错误并继续后续记录，同时关闭遗留的 `connecting` 尝试；成功行照常入账。
- 普通线路失败却占北辰待核：混合候选中实际派发普通线路的调用现在释放北辰预留，不再写入 `pending_review/unconfirmed_dispatch`。
- 回执批处理首笔失败后整批等待：失败回执留在进程内重试队列，同批其他回执立即入账；重启后仍由完整分页巡检兜底。分页失败不会被记成读取失败，归档检查点增加 2 分钟失败退避，持续失败的渠道不再永久占用每轮开头。


### 学生月度用量与待核

在隔离的本机 PostgreSQL 设置 `NEBULA_TEST_POSTGRES` 后运行 `go test ./internal/usage -run 'TestStudentUsageContractPostgres|TestStudentCallReceipt|TestBeichenLedgerPostgres' -count=1 -v`。测试以真实查询和响应 JSON 验证跨项目和 Key 的精确求和、完整及部分 Token、缺失历史证据、停用 Key 的零额调用、待核补记与回执访问校验。

最近调用的边界、游标和失败金额可用 `go test ./internal/usage ./internal/api/http -run 'TestStudentRecent|TestStudentPersonalUsageResponsesAreNotStored|TestRequestContextReturnsOneQueryableRequestID' -count=1 -v` 验证；指定隔离库后，教师逐笔和同账期交叉核对用 `go test ./internal/usage -run 'TestTeacherStudentUsageCallsPostgres|TestTeacherStudentUsagePostgres' -count=1 -v`。前端运行 `npm test -- StudentUsage`：核对失败/待核的积分不是已消费、已知 Token 总量保留、今天/本月翻页跨北京时间边界仍命中首屏区间。

- Token 总量大于四项之和时，查看 `token_coverage.unclassified_tokens`。分项为 `null` 时，用同一账月的逐笔 `usage_state`、`usage_reason` 和原始协议计数核对。缓存命中率的实际样本数在 `cache_hit_coverage.sample_calls`。
- 待核与在途金额差异可用同一账月的 `pending_review_calls`、`pending_review_credits` 和 `in_flight_credits` 复核。账页间的已用和次数应比较同一账月的服务端汇总 `data.totals`、`data.models`，最近调用分页可用来查对应的逐笔状态。
- 两把 Key 都能受理请求、旧 `available` 却显示为零时，检查 `available_effective` 和 `project_member_available`。前者还受项目总余额限制，后者等于所属项目的个人余额。运行 `go test ./internal/api/http -run TestStudentUsageEffectiveBalanceHTTPPostgres -count=1 -v`，复现 Key 月桶为零、两把 Key 通过受理和项目总余额不足的场景。
- 在 `frontend` 执行 `npm test -- StudentUsage studentUsage.test.ts schoolBillingFlow`，核对项目和 Key 用量、精确小数余额、零额已结算次数、在途占用和待核笔数。发现跨 Key 数字混入时，核对同一项目下对应 Key 的 `models` 与 `available_effective`。

学生模型广场、申请密钥和个人用量以积分展示金额。单笔回执的金额区核对已扣积分、适用的待核预留和结算状态。申请列表和详情显示「已提交、导师审核、领取生效」三步。若学生页仍出现人民币换算或原始实扣，先核对页面是否仍在渲染旧文案或回执的 `actual_cost`，再用同一账月、同一笔请求核对扣分、预留和历史调用数。前端回归可用模拟响应执行 `npm run test -- StudentModels StudentKeys StudentUsage schoolBillingFlow`。

### 学生模型目录搜索

核对师生报价时，在本机隔离库运行 `go test -p 1 ./internal/catalog ./internal/api/http ./internal/dataplane -run '^TestBeichenStudent(Offer|Price)|^TestBeichenTeacherEnablesDiscoveredModelForStudent$' -count=1 -v`。从教师概览和学生列表、Key 或目录获取 `student_offers`，逐项对照协议、`route_ref`、`quote_version` 与档位。目录首次浏览和带查询的分页响应都验证同样报价。学生看不到教师的逐线路诊断字段。

型号从默认列表消失时，先切「暂不可使用」或打开「诊断信息 → 型号线路与报价诊断」。在教师 `student_offer_routes[]` 的同一条绑定核对 Key 覆盖、分组和修订、派发资格、探活时间及缺价原因。仅官网型号可在「官网目录与差异」核对。短时探活异常时确认是否有独立合格的备用 Key。运行 `go test ./internal/controlplane -run 'Test(ModelListingUsesPublishedKeyCoverageAndCurrentPrice|TeacherModelListHidesPendingAndUnroutedModelsPostgres)' -count=1 -v` 验证。切换备用线路时，用假的上游请求比对实际派发、`gateway_calls.beichen_dispatch_quote` 及账本实扣。倍率用于复核对应的费率换算，结算使用派发快照及实际用量。

#### 北辰目录和报价刷新失败

同一渠道的型号在一次扫描或采价失败后批量消失时，先在教师概览的 `datasets` 核对该 Key 的 `catalog` 和 `billing` 上次成功时间与错误，再在 `bound_routes[]` 或 `student_offer_routes[]` 核对 `catalog_grace`、`catalog_last_success_at` 和报价的 `valid_until`。只有目录扫描被判定为临时中断时才写入 `maintenance_state` 中的 `beichen_catalog_grace/<credential_id>`；401/403、`GROUP_NOT_ALLOWED`、停用、换 Key、换组不会开启宽限。报价没有宽限：计费刷新失败只标记待刷新，仍在 `expires_at` 内的普通价继续可用，过期后不得派发或结算。目录部分清单只为实际看到的型号刷新证据，其他型号仍按各自 `last_seen_at` 与 72 小时窗口判断；完整重扫确认缺席后立即退出当前覆盖。有普通档有效报价的探活宽限线路仍在师生可用清单，学生可以申请。教师展开线路诊断可查看 `probe_grace` 和具体阻断原因。

出现 401/403、`GROUP_NOT_ALLOWED` 或官网停用时，先恢复对应 Key 权限再重扫。换 Key、换组或倍率冲突时，核对新身份与新价并重新同步。目录宽限出现后，确认 `maintenance_state` 里的失败时间是临时错误；401/403 后即使后续部分扫描只看到其他型号，也不能恢复原型号。报价过期或刷新失败时，核对 `valid_until` 和 `datasets.billing.last_error`；计费 503 不应让仍在有效期内的报价提前失效，过期报价不得放行。网关报“线路或报价在派发前已变化”时，核对请求前后的 Key 修订、分组和报价版本，确认是否已自动切换备用线路。无价或报价不可结算时不得放行，应重新预览或恢复报价。完整手动价优先于用量推算价，只要四项费率完整即可派发。

将 `NEBULA_TEST_POSTGRES` 设为隔离的本机库，执行下列回归。用例核对目录 1、24、71 与 72 小时边界、401/403/`GROUP_NOT_ALLOWED`、部分扫描只恢复实际出现的型号，以及官网单独换组后旧组目录失效。报价用例核对计费 503 保留有效报价、手动价优先于推算价，以及报价在候选选出后到期时无派发和无待核账。网络用例在等待 TCP 连接时修改 Key 或报价，检查 HTTP/1.1、HTTP/2 的上游请求计数和账本，再检查 Realtime 报价到期后的音频帧是否被转发。上游采价和网关使用模拟响应。

```powershell
go test ./internal/api/http -run 'TestBeichenCatalogRefresh(Grace|PartialAndDefinitiveFailures)HTTPPostgres$' -count=1 -v
go test ./internal/beichen -run 'TestBeichenBillingGroupRefreshPostgres$' -count=1 -v
go test ./internal/dataplane -run 'TestBeichen(Gateway(HonorsStrictPriceExpiry|RejectsPreDispatchRouteChange|ReroutesAfterPreDispatchRouteChange|ConditionalQuoteExpiresBeforeDispatch|RechecksAfterConnectionWait|WebsiteGroupChangesCatalogGrace)|RealtimeBlocksStaleInput)Postgres$' -count=1 -v
```

直接提交模型申请返回 `409 MODEL_NOT_READY` 时，先根据 `error.details.reason_code` 核对线路或报价，再刷新模型广场。将 `NEBULA_TEST_POSTGRES` 指向 `127.0.0.1:55432` 上一次性的 `nebula_test` 库，运行 `go test ./internal/api/http -run '^TestStudentModelApplicationRequiresAvailableModelPostgres$' -count=1 -v`。用例先建立有效学生项目成员资格，再直接调用申请接口，依次验证缺价、仅官网目录、停用 Key、从未验证通过的 404 线路及合格备用 Key。拒绝时核对申请和提交审计行数，确认教师仍可查询未报价的扫描结果。

运行 `go test ./internal/api/http -run 'TestStudentCatalog(Batch|Bounds)HTTPPostgres' -count=1 -v`。测试记录 PostgreSQL 实际执行的 SQL，比较 1 个匹配和 23 个匹配的第二页，检查排序、候选总数、绑定优先级、协议和探活证据。搜索被拒绝时，检查 `q` 的 128 字符上限、`page` 的 1 至 10000 范围、`page_size` 的 1 至 50 范围及 URL 编码。

「已允许」项目对不上时，读取无搜索词的第一页 `directory.models[].allowed_projects` 和 `directory.unavailable_grants[]`，按项目 ID 核对授权，按组织 ID 到组织列表查显示名称。响应缺项目字段时先刷新并排查版本。项目候选不全时可在模型申请弹窗重读项目，核对 `can_apply`、`has_mentor` 与 `mentors[]`。白名单按本人 Key 的 `access_active` 和模型的 `addable` 核对。模型价读取出现单项错误时，可从后台日志按 `model_id` 核对隔离后的读失败，再重读默认列表确认其他型号仍可见。

默认行保留旧价但官网 Key 清单已确认停用或换组时，按报价的 `route_ref` 回到概览核对同一线路。`route_ref` 已不存在且概览已有 `student_offer_routes` 时，该报价按失效处理：有独立健康的备用报价就换用备用价，全部线路失效则退出「可使用」并说明原因。教师 `quote_provider_id` 同样按报价自身的 `route_ref` 定位绑定，不按协议或派发资格猜测；跨供应商备用线路成为唯一合格报价来源时，该字段必须指向备用供应商。报价线路查询失败或无法唯一匹配时返回 `quote_provider_id=unknown`，前端不得回退主 `provider_id`；该型号不参与按供应商恢复的降级列表，其他归属明确的型号继续显示。学生 `common_models[]`、`library_models[]` 和本人 Key 的 `models[]` 只返回服务端 `addable=true` 的型号，项目授权事实单独保留；供应商全停时仍有效的授权进入 `unavailable_grants[]` 并带 `allowed_projects[]`。设置隔离的本机 `NEBULA_TEST_POSTGRES` 后运行 `go test -p 1 ./internal/api/http -run 'Test(BeichenStudentOffersAcrossRoles|StudentCatalogBatchHTTP)Postgres$' -count=1 -v`，确认可用与暂不可用列表都带授权、停用全部 Key 后仍有授权条目，且 1 个匹配和 23 个匹配的分页都保持 10 条 SQL。前端运行 `npm test -- BeichenSchoolModels` 核对旧价撤销、备用价接管、未知报价供应商不回退主供应商和全部失效隐藏；运行 `go test ./internal/controlplane -run '^TestResolveQuoteProviderIDMarksReadFailureUnknown$' -count=1` 核对查询失败时返回 `unknown`。

前端运行 `npm test -- StudentModels StudentKeys BeichenSchoolModels schoolBillingFlow`，验证空或过期报价隐藏申请入口、服务端列表过滤、两端选择同一普通档、缓存读取零价和缺项、教师上游实际价与诊断入口，以及新版「暂不可使用」和档位入口。模型申请意见、白名单及单笔调用的 Token 详情默认折叠。使用长模型名、同名项目及空响应，在 375px 和桌面宽度通过键盘检查选项、审批状态、重试与手工连接。开启减少动态效果后检查弹窗四边仍在视口内。对照网络请求核实审核仅调用 `/review`，查看密钥才读取本人连接响应。用占位密钥确认地址中只有一个 `/v1`，密钥只通过请求头发送。

### 教师学生用量

配置隔离的本机 `NEBULA_TEST_POSTGRES` 后执行以下检查。

```powershell
go test ./internal/usage ./internal/controlplane ./internal/api/http -run 'Test(TeacherStudentUsage|StudentUsageContract)' -count=1 -v
go vet ./internal/usage ./internal/controlplane ./internal/api/http
cd frontend
npm test -- TeacherStudentUsage router
npm run typecheck
npm run build
```

教师逐笔记录使用 `go test ./internal/usage -run TestTeacherStudentUsageCallsPostgres -count=1 -v` 核对成功调用的 1.10 倍率、基础积分、北辰实扣、金额来源与 Token，以及失败调用没有已扣积分且 Token 总量仍可见。前端 `npm test -- TeacherStudentUsage` 检查按学生/Key/模型自动读取，查询超时后保留旧数据并标记陈旧；学生列表继续响应。

历史 Key 可见性使用 `go test ./internal/usage -run TestStudentUsageDoesNotBorrowQuotaBeforeMembershipOrKeyApprovalPostgres -count=1 -v` 核对：目标历史月之前未加入项目或未获批的 Key 不出现；该月已有真实账目的旧 Key 仍出现。另运行 `go test ./internal/api/http -run 'TestStudentUsage(ReadRoutesSetNoStoreBeforeAuthRejections|TeacherRoleRejectionIsPrivateNoStorePostgres)' -count=1 -v`，确认匿名 401 和教师角色 403 都带 `Cache-Control: private, no-store`。前端 `npm test -- TeacherStudentUsage` 还检查列表轮询失败保留旧结果、`role=alert` 陈旧提示与数据时间，以及项目合计、跨 Key 模型合计和在途积分。

PostgreSQL 样例覆盖两位同名学生、共享两个项目、每个项目多把历史 Key 和多模型，核对精确积分、调用和已知 Token 的逐层加总，以及停用或退出项目后的历史、零额、待核、账月边界、归档归属和分页排序。HTTP 测试验证教师鉴权、禁缓存、无效参数和明细为空的状态码。前端测试覆盖查询、翻页、下钻、空态、加载失败重试及切换条件后的过期明细。

- 金额看起来对不上时，使用相同的 `month`、`project_id` 对比学生行的 `credits` 和明细的 `totals.credits`，再核对项目及 Key 的 `used`。用量查询使用受理账月，调用发生时间可能跨自然月。已扣积分与 `pending_review_credits` 各有独立口径。
- 缺 Token 或最近时间但有已结算记录时，检查 `monthly_usage_cube` 是否仍有对应维度并查看明细 `token_coverage`。原始逐笔记录到期后，账本保留积分和次数。
- 切换项目后「未确认归属 / 校方使用」仍按整个学校账月汇总。两条流水共用响应编号时，先核对回执的流水行号。回执仅确认对应行。缺少回执时，核对整个派发时间窗口是否只有一条候选。`TestTeacherStudentUsageUnattributedReceiptHTTPPostgres` 覆盖同号不同流水、唯一候选和跨账月歧义。
- 列表翻页会复用最多 5 秒的报表快照。刚补记的金额可以在明细先显示，随后出现在重新读取的列表。列表读库超过 3 秒时返回 503。使用 `TestTeacherStudentUsageSnapshotHTTPPostgres`、`TestTeacherStudentUsageTimeoutHTTPPostgres` 和 `TestTeacherStudentUsageOverCacheLimitHTTPPostgres` 核对 10 万笔调用下冷热读库次数、到期刷新、超时恢复及超出缓存预算时的精确总数。

#### 10 万笔账月的查询计划

在本机 PostgreSQL 17.12 的隔离 schema 上，以同一份数据对比基线 `21673068` 与修复 SQL。样本含 12 个账月共 21 万次调用，目标账月 10 万次调用、1500 名学生及 49829 条上游归档。下表为 `EXPLAIN (ANALYZE, BUFFERS, TIMING OFF)` 三次的执行时间中位数，查询均使用实际参数的计划。

| 场景 | 主要计划节点或实际执行情况 | 中位数 |
| --- | --- | ---: |
| 基线首页 | `Parallel Seq Scan on gateway_calls`，物化 `CTE matches` 后统计和排序 | 277.370 ms |
| 基线越界页 | 同样并行扫描及物化，仍计算总人数 | 277.058 ms |
| 修复后未命中缓存 | 同样并行扫描，直接输出 1500 条学生汇总供缓存 | 281.614 ms |
| 修复后命中缓存的后续页及越界页 | 复用汇总和全校归档统计，执行 0 条报表 SQL | 无数据库报表计划 |
| 基线归档汇总 | 归档按时间筛选，以响应声明排除已归属数据 | 36.912 ms |
| 修复后归档汇总 | 按回执流水或唯一派发候选排除，计划额外含一次 `Hash Anti Join` | 44.583 ms |

首次加载仍需汇总该账月，性能收益来自省去后续页面的两条报表查询。执行 `go test ./internal/api/http -run TestTeacherStudentUsageSnapshotHTTPPostgres -count=1 -v` 可以用独立样本复核真实 HTTP 请求的冷热查询次数和耗时。

### 北辰网页报价持续为 0/4

先从已核实的学校 HTTPS 入口读 `/.well-known/nebula-release.txt`。学校若显示 0.15.0，采价任务还依赖预配的分组行。同步可以先写入 Key 账单倍率，随后因缺少分组而跳过官网价表。北辰的标准 Key 账单格式可以省略分组 ID，网页价表本身要求登录。价格成功数统计有效的报价快照，流水成功数取决于有效的上游 Key 绑定和已成功读取的流水分页。

有学校教师登录权限时，读取 `GET /api/v1/teacher/providers/{provider_id}/beichen`，核对 `datasets` 中 `catalog`、`billing`、`prices` 的时间和错误，以及 `website_sync` 的覆盖数。有校方授权的数据库维护者可用下列只读查询核对同一渠道的采价状态。结果只含分组、状态、时间和行数。

```sql
SELECT j.channel, a.group_id AS configured_group, a.upstream_key_id IS NOT NULL AS has_receipt_key,
       j.discovery_error, b.last_success AS multiplier_seen, d.last_success AS price_seen, d.last_error,
       snap.group_id AS quote_group, snap.effective_at AS quote_seen, snap.expires_at,
       snap.credential_revision = c.updated_at AS same_metadata_revision,
       (SELECT count(*) FROM beichen_price_versions v
        WHERE v.credential_id = c.id AND v.effective_at = snap.effective_at AND v.source = 'panel') AS flat_prices,
       cp.last_success AS receipt_seen
FROM beichen_provision_channels j
JOIN provider_credentials c ON c.id = j.credential_id
LEFT JOIN beichen_panel_access a ON a.credential_id = c.id
LEFT JOIN beichen_datasets b ON b.credential_id = c.id AND b.kind = 'billing'
LEFT JOIN beichen_datasets d ON d.credential_id = c.id AND d.kind = 'prices'
LEFT JOIN LATERAL (
  SELECT group_id, effective_at, expires_at, credential_revision FROM beichen_panel_snapshots
  WHERE credential_id = c.id ORDER BY effective_at DESC LIMIT 1
) snap ON true
LEFT JOIN beichen_usage_checkpoints cp ON cp.credential_id = c.id
  AND cp.revision = a.updated_at AND cp.upstream_key_id = a.upstream_key_id
WHERE c.status = 'active'
ORDER BY j.channel;
```

续期后重启仍提示网页登录失效时，核对学校后端是否挂载原来的私有卷，且服务能写入 `LAB_BEICHEN_SEAL_DIR`。续期状态文件需要由同一卷上的学校收件私钥解密。新交付的网页登录捕获使用独立的续期状态。

设置 `NEBULA_TEST_POSTGRES` 指向隔离的本机 PostgreSQL，再运行 `go test ./internal/beichen ./internal/dataplane -run 'TestSavedWebSessionSurvivesProcessRestart|TestScheduledWebsitePricesPostgres|TestPanelPostgresPriceLifecycle|TestReceiptSweepPostgresG3|TestBeichenTeacherEnablesDiscoveredModelForStudent' -count=1 -v`。覆盖真实进程重启、三轮四路采价、固定分组校验、新模型补价、已有快照升级、1.10 扣费和教师接口状态。所有上游请求使用模拟响应。
7. 预期的维护教师看不到工作区时，核对学校维护 HTTPS、登录账号的校内 UUID 和校方提供的固定应用地址。工作区配置无效时会记录简短的启动提示，学校网站继续提供服务。若能打开工作区但流水时间仍旧，需分别核验工作区登录状态和后台数据来源。运行 `go test ./internal/api/http -run 'TestSchoolWorkspace|TestBeichenOverviewPreventsSharedCaching'` 可检查教师隔离、空配置和缓存。

| 现象 | 常见根因 | 解决方案 | 排查建议 |
| --- | --- | --- | --- |
| 服务启动时报缺少环境变量 | 未加载 `.env`，或关键 secret 仍为空 | 按 `.env.example` 配置运行环境 | 先核对变量名，不要在日志/工单粘贴变量值 |
| `go` 命令不存在 | 新终端未加载用户 PATH，或 Go 未安装 | 重新打开终端，确认 Go bin 在 PATH | 运行 `go version`；本机约定安装在 `D:\dev\caches\go` |
| Ent 生成结果与 Schema 不一致 | 修改 Schema 后未运行生成器 | 运行 Ent generate 并提交生成代码 | 运行 `go generate ./internal/infrastructure/db/ent`，再检查 Git diff |
| 数据库提示 `type citext does not exist` | PostgreSQL 未启用 `citext` extension | 对正确数据库执行迁移命令 | 先确认 DSN，再运行 `go run ./cmd/migrate` |
| 数据库连接失败 | DSN、网络、账号、TLS 参数错误 | 修正 `DATABASE_URL` 或启动 PostgreSQL | 检查 5432 端口、数据库名和 `sslmode`；不要输出密码 |
| Redis 连接失败 | Redis 未启动、URL 错误或 ACL 不允许 | 启动 Redis或修正 `REDIS_URL` | 检查 6379 端口；确认 DB index 和 TLS scheme |
| 验证码一直收不到 | SMTP 配置错误、冷却中、垃圾邮件拦截 | 修正 SMTP，等待冷却后重发 | 用 request ID 查邮件发送错误；不要索取验证码 |
| 验证码提示无效或锁定 | code 过期、用途不一致、失败次数超过上限 | 重新发送对应用途验证码，等待锁定过期 | 核对 email 规范化结果、purpose、TTL 和 Redis key TTL |
| 注册提示邮箱已存在 | `users.email` 使用 citext 唯一，大小写视为相同 | 使用登录/重置密码，不要重复注册 | 用脱敏邮箱查询用户状态；检查是否 `disabled` |
| 登录一直 401 | 密码错误、账户禁用、JWT 配置变化 | 重置密码或由老师恢复账户；重新登录 | 不区分“邮箱不存在”和“密码错误”；检查服务端 request ID |
| 生产旧测试账号仍可登录或出现在候选中 | 新版本停止自动创建，但存量账号需要显式停用 | 先发布新版本，再按精确邮箱或 UUID 干跑并执行停用；具体见[安全收口旧测试账号](#安全收口旧测试账号) | 核对账号、档案和停用审计均已更新；不要按姓名批量停用 |
| Refresh 突然全部失效 | token 被轮换后重用，session family 被撤销 | 清除 Cookie 后重新登录 | 检查是否多标签页并发 refresh；确认 Redis 未被清空 |
| 浏览器没有 refresh Cookie | 非 HTTPS 环境却设置 Secure，或跨站 Cookie 被阻止 | 本地环境关闭 Secure；生产使用 HTTPS 同源 | 检查 Set-Cookie、SameSite、Path 和浏览器存储策略 |
| SSE 连接 401 | 浏览器 EventSource 无法附加 Authorization Header | 使用 fetch streaming 并携带 Bearer token | 检查请求 Header；禁止把 token 放在 URL |
| SSE 已连接但状态不更新 | Redis stream 不可用、事件过期或客户端只监听未刷新 REST | 恢复 Redis并重新拉取权威 REST 状态 | 查看 heartbeat、Last-Event-ID 和用户 stream；事件不是权威数据 |
| 学生提交 Key 或模型申请返回 `409 PROJECT_HAS_NO_MENTOR` | 项目没有非申请人的有效导师，服务端已写提交拦截审计 | 由教师为项目指派有效导师后重试；已有待审单可先改派 | 查看项目 `can_apply`、`mentors[]` 和 `project_access_audits` 的 `submission_blocked` |
| 申请提示 Key 名称冲突 | 同一学生已有同名进行中/生效 Key，citext 不区分大小写 | 更换名称，或等待原申请进入 rejected/revoked | 查询自己的 Key 列表，核对状态和大小写 |
| 批准或直接授予模型返回 `MODEL_NOT_READY` | 校内模型暂停发布、已停用或正倍率缺失 | 由教师恢复模型发布后重试 | 通过错误中的模型 ID 检查模型状态和倍率 |
| 首次保存模型默认倍率返回 `multiplier change reason is required` | 后端把 NULL -> 默认倍率误判为倍率变更 | 首次设置倍率不要求原因；只有已有倍率改为不同值时填写变更原因 | 用默认基础配置直接保存，应返回 200 并进入 Binding 节点 |
| 老师新增模型搜不到 Matrix 候选 | `model-catalog` 未启动、`MATRIX_APIKEY` 缺失或最近同步失败 | 检查生产 worker 状态和日志；失败保留上次快照，不清表、不把目录暴露给学生 | `docker compose -p nebula-api -f compose.production.yaml ps model-catalog`；日志不得包含 API Key |
| 一键配置拒绝测试地址 | 手写 Base URL 解析到 localhost、私网、链路本地或云元数据地址 | 使用公网 HTTP/HTTPS 上游，或先注册经审核的供应商 | 不得关闭连接阶段 DNS/IP 校验或允许重定向绕过 |
| 一键配置弹窗出现在右下角、测试后仍显示大段响应 | 子表单使用页面内 fixed panel，且把 Probe 原始响应保存为渲染状态 | 一键配置和首次询问统一使用 Portal Dialog；后端只返回标准化配置与状态摘要，成功后关闭弹窗并写回第二步 | `cd frontend; npm run test -- src/views/teacher/TeacherModels.test.ts`；页面同时打开主向导和子弹窗时，两者都应在视口中央 |
| 一键配置未带出简介、标签、能力或容量始终是默认值 | Probe 未请求供应商模型目录、未精确匹配上游模型 ID，或只解析结构化容量字段 | Probe 固定先请求 `/v1/models`，将真实 description 写入表单，并统一执行 tags/model type/endpoint types/description 映射与 description 正则、模型族、全局默认容量规则 | `go test ./internal/catalog ./internal/controlplane`；不要记录目录原始响应或供应商 Key |
| Binding 加号打开的表单仍出现在右下角 | Binding 仍使用旧 `.inline-editor` 页面面板，没有进入 Dialog Portal | 新增和编辑 Binding 统一使用 `AppDialog`，删除旧 inline editor 样式 | `cd frontend; npm run test -- src/views/teacher/TeacherModels.test.ts`；打开 Binding 后应存在主向导和居中的 Binding Dialog |
| 学生 `0x` 模型显示 0 次而老师有记录 | 学生查询遗漏 `zero_cost_count` | 学生调用数使用 `charged_count + zero_cost_count`，0 credits 行仍返回 | `go test ./internal/usage`；对照学生个人用量与老师/导师免费模型汇总 |
| 学生模型申请弹窗关闭后焦点丢失 | 外部按钮打开弹窗，关闭时没有指定返回位置 | 恢复到打开弹窗的按钮，按钮已移除时返回所在区域标题 | 用键盘打开申请、审核或连接弹窗，按 Escape 后检查焦点和弹窗状态 |
| 导师看不到待审 Key | 导师不是目标项目的有效成员、本人是申请人、申请已由导师改派或已经处理 | 由导师确认项目指派或改派，再刷新待办 | 查 `active_project_mentors`、`review_mentor_id` 和 Key 当前状态 |
| 导师重复审批得到 409 | 条件更新阻止并发重复状态迁移 | 刷新详情，不要重复提交 | 检查审计时间线和当前状态，不要直接改数据库 |
| 导师审批返回 `503 DEPENDENCY_UNAVAILABLE` | 项目、账月、成员或审计事务失败 | 检查 `request_id` 对应错误以及 `0093` 是否已迁移 | 在隔离库运行 `TestStudentKeyApplicationWithoutModelsPostgres` |
| 提交申请返回 `409 PROJECT_HAS_NO_MENTOR` | 模型项目缺少可审核的导师，或 Key 入项缺少独立导师 | 由导师核对项目组织和导师指派，再重新提交 | 读取对应用途的学生项目 `can_apply` 及项目 `access-audits` |
| 学生模型写入口返回 `410 STUDENT_MODEL_WRITE_RETIRED` | 客户端仍发送旧 Key 模型写入请求 | 通过独立模型申请由项目导师审核 | 验证项目授权及额度前后相同 |
| 导师驳回申请返回原因缺失 | 驳回请求没有填写非空审核意见；通过请求的审核意见可以省略 | 在驳回弹窗填写具体原因；通过时可以留空意见 | 期望错误码为 `REJECTION_REASON_REQUIRED`；通过请求空 body 应返回 `204` |
| 导师审批导师项目申请提示导师关系异常 | 审批时发现导师未加入项目所属组织，或导师已经是项目成员；空 body 则可能是请求体解析错误 | `MENTOR_NOT_IN_ORGANIZATION`：在“组织管理”重新分配导师；`MENTOR_ALREADY_PROJECT_MEMBER`：无需重复审批并刷新列表 | 查看响应 `error.code`；核对 `organization_members`、`project_members` 和申请状态 |
| 导师待办列表没有 ACTIVE Key | 导师待办列表只列待审 Key，已生效 Key 的日常管理仍由项目导师负责 | 由负责导师查看、停用或恢复 Key | 导师仍可按 Key ID 读取审核详情、模型申请和项目审计 |
| 批准申请后学生成员关系缺失 | 审批事务回滚或数据库约束失败 | 核对请求结果和事务错误，修复后重新批准 | 同时检查 Key、组织成员、项目成员和审计记录 |
| 领取接口没有再次返回完整 Key | 领取是一次性状态迁移，连接详情有独立的本人权限校验 | 在本人 Key 详情打开「查看密钥」，或按页面提示确认重置 | 核对 `claimed_at`、prefix 及连接权限。排查记录只使用 prefix |
| 领取时报 `KEY_ALREADY_CLAIMED` | Key 已是 ACTIVE 或并发请求已有一个成功 | 刷新列表后打开本人「查看密钥」 | 核对 `claimed_at`、prefix 和当前项目资格 |
| 网关返回 invalid API key | Key 不存在、HMAC pepper 变化、状态非 ACTIVE | 使用正确 Key；恢复原 pepper 或重新申请 | 只记录 prefix；检查部署间 `API_KEY_HASH_PEPPER` 是否一致 |
| 网关返回 `model_not_allowed` | 学生项目缺少当前有效授权，或授权在选路后变动 | 使用 `GET /v1/models` 核对当前 Key 的模型 | 核对 `active_student_project_model_grants` 与项目、账号和成员资格 |
| 北辰返回 429 `unresolved_exposure_limit` | 同一学生待核预留加本笔默认预留达到上限 | 核对跨项目和 Key 的待核金额 | 按学生 ID 执行 `SELECT count(*), coalesce(sum(unresolved_credit_milli),0) FROM gateway_calls WHERE user_id=$1 AND beichen_state='pending_review'`；同一学生非北辰路由仍可受理 |
| 网关返回 429 `student_concurrency_exceeded` | 同一学生派发中的调用已达上限，所有 Key 和项目共用名额 | 等已有调用结束后重试；直接运行或本地 Compose 可设置 `NEBULA_STUDENT_CONCURRENCY_LIMIT` 覆盖默认 5，生产 Compose 显式指定 5 | 设置本机测试库 `NEBULA_TEST_POSTGRES`，运行 `go test -p 1 ./internal/usage ./internal/dataplane -run 'TestGatewayQuotaPostgres\|TestStudentConcurrencyHTTPPostgres' -count=5`，核对第六笔被拒且未计费 |
| 回退后返回 429 `pending_review_limit` | `NEBULA_UNRESOLVED_EXPOSURE=0`，待核笔数达到旧上限 | 核对待核行数，默认上限为 20 | 只想关闭推荐分项扣款时，保留额度开关默认值，设置 `NEBULA_PENDING_AUTO_SETTLE=0` |
| 北辰响应成功但缓存明细缺失，仍显示待核 | 区间过宽、上界未知、定价超过上界容差，或未获得可信终态用量 | 用调用 ID 查询 `beichen_review_reason`、`unresolved_credit_milli`、`pricing_detail`，核对派发时费率及终态用量 | 设置本机测试库 `NEBULA_TEST_POSTGRES`，运行 `go test -p 1 ./internal/dataplane -run 'TestBeichenPending\|TestBeichenGemini' -count=1 -v` |
| 网关返回 model unavailable | 模型、binding 或 provider 被停用 | 老师启用完整路由链或添加 binding | 按 model -> binding -> provider 顺序排查状态和 priority |
| 上游 429/5xx 后没有切换 | 没有下一个 ACTIVE binding，或流已经开始写出 | 添加低优先级候选；流开始后只能返回当前错误 | 查看候选排序、adapter、priority 和首字节是否已发送 |
| multipart 请求失败 | Content-Type boundary 丢失、文件过大或客户端重复读取 body | 保留原始 Content-Type，调整允许大小 | 检查请求大小和 boundary；不要把文件内容写入日志 |
| Anthropic Messages 返回鉴权错误 | 缺少 `x-api-key` 或 `anthropic-version` | 使用协议原生 Header | 确认网关覆盖上游 key，不透传客户端 key |
| 网关返回 `model_not_allowed`，但模型已在 Key 白名单 | 模型没有与当前入口协议匹配的 ACTIVE adapter Binding | 按入口创建 Responses、Embeddings、Images、Audio、Videos、Realtime、Moderations、Rerank 等独立 Binding | 不要用 `openai_compatible` 代替其他协议；检查 Binding、provider 和 model 状态 |
| Gemini `v1beta` 返回 400/401 | 使用了禁止的 `?key=`、缺少 `x-goog-api-key`/Bearer，或没有 `google_gemini_v1beta` Binding | 使用 Header 携带 Nebula Key，并为模型创建 Gemini Binding | 核对路径 `/v1beta/models/{public_model}:operation`、adapter 和供应商 Base URL；不要记录 key |
| Gemini batch embeddings 上游提示 model 不匹配 | Binding 上游模型名错误，或批量请求内的 model 不是合法 Gemini embedding 模型 | 修正 Binding 的上游模型名 | 网关会统一改写路径和 `requests[*].model`；检查上游返回但不要输出供应商凭据 |
| Realtime WebSocket 连接失败 | token 放在 query、模型不允许、subprotocol 不匹配 | 使用 Authorization 或约定 subprotocol | 检查 Upgrade 响应、模型 query 和白名单；禁止记录 token |
| Codex CLI 普通请求可用但 compact 或 WebSocket 失败 | 缺少 `/v1/responses/compact`、Responses WebSocket Upgrade 未转发、`OpenAI-Beta` 被删除，或 compact output 被代理裁剪 | 使用 `openai_responses` Binding，确认 HTTP 与 WS 都指向支持 Responses 的上游 | compact 必须保留完整 output/`encrypted_content`；检查 `prompt_cache_key`、`previous_response_id` 与 Upgrade Header，不要打印加密内容 |
| Realtime WebSocket 生成失败 | 连接未使用 `/v1/realtime` WebSocket、模型不在 Key 白名单或额度耗尽 | 使用 WebSocket 并在连接 query 指定允许模型；额度耗尽时等待下月或使用 0 倍率模型 | 检查协议 error event 与 request ID；不再提供 WebRTC client secret/calls 路由 |
| Video 创建或 remix 成功但新 ID 查询、下载或再次 remix 404 | Redis 资源路由过期、响应用了 `task_id` 以外的非标准 ID 字段，或原 Binding/provider 已停用 | 在 TTL 内使用响应中的标准 `id` 或 `task_id`，恢复对应 Binding/provider；必要时重新创建 | 检查 `gateway:resource-route:v2:{key_id}:video:{id}`；确认请求使用创建该资源的同一把 Key，不要把 video ID 当模型重新路由 |
| Backend 启动时报 `GATEWAY_RESOURCE_ROUTE_TTL_HOURS` 配置错误 | Doppler 仍只保存旧视频任务 TTL 字段或值不是正整数小时 | 在 `nebula-api` 对应 config 中写入 `GATEWAY_RESOURCE_ROUTE_TTL_HOURS=24` 并删除旧字段 | 使用按名配置读取确认新字段存在；不要输出整份 secret 配置 |
| `/v1/files`、`/v1/uploads` 或 `/v1/batches` 返回 404 | 这些是有状态资源 API，当前按模型 Binding 的首期网关未实现 | 不要映射到任意默认模型；如需该能力先设计资源归属、权限和生命周期契约 | NewAPI 参考实现同样把多项 Files 路由标为未实现；透明代理无法解决后续 resource ID 应回到哪个上游的问题 |
| 供应商凭据配置后仍不可用 | 加密主密钥不一致或密文损坏 | 恢复原主密钥，无法恢复时重新录入凭据 | 不输出密文/明文；检查 AEAD 解密错误和 key 长度 |
| 修改常用模型后学生页面不刷新 | 全局 SSE 事件丢失或客户端未重新请求模型广场 | 收到事件后重新 GET 模型广场 | 检查 global stream revision；不要把 SSE payload 当完整数据 |
| API 返回 404 但资源存在 | 为防越权，资源不可见与不存在统一返回 404 | 使用正确角色和资源范围 | 检查 JWT user ID、角色、组织/项目成员关系 |
| API 返回未知字段错误 | 控制面拒绝未声明 JSON 字段 | 按 API 文档删除错误字段 | 核对字段拼写和 DTO 版本，不要关闭严格解码 |
| Doppler 启动提示 config 不存在 | config 名拼写错误或当前账号无权限 | 使用真实配置 `nebula-api/dev_personal` 并重新登录 | 运行 `doppler configs --project nebula-api`；只共享 config 名，不粘贴变量值 |
| Doppler 启动提示 placeholder values | `dev_personal` 中仍保存 `.env.example` 占位符或必填值为空 | 在 Doppler 中替换提示的变量；不要写入仓库或聊天 | 只核对变量名与占位状态，不输出真实值；修复后重新运行启动脚本 |
| Doppler 启动提示密钥长度/格式不合格 | JWT/HMAC pepper 少于 32 UTF-8 bytes，或供应商主密钥不是恰好 32 bytes 的 Base64 | 重新生成满足契约的随机值并保存到 Doppler | 只输出长度/格式布尔结果，不输出密钥；三个 JWT/HMAC 值均至少 32 bytes，供应商 key 解码后必须恰好 32 bytes |
| Compose 提示必须通过脚本运行 | 未设置 `NEBULA_VERSION` 或未完成 DSN 安全改写 | 使用 `.\scripts\compose.ps1 ...` 作为唯一入口 | 检查根目录 `VERSION` 是否为 `X.X.X`，不要手工复制 secret 到 shell |
| 启动脚本拒绝 DATABASE_URL | Doppler DSN 指向外部 host、缺少账号密码或数据库名 | 将 `dev_personal` 配置为本地 loopback DSN，或明确确认后调整本地配置 | 只检查 host 类别和字段是否存在，不输出完整 DSN |
| `postgres` 一直 unhealthy | 命名卷中的初始化账号与当前 Doppler DSN 不一致、卷损坏，或旧宿主机 libseccomp 将 PostgreSQL 新 syscall 错误返回为 `EPERM` | 恢复创建该卷时的 Doppler 数据库配置；生产必须保留版本化 ENOSYS seccomp profile；需要清空卷时先获得明确授权 | 查看 postgres 日志；若出现 `pwritev2`/`Operation not permitted`，运行隔离的 `pg_test_fsync` 验证 profile，禁止使用 `seccomp=unconfined` |
| `redis` 一直 unhealthy | Redis 启动失败、AOF 损坏或 Docker 磁盘异常 | 根据 Redis 日志修复；不要擅自删除数据卷 | `.\scripts\compose.ps1 logs --tail 100 redis` 和 `docker system df` |
| `migrate` exited (1) | PostgreSQL 未就绪、凭据不匹配、`citext`/Ent schema 创建失败 | 修正本地 DSN或数据库权限后重建一次性 service | `.\scripts\compose.ps1 logs --tail 100 migrate`；确认目标是 Docker 本地卷 |
| `backend` 不启动 | migrate 未成功、Redis 不健康或 Doppler 必填配置错误 | 先恢复依赖，再重新 `up -d` backend | 按 postgres -> redis -> migrate -> backend 顺序查看 `ps` 和日志 |
| `maintenance` 一直处于 `health: starting` 或 unhealthy | 分钟恢复或小时维护未在本进程启动后成功、最近有错误，或两项心跳超过各自时限 | 分别修复分钟与小时任务；容器健康同时核对两项状态 | 检查 `maintenance_state` 的两行 `last_success_at`、`last_error`，再运行 `go test ./internal/usage -run 'TestMaintenance' -count=1 -v` |
| 本机没有创建测试账号，日志出现 ignored 警告 | 只设置了 `APP_ENV=local/test` 或测试槽位，没有显式开关；生产也会忽略 | 隔离本机把 `ALLOW_TEST_ACCOUNT_BOOTSTRAP` 设为 `1` 并通过本地 Compose 启动；生产保持关闭 | 运行 `go test ./internal/config ./scripts -run 'Test(LoadGatesBootstrapTestAccounts|TestAccountsOnlyLoadExplicitLocalOptIn)'`；不要从生产数据库复制账号 |
| `/health/live` 成功但 `/health/ready` 503 | PostgreSQL、Redis、数据库迁移校验或停机流程未达到就绪条件 | 核对故障依赖与迁移记录 | 根据 `checks` 或后台停机日志定位 |
| 公网 API 返回 Cloudflare `530`，Tunnel 控制台显示 `Active replicas: 0 / Down`，浏览器同时报告 CORS 缺少 `Access-Control-Allow-Origin` | backend 正常但 cloudflared 到 Cloudflare edge 的长连接不可达；CORS 报错只是 530 页面没有业务 CORS Header 的二次表现 | 恢复服务器到 Cloudflare edge 的直连网络；发布同时验证 readiness、发布标识和不带 Key 的 `/v1/models` 标准 401 | 检查 cloudflared 日志和两个公网响应；不得把 `Registered tunnel connection` 或健康页 200 单独当成业务可用 |
| 8080 端口被占用 | 本机其他程序已监听 `127.0.0.1:8080` | 停止冲突程序；端口契约变更需同步 Compose 和文档 | `Get-NetTCPConnection -LocalPort 8080 -State Listen` |
| 修改代码后仍运行旧行为 | 未重建镜像或 `VERSION`/image tag 与预期不一致 | 执行 `.\scripts\compose.ps1 up -d --build`，发布时按 SemVer 更新 `VERSION` | `.\scripts\compose.ps1 images` 与 `docker image inspect nebula-api-backend:<version>` |
| 2C2G 服务器部署时 CPU、内存或磁盘 I/O 突增 | 冷构建或依赖变动导致缓存失效，转储核验也需要磁盘 I/O | BuildKit 复用稳定命名的缓存，并通过 `COMPOSE_PARALLEL_LIMIT=1` 控制并行度 | 用 `go test ./scripts` 检查缓存约定，用 `docker stats --no-stream` 和 `iostat -xz 1 3` 观察 |
| 后续发布仍反复下载全部 Go module 或全量编译 | Docker builder 首次运行、BuildKit 未启用、Go 版本/`go.mod`/`go.sum` 变化，或 builder cache 被人工清理 | 保持 `DOCKER_BUILDKIT=1` 和 Dockerfile 中的 `nebula-go-mod`/`nebula-go-build` cache mount；允许首次冷构建完成，后续构建自动复用 | 使用 `docker system df -v` 只读检查 Build Cache；不得在部署脚本中自动执行 `docker builder prune`，磁盘确有压力时必须先确认清理范围并获得授权 |
| main push 后没有部署 | workflow 未进入 `production` environment，或 GitHub 缺少 `DOPPLER_TOKEN` | 检查 Actions 运行记录和 environment secret；不要把 token 改写到 workflow | `gh run list --workflow deploy.yml` 和 `gh secret list --env production`，只核对名称 |
| 部署在读取 Doppler 配置时超时 | GitHub Runner 或云服务器到 Doppler API 的网络波动；旧的 CLI 完整配置下载特别容易受 dynamic secrets 影响 | 两端均使用 `curl` 的按名 REST 查询并对同一请求最多重试五次；生产服务器必须能直连 Doppler HTTPS API | 查看 `Sync source and deploy` 日志并在服务器执行不输出 secret 的 Doppler API 连通性检查；不要将生产配置复制到 GitHub secret |
| 部署在 SSH 校验阶段失败 | Doppler 主机信息已更新但 `DEPLOY_SSH_KNOWN_HOSTS` 仍是旧主机公钥，或密码认证被禁用 | 在可信通道核对新服务器公钥并同时更新五个 `DEPLOY_SSH_*` 变量 | 不得关闭 `StrictHostKeyChecking`；不要在日志打印密码或完整 Doppler 配置 |
| 远端镜像未更新 | 源码同步失败、服务器本地构建失败、磁盘不足或 Docker 服务异常 | 修正 SSH/Docker/构建网络问题后重新 push 新 commit | 检查 workflow 的 `Sync source and deploy` 日志、`docker image inspect nebula-api-backend:<version>`、`df -h /opt` 和 `docker system df`；不得删除无关项目镜像或卷 |
| migrate 成功但应用健康检查超时 | backend 配置错误、依赖未健康、端口冲突或 frontend 未启动 | 按 postgres -> redis -> migrate -> backend -> frontend 顺序定位 | `cd /opt/nebula-api && docker compose -p nebula-api ps`；日志中不得输出 DSN 或 secret |
| 云服务器 8080/8081 从公网不可达 | Compose 按安全契约只绑定 loopback | 使用 SSH tunnel；配置域名、TLS 和反向代理应作为独立部署变更 | 服务器执行 `ss -lntp '( sport = :8080 or sport = :8081 )'`，应只看到 `127.0.0.1` |
| DataGrip 无法连接生产 PostgreSQL | PostgreSQL 未加入专用 `management` 网络导致 Docker 未创建 loopback 端口转发，或 SSH tunnel 配置错误 | 保持 PostgreSQL 同时加入 `data` 和仅该服务使用的 `management` 网络，映射服务器本机 `127.0.0.1:15432`，并在 DataGrip 启用 SSH tunnel；不要连接公网 5432 | 服务器执行 `ss -lntp '( sport = :15432 )'`，应看到 `127.0.0.1:15432`；DataGrip General 使用 `127.0.0.1:15432`，SSH 使用服务器 22 端口 |
| 前端打开后白屏 | 前端生产构建失败、静态资源未进入镜像或路由脚本异常 | 先完成 typecheck/build，再重建 frontend 镜像 | `cd frontend; npm run typecheck; npm run build`，浏览器查看 Console 与 Network，不粘贴 token |
| 页面或表格请求期间没有加载反馈，或骨架跑到页面右上角 | 页面绕过官方 API client、局部初次加载状态被提前标记为完成，或把骨架误放入全局网络层 | 所有控制面请求使用类型化 API client；全局层只允许顶部进度条，页面/表格骨架必须由对应内容区域的 `LoadingRegion` 承载；不要用空列表冒充加载完成 | 浏览器 Network 节流后依次访问所有侧栏页面，确认骨架位于对应列表/表单容器；运行 `cd frontend; npm run test -- src/components/NetworkLoadingLayer.test.ts src/components/LoadingRegion.test.ts src/composables/useLoadState.test.ts` |
| 请求完成后加载动画一直不消失 | 请求计数没有在异常路径 `finally` 中递减，或页面启动了未结束的普通 HTTP 请求 | 保证成功、失败和 `401` 重试都成对维护计数；持续连接必须使用独立 SSE/WebSocket 通道，不能计入普通请求 | 检查 Network 中未结束请求及 `networkActivity` 调用链；运行 API client 回归测试，不通过吞错或强制归零掩盖问题 |
| 快速重复点击造成多次提交 | 写操作没有局部 pending key，按钮只依赖全局提示但仍可点击 | 使用 `LoadingButton` 和 keyed pending action，在 promise 完成前禁用同一操作 | Network 中同一资源操作只能有一个在途请求；运行 `cd frontend; npm run test -- src/composables/usePendingActions.test.ts` |
| 导师从“审核密钥”点击“项目管理”后整个工作台变空 | 导师与老师的项目页面使用了相同 Vue Router `name`，后注册路由移除了先注册的 `/mentor/projects` 记录 | 所有工作区路由使用全局唯一技术名称，中文标题通过 `meta.title` 展示；禁止复用展示文案作为路由名 | 运行 `cd frontend; npm run test -- src/router/index.test.ts`，并在浏览器确认 `/mentor/projects` 的 `route.matched` 非空且项目接口已发出 |
| 老师模型管理的新增模型弹窗中 checkbox 与文字错位或纵向间距异常 | 全局普通输入框样式覆盖了 checkbox 的宽度、显示方式和上边距 | 使用模型表单专用 checkbox 选项布局，并重新部署前端 | 打开老师 `模型管理 -> 新增模型`，确认输入/输出模态及“全局常用模型”的 checkbox 与文字同一行、间距一致 |
| 老师配置 Binding 后模型卡片仍显示“待配置”且同时显示“路由就绪”小泡泡 | 卡片直接渲染数据库 `status`，又重复渲染派生的 `route_ready`；`pending_configuration + route_ready=true` 的展示语义没有统一 | 卡片将该组合展示为“已就绪”，移除“路由就绪/未就绪”小泡泡；数据库状态仍由模型启用/停用契约控制 | 配置 ACTIVE Binding 和 ACTIVE provider 后刷新老师模型列表，确认卡片只有“已就绪”状态徽标；运行 `cd frontend; npm run test -- src/utils/models.test.ts` |
| 直接打开或刷新 `/login`、`/teacher/...` 返回 Vercel `404: NOT_FOUND` | Vercel 未读取 `frontend/vercel.json`，通常是 Root Directory 不是 `frontend` 或新配置尚未部署 | 将 Vercel Root Directory 设置为 `frontend` 并重新部署当前版本 | 直接请求 `/login` 和 `/teacher/key-reviews`，确认 HTTP 200 且响应为 `index.html`；不要改用 hash 路由或增加后端旧路由 |
| 页面刷新后回到登录页 | refresh Cookie 不存在、Path/Secure/SameSite 不匹配，或 Redis session 已失效 | 修正 Cookie 与同源部署配置后重新登录 | 检查 `/api/v1/auth/refresh` 状态和 Set-Cookie 属性；前端不会从 JS 读取 refresh token |
| 登录后刷新页面被重定向到登录页，且 refresh Cookie 原本有效 | 路由守卫与 `App.vue` 同时调用 bootstrap，单次轮换 refresh token 被并发使用，后端将第二次请求识别为重用并撤销 session family | 由 auth store 提供 single-flight bootstrap，并让路由守卫复用同一个 Promise；不要在多个启动入口重复调用 refresh | 运行 `cd frontend; npm run test -- src/store/auth.test.ts`，浏览器 Network 中刷新页面应只有一个 `/api/v1/auth/refresh` 请求 |
| 多个请求同时 401 导致反复刷新 | API client 未共享 refresh 请求，或 refresh token 被并发轮换重用 | 使用前端内置 single-flight client，禁止页面直接调用 fetch | Network 中应只有一个并发 refresh；若 session family 被撤销则重新登录 |
| 前端提示接口 404 | 未通过 Vite/Nginx 代理访问、路径写成旧路由或 backend 未启动 | 使用相对 `/api/v1` 路径并恢复 backend | 检查浏览器请求 URL、`frontend/nginx.conf` 和 Compose 网络，不增加旧路由别名 |
| 注册成功收到验证码但提交返回 `VALIDATION_ERROR` 且提示未知字段 | 注册页面把 `role`、密码确认字段等 UI 状态一并发送；后端注册 DTO 只接受 `name`、`email`、`password`、`verification_code` 并严格拒绝未知 JSON 字段 | API client 现在显式构造四个允许字段；更新前端构建后重新注册 | 浏览器 Network 查看请求 JSON 的字段名，不要提交 `role`、`confirm` 或其他表单状态；错误提示会指出具体字段 |
| 前端错误提示出现 `body: 包含不支持字段` 或英文原始错误 | 客户端直接展示 Gin/JSON 解析器原文，未按错误码和字段原因翻译 | 使用统一 API error 文案映射；校验错误显示具体字段和可执行处理方式 | 检查响应 `error.code`、`error.details` 和 `request_id`；不要把完整请求头或 token 粘贴到工单 |
| 前端 SSE 无状态更新 | 使用 EventSource 无法带 Bearer，或 fetch stream 中断 | 使用内置 fetch streaming，重连后重新拉取列表 | 检查 `/api/v1/events` Authorization 与响应 Content-Type；不要把 token 放 query |
| 领取弹窗关闭后找不到完整 Key | 关闭时清除页面持有的明文 | 由本人主动打开「查看密钥」。历史 Key 无可读凭据时，按页面提示确认重置 | 核对本人连接详情的 `connection.can_view_key` 和 `connection.can_regenerate`，审核接口只用于读取状态 |
| 8081 端口被占用 | 本机其他进程占用前端入口 | 停止冲突进程或按正式变更流程修改端口和文档 | `Get-NetTCPConnection -LocalPort 8081 -State Listen` |
| DeepSeek harness 已完成回答，调用审查仍是 `upstream_failed` 且没有 token | 客户端携带 `gzip`/`br` 时，`deepseek-flash` 的 SSE 会混入二进制；网关原样转发该压缩头，流里没有可解析的 `data:` 事件和 `usage` | 向上游请求 `Accept-Encoding: identity`。学生提问的失败轮次仍保留；历史失败记录没有用量，不能补记 token | 运行 `go test ./internal/dataplane -run 'TestUpstreamRequestDisablesResponseCompression|TestDeepSeekAnthropicUpstreamUsesOfficialPrefix'` |
| 调用审查出现成串 `upstream_failed`，用户 prompt 为「—」或客户端标题/时钟文本 | 上游以 HTTP 200 结束 SSE，且在正常 `data:` 事件前断开；这类请求没有学生句子，也没有会话编号，每次重试都新开一轮 | 审查列表只保留存有学生提问的轮次。空标题，以及「Generate the session title」和「Time sampled while preparing turn」开头的客户端请求不列出。学生提问失败的轮次仍保留 | 运行 `go test ./internal/usage -run 'TestHumanTurnTextDropsClientBookkeeping|TestCallReviewPromptSQLHidesEmptyAndClientBookkeeping'`；不要把响应正文补进审查列表 |
| 同一句用户提示词换了模型，调用审查只显示先用的模型 | 没有新提示词的后续调用只在同一模型的行里查找，换模型后新开了空标题行，审查列表把空标题丢掉 | 没有新用户提示词时，换模型的调用留在已有提示词那一行。这一行按实际调用顺序列出用过的模型。新的用户提示词仍另开一行 | 运行 `go test ./internal/usage -run 'TestModelSwitchWithoutNewPromptJoinsThePromptRow|TestModelSwitchWithNewQuestionOpensARow'` |
| `down` 后数据仍存在 | 命名卷按设计持久化 | 重新启动即可恢复；不要把持久化误判为清理失败 | `docker volume ls --filter name=nebula-api_`；`down -v` 会永久删除数据 |

## 4. 分层排查顺序

1. 使用 response Header 或 envelope 中的 `request_id` 关联日志。
2. 检查请求方法、标准路由、Content-Type 和认证 Header。
3. 检查当前用户状态、角色和资源归属。
4. 检查 PostgreSQL 权威状态及合法状态迁移。
5. 检查 Redis 中的短期状态、TTL 和 stream。
6. 检查供应商/模型/binding 三层启用状态。
7. 最后检查上游连接、超时、429/5xx 和协议响应。

禁止通过关闭权限校验、吞掉错误、手工修改单张表、返回完整 secret 或启用旧路由来“临时解决”问题。

## 5. 新功能同步模板

每个新增功能至少在本文件补充以下内容：

```markdown
### 功能名称

- 测试范围：
- 正常路径：
- 权限/安全边界：
- 并发或事务边界：
- 常见现象：
- 根因：
- 解决方案：
- 排查命令或观察点：
- 不得记录的敏感信息：
```

### 缺终态待核积压

在北辰对账查看「自动结算」和「账日范围与覆盖」。若显示缺终态暂停，先核对 `NEBULA_TERMINAL_PENDING_POLICY`。超过等待时限仍未结时查看原终态恢复队列、调用结束时间、批次设置，以及下文的持久任务与 `pricing_detail.closure_reason`。旧缺终态核销使用 `pricing_detail.reason`。

设置本机测试库 `NEBULA_TEST_POSTGRES` 后运行 `go test -p 1 ./internal/dataplane -run 'TestTerminalPending|TestRework' -count=1 -v`。测试核对实扣和零额核销、宽限期、暂停、后台并发、迟到用量和月度账本，以及 OpenAI 缓存包含在输入总数中的计费口径。

### 北辰待核只读试判

在本机隔离库完成显式迁移并设置 `DATABASE_URL` 后，可运行以下命令。支持仅有读取权限的数据库账号。带 `--once` 时出现整轮读取失败或单笔失败会返回非零退出码，失败明细见 JSON 日志。

```powershell
go run ./cmd/maintenance pending-trial --once
go test -p 1 ./internal/usage ./internal/dataplane ./internal/api/http -run 'Test(BeichenPendingTrial|TerminalPending|BeichenPendingRetiredActions)' -count=1 -v
```

`beichen_pending_trial_progress` 记录一轮起始及每个完成的批次，`beichen_pending_trial_finished` 记录结束状态。按 `sweep_id` 汇总，`pending_by_reason` 是该轮开始时的待核快照，`by_reason` 是这轮已经复验的结果。`scanned` 含已成功复验、已离队和失败的候选。`oldest_pending_at` 是最老待核调用的创建时间。扫描期间原账务流程仍可推进，快照数和逐笔完成数可能不同。

单笔坏行查看 `failures_by_reason` 和 `last_failed_call_id`，核对该笔现存的派发时间、缓存计数和回执。坏行之后的批次继续扫描。整轮读取失败查看 `error_code`。循环模式以 `next_retry_at` 标明失败后的下次试判时间。`earliest_finalization_retry_at` 和 `earliest_terminal_retry_at` 来自原账务证据，分别表示已保存的终态重试时间和已失败的缺终态调用再次满足宽限期及冷却条件的最早时间。关闭缺终态策略时没有该策略的试判重试时间。重启后从当前队首再扫描，可用新的 `sweep_id` 对照进度。

回归检查覆盖试判与假上游的同报价结果、真实零或证据缺项的区分、回执归属、空队列、跨批、坏行与重启。用 PostgreSQL 全行快照和更新版本核对试判前后的调用、预留、三层月桶、用量汇总、回执、归档、原重试队列及审计。日志仅保留汇总、原因码和定位失败所需的内部编号。

多个测试包共用一个隔离库并行执行时，先在该测试库的 `public` schema 安装 `citext`、`pg_trgm` 和 `pgcrypto` 扩展。若报 `type "citext" does not exist`，先核对扩展是否装到了某个用例的临时 schema。临时 schema 删除时会带走其中的扩展。此时用新隔离库预装扩展后重跑原测试。

### 北辰待核自动收口

在隔离库将 `DATABASE_URL` 和 `NEBULA_TEST_POSTGRES` 指向本机测试实例后运行。测试自行设定样本的证据期限，并用测试计数、报价和归档回执执行后台周期。

```powershell
go run ./cmd/migrate
go test -p 1 ./internal/usage ./internal/dataplane ./internal/infrastructure/db ./internal/api/http ./internal/beichen -run 'Test(BeichenPendingSettlement|BeichenPendingTrial|TerminalPending|BeichenPendingRetiredActions|BeichenReconciliationReadContract)' -count=1 -v
```

迁移用例从 `0091` 连续应用 `0092` 和 `0093`，再执行一次迁移并检查校验和。分别运行 `TestBeichenPendingSettlementMigrationPostgres` 和 `TestStudentProjectModelAccessMigrationPostgres` 核对存量待核、历史授权回填和旧关联只读。关键账务回归包括旧账完整等待窗口、按原快照精确扣分、真实零、冲突与宽区间到期关闭、回执匹配和歧义、持久终态优先、独立进程竞争、三层月桶精确扣分、失败回滚后重试和迟到成本归学校。

```sql
SELECT last_success_at,last_error,updated_at
FROM maintenance_state WHERE name='beichen-pending-settlement';

SELECT state,review_reason,reason,count(*),min(pending_since),min(next_attempt_at),max(consecutive_failures)
FROM beichen_pending_settlements GROUP BY state,review_reason,reason;

SELECT call_id,deadline_at,next_attempt_at,error_code,late_recheck_at
FROM beichen_pending_settlements
WHERE state='retry' OR (completed_at IS NULL AND deadline_at<=now())
ORDER BY deadline_at,call_id LIMIT 100;
```

`disabled` 表示配置关闭或本机未启用。生产 Compose 在缺省和空值时采用 `72h`，正时长可覆盖。`invalid_window_configuration` 表示格式或取值无效。`item_retry` 表示本轮至少一笔失败。查看任务的 `error_code`、连续失败数和重试时间，定位后复查后续扫描。当下一轮扫描成功但该笔仍在等待重试时，教师摘要继续依据持久任务显示重试。状态超过三分钟未更新时核对后台容器、数据库与 0092 迁移版本。到期仍在排队的原终态可以用 `gateway_call_finalizations` 对照。

收口为零时用任务状态、原预留和原因区分真实零与缺证关闭。基础价或上游金额为 `NULL` 表示暂无可核实依据。迟到回执可查 `late_receipt_row_id` 与 `applied=false`，并核对学生月桶和次数未二次更新。

**暂停和回滚。** 所有后台实例设置 `NEBULA_BEICHEN_PENDING_CLOSE_AFTER=off` 并重启可暂停自动收口。若同时暂停尚未接管记录的旧缺终态扫描，另设 `NEBULA_TERMINAL_PENDING_POLICY=hold`。已登记的任务保留原期限和状态，迟到归档继续对账。恢复为 `72h` 或另一批准时长后，后台从原任务继续扫描。代码或页面回退须保留 0092 数据及对两条退役 POST 的禁写保护。原结账及迟报证据留存供对账。

**教师页面验收。** 零积压和有积压都从对账结论进入。默认显示账日覆盖结论、一个后台状态和「刷新对账」。通过键盘展开范围、金额与 Token、模型与渠道或未关联流水，再核对严格空态、坏行的可读原因、逐笔的前后页和失败重试。至少用 320 像素窄屏检查可读性和横向边界。过期页面与不同角色直发旧 POST，核验 410／401／403 和防缓存响应头。恢复后再次刷新，核对告警和重试数清除。用既有申请与审批用例覆盖教师和学生正常入口。

在 `frontend` 运行 `npm test -- BeichenReconcile BeichenModelUsageDrawer TeacherProjectSpend TeacherStudentUsage`，并执行全量前端测试、类型检查和构建。

### 网关完整性回归

先运行非数据库回归，再用独占的本机 PostgreSQL 测试库串行运行网关、用量和迁移用例。上游形态由本机测试程序提供。

```powershell
go test ./internal/dataplane ./internal/usage ./internal/controlplane ./internal/api/http -count=1
go test -p 1 ./internal/dataplane ./internal/usage ./internal/infrastructure/db -run 'TestGatewayIntegrity|TestBeichenPostgresGatewayReconciliation|TestKeyVideoResourceOwnershipPostgres|TestRecoverExpired|TestMigrationChecksums' -count=1
```

| 现象 | 排查依据 |
| --- | --- |
| 供应商返回 3xx 或地址校验失败 | 检查绑定填写的供应商主机、DNS 解析和 `gateway_call_attempts.http_status`。网关拒绝上游重定向，解析到回环、内网、链路本地或多播地址的结果不会被拨号。 |
| SSE 输出已出现，同学生下一笔返回 429 | 检查前笔的 `gateway_calls.billing_state` 与 `gateway_call_attempts.status`。出现首段输出时仍应为 `pending` 和 `connecting`，终帧或断流后才释放。客户端收到传输错误时，应对照 `usage_state` 和已保留的计数。 |
| 正文中断或终态存储失败 | 正文读取在写出任何字节前失败时返回 502。已经开始传输时检查客户端读取错误。终态事务失败后，网关会重试写入 `gateway_call_finalizations`。终态和队列均写不进去时会出现 `retry_queued=false`，同时记录是否获得内存重试名额。检查 `retry_at`、`failed_attempts`、`last_error_code` 与分钟维护回报，确认排队的调用重放后清除且只扣一次。 |
| WebSocket 打不开或生成一直在途 | 检查版本 13、Origin 和首帧时限。核对响应 ID、`lease_expires_at` 与对应尝试状态。上游明确返回 401、403 或 429 时应有失败尝试，且没有北辰待核占用。 |
| remix 新 ID 查询 404 | 在 `gateway_calls` 或 `gateway_call_finalizations` 核对原 Key、项目、学生、模型、线路、凭据和成功创建结果，再复核当前项目模型授权。 |
| 已归属视频 GET 在账本故障时返回 404 | 资源不存在、Key 不匹配和依赖故障必须分开。检查日志 SQL 错误；账本、binding 或模型授权资料读取失败应返回 `503 dependency_unavailable`，只有无行或授权不符才返回 404。 |
| 空 Realtime 连接导致后续 HTTP 返回 429 | `gateway_calls` 不应有开连占位行，`gateway_call_attempts` 不应有连接尝试。检查会话是否发送了 `response.create`，以及 VAD 的 `response.created` 是否在准入成功后转发。关闭 VAD 时收到无关联 `response.*` 应由 `untracked_response` 关闭连接且不产生调用。 |
| WebSocket 两端子协议不同 | Realtime 应在客户端 101 前返回 502 `subprotocol_mismatch`。Responses 在首帧前无法确定上游，网关只在客户端已选协议上向上游协商；上游未选中同一协议时在首帧转发前返回错误并以 1002 关闭。检查请求与上游的 `Sec-WebSocket-Protocol` 日志和主动拨号记录。 |

### 四种生成协议的用量记录

| 协议 | 用量来源与终态 | 用量丢失的出口 |
| --- | --- | --- |
| OpenAI Chat | JSON 的 `usage`。SSE 读取累计用量事件和 `[DONE]`，支持 EOF 时完整的末段。 | 客户端显式关闭 `include_usage`、兼容上游忽略请求选项，或者断开前未发用量。正常终态无计数时为 `usage_not_reported`。 |
| OpenAI Responses | JSON 的 `usage`、SSE 和 WS 的 `response.usage` 或顶层 `usage`。终态快照优先，终态不全时保留能归属同一调用的已知值。 | 只收到准备帧、提前断流、终帧超限、终态缺计数或响应 ID 冲突。WS 的无 ID 中间帧只有在唯一在途时才可观察。重复末帧不会再入账。 |
| Anthropic Messages | JSON 的 `usage`，或 SSE 中 `message_start` 的输入与 `message_delta` 的累计输出，结束于 `message_stop`。 | 开始帧的输出计数只是暂态，终态未再报告输出时保持空值并记 `terminal_usage_incomplete`。缓存创建合计和 5 分钟、1 小时子项有矛盾时保留 `conflicting_cache_creation_counts`。 |
| Gemini | JSON 对象、JSON 数组或 SSE 的 `usageMetadata`。候选结束后还可能另发用量，SSE 读到 EOF。 | 候选未全部结束、最后输出之后没有用量、元数据不可读。缺少缓存命中计数时输入拆分保留未知并记 `cache_read_not_in_usage_metadata`；原生用量没有独立缓存写入字段时记 `cache_write_not_in_usage_metadata`。 |

受理前的拒绝没有派发用量。派发后连接失败、响应头超时和非 2xx 响应可能有未知用量，原尝试状态和原因仍可查。已写用量的新调用应同时有校内 `model_id` 和派发时的 `upstream_model_name`。上游漏报实际模型时，检查 `error_category` 或 `beichen_review_reason`，以及原派发快照。旧行继续按原有读侧规则处理。总量已知但四项拆不开时，查看 `usage_state` 和 `usage_reason`，例如 `token_breakdown_unconfirmed`。可由协议恒等式唯一确定的输入分项直接写入该笔。

SSE 可观察开头 512 字节来识别误标格式，每行、每个事件最多观察 256 KiB。只有已确认的 SSE 响应在客户端断开或终态需要补读时使用 500 毫秒和 256 KiB 旁路预算，硬截止从补读入口起算，上游读取是否及时返回都不延长该时限。真实非流式 JSON 保留原取消宽限，慢正文仍可完整结算。Responses WebSocket 在读取分片时扣减同一预算，单帧恰好等于上限可以成功，超过上限即停止并保留此前已收到的证据。已关闭的上游连接只保留收到的证据，Close 在后台收尾，不阻塞终态落库。普通 JSON 观察前 8 MiB，超限或截断时保留已读完的用量字段，正文按原协议处理。压缩响应可以正常透传，用量观察标为 `unsupported_usage_encoding`。已知终态的持久写入延后期间，可按 `call_id` 检查 `gateway_call_finalizations`。终态和队列都不可用时，每个网关进程最多保留 32 笔，最多 30 秒用于有限的内存重试。持续故障、名额耗尽和进程退出可能留下只有受理记录的调用。

用隔离的本机 PostgreSQL 和模拟上游复查落库、末帧、断流、缺项和重放。两个参考实现分别展示了从流中提取终态计数、以及按每次调用去重入库的做法。 [sub2api 的 SSE 用量处理](https://github.com/Wei-Shaw/sub2api/blob/8cd45b9990521fbf343bc9eb0dfbd40b76b0ad81/backend/internal/service/openai_gateway_response_handling.go#L1275-L1303) · [Agent2API 的请求写入](https://github.com/aimod-cc/Agent2API/blob/9ffe62cff0f12247ea53e13822451bb4a63e53b3/desktop-tauri/src-tauri/server/src/server/request_stats/writer.rs#L53-L91)

```powershell
go test -p 1 ./internal/dataplane -run 'TestGatewayUsage|TestGatewayIntegrityTerminalWriteReplayPostgres|TestBeichenHTTPDisconnectLedger|TestSSEObserver|TestUsageTail|TestSocketReadBudget' -count=1
```
