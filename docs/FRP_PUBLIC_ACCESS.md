# 25555 本机入口与公网访问边界

## 硬性规则

- `25555` 只允许宿主机和本机浏览器的回环地址访问，默认地址是 `http://127.0.0.1:25555/`。
- 除下文的「实验室部署例外」外，禁止用 FRP、frpc、frps、ngrok、路由器端口转发、DMZ 或云安全组把 `25555/TCP` 暴露到公网。
- 公网访问必须走生产 HTTPS 入口：`compose.production.yaml`、Doppler 和 Cloudflare Tunnel。具体主机名以生产部署配置为准。
- 本机浏览器书签 `http://127.0.0.1:25555/teacher/...` 继续可用。不要强制改成 HTTPS，也不要改成本机以外的地址。

这样规定的原因是，`25555` 的明文 Nginx 入口无法安全地区分本机浏览器和经 TCP 转发到达的远端客户端。frpc 会把远端连接送到本机回环地址，客户端还可以自带 `Host`、`X-Forwarded-For` 或伪装成 HTTPS 的协议头。只在后端比较这些请求头，无法把伪造请求和真实本机请求分开。

## 启动护栏

`frontend/lab-maintenance/start.sh` 在启动 Nginx 前递归检查 frpc 配置。以下任一情况会拒绝启动，并打印中文原因和具体文件：

- 主配置或任意被 `includes` 引用的文件里出现 `25555`（数字、引号、数组、`25_555`、`+25555`、`0x63d3`、`0o61723` 等写法均按 25555 处理），且同一文件出现 `remote`、`remotePort`、`remote_port`、TLS、代理或其他远端映射语义。判定故意偏保守，宁可误拒。
- `includes` 支持相对路径、目录、通配符和多层嵌套。任一 include 路径不存在、不是普通文件、不可读、目录为空、通配符无匹配、解析失败或形成循环时，拒绝启动并打印具体路径。
- 检测到本机有 `frpc` 进程，但找不到任何可读的 frpc 配置时，拒绝启动。
- 环境变量 `LAB_25555_FRP_EXPOSED` 显式声明暴露（值为 `1`、`true`、`yes`、`frp`、`public` 或 `tcp`）。
- 显式提供 `LAB_FRPC_CONFIG` 或 `FRPC_CONFIG`，但路径不存在、文件不可读或目录为空。

唯一例外是实验室部署本身：`compose.local.yaml` 给 `frontend` 设置了 `LAB_25555_ALLOW_PUBLIC=1`，启动脚本会跳过 frpc 扫描并打印一行提示。这个开关只应出现在实验室编排里；本机开发不要设置。宿主机入口 `scripts/compose-local.sh` 默认把护栏结果当作警告继续启动，只有设置 `LAB_25555_STRICT=1` 时才按拒绝处理。

默认会检查常见的 `/etc/frp/frpc.toml`、`/etc/frpc.toml`、`/run/frp/frpc.toml`、`/data/home/lab_proj/frp_0.62.0_linux_amd64/frpc.toml` 和用户配置目录。容器内看不到宿主机的 frpc 配置时，启动脚本不会误报；标准本机启动入口 `scripts/compose-local.sh` 会先在宿主机做同一项检查。也可以单独运行：

~~~bash
scripts/check-25555-local-only.sh
~~~

如果 frpc 配置在非默认位置，启动前显式指定路径。路径列表用冒号分隔：

~~~bash
LAB_FRPC_CONFIG=/path/to/frpc.toml scripts/compose-local.sh up -d
~~~

护栏判定规则：

~~~bash
bash scripts/test-lab-public-entry-guard.sh
~~~

该测试会分别验证：直接映射、单层 include、多层 include、目录 include、通配符加数组/TLS 写法、缺失 include、显式暴露声明和 frpc 进程无配置都会被拒绝；无关代理和无配置的正常启动会通过。

## 护栏边界

本护栏只覆盖可读的 `frpc` 配置及其 `includes`。`ssh -R`、`iptables DNAT`、路由器端口映射，以及运行在另一台机器上的 `frps` 等其它转发方式无法由本仓库脚本检测。因此任何把 `25555` 暴露到公网的做法一律禁止，这是部署使用约定，不是可选建议。

## 处理已有 FRP 映射

1. 查看正在使用的 `frpc.toml`。不要把 token 或完整配置贴到工单或聊天里。
2. 删除类似下面的代理段：

~~~toml
[[proxies]]
name = "MegaFlowAI-api-platform"
type = "tcp"
localIP = "127.0.0.1"
localPort = 25555
remotePort = 25555
~~~

3. 重载 frpc，例如：

~~~bash
/data/home/lab_proj/frp_0.62.0_linux_amd64/frpc.sh restart
~~~

4. 在 frps 服务器防火墙、云安全组和上游网络设备上关闭公网 `25555/TCP`。仅删除本地 frpc 段而不关闭远端端口，不应视为完成。
5. 重新运行 `scripts/compose-local.sh`。护栏通过后，本机入口仍是 `http://127.0.0.1:25555/`。

## 公网访问

公网入口使用生产 Compose 和 Cloudflare Tunnel。Tunnel 的服务目标指向生产后端，不把本机实验室 `25555` 作为公网源。生产 HTTPS 的登录、同源校验、426 明文拒绝和证书校验按现有生产部署文档验收。不要把生产 Tunnel 配置改成连接 `127.0.0.1:25555`。

本机调试使用：

~~~bash
curl --noproxy '*' -i http://127.0.0.1:25555/
curl --noproxy '*' -fsS http://127.0.0.1:25556/health/ready
~~~

本机 HTTPS 监听仍可能用于本地兼容检查，但它不是公网入口，不能作为允许 FRP 暴露 `25555` 的理由。

## 校方北辰工作区入口

校方给维护教师开通远程应用并在该应用中限定访问者后，将教师的中转站用户 UUID 填入 `LAB_BEICHEN_WORKSPACE_TEACHER_ID`，将受管应用稳定的 HTTPS 地址填入 `LAB_BEICHEN_WORKSPACE_URL`。这两项由学校部署配置读取，工作区使用独立主机名，以隔离中转站登录 Cookie。地址应直接指向工作区，使用不含用户名、密码、查询参数和片段的长期入口。

同一教师登录生产 HTTPS 站点后，在「供应商管理 → 北辰 → 查看模型」打开工作区。只指定教师时，页面显示应用地址待配置。进入工作区时由该应用独立验证用户。入口只是导航，后台获取网页数据还需要已接通的数据读取方式，可通过价格和逐笔归档成功时间核验。

## 北辰渠道配置和教师网页登录

1. 在已核实的生产 HTTPS 入口读取 `/.well-known/nebula-beichen-recipient`。该入口只返回收件公钥和算法。学校持久卷内的收件私钥与 HTTPS 身份各自保存。首次取得证书时，可在浏览器证书详情中导出单张 DER 格式的服务器证书，用 `Get-FileHash -Algorithm SHA256 <证书路径>` 计算指纹，与校方通过独立渠道确认的 SHA-256 逐字核对。
2. 在管理电脑的仓库目录运行 `scripts/seal-beichen.ps1 -Certificate <校方已核实的证书路径>`。工具先核对学校证书和公钥，再在本机读取推理 Key，写出 `internal/infrastructure/schoolseal/school-config.sealed.json`。只预配 CC1、GM1 和 G3 时加 `-SkipGemini`。省略配置只跳过 Gemini 的预配，已有凭据状态由学校数据库管理。
3. 渠道密文按学校现有的 GitHub 更新流程交付。服务器更换收件密钥时，可用校方确认的生产 HTTPS 入口取回新公钥，重新加密渠道配置。
4. 教师在生产 HTTPS 入口进入「供应商管理 → 北辰 → 网页登录」，保存北辰网页会话，再点「测试抓取」查看平台、模型和失败项。会话加密持久保存在学校，由后台抓取与续期使用。

## 通过学校正式邮件确认指纹

0.11.1 的收件人已确认收到通知。自 0.12.0 起，实验室 Compose 中的通知批准默认为空。后续如需另发，可经收件人同意设置运行时变量 `LAB_CERTIFICATE_NOTICE_REQUEST_SHA256` 和 `LAB_CERTIFICATE_NOTICE_EXPIRES_AT`。收件地址和申请随机数仅留在请求方。配置中的公开 SHA-256 将一个注册邮箱摘要、一次随机数和发行版本绑定到一封固定内容的通知。未配置批准、超过 24 小时有效窗口、已过期或处于日志邮件模式时不提供发送入口。

在生产维护 HTTPS 上提交预先批准的请求，格式见 API 文档。收件人从学校正式发件地址取得邮件后，核对版本、生产入口和完整指纹。客户端逐字节比对当前叶证书的 SHA-256，并校验证书有效期和 IP 后，方可使用正常账号或网关凭据。不要从同一公网连接抄出指纹作为独立确认值。一次受理后的 SMTP 错误或超时可能发生在实际投递之后，应先检查邮箱及垃圾箱。

## 本机维护证书

学校实例首次启动时自行生成证书，私钥只由后端进程读写并保存在独立命名卷。管理员在本机执行以下命令可取得正在使用的服务器证书摘要。可通过经核实的学校邮件独立传递完整 SHA-256。专用维护客户端支持按指纹信任单张服务器证书，并校验 IP 和有效期。普通浏览器使用自身的证书信任机制；若出现未知签发机构，请在获信任的生产 HTTPS 入口登录。发布网页本身不会更改学生设备的信任设置。

~~~bash
bash scripts/compose-local.sh logs --no-color --tail=300 backend | grep 'maintenance HTTPS certificate' | tail -1
~~~

若日志显示 maintenance HTTPS unavailable，先检查命名卷的权限及证书有效期。保留现有卷，按学校批准的流程轮换证书并重新分发指纹。换版前按[发布与恢复操作手册](TESTING_AND_TROUBLESHOOTING.md#发布与恢复)保留数据库、Redis 和学校证书卷。

## 端口约定

`25555` 是实验室内网控制台的保留端口，只用于本机回环。新增项目不得复用这个端口，也不得把任何项目的 `remotePort` 设为 `25555`。需要公网访问时，使用该项目自己的生产 HTTPS 入口。
