# MiniSTRM

轻量级 Go 单二进制工具：**监控本地已整理好的文件上传至 115 → 生成 STRM → 内嵌 Emby 反向代理（替代 Caddy）并直链 302 转发播放**。

## 核心功能

- **115 双模式鉴权与优先回退策略**：支持 **Cookie** 与官方 **Open API（自定义 `AppID` + PKCE 扫码 + 自动刷新 `refresh_token`）**；同一账号可同时保存两套凭据，并支持按账号或按操作（上传/直链/文件读取）配置 `cookie`、`open`、`cookie_first`、`open_first` 策略
- **监控上传 + 秒传 + 断点续传**：`fsnotify` 目录监听 + 定时轮询兜底，写入稳定防抖，SHA1 秒传优先，未命中走阿里云 OSS 分片重试与断点续传
- **STRM 生成**：按相对路径精确生成 `.strm`（仅针对视频文件），原子写入，统一为 `/redirect/p/<pick_code>/<RFC3986编码文件名>` 极简直链格式
- **内嵌 Emby 代理（`:8090`）**：负责反向代理 Emby HTTP/WebSocket 并拦截播放会话事件；**`:3005`** 既是 Web 管理台也是直链 `/redirect` 解析入口
- **多端 / 多账号播放**：主账号并发自动副本 + 过期清理；子账号绑定 Emby 用户走 SHA1 秒传转存；403/404/410 自动刷新恢复
- **生活事件增量同步**（Cookie 模式）：支持 `web` → `android` HTTP 405 自动回退

## 快速启动

```bash
docker compose up -d --build
```

或本地直接构建：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ministrm ./cmd/ministrm
CONFIG_DIR=./config STRM_DIR=./media UPLOAD_WATCH_DIR=./watch UPLOAD_REMOTE_PATH=/CloudMedia \
  EMBY_UPSTREAM=http://127.0.0.1:8096 STRM_BASE_URL=http://127.0.0.1:3005 ./ministrm
```

首次启动会在 `CONFIG_DIR/initial_admin_password` 生成管理员初始密码（权限 `0600`）。

### 前端开发与构建

前端位于 `frontend/`（React 19 + Vite 8 + Tailwind CSS v4 + shadcn/ui `radix-nova` + Lucide + Motion + Sonner）：

```bash
cd frontend && npm install && npm run build
```

构建产物输出到 `static/react-app/`，本地启动 `./ministrm` 会自动识别并托管（也可显式指定 `STATIC_DIR`）。开发模式运行 `npm run dev`（端口 `5173`，自动代理 `/api` 与 `/health` 到 `http://127.0.0.1:3005`）。

## 常用环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `CONFIG_DIR` | `./config` | 配置、数据库、日志目录 |
| `DB_PATH` | `<CONFIG_DIR>/ministrm.db` | SQLite 数据库路径 |
| `STRM_DIR` | `/media` | STRM 输出根目录 |
| `PORT` | `3005` | Web 控制台、API 与直链 `/redirect` 解析端口 |
| `EMBY_PROXY_PORT` | `8090` | 内嵌 Emby 反向代理端口 |
| `EMBY_UPSTREAM` | 空 | Emby 上游地址（如 `http://127.0.0.1:8096`） |
| `STRM_BASE_URL` | `PUBLIC_URL` | 写入 `.strm` 的播放地址前缀 |
| `STRM_CONTENT_ENCODED` | `false` | 是否对 `filepath` 做 URL 编码 |
| `UPLOAD_WATCH_DIR` | 空 | 监控上传的本地目录 |
| `UPLOAD_REMOTE_PATH` | `/` | 对应的 115 目标目录 |
| `UPLOAD_GENERATE_STRM` | `true` | 上传成功后自动生成 `.strm` |
| `UPLOAD_DELETE_LOCAL` | `false` | 上传成功后是否删除本地源文件 |
| `UPLOAD_STABLE_SECONDS` | `10` | 文件大小/mtime 稳定判定时长 |
| `UPLOAD_POLL_SECONDS` | `30` | 挂载盘轮询兜底间隔 |
| `UPLOAD_WORKERS` | `2` | 上传并发数 |
| `SYNC_ENABLED` | `true` | 是否开启后台定时同步 |
| `PAN115_AUTH_STRATEGY` | `auto` | 全局 115 鉴权策略（`auto` / `cookie` / `open` / `cookie_first` / `open_first`） |
| `PAN115_UPLOAD_AUTH` | 空 | 上传操作策略覆盖（继承全局） |
| `PAN115_DOWNLOAD_AUTH` | 空 | 直链播放（`DownloadLink`）策略覆盖（继承全局） |
| `PAN115_FILE_AUTH` | 空 | 文件列表/同步/读取操作策略覆盖（继承全局） |
| `TRUSTED_PROXY_IPS` | 空 | 可信反向代理 IP/CIDR |

## 核心接口

- `GET /health`、`GET /api/health`
- `POST /api/auth/login`、`POST /api/auth/logout`、`POST /api/auth/password`、`GET /api/auth/status`
- `POST /api/accounts/open/start`（自定义 `app_id`）、`GET /api/accounts/open/{token}/image`、`GET /api/accounts/open/{token}/poll`
- `POST /api/accounts/qr/start`、`GET /api/accounts/qr/{token}/image`、`GET /api/accounts/qr/{token}/poll`
- `GET/POST /api/accounts`、`PUT/PATCH /api/accounts/{id}/strategy`、`GET/POST /api/emby-bindings`、`DELETE /api/emby-bindings/{embyUserID}`
- `GET /api/upload/jobs`、`POST /api/upload/jobs/{id}/retry`
- `GET /api/sync/status`、`POST /api/sync/run`
- `GET /api/playback/records`、`GET /api/logs/stream`、`GET /api/logs/download`
- `GET/HEAD /redirect/p/{pick_code}/{filename}`（统一极简直链格式）
