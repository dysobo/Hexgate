# Hexgate AI 自动化部署与配置指南

> **文档定位**：本文档面向 AI Agent / 自动化运维脚本编写，提供 **零歧义、可直接执行** 的 Hexgate 部署流程、环境变量参考、`config.yaml` 完整 Schema、全量插件配置规范、管理 REST API / MCP 自动化配置方法与验收探针。
>
> **项目概述**：Hexgate 是自托管的多网盘 → Emby 播放与媒体自动化管理平台，采用 **纯内核（Caddy 302 网关 + Go 管理服务 + React 面板）+ 外置三域插件（网盘驱动 / 资源源 / 下载器）** 架构，通过 UDS（Unix Domain Socket）解耦通信。

---

## 1. 架构与关键防呆约束（AI 执行前必读）

### 1.1 运行时组件与端口

| 组件 | 默认端口 | 职责 | 备注 |
| --- | --- | --- | --- |
| `hexgate-server` | `2084` | Web 管理面板、REST API、SQLite 存储、调度器、插件宿主、OpenAPI/MCP | 环境变量 `SERVER_PORT` 可覆盖 |
| `caddy`（内嵌 `redir302`） | `2083` | 主 Emby 反向代理 + 302 媒体直连重定向网关 | Emby 客户端应连接此端口 |
| `caddy`（附加 Emby） | `2077`–`2082` | 附加 Emby 实例的独立 302 网关（按需自动生成） | 最多 6 个附加实例 |
| `caddy` Admin | `127.0.0.1:2019` | Caddy 本地热重载管理口 | 仅容器/本机内部使用，无需暴露公网 |
| 外置插件进程（13 个） | UDS Socket | 7 存储驱动 + 4 资源源 + 2 下载器 | 由 `hexgate-server` 自动发现并拉起 |

### 1.2 核心目录布局

容器内标准挂载点（宿主机本地运行则在项目根目录下对应目录）：

| 路径 | 用途 | 持久化要求 |
| --- | --- | --- |
| `/data` | `config.yaml`、`Caddyfile`、`hexgate.db`（SQLite）、`.jwt_secret`、`log/`、`run/`、`plugins/state/`、`site-configs/` | **必须持久化** |
| `/strm` | 生成的 `.strm` 及伴随元数据文件（字幕/NFO/海报） | **必须持久化并与 Emby 共享挂载** |
| `/media` | 本地媒体目录（供本地整理、文件管理器、上传监控使用） | 按需持久化 |
| `/data/plugins/{drivers,sources,downloaders}` | 用户自定义热插拔插件二进制目录 | 可选 |

### 1.3 AI 避坑铁律（CRITICAL）

1. **禁止手改 `data/Caddyfile`**：`hexgate-server` 启动及每次保存配置后都会自动重写 `data/Caddyfile` 并执行 `caddy reload`（仅当 `AUTO_GEN_CADDYFILE=false` 时容器启动不重写）。
2. **`PUT /api/config` 必须遵循 Read-Modify-Write + 乐观锁**：
   - 先调用 `GET /api/config` 获取完整 `data` 与 `revision`。
   - 仅修改需要变更的字段，然后原样提交完整 `data`（避免未传字段被零值覆盖），并在请求头携带 `X-Hexgate-Config-Revision: <revision>`（或请求体带 `revision` 字段）。若返回 `412 Precondition Failed`（`CONFIG_REVISION_CONFLICT`），需重新 `GET` 合并后再提交。
3. **115 账号与其它插件的配置入口不同**：
   - 115 网盘账号配置在 `config.yaml` 顶层的 `cookies`（Cookie 模式）与 `open_platform`（开放平台 OAuth 模式），**不要**通过 `/api/plugins/115/instances` 创建。
   - 其余存储（`webdav`/`openlist`/`123pan`/`alipan`/`cloud189`/`guangyapan`）、资源源（`pansou`/`tg`/`anime`/`pt`）、下载器（`qbittorrent`/`transmission`）统一配置在 `plugins.instances`，推荐通过 `/api/plugins/:id/instances` 接口增删改查。
4. **`system.host` 必须填写**：填宿主机/反代 IP 或域名（如 `192.168.1.10` 或 `media.example.com`，不带端口或路径）；否则 STRM 生成任务无法就绪。
5. **路径映射一致性**：
   - STRM 联动：`emby.hexgate_strm_path`（默认 `/strm`）是 Hexgate 看到的路径，`emby.emby_strm_path` 是 Emby 容器看到的对应路径。两者必须精确对应宿主机同一目录。
   - PT 硬链：`subscription.staging_dir` 应与下载器落盘目录处于宿主机同一文件系统（同盘硬链零拷贝）。若下载器容器路径与 Hexgate 路径不同，必须配置下载器插件的 `local_save_path` 或 `subscription.downloader_path_mappings`。
6. **源码编译与运行约束**：
   - 所有 `go build` / `go test` 命令必须加 `GOWORK=off`（内核与各插件按独立 `go.mod` 隔离）。
   - `cmd/server` 依赖 SQLite 需 `CGO_ENABLED=1`；`cmd/caddy` 与全部外置插件使用 `CGO_ENABLED=0`。
   - 原生运行 `hexgate-server` 时，当前工作目录下必须存在 `./frontend/dist`，否则 Web 管理页面返回 404。

---

## 2. 部署方式

### 方式 A：Docker Compose 部署（推荐，支持 `linux/amd64` 与 `linux/arm64`）

官方多架构镜像：
- 主源：`ghcr.io/qoo-330ml/hexgate:latest`
- 备用：`qoo330ml/hexgate:latest`

#### 1) 准备目录与 `docker-compose.yml`

```bash
mkdir -p hexgate/{data,strm,media}
cd hexgate
```

写入 `docker-compose.yml`：

```yaml
services:
  hexgate:
    image: ghcr.io/qoo-330ml/hexgate:latest
    container_name: hexgate
    restart: unless-stopped
    environment:
      - TZ=Asia/Shanghai
      # 可选：固定 JWT 密钥（不设则自动持久化至 /data/.jwt_secret）
      # - JWT_SECRET=请替换为至少32位随机字符串
      # 可选：日志级别 debug|info|warn|error，格式 console|json
      # - HEXGATE_LOG_LEVEL=info
      # - HEXGATE_LOG_FORMAT=console
    ports:
      - "2083:2083"   # 主 Emby 302 播放反代入口
      - "2084:2084"   # Web 管理面板 + REST API + MCP（默认 admin / admin123）
      # 如需配置附加 Emby 实例，按需放开 2077-2082：
      # - "2077-2082:2077-2082"
    volumes:
      - ./data:/data
      - ./strm:/strm
      - ./media:/media
      # 若配合 qBittorrent / Transmission 做 PT 自动订阅，挂载相同下载目录以支持同盘硬链：
      # - /path/to/downloads:/downloads
```

> **冷启动预置配置（可选）**：如果希望容器首次启动即带好配置，可在 `docker compose up -d` 之前直接将编辑好的配置文件写入 `./data/config.yaml`。若该文件不存在，容器入口脚本 `/entrypoint.sh` 会自动从内置模板 `/app/config.example.yaml` 初始化。

#### 2) 启动并验收

```bash
docker compose up -d
docker compose logs --tail=50 hexgate
```

#### 3) 健康检查（验证服务就绪）

```bash
# 1. 验证管理端口 HTTP 响应（返回 200）
curl -fsS -o /dev/null -w "%{http_code}\n" http://127.0.0.1:2084/

# 2. 验证默认账号登录并换取 JWT Token
TOKEN=$(curl -fsS -X POST http://127.0.0.1:2084/api/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"admin123"}' | jq -r '.token')
echo "JWT 获取成功: ${TOKEN:0:16}..."

# 3. 检查全部外置插件是否被自动发现
curl -fsS http://127.0.0.1:2084/api/plugins \
  -H "Authorization: Bearer $TOKEN" | jq '[.plugins[] | {id: .manifest.id, category: .manifest.category, running: .running}]'
```

预期：`plugins` 应包含 13 个插件（`115`, `123pan`, `alipan`, `cloud189`, `guangyapan`, `openlist`, `webdav`, `pansou`, `tg`, `anime`, `pt`, `qbittorrent`, `transmission`）。

---

### 方式 B：从源码构建 Docker 镜像

```bash
git clone <仓库地址> Hexgate && cd Hexgate
docker build -t ghcr.io/qoo-330ml/hexgate:latest .
docker compose up -d
```

> Dockerfile 多阶段构建依赖 `node:20-alpine`、`golang:1.26-bookworm` 与 `debian:bookworm-slim`，会自动编译前端、`caddy`、`hexgate-server` 及全部 13 个外置插件并打包进镜像。

---

### 方式 C：宿主机原生源码构建与运行（Linux / macOS）

#### 1) 环境要求
- Go `>= 1.26.11`（`go.mod` 要求 `go >= 1.26.0`，`toolchain go1.26.11`）
- Node.js `>= 20` 与 `npm`
- C 编译器与 SQLite 开发库（Linux：`build-essential libsqlite3-dev`；macOS：Xcode Command Line Tools）

#### 2) 编译与启动

```bash
# 1. 安装前端依赖（首次）
(cd frontend && npm ci)

# 2. 一键编译前端 + caddy + server + 全部 13 个外置插件（输出至 ./plugins/{drivers,sources,downloaders}/）
make build

# 3. 首次初始化配置并启动（若 data/config.yaml 不存在，make start 会从模板生成并提示后退出，再执行一次即可启动）
make start
# 若仅需不重新编译直接重启：
make start-no-build
# 停止全部进程：
make stop
```

#### 3) 独立发布包部署（纯内核 + 按需热插拔插件）

```bash
make package-release
# 产物位于 ./dist/：
#   hexgate-core-<os>-<arch>.tar.gz              （含 hexgate-server、caddy、frontend/dist、data/config.example.yaml）
#   hexgate-driver-<name>-<os>-<arch>.tar.gz     （解压放入 ./plugins/drivers/ 或 ./data/plugins/drivers/）
#   hexgate-source-<name>-<os>-<arch>.tar.gz     （解压放入 ./plugins/sources/ 或 ./data/plugins/sources/）
#   hexgate-downloader-<name>-<os>-<arch>.tar.gz （解压放入 ./plugins/downloaders/ 或 ./data/plugins/downloaders/）
```

部署步骤：解压 `hexgate-core` 到目标目录，将所需插件二进制放到 `plugins/{drivers,sources,downloaders}/`（或设置 `HEXGATE_PLUGIN_DIR`），执行：

```bash
./hexgate-server -generate-caddyfile -config ./data/config.yaml -out ./data/Caddyfile -log-dir ./data/log
CONFIG_PATH=./data/config.yaml SERVER_PORT=2084 ./hexgate-server &
./caddy run --config ./data/Caddyfile --adapter caddyfile &
```

---

## 3. 环境变量完整参考

| 环境变量 | 默认值 | 作用 |
| --- | --- | --- |
| `CONFIG_PATH` | `/data/config.yaml` | 主配置文件路径（优先级：`CONFIG_PATH` > `HEXGATE_CONFIG` > `CADDY_CONFIG`） |
| `HEXGATE_CONFIG` | `/data/config.yaml` | `entrypoint.sh` 与服务端读取的配置路径备选 |
| `CADDY_CONFIG` | `/data/config.yaml` | 兼容旧版的配置路径备选 |
| `CADDY_FILE` | `/data/Caddyfile` | 生成与加载的 Caddyfile 路径 |
| `AUTO_GEN_CADDYFILE` | `true`（非 `false` 即生效） | 设为 `false` 时容器启动不强制覆盖已有 Caddyfile |
| `CADDY_BIN` | 自动查找 `caddy` / `/usr/local/bin/caddy` / `./caddy` | 指定 `caddy` 可执行文件路径（供热重载使用） |
| `CADDY_LOG_DIR` | `/data/log` | Caddy 及服务端默认日志目录 |
| `SERVER_PORT` | `2084` | `hexgate-server` 监听端口 |
| `JWT_SECRET` | 自动生成并持久化到 `<config目录>/.jwt_secret` | 管理面板与 API 的 JWT HS256 签名密钥（建议 ≥ 32 字符） |
| `TZ` | `Asia/Shanghai` | 容器与定时任务时区 |
| `HEXGATE_PLUGIN_DIR` | 容器内默认 `/app/plugins/...:/data/plugins/...` | 冒号分隔的插件二进制扫描目录列表 |
| `HEXGATE_PLUGIN_RUN_DIR` | `<config目录>/run/plugins` | 插件 UDS Socket 存放目录 |
| `HEXGATE_PLUGIN_SOCKETS_FILE` | `<config目录>/run/plugin_sockets.json` | 供 Caddy 发现插件 Socket 的注册表文件 |
| `HEXGATE_PLUGIN_STATE_DIR` | `<config目录>/plugins/state` | 各插件持久化状态目录（如 OAuth Token 缓存、TG 历史索引、PT 自定义脚本） |
| `HEXGATE_LOG_FILE` | 容器内 `${LOG_DIR}/server.log` | 管理服务日志文件路径（留空仅输出 stdout） |
| `HEXGATE_LOG_LEVEL` | `info` | 日志级别：`debug` / `info` / `warn` / `error` |
| `HEXGATE_LOG_FORMAT` | `console` | 日志格式：`console` / `json` |
| `HEXGATE_LOG_MAX_SIZE_MB` | `50` | 单个日志文件轮转上限（MB） |
| `HEXGATE_LOG_MAX_BACKUPS` | `5` | 历史日志文件保留份数 |
| `HEXGATE_REDIR302_DEBUG` | `0` | 设为 `1` 开启 Caddy `redir302` 详细调试日志 |
| `HEXGATE_CLOUD_URL` | 空 | 可选：外部 IP 归属地云查询基址 |
| `HEXGATE_CLOUD_API_KEY` | 空 | 可选：外部 IP 归属地云查询密钥 |

---

## 4. 自动化配置方式（API / MCP / 文件）

AI 配置 Hexgate 有三种通道，**运行态优先使用通道 1（REST API）**，因为它会自动做格式校验、乐观锁保护并立即热重载 Caddy、插件、Cron 调度器与监控器。

### 4.1 通道 1：管理 REST API（推荐）

#### 步骤 1：登录获取 Bearer Token（有效期 7 天）

```bash
BASE_URL="http://127.0.0.1:2084"
TOKEN=$(curl -fsS -X POST "$BASE_URL/api/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"admin123"}' | jq -r '.token')
```

#### 步骤 2：安全修改主配置（Read-Modify-Write + Revision 乐观锁）

```bash
# 1. 拉取当前完整配置与版本号
RESP=$(curl -fsS "$BASE_URL/api/config" -H "Authorization: Bearer $TOKEN")
REV=$(echo "$RESP" | jq -r '.revision')

# 2. 用 jq 在现有配置上做局部修改（示例：修改管理员密码、system.host、emby、tmdb）
UPDATED=$(echo "$RESP" | jq '
  .data.admin.password = "NewStrongPass!2026" |
  .data.system.host = "192.168.1.10" |
  .data.emby.url = "http://192.168.1.10:8096" |
  .data.emby.api_key = "YOUR_EMBY_API_KEY" |
  .data.organizer.tmdb_api_key = "YOUR_TMDB_API_KEY"
')

# 3. 提交保存（自动触发热重载 + 重生成 Caddyfile）
curl -fsS -X PUT "$BASE_URL/api/config" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "X-Hexgate-Config-Revision: $REV" \
  -d "$(jq -n --argjson data "$UPDATED" --arg rev "$REV" '{data: $data, revision: $rev}')"
```

> **修改管理员密码后**：已签发的 JWT 仍有效直到过期，但下次登录需使用新密码。

#### 步骤 3：插件实例管理 API（存储驱动 / 资源源 / 下载器）

| 操作 | 方法与路径 | 说明 |
| --- | --- | --- |
| 列出全部插件及当前实例 | `GET /api/plugins?category=all\|storage\|source\|downloader` | 返回每个插件的 `manifest`（含字段 Schema）及已配置 `instances` |
| 新增插件实例 | `POST /api/plugins/:plugin_id/instances` | 请求体为 `PluginInstance` JSON，保存后自动热加载 |
| 更新插件实例 | `PUT /api/plugins/:plugin_id/instances/:instance_id` | 密钥字段留空或传掩码时自动保留原值 |
| 删除插件实例 | `DELETE /api/plugins/:plugin_id/instances/:instance_id` | 移除配置并停止实例 |
| 测试插件连通性 | `POST /api/plugins/:plugin_id/instances/test` | 请求体同 `PluginInstance`，可保存前先测连通性 |
| 诊断资源源/实例 | `POST /api/plugins/:plugin_id/instances/:instance_id/diagnose` | 执行深度诊断 |
| 触发扫码登录流 | `POST /api/plugins/:plugin_id/auth/:flow/start` | 适用于 `alipan`/`cloud189`/`guangyapan`/`tg` |
| 轮询扫码登录状态 | `GET /api/plugins/:plugin_id/auth/:flow/status?session_id=...` | 返回扫码结果并带回 Token |
| 执行插件动作 | `POST /api/plugins/:plugin_id/instances/:instance_id/actions/:action` | 如 `account_info`、`offline_download`、`list_channels` |

示例：新增并测试一个 qBittorrent 下载器实例：

```bash
# 先测试连通性
curl -fsS -X POST "$BASE_URL/api/plugins/qbittorrent/instances/test" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "主qB",
    "enabled": true,
    "base_url": "http://192.168.1.10:8080",
    "username": "admin",
    "password": "qb_password",
    "extra": {
      "default_save_path": "/downloads/hexgate",
      "local_save_path": "",
      "default_category": "hexgate"
    }
  }'

# 测试通过后保存实例
curl -fsS -X POST "$BASE_URL/api/plugins/qbittorrent/instances" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "id": "qbittorrent-main",
    "name": "主qB",
    "category": "downloader",
    "type": "qbittorrent",
    "enabled": true,
    "base_url": "http://192.168.1.10:8080",
    "username": "admin",
    "password": "qb_password",
    "extra": {
      "default_save_path": "/downloads/hexgate",
      "local_save_path": "",
      "default_category": "hexgate"
    }
  }'
```

### 4.2 通道 2：内置 OpenAPI 与 MCP 协议（原生 Agent 集成）

Hexgate 管理服务内置了 OpenAPI 3.0 描述和 JSON-RPC 2.0 MCP 端点（均需 `Authorization: Bearer <JWT>`）：
- OpenAPI Schema：`GET /api/openapi.json`
- MCP Endpoint：`POST /api/mcp`（支持 `initialize`、`tools/list`、`tools/call`）

内置 MCP 工具清单（16 个）：
- 只读查询：`system_overview`、`accounts_budget_status`、`tasks_list`、`organizer_records_list`、`organizer_tmdb_search`、`deletions_pending_list`、`subscriptions_health`、`subscriptions_list`、`subscriptions_detail`、`subscriptions_discover`、`downloaders_landing_health`
- 写入/触发：`deletions_pending_restore`、`share_transfer_execute`（需 `confirm: true`）、`strm_task_run`、`subscriptions_create`、`subscriptions_search_now`

### 4.3 通道 3：直接编辑 `data/config.yaml`（冷配置）

适用于容器尚未启动时预生成完整配置。若在服务运行中直接修改了 `data/config.yaml`，需重启容器或重启 `hexgate-server` + `caddy` 以重新生成 Caddyfile 并加载插件和调度器。

---

## 5. `config.yaml` 完整配置 Schema 详解

以下按顶层模块逐一列出全部字段（YAML 键名与 API JSON 键名完全一致）。

### 5.1 管理员与个人资料（`admin` / `profile`）

```yaml
admin:
  user: "admin"          # 管理员登录用户名
  password: "admin123"   # 管理员密码（部署后务必修改）

profile:
  display_name: "admin"
  email: ""
  avatar_url: "/avater.jpg"
  theme: "dark"          # dark | light
  ui_theme: "default"
```

### 5.2 系统全局设置（`system`）

```yaml
system:
  host: "192.168.1.10"          # 【必填】本机局域网 IP 或域名（不带协议和端口），用于生成 STRM 内直连 URL
  public_host: ""               # 可选：外网访问域名/地址（用于邀请链接、通知回调链接拼接）
  proxy: ""                     # 可选：全局代理，如 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080（TMDB、插件公网请求默认继承）
  webhook_api_key: ""           # 可选：外部公开接口密钥（用于 /api/emby/event 与 /api/share-transfer）
  shortcut_token: ""            # 可选：iOS 快捷指令令牌（用于 /api/shortcut/search 与 /api/shortcut/transfer）
```

> 可用 `POST /api/config/proxy/test`（`{"proxy":"http://..."}`）验证代理连通 TMDB 的延迟与状态码。

### 5.3 115 网盘账号配置（`cookies` & `open_platform`）

115 网盘同时支持 Cookie 驱动和开放平台 OAuth 驱动，由核心统一调度：

```yaml
cookies:
  cache_ttl: 1800               # 302 直链缓存秒数（默认 1800）
  sticky_ttl: 14400             # 同用户/IP 粘性绑定秒数（默认 14400）
  qps: 0.8                      # 普通 API 请求 QPS 限制（默认 0.8）
  download_qps: 1               # 获取下载直链 QPS 限制（默认 1）
  sign_in_enabled: true         # 是否开启每日自动签到
  transfer_mode: "on"           # 内部会归一化为 "on"
  instant_transfer_dir: "/Hexgate" # 秒传/转存默认工作目录
  coplay_copy_enabled: false    # 是否开启同播复制（多设备并发防风控）
  coplay_copy_dir: "同播复制缓存"
  coplay_session_ttl: 14400
  daily_budget: 0               # 可选：单账号每日 API 请求预算上限（0 表示不限）
  max_read_slots: 0             # 可选：并发读槽位上限
  main_cookies:                 # 主账号列表（用于 STRM、整理、主播放）
    - name: "主号1"
      enabled: true
      cookie: "UID=...; CID=...; SEID=...; KID=..."
  guest_cookies:                # 可选：小号/客账号池（用于负载均衡或绑定指定 Emby 用户）
    - name: "小号1"
      enabled: true
      cookie: "UID=...; CID=...; SEID=...; KID=..."
      load_balance_enabled: true        # 加入公共播放负载均衡
      guest_cleanup_enabled: true       # 自动按水位清理小号转存缓存
      guest_cleanup_low: 70             # 清理下限百分比（默认 70）
      guest_cleanup_high: 90            # 触发清理上限百分比（默认 90）
      personal_transfer_enabled: false  # 是否专供绑定用户个人转存播放
      bound_emby_users:                 # 可选：绑定指定 Emby 用户
        - id: "emby_user_id"
          name: "用户名"

open_platform:
  client_id: "100195135"        # 115 开放平台 AppID
  client_secret: ""             # 可选
  redirect_uri: ""              # 可选
  accounts:
    - name: "开放平台主号"
      enabled: true
      role: "admin"             # admin | guest（默认 admin）
      refresh_token: ""
      access_token: ""
      expires_in: 0
      token_obtained_at: 0
```

> **扫码获取 115 Cookie/Token API**：
> - Cookie 扫码：`GET /api/115/qrcode/token` → `GET /api/115/qrcode/status` → `POST /api/115/qrcode/result`
> - 开放平台扫码：`GET /api/115/open/qrcode/token` → `POST /api/115/open/qrcode/status` → `POST /api/115/open/qrcode/result`

### 5.4 外置插件实例配置（`plugins.instances`）

`plugins.instances` 是数组，每个元素为 `PluginInstance`：

```yaml
plugins:
  instances:
    - id: "唯一ID（如 openlist-main，留空自动生成）"
      name: "实例显示名（必填）"
      category: "storage"       # storage | source | downloader（留空按 type 自动推断）
      type: "openlist"          # 插件 ID，见下表
      enabled: true
      base_url: ""              # 服务地址（按插件要求填写）
      root_path: "/"            # 存储驱动远程根路径
      username: ""
      password: ""
      token: ""                 # API Token / Cookie / Session 等
      stream_mode: "auto"       # 存储驱动播放模式：auto | redirect | proxy
      insecure_tls: false       # 跳过 HTTPS 证书校验
      extra: {}                 # 插件专属扩展字段，见下方逐插件清单
      host_policy:              # 可选：核心统一限流与路由策略
        qps: 0                  # API QPS（0 使用插件默认）
        download_qps: 0         # 下载/直链 QPS
        min_interval_sec: 0     # 最小请求间隔秒数
        jitter_ratio: 0         # 随机抖动比例 [0, 1]
        max_concurrent: 0       # 最大并发数
        load_balance_enabled: false
        priority: 0
        role: ""
        bound_emby_users: []
```

#### A. 存储驱动插件（`category: "storage"`）

| `type` | 必填/核心字段 | `extra` 专属键名与说明 | 扫码流 ID |
| --- | --- | --- | --- |
| `webdav` | `base_url`、`root_path`、`username`/`password` 或 `token`、`stream_mode` | 无 | 无 |
| `openlist` | `base_url`（如 `http://127.0.0.1:5244`）、`root_path`、`token`（优先）或 `username`+`password`、`stream_mode` | 无 | 无 |
| `123pan` | `token`（静态 AccessToken）或 `extra.client_id`+`extra.client_secret`、`base_url`（默认官方）、`root_path`、`stream_mode` | `client_id`、`client_secret`、`root_folder_id`（默认 `0`）、`use_direct_link`（bool，优先直链空间） | 无 |
| `alipan` | `root_path`、`stream_mode`、`token`（可选静态） | `refresh_token`、`use_online_api`（bool，默认 `true`）、`api_url_address`（默认 `https://api.oplist.org/alicloud/renewapi`）、`alipan_type`（`default`\|`alipanTV`）、`client_id`、`client_secret`、`drive_type`（`resource`\|`backup`\|`default`）、`root_folder_id`（默认 `root`）、`remove_way`（`trash`\|`delete`）、`rapid_upload`（bool，默认 `true`） | `qrcode` |
| `cloud189` | `root_path`、`stream_mode` | `refresh_token`、`access_token`、`drive_type`（`personal`\|`family`）、`family_id`（家庭云留空自动探测）、`root_folder_id` | `qrcode` |
| `guangyapan` | `root_path`、`stream_mode` | `refresh_token`、`access_token`、`device_id`（留空自动生成）、`root_folder_id` | `device_oauth` |

> `115` 驱动插件由 `hexgate-driver-115` 提供，但账号配置直接读取顶层 `cookies` 和 `open_platform`，无需在 `plugins.instances` 重复填写。

#### B. 资源源插件（`category: "source"`）

| `type` | 必填/核心字段 | `extra` 专属键名与说明 | 扫码流 ID |
| --- | --- | --- | --- |
| `pansou` | `base_url`（自托管 PanSou 地址，不含 `/api/search`）、`token`（可选） | `cloud_types`（逗号分隔如 `115,quark,123,aliyun,magnet`）、`feed_keywords`（如 `4K,HDR`）、`proxy_url`（留空继承系统代理，`direct` 强制直连）、`timeout_sec`（默认 `20`） | 无 |
| `tg` | `token`（MTProto Session，公开频道可留空）、`base_url`（默认 `https://t.me/s`） | `channels`（**必填**，逗号/换行分隔频道用户名/邀请链/`-100...` ID）、`fetch_mode`（`auto`\|`web`\|`mtproto`）、`cloud_types`、`enable_history_index`（bool，默认 `true`）、`search_pages`（1–5，默认 `2`）、`enable_global_search`（bool）、`enable_realtime_monitor`（bool）、`realtime_scope`（`configured`\|`all_joined`）、`history_backfill_pages`（1–200）、`concurrency`（1–10，默认 `4`）、`api_id`（私密频道必填）、`api_hash`（私密频道必填）、`proxy_url`、`timeout_sec`（默认 `20`） | `qr_login` |
| `anime` | `base_url`（镜像域名，可选） | `site`（**必填**：`mikan`\|`nyaa`\|`dmhy`）、`custom_rss_url`、`subgroups`（白名单逗号分隔）、`exclude_keywords`（排除词逗号分隔）、`nyaa_category`（默认 `1_0`）、`nyaa_filter`（`0`\|`1`\|`2`）、`proxy_url`、`timeout_sec`（默认 `25`） | 无 |
| `pt` | `base_url`（内置站可留空）、`token`（NexusPHP 填 Cookie，M-Team 填 `x-api-key`） | `site_id`（**必填**，如 `hdsky`/`mteam`/`chdbits`，可调用 `GET /api/pt/sites/catalog` 查内置清单）、`driver`（`nexusphp`\|`mteam_api`\|`custom_script`）、`api_url`（API 站必填，如 `https://api.m-team.cc`）、`passkey`（留空可从 Cookie 自动提取）、`rss_url`（自定义筛选 RSS，优先级最高）、`feed_mode`（`auto`\|`rss_only`\|`web_only`）、`auto_confirm_announcement`（bool，默认 `true`）、`user_agent`、`site_config_yaml`、`proxy_url` | 无 |

#### C. 下载器插件（`category: "downloader"`）

| `type` | 必填/核心字段 | `extra` 专属键名与说明 |
| --- | --- | --- |
| `qbittorrent` | `base_url`（如 `http://192.168.1.10:8080`）、`username`、`password` | `default_save_path`（qB 视角下载目录，如 `/downloads/hexgate`）、`local_save_path`（Hexgate 容器对应路径，同路径留空）、`default_category`（默认 `hexgate`） |
| `transmission` | `base_url`（如 `http://192.168.1.10:9091/transmission/rpc`）、`username`、`password` | `default_save_path`（TR 视角下载目录）、`local_save_path`（Hexgate 对应路径，同路径留空） |

---

### 5.5 Emby 对接与媒体增强（`emby`）

```yaml
emby:
  url: "http://192.168.1.10:8096"       # 主 Emby 真实内网地址（Caddy 2083 端口将反代至此）
  api_key: "YOUR_EMBY_API_KEY"          # 主 Emby API Key（在 Emby 后台「API 密钥」生成）
  hexgate_strm_path: "/strm"            # Hexgate 看到的 STRM 根目录
  emby_strm_path: "/strm"               # Emby 看到的 STRM 根目录（两者映射到宿主机同一目录）
  playback_preheat_enabled: true        # 开启 PlaybackInfo / 下一集直链预热（默认 true）
  detail_preheat_enabled: true          # 开启详情页预热（默认 true）
  detail_preheat_delay_ms: 800          # 详情页预热防抖毫秒（100–30000，默认 800）
  delete_sync_enabled: false            # Emby 删除媒体时同步删除本地 .strm（需在 Emby 配置 Webhook 指向 http://<hexgate>:2084/api/emby/event?api_key=<webhook_api_key>）
  delete_remote_115_enabled: false      # 删除同步时是否连带删除远端云盘源文件（慎开）
  delayed_delete_enabled: false         # 开启延迟回收保护期（先入待删池，到期再删远端）
  delayed_delete_days: 7                # 延迟回收天数（默认 7）
  auto_delete_batch_limit_files: 50     # 单批自动删除文件数熔断上限（默认 50）
  auto_delete_batch_limit_gb: 200       # 单批自动删除容量熔断上限 GB（默认 200）
  event_notify_enabled: false           # 将 Emby Webhook 事件推送到 Hexgate 通知中心
  event_notify_events:
    - "playback.start"
    - "playback.pause"
    - "playback.resume"
    - "playback.stop"
    - "library.new"
    - "library.deleted"
    - "library.scan"
  additional_servers:                   # 可选：附加 Emby（仅做 302 反代，自动占用 2077–2082）
    - name: "副 Emby"
      enabled: false
      url: "http://192.168.1.11:8096"
      api_key: ""
      port: 2077                        # 可选：指定 2077–2082，留空按顺序分配
  media_segments:                       # 片头片尾跳过透明注入（/MediaSegments/{item_id}）
    enabled: true                       # 默认 true
    introdb_enabled: true               # 默认 true
    introdb_base_url: "https://api.introdb.app"
    todb_enabled: false                 # TheIntroDB 辅源
    todb_base_url: "https://api.theintrodb.org"
    todb_api_key: ""
    merge_chapters: false
```

### 5.6 Emby 播放风控与 IP 归属地（`emby_monitor` / `ip_location`）

```yaml
emby_monitor:
  enabled: false                        # 开启后台播放会话轮询风控
  check_interval: 10                    # 轮询间隔秒数（默认 10）
  alert_threshold: 2                    # 同账号并发不同 IP/网段触发阈值（默认 2）
  risk_action: "disable_user"           # 命中处置：audit | stop_session | disable_user
  whitelist: ["admin"]                  # 豁免 Emby 用户名列表
  ipv6_prefix_length: 64                # IPv6 网段聚合前缀（1–128，默认 64）
  concurrent_stream:                    # 同账号并发流数限制
    enabled: false
    max_streams: 1
    risk_action: "stop_session"         # audit | stop_session | disable_user
    cooldown_seconds: 60
  client_control:                       # 第三方播放器/客户端管控
    enabled: false
    risk_action: "audit"
    cooldown_seconds: 300
    rules:
      - name: "第三方播放器审计"
        enabled: true
        match: ["infuse", "vidhub", "kodi", "vlc"]

ip_location:
  use_geocache: false                   # false 使用内置 IP138 查询，true 使用 hiofd 本地库
  timeout: 10
  cache_ttl: 86400
```

### 5.7 STRM 生成与 115 生活事件增量同步（`strm`）

```yaml
strm:
  api_delay_ms: 2000                    # 扫描接口节流间隔毫秒（默认 2000）
  strm_exts:                            # 视为媒体文件生成 .strm 的扩展名
    - ".mkv"
    - ".mp4"
    - ".avi"
    - ".mov"
    - ".wmv"
    - ".webm"
    - ".m4v"
    - ".ts"
    - ".m2ts"
    - ".iso"
    - ".mp3"
    - ".flac"
    - ".wav"
    - ".aac"
    - ".ogg"
    - ".wma"
    - ".m4a"
    - ".ape"
    - ".opus"
    - ".alac"
    - ".dsf"
    - ".dff"
  metadata_exts:                        # 开启 download_metadata 时随 .strm 下载的伴随文件
    - ".ass"
    - ".srt"
    - ".ssa"
    - ".sub"
    - ".idx"
    - ".vtt"
    - ".nfo"
    - ".jpg"
    - ".jpeg"
    - ".png"
  life_events:                          # 115 生活事件增量游标轮询（近实时增量生成 STRM，无需全量扫盘）
    enabled: false
    poll_interval_seconds: 15           # 范围 5–3600，默认 15
    error_backoff_seconds: 30           # 范围 10–3600，默认 30
    init_mode: "latest"
  tasks:
    - name: "电影库"                    # 任务名称
      enabled: true
      driver_name: ""                   # 留空默认使用 115 主号；多网盘填 plugins.instances 中的 ID 或 Name
      path: "/媒体库/电影"              # 网盘源目录路径
      output_dir: "/strm/电影"          # 本地 STRM 输出目录（留空默认 /strm/<name>）
      strip_prefix: 0                   # 生成本地目录时剥离前几级远程路径
      mode: "skip"                      # skip（跳过已存在） | overwrite（覆盖重写）
      strm_format: "pickcode"           # pickcode（115 推荐，重命名不失效） | path（通用路径模式）
      media_type: "auto"                # auto | movie | tv
      redirect_port: 2083               # 主 Emby 用 2083；附加 Emby 填其 2077–2082 端口
      download_metadata: false          # 是否同步下载字幕/NFO/海报到本地
      schedule: true                    # 是否开启定时执行
      cron_expr: "0 */4 * * *"          # 标准 5 位 Cron 表达式
```

> 手动触发第 `index` 个（从 0 开始）STRM 任务：`POST /api/tasks/strm/{index}/run`。
> 就绪检查：`GET /api/tasks/strm/check`（若配置缺项会直接返回中文缺失原因列表）。

### 5.8 识别整理与二级分类（`organizer` / `movie` / `tv`）

```yaml
organizer:
  tmdb_api_key: ""                      # 【识别整理/订阅必填】TMDB v3 API Key
  language: "zh-CN"
  region: "CN"
  share_transfer:                       # 115 分享链接一键转存配置
    enabled: false
    save_path: "/待整理"                # 分享转存落盘目录
    auto_organize: true                 # 转存后自动触发整理
    auto_generate_strm: true            # 整理后自动生成 STRM
  tasks:
    - name: "云端自动整理"
      enabled: true
      task_type: "cloud"                # cloud（网盘内整理） | local（本地文件整理）
      local_mode: "copy"                # 仅 local 生效：copy | move | hardlink | symlink
      driver_name: ""                   # 留空默认 115，或填插件实例 ID/Name
      source_path: "/待整理"            # 待整理源目录
      movie_dest_path: "/媒体库/电影"   # 电影目标根目录
      tv_dest_path: "/媒体库/剧集"      # 剧集目标根目录
      auto_generate_strm: true          # 整理完自动触发关联 STRM 任务
      strm_task_index: 0                # 关联的 strm.tasks 索引（-1 表示不指定）
      schedule: true
      cron_expr: "*/10 * * * *"         # 默认每 10 分钟
      dry_run: false                    # true 为仅预演不实际移动/重命名
      min_video_size_mb: 100            # 忽略小于此大小（MB）的样片/广告视频
      movie_naming_fields: []           # 可选自定义命名字段
      tv_naming_fields: []
      metadata:                         # 仅 local 整理刮削用
        enabled: false
        nfo: true
        poster: true
        backdrop: true
        banner: false
        logo: false
        thumb: false
        disc: false
        fanart_api_key: ""

# 电影二级分类（按顺序从上到下匹配，空对象为兜底分类）
movie:
  动画电影:
    genre_ids: "16"
  华语电影:
    original_language: "zh,cn,bo,za"
  外语电影:

# 剧集二级分类（按顺序匹配，空对象为兜底分类）
tv:
  国漫:
    genre_ids: "16"
    origin_country: "CN,TW,HK"
  日番:
    genre_ids: "16"
    origin_country: "JP"
  纪录片:
    genre_ids: "99"
  儿童:
    genre_ids: "10762"
  综艺:
    genre_ids: "10764,10767"
  国产剧:
    origin_country: "CN,TW,HK"
  欧美剧:
    origin_country: "US,FR,GB,DE,ES,IT,NL,PT,RU,UK"
  日韩剧:
    origin_country: "JP,KP,KR,TH,IN,SG"
  未分类:
```

### 5.9 上传监控与文件管理器（`upload` / `file_manager`）

```yaml
upload:
  tasks:
    - name: "本地自动上传"
      enabled: false
      local_path: "/media/upload"       # 本地监控目录
      remote_path: "/待整理"            # 网盘目标目录
      conflict_mode: "skip"             # skip | overwrite
      driver_name: ""                   # 留空默认 115，或填插件实例 ID/Name
      cookie_name: ""                   # 可选：指定 115 账号名
      watch: true                       # 开启 fsnotify 实时监控上传
      rapid_upload: true                # 开启秒传尝试
      generate_strm: false              # 上传后是否触发 STRM
      strm_task_index: 0

file_manager:
  local_roots:                          # Web 文件管理器白名单本地目录
    - name: "媒体目录"
      path: "/media"
    - name: "STRM目录"
      path: "/strm"
```

### 5.10 Cloud-First + PT 自动订阅引擎（`subscription`）

```yaml
subscription:
  enabled: true
  scheduler_enabled: true               # 默认 true；显式设 false 才暂停后台订阅调度
  dry_run: false                        # true 仅演练匹配不实际转存/下载
  feed_poll_interval_minutes: 20        # 被动 Feed（RSS/TG）轮询间隔分钟（默认 20，最小 1）
  active_search_interval_minutes: 5     # 主动搜源间隔分钟（默认 5）
  search_groups_per_tick: 0             # 每轮主动搜源组数（0 为内置默认）
  movie_release_grace_days: 0           # 电影上映宽限天数
  cloud_offline_timeout_minutes: 0      # 云盘离线超时分钟
  share_watch_interval_minutes: 0       # 固定分享链接追更检查间隔
  share_auto_relink: false              # 分享失效自动换源
  staging_dir: "/downloads/hexgate/.staging" # PT 下载完成后的暂存硬链目录（务必与下载目录同盘）
  cleanup_staging_after_upload: true    # 上传云盘后自动清理暂存硬链
  default_downloader_id: "qbittorrent-main"  # 默认下载器插件实例 ID
  default_storage_id: ""                # 默认目标云盘实例 ID（留空用 115）
  default_delivery_order: []            # 可选：自定义投递优先级顺序
  stalled_minutes_before_replace: 0     # 卡死替换阈值（分钟）
  trial_min_bytes_growth: 0             # 试跑最小字节增长
  pt_search_mode: "initial_then_rss"    # initial_then_rss（默认）| rss_only | always_active
  pt_fallback_24h_enabled: false        # 24 小时 RSS 未命中时是否兜底主动搜索 PT
  pt_verify_rss_metadata: true          # 懒核验 RSS 缺失的 Free/H&R/做种数（默认 true）
  downloader_path_mappings:             # 当下载器与 Hexgate 路径不一致时填写
    - downloader_id: "qbittorrent-main"
      remote_prefix: "/downloads"       # 下载器视角路径前缀
      local_prefix: "/media/downloads"  # Hexgate 容器视角路径前缀
  seed_guard:                           # PT 保种防 H&R 守卫
    respect_hr: true
    min_seed_hours: 72
    min_seed_ratio: 1.0
    auto_delete_after_satisfied: false
  pt_cookie_sync:                       # PT Cookie 自动同步（CookieCloud / 浏览器扩展）
    cookiecloud_enabled: false
    cookiecloud_url: ""
    cookiecloud_uuid: ""
    cookiecloud_password: ""
    cookiecloud_interval_min: 60        # 15–1440，默认 60
    cookiecloud_auto_create: false
    cookiecloud_user_agent: ""
    extension_sync_token: ""            # 浏览器插件推送令牌（可调 POST /api/pt/cookie-sync/extension-token/rotate 生成）
    extension_auto_create: false
```

> 订阅引擎支持独立读写接口：`GET /api/subscriptions/settings` 与 `PUT /api/subscriptions/settings`，以及一键全链路体检：`GET /api/subscriptions/health` 和 `GET /api/downloaders/landing-health`。

### 5.11 通知中心（`notification`）

```yaml
notification:
  enabled: false
  type: "all"                           # all | 或特定通道策略
  events:                               # 订阅的通知事件类别
    - "playback"
    - "strm"
    - "organizer"
    - "upload"
    - "resource_subscriber"
    - "account"
    - "emby"
    - "system"
  email:
    enabled: false
    host: "smtp.example.com"
    port: "587"
    username: ""
    password: ""
    from: ""
  barks:
    - name: "iPhone Bark"
      enabled: false
      url: "https://api.day.app/YOUR_KEY/"
  webhooks:
    - name: "自定义 Webhook"
      enabled: false
      url: "https://example.com/hook"
      body: ""                          # 可选自定义 JSON 模板
  serverchans:
    - name: "Server酱"
      enabled: false
      sendkey: ""
      uid: ""
      tags: ""
      short: ""
  wechat_work_apps:                     # 企业微信应用（同时支持双向互动回调 /api/wechatwork/callback/:index）
    - name: "企微助手"
      enabled: false
      corp_id: ""
      agent_id: ""
      secret: ""
      proxy_url: ""                     # 可选企微反代地址
      token: ""                         # 接收消息回调 Token
      encoding_aes_key: ""              # 接收消息回调 EncodingAESKey
      admin_users: ""                   # 逗号分隔管理员企微 UserID
```

> 测试通知发送：`POST /api/notification/test`。

### 5.12 HexPool 互助池节点（`hexpool`，可选高级功能）

```yaml
hexpool:
  enabled: false
  pool_url: ""                          # 网关地址
  node_name: ""
  node_id: ""
  node_token: ""
  apply_secret: ""
  callback_url: ""
  callback_secret: ""
  # 共享范围自动锁定为 strm.tasks 中全部 115 路径（含已暂停任务），不可手工指定或排除
  auto_sync_interval_min: 360           # 默认 360 分钟（6 小时）；范围 15~10080 分钟
  assist_enabled: false
  assist_max_qps: 0.2
  assist_max_per_hour: 60
  assist_max_per_day: 300
  assist_max_concurrency: 2
  receive_driver: ""
  receive_dir: "/HexPool收件箱"
  auto_pipeline: false
```

---

## 6. AI 端到端部署与配置剧本（Playbooks）

### 剧本 1：最小可用（115 + Emby + STRM 302 直连播放）

按顺序执行以下 6 步，每步均可由脚本自动验证：

1. **启动容器**：按第 2 节方式 A 运行 `docker compose up -d`（确保 `./strm:/strm` 同时挂载给 Emby 容器）。
2. **登录拿 JWT**：`POST /api/login`（默认 `admin`/`admin123`）。
3. **一次性写入核心配置**（通过 `GET /api/config` → 修改 → `PUT /api/config` 带 `X-Hexgate-Config-Revision`）：
   - 修改 `admin.password` 为强密码
   - 填写 `system.host` 为宿主机/访问 IP 或域名
   - 填写 `cookies.main_cookies[0]`（`name`、`enabled: true`、`cookie`）
   - 填写 `emby.url`、`emby.api_key`、`emby.hexgate_strm_path`、`emby.emby_strm_path`
   - 在 `strm.tasks` 添加至少 1 条任务（`enabled: true`、`path`、`output_dir`、`redirect_port: 2083`）
4. **校验就绪状态**：
   ```bash
   curl -fsS "$BASE_URL/api/tasks/strm/check" -H "Authorization: Bearer $TOKEN"
   ```
   确认返回无缺失项。
5. **触发首次 STRM 生成并检查 Emby 同步**：
   ```bash
   curl -fsS -X POST "$BASE_URL/api/tasks/strm/0/run" -H "Authorization: Bearer $TOKEN"
   curl -fsS "$BASE_URL/api/tasks/strm/progress" -H "Authorization: Bearer $TOKEN"
   ```
6. **验证 Caddy 302 网关**：
   - Emby 媒体库添加 `/strm/<任务目录>` 并扫描。
   - Emby 客户端连接 `http://<system.host>:2083` 播放影片，查看 `./data/log/access.log` 确认返回 `302` 跳转至网盘 CDN。

---

### 剧本 2：接入非 115 网盘（如 123云盘 / OpenList / 阿里云盘 / WebDAV）

1. 通过 `POST /api/plugins/<type>/instances/test` 验证凭据连通性。
2. 通过 `POST /api/plugins/<type>/instances` 创建实例并记录其 `id`（例如 `openlist-nas`）。
3. 在 `strm.tasks`（或 `organizer.tasks`）中新增任务，将 `driver_name` 设为该实例的 `id`（`openlist-nas`），`strm_format` 设为 `"path"`。
4. 触发 `POST /api/tasks/strm/<index>/run` 并验证 `.strm` 文件生成与 2083 端口播放。

---

### 剧本 3：开启全自动追剧（识别整理 + 资源源 + 下载器 + 订阅引擎）

1. 在主配置填写 `organizer.tmdb_api_key`（如需访问外网，同时配置 `system.proxy` 并用 `POST /api/config/proxy/test` 验通），并配置至少一条 `organizer.tasks`（云端整理任务，关联 `strm_task_index`）。
2. 添加资源源插件（至少 1 个，推荐按 Cloud-First 顺序组合）：
   - 网盘源：`POST /api/plugins/pansou/instances` 和/或 `POST /api/plugins/tg/instances`
   - BT/PT 源：`POST /api/plugins/anime/instances` 和/或 `POST /api/plugins/pt/instances`
3. 若启用 BT/PT，添加下载器插件：`POST /api/plugins/qbittorrent/instances`（或 `transmission`），并确保下载目录已与 Hexgate 共享挂载。
4. 通过 `PUT /api/subscriptions/settings` 配置 `default_downloader_id`、`staging_dir`、`downloader_path_mappings`、`seed_guard`。
5. 运行全链路健康检查：
   ```bash
   curl -fsS "$BASE_URL/api/subscriptions/health" -H "Authorization: Bearer $TOKEN" | jq .
   curl -fsS "$BASE_URL/api/downloaders/landing-health" -H "Authorization: Bearer $TOKEN" | jq .
   ```
   确保返回中 TMDB、目标云盘、Emby 影子库、资源源、下载器落点与硬链检查全部健康。
6. 创建订阅验证：
   ```bash
   # 搜索 TMDB 条目
   curl -fsS "$BASE_URL/api/discover/search?query=沙丘&kind=movie" -H "Authorization: Bearer $TOKEN" | jq .
   # 创建订阅
   curl -fsS -X POST "$BASE_URL/api/subscriptions" \
     -H "Authorization: Bearer $TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"kind":"movie","tmdb_id":438631,"selection_mode":"smart"}'
   ```

---

## 7. 验收与排障快速检查表

| 检查项 | 命令 / 接口 | 正常判定 / 排查方向 |
| --- | --- | --- |
| 服务总览 | `GET /api/dashboard/overview` | 检查 115/Emby 就绪状态、定时任务统计 |
| STRM 就绪校验 | `GET /api/tasks/strm/check` | 缺失项为空；若报错按提示补全 `system.host` / 存储 / 任务 |
| 插件进程状态 | `GET /api/plugins` | 目标插件存在且可响应；缺失时查 `HEXGATE_PLUGIN_DIR` 权限与二进制架构 |
| 115 账号与预算 | `GET /api/accounts` | 确认账号在线且未进入 405 风控冷却 |
| 订阅全链路体检 | `GET /api/subscriptions/health` | 逐项检查 TMDB、云盘、Emby、资源源、下载器状态 |
| 下载器硬链落点 | `GET /api/downloaders/landing-health` | 确认 `local_prefix` 可读且与 `staging_dir` 同设备号（`st_dev` 一致） |
| 异常日志检索 | `GET /api/logs/anomalies` 或查看 `data/log/server.log`、`data/log/caddy.log`、`data/log/access.log` | 定位 302 跳转、鉴权、插件通信或 Emby 反代报错 |
| 配置冲突 (412) | `PUT /api/config` 返回 `CONFIG_REVISION_CONFLICT` | 重新 `GET /api/config` 取最新 `revision` 合并后重放 |
| Caddy 未生效 | 检查 `data/Caddyfile` 时间戳与 `data/log/caddy.log` | 确认 `CADDY_BIN` 可访问且 Caddy 2019 管理口运行中 |

---

## 8. 从现有 NAS / 已有容器自动提取信息与平滑迁移（AI 专用 SOP）

当目标 NAS 上已经运行了 Emby、旧版 302 工具（如 emby2Alist / Symedia / 115-strm / MediaLinker / OpenList）、MoviePilot、qBittorrent、PanSou、CookieCloud 等容器时，AI 应按本节 SOP **只读扫描提取信息 → 生成映射清单请用户确认 → 自动写入 Hexgate 并验证**。

### 8.1 安全与共存红线（MUST）

1. **只读探测，绝不破坏旧服务**：对现有 Emby、旧 302、MoviePilot、下载器容器只执行 `docker ps`、`docker inspect`、只读读取其挂载的配置文件/SQLite；**禁止**在未经用户明确同意前停止、删除或修改原有容器及其数据。
2. **端口冲突前置检查**：部署前先检查宿主机 `2083`、`2084` 是否被旧 302 或其它服务占用（`ss -tlnp` / `lsof -i :2083` / `docker ps --format '{{.Names}} {{.Ports}}'`）。若冲突，改用空余宿主机端口映射（例如 `2093:2083`、`2094:2084`），待验证通过后再切换。
3. **STRM 目录防误覆盖**：若 Emby 当前已在扫描旧工具生成的 STRM 目录，先确认用户要「直接复用同目录（`mode: skip`）」还是「新建独立目录（如 `/strm_hexgate`）并行测试」，切忌直接用 `overwrite` 覆盖旧目录。
4. **敏感凭据脱敏汇报**：从旧容器提取到的 115 Cookie、Emby API Key、TMDB Key、PT Cookie/Passkey、qB 密码、通知 Secret 等，直接写入 Hexgate 配置或通过本机 API 提交，向用户汇报时仅展示前后 4 位脱敏摘要与验证结果，**不要在对话中回显完整明文**。

### 8.2 NAS 容器盘点与信息提取命令

AI 可先执行只读盘点，识别宿主机上所有相关容器、网络、端口和卷挂载：

```bash
# 1. 列出所有运行中容器及端口映射
docker ps --format "table {{.Names}}\t{{.Image}}\t{{.Ports}}\t{{.Status}}"

# 2. 导出所有容器的挂载点与环境变量（用于定位配置文件路径、媒体目录、下载目录、STRM 目录）
docker inspect $(docker ps -q) --format '{{.Name}} | Net={{range $k,$v := .NetworkSettings.Networks}}{{$k}}({{$v.IPAddress}}) {{end}} | Mounts={{range .Mounts}}{{.Source}}->{{.Destination}} {{end}}'
```

### 8.3 常见旧容器 → Hexgate 配置映射表

AI 识别出宿主机上存在的容器后，按以下路径与字段提取信息并映射到 Hexgate：

| 信息类别 | 常见来源容器与配置位置（宿主机挂载目录） | 映射到 Hexgate 的目标配置 |
| --- | --- | --- |
| **Emby 地址、API Key、路径** | `emby` / `embyserver`：`docker inspect` 查端口与 `/strm`、`/media` 宿主机挂载；API Key 查 `<emby_config>/data/authentication.db`（`Tokens` 表）或旧 302/MoviePilot 里的 `EMBY_APIKEY` | `emby.url`、`emby.api_key`、`emby.hexgate_strm_path`、`emby.emby_strm_path`；`docker-compose.yml` 挂载同一宿主机 STRM 目录 |
| **115 Cookie / OpenToken** | MoviePilot (`config/app.env`、`user.db`)、Symedia/115-strm/p115strmhelper (`config.yaml`/`config.json`/`.env`)、OpenList/AList (`data/data.db`)、旧 302 工具配置 | `cookies.main_cookies[]`（Cookie 含 `UID/CID/SEID/KID`）或 `open_platform.accounts[]`（RefreshToken） |
| **STRM 任务配置** | 旧 STRM 工具配置（115-strm / Symedia / p115strmhelper / Auto_Symlink / CloudDrive2 规则）与 Emby 媒体库目录（`<emby_config>/root/default/`） | `strm.tasks[]`（`path` 网盘源目录、`output_dir` 本地输出目录、`driver_name`、`strm_format`、`redirect_port`、`cron_expr`） |
| **TMDB API Key 与代理** | MoviePilot (`app.env` 的 `TMDB_API_KEY`、`PROXY_HOST`)、旧整理工具配置、Emby/MetaTube/NAS 代理容器（Clash/Mihomo/v2rayA 端口） | `organizer.tmdb_api_key`、`system.proxy`（用 `POST /api/config/proxy/test` 验证） |
| **已有追剧/订阅（TMDB ID）** | MoviePilot `user.db`（`subscribe` 表中的 `tmdbid`、`type`、`season`）、Radarr/Sonarr 数据库、或用户手工提供的 TMDB ID 列表 | 部署完成后批量调用 `POST /api/subscriptions`（`{"kind":"movie|tv","tmdb_id":<id>,"selection_mode":"smart"}`）导入 |
| **PT 站点 & CookieCloud** | MoviePilot `user.db`（`site` 表：域名/Cookie/Passkey/RSS/UA）、`app.env`（`COOKIECLOUD_*`）、Prowlarr/Jackett 配置、CookieCloud 容器环境变量 | `plugins.instances[]`（`type: "pt"`, `extra.site_id`/`driver`/`passkey`/`rss_url`, `token` 填 Cookie 或 M-Team API Key）；CookieCloud 填入 `subscription.pt_cookie_sync` |
| **qBittorrent / Transmission** | `qbittorrent` / `transmission` 容器挂载（宿主机下载目录 ↔ 容器 `/downloads`）与 `qBittorrent.conf` / `settings.json`，或 MoviePilot 下载器表 | `plugins.instances[]`（`type: "qbittorrent"`/`"transmission"`，`base_url`/`username`/`password`/`extra.default_save_path`/`extra.local_save_path`）+ `subscription.default_downloader_id`、`subscription.staging_dir`、`subscription.downloader_path_mappings`；用 `GET /api/downloaders/landing-health` 验同盘硬链 |
| **TG 频道与 PanSou** | `pansou` 容器配置/环境变量（服务端口、Token、频道列表）、CloudSaver/旧搜索工具里的 TG 频道列表与 `api_id`/`api_hash` | `plugins.instances[]`（`type: "pansou"` 和/或 `type: "tg"`，`extra.channels`/`api_id`/`api_hash`/`proxy_url`） |
| **通知渠道** | MoviePilot (`user.db` 通知表 / `app.env` 的 `WECHAT_*`、`BARK_*`、`WEBHOOK_*`、`SERVERCHAN_*`、`SMTP_*`)、旧 302 通知配置 | `notification`（`wechat_work_apps`、`barks`、`webhooks`、`serverchans`、`email`），调用 `POST /api/notification/test` 验通 |
| **其他网盘（OpenList/WebDAV/123/阿里/天翼）** | OpenList/AList (`data/config.json`、`data.db`)、WebDAV 服务、旧挂载容器 | `plugins.instances[]` 对应 `type`（`openlist`/`webdav`/`123pan`/`alipan`/`cloud189`/`guangyapan`），用 `POST /api/plugins/:id/instances/test` 验通 |

### 8.4 推荐执行顺序（AI 迁移流水线）

1. **阶段 1 — 只读勘察与方案确认**：扫描容器 → 提取上述 10 类信息（敏感字段脱敏）→ 检查端口与路径映射（尤其确认 Emby STRM 路径与 qB 同盘硬链路径）→ 向用户输出「提取结果摘要 + 缺失项清单（如加密保存无法明文读取的 qB 密码或 115 扫码需求）+ 拟用端口与挂载方案」，获得确认后再执行写入。
2. **阶段 2 — 部署 Hexgate 容器**：根据勘察到的宿主机真实路径生成 `docker-compose.yml`（精准挂载 `./data:/data`、宿主机 STRM 目录到 `/strm`、媒体目录到 `/media`、下载器同盘目录到 `/downloads`），启动并验证 `2084` 管理口与 13 个插件就绪。
3. **阶段 3 — 自动写入配置并逐项验收**：
   - 登录拿 JWT → 修改管理员密码 → `PUT /api/config`（带 `X-Hexgate-Config-Revision`）写入 `system`、`cookies`/`open_platform`、`emby`、`strm`、`organizer`、`notification`、`subscription`。
   - 逐个调用 `/api/plugins/:id/instances/test` 与 `/api/plugins/:id/instances` 写入下载器、PT 站点、PanSou/TG 频道、其他网盘插件。
   - 若提取到了历史追剧 TMDB ID，批量调用 `POST /api/subscriptions` 导入。
4. **阶段 4 — 全链路体检并交付报告**：依次调用 `/api/tasks/strm/check`、`/api/subscriptions/health`、`/api/downloaders/landing-health`、`/api/notification/test`，汇总每项通过/失败状态，以及给 Emby 客户端切换的 302 接入地址（`http://<host>:2083` 或自定义端口）。

