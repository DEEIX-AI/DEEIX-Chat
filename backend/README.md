# DEEIX Chat Backend

DEEIX Chat 后端是 Go API 服务，负责认证、用户、对话、模型渠道、模型能力、文件处理、知识库、MCP 工具、官方原生工具、记忆、计费、支付、系统设置、审计日志与可观测性等核心业务。

## 技术栈

- Go 1.26.11
- Gin
- Gorm
- PostgreSQL + pgvector 或 SQLite + sqlite-vec
- Redis 或进程内 memory cache
- Swagger (`swag`)
- S3 兼容对象存储（可选）
- OpenTelemetry Trace（可选）
- MCP Streamable HTTP JSON-RPC（可选）

## 运行时与目录结构

后端是一个 Go 单运行时服务：开发时提供 API，生产镜像中还可以托管 `apps/web/out` 静态资源。启动链路和请求链路如下：

```text
backend/cmd/server/main.go
  -> backend/internal/cli
  -> backend/internal/app
  -> backend/internal/transport/http
  -> application use cases
  -> repository / ports contracts
  -> infra implementations
```

```text
backend/
├── cmd/server/             # 可执行入口
├── internal/
│   ├── cli/                # 进程启动
│   ├── app/                # 依赖装配与生命周期
│   ├── application/        # 用例编排和事务协调
│   ├── domain/             # 领域模型和业务规则
│   ├── ports/              # 外部集成的数据契约与错误
│   ├── repository/         # 持久化接口
│   ├── infra/              # 数据库、缓存、存储和外部服务适配器
│   ├── transport/http/     # Handler、DTO、中间件和路由
│   ├── shared/             # 响应、安全、生命周期等共享能力
│   └── pkg/                # 通用内部工具包
├── docs/                   # 生成的 Swagger 文件
├── scripts/                # lint 和开发脚本
├── tools/                  # 工具依赖
└── Makefile                # 后端开发命令
```

`application` 不直接依赖 Gorm、Redis 或具体 provider。接口由消费方声明，具体实现位于 `infra`；依赖在 `internal/app` 统一创建和注入。

## 文档入口

- [项目主 README](../README.md)
- [前端 README](../apps/web/README.md)
- `docs/README.md`：后端文档索引
- `docs/swagger.json` / `docs/swagger.yaml`：Swagger API 文档

## 核心约束

- 启动链路为 `cmd/server/main.go -> internal/cli -> internal/app`。
- Handler 只负责 HTTP 入参、鉴权上下文、响应转换，不写业务逻辑。
- Application 层承载用例编排，不直接依赖 Gorm、Redis、Docker 等基础设施实现。
- Repository 接口位于 `internal/repository`，具体实现位于 `internal/infra/persistence`。接口是消费方契约，只声明对应用例实际调用的方法；同一个实现可以同时满足多个接口，不把实现的方法集抄成接口。
- 第三方集成的数据契约与错误值位于 `internal/ports/<域>`，接口由 `application` 消费方声明，`internal/infra/<域>` 以相同签名实现；出站端口不放进 `repository`。
- 依赖全部在 `internal/app` 创建并注入；Application 构造函数不对 nil 依赖兜底创建子服务，同层 service 依赖默认使用具体类型。
- 共享基础设施位于 `internal/infra`，通用响应、请求元数据等位于 `internal/shared`。
- HTTP DTO 和 Swagger annotation 是传输契约唯一事实源；Handler 在 HTTP 边界把 DTO 转换为 Application Input，不向领域层或基础设施层泄漏 Gin DTO。
- JSON、校验标签和指针类型必须准确表达必填、可选、可空以及显式 `0`/`false`；不要让前端修补错误的 Swagger 语义。
- 模型能力 JSON 是请求参数、可视化控件、官方原生工具和图像流式能力的后端事实源。
- 只为明确支持的公开契约保留兼容行为，不增加推测性的兼容 helper；破坏性 API 或数据变更必须说明迁移与兼容影响。

## 对话中的代码执行附件

普通对话中，已启用的原生代码执行工具返回结构化文件时，服务端将它们保存为回复附件。此能力不会自动启用任何工具，不根据模型名选择协议，也不会解析回答中的下载地址。临时对话不保存此类文件。

- OpenAI Responses：自动容器执行成功后，使用同一容器的文件引用和内容接口。
- Anthropic Messages：执行成功后，使用 Files API 验证文件可下载并取得内容。
- Google Generate Content / Gemini Interactions：只处理执行成功后的内联文档。位图仍走原有图片处理流程。

静态 SVG 图表（最多 1 MiB，使用 SVG 命名空间、基础图形、文本和本地标记，不含脚本、样式表或外部资源）以 `.svg` 文件下载。SVG 与含 HTML/XML 源码的 `.txt` 均按 `text/plain` 附件处理，不作为网页或内联图片渲染。重新生成和编辑时与普通发送一样跳过失败轮次，仍校验本轮及有效历史的文件引用。

管理员可在模型的原生工具设置中配置可用性和默认启用状态。网关须转发相应的工具事件和文件接口；远程下载仅访问原渠道，不跟随重定向。文件使用现有上传、用户配额和处理流程，包括站点配置的提取引擎。跨消息复用内容时保留各消息的附件名。

支持 DOCX、XLSX、PPTX、PDF、TXT、Markdown、CSV、JSON、静态 SVG、PNG、JPEG、GIF、WebP。每条回复最多 4 个生成文件，合计 20 MiB；单个 Office 包解压后不超过 64 MiB。仍受站点 MIME 白名单和上传限制约束。超限或保存失败时保留原有正文和其他成功附件，消息状态仍为 `success`，通过已有 `errorCode` 字段返回 `generated_file_save_failed`，供客户端显示提示。

## 按需生成附件

普通对话可以向支持函数调用的模型提供内置工具 `deeix_create_file`。模型自行决定是否调用，服务端根据结构化正文生成文件，不执行模型代码、不解析聊天命令，也不会自动打开厂商的代码解释器。仅生成文件时不再额外请求一次模型。提供工具会增加输入 token，生成文件正文也会消耗输出 token。

- **站点默认**：在管理端「会话配置」开启「默认按需生成附件」（`chat.auto_create_files_default`）。初始值为 `false`，这是默认偏好而不是强制禁用。配置保存在现有系统设置中，沿用原数据库升级无需重新设置；未指定偏好的新模型也继承该值。
- **模型能力**：在能力 JSON 顶层设置 `"autoCreateFiles": true` 可仅为指定模型默认开启；省略时跟随站点设置。`"autoCreateFiles": false` 或 `"functionCalling": false` 则禁止该模型使用内置文件工具，用户不能覆盖。按实际选中的协议和模型判断，故障转移后重新检查。
- **用户偏好**：「设置 → 聊天 → 文件处理 → 按需生成附件」（`chat.auto_create_files`）可选跟随默认设置（`default`）、允许时开启（`true`）或关闭（`false`）。显式选择优先于模型和站点默认值。临时对话、禁止参数透传、禁用工具、工具预算耗尽或无可用文件类型时不提供此工具。

支持 DOCX、XLSX、PDF、PPTX、CSV、TXT、Markdown、JSON 和静态 SVG。仅向模型提供上传白名单允许的格式，例如 SVG 与 TXT 需允许 `text/plain`，PPTX 需允许 `application/vnd.openxmlformats-officedocument.presentationml.presentation`。每份正文最多 1 MiB；PDF、PPTX 最多 100 页。PDF 使用阅读器提供的字体，无法编码非 BMP 字符。与原生工具生成的文件共用上述数量、大小、存储和处理限制。

需要计算或执行代码时，请另行在相应模型的原生工具设置中允许并按需设为默认开启，仍遵循用户的工具选择和上游计费规则。

## HTTP 响应

标准响应统一为 `errorMsg + data`：

```json
{
  "errorMsg": "",
  "data": null
}
```

分页响应统一放入 `data`：

```json
{
  "errorMsg": "",
  "data": {
    "total": 0,
    "results": []
  }
}
```

所有标准接口通过 `internal/shared/response` 返回，不新增重复 response 包。

## HTTP 入口

| 路径 | 作用 |
| --- | --- |
| `GET /healthz` | 进程存活检查，返回当前版本信息。 |
| `GET /readyz` | 就绪检查，执行已注册的依赖检查；未就绪或排空时返回 `503`。 |
| `GET /api/v1/version` | 公开构建信息，包含版本、提交、构建时间和 `buildID`。响应使用 `no-store`。 |
| `/api/v1/*` | 业务 API；认证、管理员权限和限流由 HTTP middleware 处理。 |
| `/swagger/index.html` | 开发环境 Swagger UI，仅在 `APP_ENV=dev` 或 `APP_ENV=development` 时注册。 |

生产环境不会注册 Swagger 路由。完整请求契约见 [`backend/docs/swagger.yaml`](./docs/swagger.yaml)，在线调试需要先以开发环境启动服务。

## 配置

默认读取仓库根目录下的 `config.yaml`，常用配置也支持环境变量覆盖。从 `backend/` 目录启动时会读取 `../config.yaml`。也可以通过 `CONFIG_FILE` 指定配置文件路径。配置模板在 `deploy/`，下面的复制命令从仓库根目录执行，并选择其中一个方案。

默认开发配置（外部 PostgreSQL + Redis）：

```bash
cp deploy/config.example.yaml config.yaml
```

完整 Compose 配置（应用、PostgreSQL、Redis）：

```bash
cp deploy/config.full.example.yaml config.yaml
```

SQLite + 进程内缓存配置：

```bash
cp deploy/config.sqlite.example.yaml config.yaml
```

关键配置：

- `APP_ENV`：运行环境，支持 `dev`/`development` 和 `prod`/`production`；未配置时默认 `prod`
- `CONFIG_FILE`：可选的配置文件路径；容器内路径应指向挂载后的文件
- `HTTP_PORT`：HTTP 端口
- `FRONTEND_DIST_DIR`：静态前端目录；Docker 镜像默认使用 `/app/frontend/out`
- `JWT_SECRET`：JWT 签名密钥
- `MCP_USER_CONTEXT_SECRET`：MCP 用户上下文签名密钥；启用 `${DEEIX_SIGNED_USER_CONTEXT}` 时必须配置，并应与外部 MCP 网关共享
- `POSTGRES_DSN`：PostgreSQL DSN
- `REDIS_ADDR` / `REDIS_USERNAME` / `REDIS_PASSWORD` / `REDIS_DB` / `REDIS_TLS_ENABLED` / `REDIS_TLS_INSECURE_SKIP_VERIFY`：Redis 连接配置；`REDIS_TLS_INSECURE_SKIP_VERIFY` 会跳过证书校验，除非非标准 TLS 端点要求，否则保持关闭
- `STORAGE_BACKEND`：`local` 或 `s3`
- `GEOIP_PROVIDER`：`ipwhois`、`ipinfo`、`mmdb` 或 `none`
- `GEOIP_DATABASE_URL` / `GEOIP_DATABASE_PATH`：MMDB 数据库下载地址与本地缓存路径
- `OTEL_ENABLED`：是否启用 OpenTelemetry Trace；未设置时，配置了 OTLP Endpoint 会自动启用
- `OTEL_EXPORTER_OTLP_ENDPOINT`：OTLP Collector 地址
- `OTEL_EXPORTER_OTLP_HEADERS`：OTLP 请求头，格式为 `key=value,key2=value2`
- `OTEL_EXPORTER_OTLP_INSECURE`：是否使用明文传输
- `OTEL_EXPORTER_OTLP_PROTOCOL`：OTLP exporter 协议，支持 `grpc`、`http`、`http/protobuf`，默认 `grpc`
- `OTEL_TRACES_SAMPLER_ARG` / `OTEL_SAMPLING_RATE`：Trace 采样率，范围 `0~1`

对应 YAML：

```yaml
observability:
  tracing:
    # 未配置 enabled 时，endpoint 非空会自动启用 Trace。
    # enabled 为 true 时 endpoint 必填；enabled 为 false 时强制关闭。
    # enabled: true
    endpoint: "http://127.0.0.1:4317"
    headers: ""
    insecure: true
    protocol: grpc
    sampling_rate: 1
```

`config.yaml` 是静态基础设施配置入口，环境变量优先级高于 YAML，整体优先级为 `环境变量 > config.yaml > 代码内置默认值`。未显式配置 `enabled` 时，`endpoint` 非空会自动启用 Trace；显式配置 `enabled: true` 时，`endpoint` 必填。运行时业务设置由数据库 settings 覆盖，不把 OpenTelemetry collector、header/token 等部署层配置放入后台管理。

初始化超级管理员用户名为 `admin`。当数据库中没有超级管理员时，后端会生成随机密码并只在首次创建账号的启动日志中输出一次，日志关键字为 `bootstrap superadmin created`。首次登录会强制修改用户名和密码；后续账号变更不通过 `config.yaml`。

`APP_ENV` 未配置时默认 `prod`。`dev`/`development` 只用于本地开发；公网生产部署应保持 `APP_ENV=prod` 或 `APP_ENV=production` 并使用生产密钥。

## 邮箱注册 Turnstile

邮箱注册可选启用 Cloudflare Turnstile 人机验证，作用范围仅限邮箱注册；OAuth/OIDC 登录或注册不需要 Turnstile 校验。

相关运行时设置：

- `auth:turnstile_registration_enabled`：是否在邮箱注册时启用 Turnstile。
- `auth:turnstile_site_key`：前端渲染 Turnstile 组件使用的 Site Key，会通过 `/api/v1/auth/login-options` 返回。
- `auth:turnstile_secret_key`：后端调用 Cloudflare siteverify 使用的 Secret Key，属于敏感设置。
- `TURNSTILE_SITEVERIFY_URL` / `security.turnstile_siteverify_url`：可选覆盖 siteverify 端点，默认使用 Cloudflare 官方地址。

启用 Turnstile 需要同时启用 `auth:email_registration_enabled`，并配置 Site Key 与 Secret Key。开启邮箱验证码注册时，前端在 `/api/v1/auth/register/email/start` 提交 `turnstileToken`；关闭邮箱验证码但允许邮箱注册时，前端在 `/api/v1/auth/register/email/complete` 提交 `turnstileToken`。

## OAuth 公共客户端授权桥（多端暂未发布）

Web、App 和桌面端统一通过当前实例完成第三方 OAuth 回调。部署必须提供外部可访问的 `PUBLIC_API_BASE_URL`，身份源回调格式为：

```text
<PUBLIC_API_BASE_URL>/api/v1/auth/providers/<provider-slug>/callback
```

`POST /auth/providers/:slug/authorize` 创建短时事务并使用服务端独立 PKCE 访问上游；`GET /auth/providers/:slug/callback` 在服务端兑换上游授权码；`POST /auth/providers/:slug/exchange` 使用公共客户端 PKCE verifier 原子兑换一次性 DEEIX grant。事务与 grant 使用现有 Redis/内存缓存后端，外部 provider code、Client Secret 和 Token 均不会进入公共客户端。旧 `/start` 与 `POST /callback` 流程继续保留，用于账号身份绑定与旧版 Web 客户端兼容。

生产环境安全校验：

- `APP_ENV` 支持 `dev`/`development` 和 `prod`/`production`，其他值会启动失败。
- `APP_ENV=prod` 时，`JWT_SECRET` 不能为空、不能过短、不能使用默认开发值。
- `APP_ENV=prod` 时，`DATA_ENCRYPTION_KEY` 不能为空、不能过短、不能使用默认开发值。
- `APP_ENV=prod` 时，`CORS_ALLOW_ORIGIN` 不能为空或 `*`，`PUBLIC_API_BASE_URL` / `PUBLIC_WEB_BASE_URL` 必须是 HTTPS。

Stripe Webhook 使用公开 API 地址：

```text
https://api.example.com/api/v1/billing/payments/stripe/webhook
```

在 Stripe Dashboard 中监听 `checkout.session.completed`，并把生成的 `whsec_...` 填入后台「计费 / 支付配置 / Stripe Webhook Secret」。

易支付当前采用 `submit.php` 页面跳转 + MD5 签名协议。后台「页面跳转网关」可填写易支付站点地址或完整的 `submit.php` 地址，例如：

```text
https://pay.example.com
https://pay.example.com/epay/
https://pay.example.com/epay/submit.php
```

系统会为站点地址自动追加 `/submit.php`，并兼容既有的子目录站点配置。要求直接提交商户密钥的私有支付 API 不属于该协议；商户密钥只用于服务端签名，不会加入支付跳转 URL。

## 本地启动

除 `make` 和 `go` 命令外，下面的 Docker 命令均在 `deploy/` 目录内执行（compose 挂载的是 `deploy/config.yaml`）。根据使用场景选择一种依赖方案。

使用本机或外部 PostgreSQL、Redis：

```bash
cp deploy/config.example.yaml config.yaml
# 按本机环境修改 database.postgres.dsn 和 database.redis.*
```

使用完整本地依赖栈：

```bash
cd deploy
cp config.full.example.yaml config.yaml
docker compose -f docker-compose.full.yml up -d
```

使用 SQLite 和进程内缓存：

```bash
cd deploy
cp config.sqlite.example.yaml config.yaml
docker compose -f docker-compose.sqlite.yml up -d
```

启动后端（仓库根目录）：

```bash
make api
```

健康检查：

```text
http://localhost:8080/healthz
http://localhost:8080/readyz
```

开发环境 Swagger UI（需要 `APP_ENV=dev`）：

```text
http://localhost:8080/swagger/index.html
```

## 存储

默认本地存储：

```yaml
storage:
  backend: local
  local:
    root_dir: ./storage
```

S3 兼容对象存储：

```yaml
storage:
  backend: s3
  s3:
    endpoint: ""
    region: auto
    bucket: ""
    prefix: ""
    access_key_id: ""
    secret_access_key: ""
    force_path_style: true
```

R2、OSS、MinIO、AWS S3 等统一走 S3 兼容协议，不为不同厂商维护重复实现。

管理员为模型、厂商或展示分组上传的自定义图标属于实例级公共展示资产，三处共用同一图标库和对象存储，但不计入任何用户的文件空间或配额。后端仅接受不超过 1 MiB、最大边长 2048 像素的 PNG、JPEG 与 WebP，并按内容哈希去重。管理员可从图标库移除无引用资产；移除后立即隐藏，但在连续 24 小时无引用保护期内仍可公开读取。后台任务会在物理删除前再次检查模型、厂商、展示分组及保留的会话运行快照引用；重新上传或保存引用会自动取消待回收状态。图标读取接口无需登录，图标内容不应包含敏感信息。

内置技术厂商受系统保护，不允许删除。自定义厂商仅在没有平台模型引用时可删除；冲突响应会返回关联模型总数和有界预览，管理员需先将这些模型迁移到其他厂商。删除自定义展示分组时，组内模型会自动恢复为按技术厂商展示。

## 外部目录快照

后端依赖两份外部目录：models.dev 模型目录（推理能力、输入/输出模态与上下文窗口）和 OpenRouter 官方模型定价。每份数据有两个位置：

| 位置 | 内容 | 写入方 |
|---|---|---|
| `internal/infra/catalogdata/data/*.json.gz` | 内置快照，随二进制发布（`go:embed`） | `make catalog-snapshot`；发布镜像与桌面端发布时刷新 |
| `storage/catalogs/models-dev.json`、`storage/catalogs/openrouter-pricing.json` | 运行时最近一次同步结果（明文 JSON） | 管理员同步成功时写入；首次启动或缓存比内置快照旧时由内置快照写入 |

运行时以 storage 中的数据为准；缺失、损坏、格式过旧或比内置快照旧时使用内置快照并写入 storage 作为种子。之后照常按需同步远端（models.dev 在管理员编辑模型或查看目录状态且超过 24 小时时后台同步；后台「编辑模型 → 模型能力」的「同步目录」会同时立即同步 models.dev 与 OpenRouter，对应 `POST /admin/llm/model-catalog/refresh` 与 `GET /admin/billing/official-pricing/openrouter?refresh=true`；OpenRouter 定价在管理员打开官方价格时按 24 小时有效期刷新）。远端不可达时继续使用已有数据，内网与离线部署也始终有可用目录；OpenRouter 定价来自内置快照时接口返回 `origin: "builtin"`，管理端会提示价格可能已变化。

后台「编辑模型 → 模型能力」中的自动识别都来自这里，由 `POST /admin/llm/model-catalog/resolve` 按表单当前值（模型名、厂商、路由协议、能力 JSON）计算：

- 模型多模态：见「原生输入」。
- 可用推理强度：自动识别与请求链路一致（能力配置中的思考参数 > models.dev 目录）；自定义时按服务端给出的模板（格式、可选档位、预算类格式的建议预算）勾选档位并指定默认档，写入能力 JSON 的 `reasoning`，保存时按显式声明校验。
- 上下文窗口：自动识别依次取 models.dev、OpenRouter，保存时带 `_deeixContextWindowMode: "auto"` 写入 `contextWindow`，修改模型名或厂商后自动清除；都未匹配时使用内置规则或全局回退值。

旧版本的 `storage/admin/models-dev-reasoning-catalog.json`、`storage/admin/openrouter-model-pricing.json` 会在首次读取时迁移到 `storage/catalogs/`。

内置快照刷新：

```bash
# backend 目录
make catalog-snapshot                                   # 拉取全部数据源
go run ./cmd/catalog-snapshot -only models-dev          # 只刷新指定数据源
go run ./cmd/catalog-snapshot -models-dev-input api.json  # 从本地文件生成，不访问网络
```

刷新默认关闭，构建时按需开启：发布镜像（`.github/workflows/image.yml`）传 `--build-arg REFRESH_CATALOG_SNAPSHOTS=true`，桌面端发布设 `DEEIX_REFRESH_CATALOG_SNAPSHOTS=1`，两者都以 `-keep-on-error` 先刷新一次再编译，拉取或校验失败（条目数异常偏少）时保留仓库中已提交的快照，构建不受外部服务影响。直接 `docker build .` 用仓库中的快照，不访问网络。

## 向量存储

Embedding 输出支持 64–4096 维。系统会通过 OpenAI-compatible `dimensions` 参数请求目标维度，并校验上游实际返回的向量长度；维度不一致时明确失败，不会通过截断或补零伪装成目标维度。PostgreSQL 按模型原始维度保存向量，SQLite 因 vec0 固定槽限制在持久化边界补零至 4096 维。文件、历史消息和用户记忆向量都会记录模型、服务端点与维度共同生成的空间签名，检索只使用当前向量空间的数据。

PostgreSQL 使用 4000 维 `halfvec` HNSW 表达式索引召回候选，再按完整 4096 维向量精确重排；这样既避开标准 `vector` ANN 的维度限制，也不会用降维距离作为最终排序结果。使用 PostgreSQL 时需安装 pgvector 0.8.0 或更高版本，以支持 `halfvec`、HNSW 迭代扫描和 4096 维 `vector` 存储；启用向量能力时，版本不满足要求会在启动迁移阶段明确失败。

从旧版本升级时，PostgreSQL 会移除 `vector(1536)` 的固定维度约束，但不会扩展或重写已有向量行；SQLite 的 `FLOAT[1536]` vec0 表会迁移为固定 4096 维并在尾部补零。旧 PostgreSQL IVFFlat 索引会通过并发 DDL 替换为 HNSW 候选索引。没有向量签名的既有文件会进入待重建状态，旧历史消息和用户记忆向量在重新生成前不会参与语义检索。大型 PostgreSQL 实例首次构建 HNSW 索引仍可能消耗较多时间与数据库资源，应在维护窗口升级并先完成数据库备份。

管理员切换 Embedding 模型、服务地址或输出维度时，系统只将不属于新空间的文件标记为待重建，不修改原始文件。后台重建按固定并发执行并按文件任务签名原子发布；新空间任务领取后，旧任务即使更晚完成也不能覆盖新分片或状态。1536 与 4096 可以双向切换，但切换完成前相关文件暂不参与新空间检索。

## GeoIP

默认使用 HTTP GeoIP 服务：

```yaml
geoip:
  provider: ipwhois
```

生产环境如果希望降低外部依赖并提升审计稳定性，可改用本地 MMDB 数据库：

```yaml
geoip:
  provider: mmdb
  database_url: "https://example.com/geoip.mmdb"
  database_path: "./data/geoip/geoip.mmdb"
  database_max_bytes: 104857600
  refresh_interval_hours: 168
  timeout_ms: 2500
```

启用 `provider: mmdb` 时，启动会优先加载本地文件；本地文件不存在或过期时，根据 `database_url` 下载并校验新数据库。刷新成功后热切换内存中的 reader，刷新失败则保留上一份可用数据库。

## 文件处理

文件链路支持三类上下文策略：

- 图片：模型支持图片输入时直接传原图上下文；模型声明不支持图片时，在所属轮次说明「当前模型不支持该类型的输入」，不发送图片。开启图片 OCR 后进入 OCR 文本提取链路。
- 文本类文件：小文件可全文注入；超出阈值时按配置走 RAG 或回退策略。
- PDF/Office 等文档：通过内置提取、Tika、Docling、MinerU 或 OCR 引擎提取文本；PDF OCR 回退可单独控制。满足原生输入条件的 PDF 改为原生发送（见下文）。

### 原生输入

模型能接收的输入模态（`text`、`image`、`pdf`、`audio`、`video`）按「能力 JSON 显式声明 > models.dev 目录」解析，与思考强度共用同一份 models.dev 目录（见「外部目录快照」，管理接口 `/admin/llm/model-catalog`），未匹配时视为未知并保持原有行为。可在能力 JSON 中用 `inputModalities` 覆盖目录，例如 `{"inputModalities": ["text", "image", "pdf"]}`。后台「编辑模型 → 模型能力 → 模型多模态」以「输入 → 输出」图标展示自动识别结果，也可在同一处切换为自定义，写入的就是这个字段；输出模态只用于展示。公开模型接口以 `inputModalities` 与 `inputModalitiesSource` 下发，模型选择器据此展示可输入类型。

PDF 原生发送需同时满足：

1. 输入模态包含 `pdf`；
2. 路由协议支持文档内容块：Anthropic Messages（`document`）、Gemini generateContent（`inlineData`）、OpenAI Responses（`input_file`）、OpenAI Chat Completions（`file`）、OpenRouter；
3. 上游可信：Anthropic 与 Gemini 原生协议按原样透传，任意地址均可；OpenAI 兼容协议只在官方地址（`api.openai.com`、`openrouter.ai`）或能力 JSON 显式声明 `inputModalities` 时启用，第三方中转站可能不认识文件内容块；
4. 文件是本系统本来会全文提供的 PDF，或没有可用提取文本的 PDF（如扫描件）；走检索的大文件保持检索。PDF 合计不超过 8MB、100 页，越新的文件越优先，超出的旧文件退回提取文本。

音频与视频（用户上传；助手生成的视频不回传）在模型输入模态包含 `audio` / `video` 时原生发送：

| 协议 | 音频 | 视频 |
|---|---|---|
| Gemini generateContent（`inlineData`，任意地址） | wav、mp3、aiff、aac、ogg、flac | mp4、mpeg、mov、avi、flv、mpg、webm、wmv、3gpp |
| OpenAI Chat Completions（`input_audio`，官方地址或显式声明） | wav、mp3 | 中转站显式声明时按 OpenRouter 方式发送 `video_url` |
| OpenRouter Chat Completions（`input_audio`、`video_url`，官方地址或显式声明） | wav、mp3、aiff、aac、ogg、flac、m4a | mp4、mpeg、mov、webm |

其余协议（Anthropic、OpenAI / OpenRouter Responses 等）没有可用的音视频输入。音视频没有文本可回退：路由无法原生发送时，所属轮次留「当前模型不支持该类型的输入」说明。上传端支持 `audio/*`（无需提取，只受全局上传大小限制），默认白名单新增常见音频格式与 `video/quicktime`、`video/mpeg`；临时对话不支持音视频。上下文预算按 Gemini 口径估算（音频 32 token/秒、视频约 300 token/秒，时长未知时由文件大小推算）。

所有原生文件（PDF、音频、视频）单次请求最多 5 个、合计不超过 14MB（base64 后仍在 Gemini 内联 20MB 上限内）。文件一律以 base64 内嵌在请求体中，不使用各家 Files API。原生文件随提交它的那一轮发送，所属轮次的 `<documents>` 中保留文件名说明；路由故障转移时按新路由重新判断。PDF 上下文预算按每页 2000 token 偏高估算。

每条回复的「处理完成 → 文件上下文」按实际发出请求的路由展示每个文件的处理方式：直读（图片内容块）、原生（原生 PDF、音频、视频）、预算 / 全文（提取文本）、检索（RAG 片段）、不支持（模型或路由不支持该类型输入）、未纳入。路由故障转移后，展示会更新为新路由的决定。上下文规划中原生文件的来源类型为 `file_native`，提取文本为 `file_full`。

普通会话中，每个附件都随提交它的那一轮发送给模型：能全文注入的放全文，按问题检索的大文件和无法读取的文件只留一句说明，模型由此始终知道附件存在。按问题检索的文件如果本轮没有拿到任何片段、也无法回退全文，会在本轮的补充上下文中以 `<attachment_status>` 列出完整文件名、本轮/历史标记和检索结果（如 `rag_error`、`rag_timeout`、`rag_empty`、`rag_low_score`、`rag_no_match`），并提示模型不得仅凭文件名声称已读取内容。检索失败或超时时列出全部未取到内容的用户附件；未命中或部分命中时只列出本轮上传的附件，避免长对话中每轮重复。助手生成的文件不在此列。该状态只随本轮发送，不进入可缓存的提示词前缀，也不扩大文件访问范围。

MinerU 可在设置中选择处理的文件类型；云端 MinerU 支持 `.doc/.docx/.ppt/.pptx/.xls/.xlsx`，自部署 MinerU 支持 `.docx/.pptx/.xlsx`。

OCR 引擎配置由后台文件设置管理，当前支持 RapidOCR、Tesseract OCR、Paddle OCR、腾讯云 OCR、阿里云 OCR、Mistral OCR 与 LLM OCR。服务地址、鉴权密钥和超时时间按具体引擎配置。

用户文件存储配额由运行时设置 `storage:user_storage_quota_bytes` 管理。后台 `/admin/files` 页面中的 `storage:max_upload_file_bytes`、`storage:user_storage_quota_bytes`、`file:image_max_bytes`、`file:doc_max_bytes` 和 `file:file_full_context_max_bytes` 统一按 MB 输入，设置值在 API、数据库和运行时内部统一按字节保存与计算；值为 `0` 表示不限制。非零时，上传、分享克隆和文件复用链路都会按用户维度校验并同步最新配额。前端 `/files` 页支持单个删除和批量删除，后端会在删除后释放对应配额。

## 知识库

知识库是独立于文件管理页面的检索集合。后端按 `domain/knowledgebase -> application/knowledgebase -> repository.KnowledgeBaseRepository -> infra/persistence/postgres/knowledgebase -> transport/http/knowledgebase` 分层，用户与管理员接口统一使用 `/api/v1/knowledge-bases` 资源路径。知识库只关联文件对象，不复制文件内容；删除知识库时仅在用户明确选择后清理未被其他资源引用的文件。

## 模型能力与官方原生工具

模型能力 JSON 支持：

- `defaultOptions`：写入用户侧默认参数 JSON，并作为请求参数来源。
- `lockedOptionPaths`：声明不可由用户覆盖的参数路径；对应值仍从 `defaultOptions` 读取，后端发送前会恢复为管理员默认值。
- `optionControls`：定义用户参数配置对话框的可视化控件，不会单独传给上游。
- `nativeToolKeys`：定义当前模型允许的厂商官方原生工具，例如 OpenAI、xAI、Google 和 Anthropic 的原生搜索、代码执行或图片生成能力。
- `inputModalities`：覆盖 models.dev 目录中的输入模态，取值为 `text`、`image`、`pdf`、`audio`、`video`；用于纠正目录、关闭某类原生输入，或为第三方 OpenAI 兼容地址开启原生 PDF。
- `image.stream`：仅对图像类模型能力生效；未配置时保持默认流式，显式写 `false` 时关闭图像流式调用。

用户手写 `tools` 时，只有命中 `nativeToolKeys` 的官方原生工具会作为官方工具保留，工具子参数会随该工具透传；普通用户不能通过 JSON 自行启用未被管理员允许的 MCP Tool 或官方原生工具。MCP Tool 仍必须由管理员在工具页配置和启用。

## 模型熔断

模型与上游两级熔断默认关闭，可在后台模型管理页统一开启。旧版本的 `circuit_breaker.defaults` 设置没有 `enabled` 字段时同样按关闭处理，不需要逐个模型调整阈值。

关闭后，路由不会读取熔断状态，也不会因上游失败累计并触发自动熔断；HTTP 429 的路由级短期退避仍独立生效。退避优先采用上游 `Retry-After`，没有有效响应头时使用有上限的指数退避；同一上游的其他路由不会被连带暂停，成功请求会清除对应路由的累计退避。重新开启熔断前必须成功清理已有模型与上游熔断状态和失败计数；关闭后的清理由系统尽力执行。最近成功/失败健康元数据、API Key 轮询状态与限流状态不会被清理。

## 上游动态请求头

上游和路由的附加请求头支持动态变量模板。变量仅在真实会话生成请求中展开；模型列表、渠道探测、标题与标签生成、上下文压缩和媒体任务不会携带这些标识。

- `${DEEIX_CONVERSATION_ID}`：公开会话 ID，适合自建网关按会话关联日志、缓存和长期记忆。
- `${DEEIX_SESSION_ID}`：会话上下文键，适合需要独立会话亲和键的自建网关。
- `${DEEIX_REQUEST_ID}`：DEEIX 当前请求 ID，同一轮生成、工具调用和路由重试保持一致，适合关联完整请求链路。
- `${DEEIX_UPSTREAM_REQUEST_ID}`：每次上游 HTTP 请求单独生成的 UUID，适合要求请求级唯一标识的 Provider。

功能默认关闭。管理员可在目标上游或路由的附加请求头中显式配置；未配置的官方 Provider 不会收到额外动态标识：

```json
{
  "X-Conversation-Id": "${DEEIX_CONVERSATION_ID}",
  "X-Session-Id": "${DEEIX_SESSION_ID}",
  "X-Request-Id": "${DEEIX_REQUEST_ID}"
}
```

OpenAI 的 `X-Client-Request-Id` 要求每次请求使用唯一值，应配置为 `${DEEIX_UPSTREAM_REQUEST_ID}`，不要使用稳定的会话或链路标识。

部分 Codex 兼容中转站会把 Codex CLI 使用的会话头作为账号或缓存分片的亲和键。仅在中转站明确支持该约定时，可在目标路由（不要在官方 OpenAI 上游）配置：

```json
{
  "session-id": "${DEEIX_SESSION_ID}",
  "thread-id": "${DEEIX_CONVERSATION_ID}",
  "x-client-request-id": "${DEEIX_CONVERSATION_ID}"
}
```

其中 `session-id` 与 DEEIX 发送的 `prompt_cache_key` 使用同一个会话上下文键。该配置只提供中转站亲和提示，不能替代 `promptCache` 能力声明，也不应作为所有 OpenAI 兼容上游的全局默认值。

## OpenAI Prompt Cache

官方 OpenAI Responses 与 Chat Completions 请求会使用同一会话上下文键作为服务端受控的 `prompt_cache_key`，以保持跨轮缓存亲和；未启用显式模式时仍使用 OpenAI 默认的 implicit breakpoint 行为。兼容中转站默认不接收 OpenAI Prompt Cache 新字段；确认中转站支持后，需要在模型能力 JSON 中显式声明：

```json
{
  "promptCache": {
    "enabled": true
  }
}
```

官方 OpenAI 也可以用 `promptCache.enabled=false` 显式关闭。缓存策略完全由模型能力配置控制，用户消息请求中的同名 Options 会被忽略。启用显式缓存时，官方 OpenAI 默认发送消息块断点；兼容中转站必须再声明 `messageBreakpoints=true` 才会收到 `prompt_cache_breakpoint`。DEEIX 会把最后一条非空的前导 system 消息和每条非空历史 user 消息保留为断点；本轮 user、动态 RAG、本轮图片及其他当前轮上下文始终不标记。旧轮次断点必须继续保留，避免删除 marker 后改写后续缓存前缀；正常连续对话每轮只为上一轮 user 新增一个断点。OpenAI 每个请求最多创建 4 个新写入，并从最近 50 个对话断点中读取最长匹配前缀。该历史策略只作用于 explicit 模式，不改变仅使用稳定 `prompt_cache_key` 的 implicit 行为：

```json
{
  "promptCache": {
    "enabled": true,
    "mode": "explicit",
    "ttl": "30m",
    "messageBreakpoints": true
  }
}
```

若中转站接受顶层 `prompt_cache_options`，但拒绝消息内容中的 `prompt_cache_breakpoint`，省略 `messageBreakpoints` 或将其设为 `false`。此时 DEEIX 仍发送稳定的 `prompt_cache_key` 和显式缓存选项，由中转站选择缓存边界。

显式缓存当前只接受 `ttl=30m`。隐式缓存使用上游默认保留策略；DEEIX 不配置或透传保留策略。未声明能力的兼容中转站不会收到 `prompt_cache_key`、`prompt_cache_options` 或 `prompt_cache_breakpoint`。DEEIX 不再依赖上游错误文本执行无记忆缓存重试。

## MCP 工具

MCP 能力由后台工具设置管理：

- 后台配置 MCP Server，服务地址必填，可配置鉴权密钥与请求头。
- Server 创建后默认启用，可同步远端 MCP Tool。
- 工具可单独启停；用户在聊天输入区选择可用工具。
- 单次 run 支持最大 LLM 调用轮数、最大工具调用次数、并发数、超时和失败重试配置。
- 工具调用结果会进入消息处理轨迹，前端与“处理链路 / 思考链路”并列展示工具链路。

管理员可在 MCP Server 的请求头中配置签名用户上下文头：把某个请求头的值填为占位符 `${DEEIX_SIGNED_USER_CONTEXT}`，每次用户工具调用时该头会被替换为 HMAC-SHA256 签名的 token，签名密钥来自独立的 `MCP_USER_CONTEXT_SECRET`，默认有效期 5 分钟。MCP 服务端或外部网关可用同一 MCP 密钥校验，按用户隔离单租户 MCP 工具。工具同步时会忽略该占位符，不会把占位符原文发送给 MCP。启用了占位符但未配置签名密钥时，工具调用会失败并不会发送请求。未配置占位符的服务端不会收到任何额外请求头。

签名密钥对所有 MCP 服务端共用，token payload 因此除了用户身份还带有目标与调用标识，服务端应一并校验：

- `user_id`、`conversation_id`：当前用户与会话。
- `request_id`：一次用户触发的 run，同一 run 内多次工具调用共用，不能用作单次调用的幂等键。
- `aud`：管理员在 DEEIX 中注册的该服务端 BaseURL 原文。服务端与自身配置的注册地址做精确字符串比较即可，不要从请求的 Host 或路径推导；不匹配即为被重放到其他服务端的 token。
- `jti`：每次工具调用签发一次。DEEIX 对同一次调用的自动重试沿用同一 token，服务端在 `exp` 之前收到重复 `jti` 且 payload 相同时应视为幂等重试（返回首次结果或直接去重），而不是拒绝。
- `exp`：过期时间（Unix 秒）。

计费侧把一次用户触发的多轮 LLM + 工具调用视为一次 run 汇总统计。

官方原生工具按上游返回的调用次数生成独立服务项；是否计费和每次调用价格由管理员在计费设置中统一配置，价格填 `0` 表示不单独计费。工具返回内容产生的模型 token 仍按模型定价计算。OpenRouter 官方模型价格导入会忽略这类工具按次费用（例如 `web_search`），避免与原生工具计费重复；模型输入、输出、缓存和 token 阶梯价格仍按模型定价导入。

OpenRouter 快速配置只要求基础 `prompt`、`completion` 有效；无法映射的图片、音频、独立 1 小时缓存价格等附加字段会被忽略并提示，不阻断其余价格导入。`min_prompt_tokens` 的覆盖从超过阈值时生效；多个覆盖同时命中时，按原数组顺序逐字段覆盖，后出现的值优先。带时间条件的覆盖不会作为常驻 token 阶梯导入。

导入的缓存写入价格保留官方公布值，包括显式的 `0`。`cacheWritePriceBasis=direct` 表示直接按配置价格计费；Claude 导入使用 `anthropic_5m`，表示价格已包含 5 分钟缓存写入费用，原生 Anthropic 的 1 小时价格按该配置值的 `8/5` 计算，兼容协议直接使用配置值。此规则不导入独立的 `input_cache_write_1h` 价格。未指定基准的已有配置沿用原有协议倍率。基准随价格保存、编辑及 JSON 导入导出一起保留。

旧版官方价格目录缓存会触发刷新；上游不可用时仍返回基础价格，并标记旧缓存。旧缓存丢失覆盖顺序的阶梯、v3/v4 中经过换算而无法还原的 Claude 缓存写入价格会跳过并提示，刷新成功后恢复完整的可导入字段。

## 版本信息

`GET /api/v1/version` 是公开接口，返回当前版本、提交、构建时间和 `buildID`，用于前端定期检测新部署并提示用户刷新。该接口设置为 no-store，避免被 CDN 或浏览器长期缓存。

## 可观测性

后端日志保持 JSON 外层字段克制，业务上下文集中写入 `msg`，`/healthz` 不输出访问日志。生产环境 Gorm `record not found` 不作为错误日志输出。

OpenTelemetry Trace 为可选能力，当前覆盖：

- Gin HTTP 请求，跳过 `/healthz`
- PostgreSQL Gorm callback
- Redis 命令
- S3 Put/Open/Delete，其中 Open 覆盖完整 reader 生命周期
- 出站 HTTP：LLM、MCP、Embedding、OAuth/OIDC、GeoIP、文件提取/OCR
- 会话关键路径：发送、RAG 检索、LLM 生成、工具执行、持久化

Trace 不记录 prompt、文件内容、工具参数、API Key 或鉴权密钥。

## 可选文件处理服务

以下 Docker 命令在 `deploy/` 目录内执行：

Apache Tika：

```bash
docker compose -f services/tika/docker-compose.yml up -d
```

Tesseract OCR：

```bash
docker compose -f services/tesseract/docker-compose.yml up -d --build
```

Docling：

```bash
docker compose -f services/docling/docker-compose.yml up -d --build
```

RapidOCR：

```bash
docker build -t deeix-chat-rapidocr services/rapidocr
```

这些服务默认使用 `deeix-chat-network`。可先执行 `docker network create deeix-chat-network`，或先启动一次根目录 compose 创建基础网络。

## 常用命令

仓库根目录：

```bash
make api        # 运行
make lint       # Go + JS lint
make fmt
make test
make api-docs   # 重新生成 Swagger 与 TS 契约
```

`backend/Makefile` 保留 Go 专属目标（`build`、`run`、`swagger`、`tidy`），根目录的 `make` 会转发到它。

接口或 DTO 变更后必须执行：

```bash
make api-docs
```

该命令会调用根工作区的 `pnpm api:generate`，使用 `backend/go.mod` 中锁定的 `swag` 版本，并同时更新：

- `backend/docs/docs.go`
- `backend/docs/swagger.json`
- `backend/docs/swagger.yaml`
- `packages/api-contract/src/types.generated.ts`

这些文件全部由生成器维护，不允许手工修改。仅检查漂移时，在仓库根目录运行 `pnpm api:check`。

## 提交前验证

在 `backend/` 目录执行：

```bash
go build ./cmd/server
go test ./...
make lint
```

回到仓库根目录后执行 API 契约漂移检查：

```bash
pnpm api:check
```

`make lint` 依次检查 `gofmt`、生产代码中的 `any` 类型写法、应用层裸 `context.Background()`、
`go vet`、`staticcheck` 与 `deadcode`。静态检查工具版本由 `backend/go.mod` 锁定；现有例外和历史诊断分别记录在
`.lint-baseline/context-background.txt` 与 `.lint-baseline/staticcheck.txt`，新增项会失败，已移除项也会
提示同步下调对应基线，确保基线只能逐步下降。`deadcode` 当前采用零基线。
