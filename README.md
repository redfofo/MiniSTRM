# MiniSTRM

一个用于管理 115 网盘影视资源的小工具：可以把本地影片自动上传到 115 网盘、生成 Emby 可识别的 `.strm` 文件，并让 Emby 直接播放网盘里的影片，不用再把大文件留在本地硬盘里。

## 主要功能

- **115 账号管理**
  - 支持手机扫码登录、粘贴 Cookie 登录，也支持使用 115 开放平台授权。
  - 同一个账号可以同时保存两种登录方式，并按需选择优先使用哪一种；一种暂时不可用时会自动切换另一种。
  - 支持添加多个账号，区分主账号和子账号。

- **本地影片自动上传**
  - 指定本地文件夹后，会自动发现新放进来的影片，等文件复制或下载完成后再开始上传。
  - 可上传到 115 网盘（上传完成后可自动生成对应的 `.strm` 文件），也支持上传到 CloudDrive2。
  - 可同时添加多条监控规则，分别设置对应的网盘目录、要包含的文件类型、要忽略的文件，以及上传成功后是否删除本地文件。
  - 支持上传中断后继续上传、失败任务单独重试或一键批量重试。

- **生成 `.strm` 文件**
  - 可将 115 网盘里的指定目录按原来的文件夹结构生成到本地 `.strm` 目录，方便 Emby 刮削和展示。
  - 支持选择覆盖或跳过已存在的文件，也可以一键重写已有 `.strm` 文件里的播放地址。
  - 可设置最小文件大小和要识别的视频格式。

- **连接 Emby 直接播放**
  - 填写 Emby 地址后，通过 `8090` 端口访问 Emby 即可直接播放 115 网盘中的影片。
  - 支持多人同时观看同一部影片，临时产生的文件会在闲置一段时间后自动清理。
  - 可将指定的 Emby 用户绑定到 115 子账号，分别通过各自的账号观看。
  - 支持在 Emby 删除影片时，同步删除 115 网盘里对应的文件。

- **自动同步**
  - 支持按间隔自动同步网盘中的影片变化，也可以在管理界面随时手动触发全量同步。

- **网页管理界面**
  - 自带中文后台，支持浅色、深色和跟随系统三种外观。
  - 首页可查看当前正在播放的影片、同步与上传进度、CPU/内存/硬盘占用以及媒体库统计。
  - 可查看同步记录、上传任务、播放记录、已生成的媒体文件和实时运行日志，支持导出诊断日志。
  - 可在后台直接配置代理地址、刷新 Emby 媒体库、清理缓存和修改管理员密码，大部分规则保存后立即生效，无需重启。

## 使用 Docker Compose 部署

直接使用现成镜像 `ghcr.io/redfofo/ministrm:latest`（支持常见 x86 和 ARM 设备），无需自行构建。

### 1. 创建 `docker-compose.yml`

新建一个目录，在其中创建 `docker-compose.yml`：

```yaml
services:
  ministrm:
    image: ghcr.io/redfofo/ministrm:latest
    container_name: ministrm
    user: "1000:1000"
    restart: unless-stopped
    ports:
      - "3005:3005" # 网页管理界面与播放地址端口
      - "8090:8090" # Emby 播放端口
    environment:
      TZ: Asia/Shanghai
      CONFIG_DIR: /config
      STRM_DIR: /media
      UPLOAD_WATCH_DIR: /watch
      UPLOAD_REMOTE_PATH: /CloudMedia
      UPLOAD_GENERATE_STRM: "true"
      UPLOAD_DELETE_LOCAL: "false"
      EMBY_UPSTREAM: http://172.17.0.1:8096 # 改为你的 Emby 地址
      STRM_BASE_URL: http://你的设备IP:3005   # 改为播放设备能访问的地址
      SYNC_ENABLED: "false"
    volumes:
      - ./config:/config # 保存配置、账号和记录
      - ./media:/media   # 存放生成的 .strm 文件
      - ./watch:/watch   # 存放待上传的本地影片
```

> 说明：
> - 如果只需要用网页管理规则，可以先删掉 `UPLOAD_WATCH_DIR` 这一行，启动后再在后台添加。
> - 如遇到目录无法写入的问题，请确保当前用户对 `./config`、`./media`、`./watch` 有读写权限；也可将 `user: "1000:1000"` 改为你自己的用户 ID。
> - 如需固定版本，可把镜像标签 `latest` 换成发布页对应的版本号（例如 `ghcr.io/redfofo/ministrm:1.0.0`）。

### 2. 启动服务

```bash
docker compose up -d
```

### 3. 首次登录

1. 浏览器打开 `http://你的设备IP:3005`。
2. 默认用户名为 `admin`。
3. 首次启动的初始密码保存在 `./config/initial_admin_password` 文件中，查看方式：

   ```bash
   cat ./config/initial_admin_password
   ```

4. 登录后建议立即在「设置 → 外观与安全」中修改密码（至少 10 位）。

### 4. 快速开始使用

1. **添加 115 账号**：进入「115 账号」，扫码登录或填写 Cookie（也可使用开放平台授权）。
2. **填写 Emby 地址**：进入「设置 → Emby 与播放」，填写你的 Emby 地址和密钥。
3. **添加规则**：进入「上传与 STRM」，新建监控上传规则或 `.strm` 生成规则，选择对应目录即可。
4. **在 Emby 中观看**：让 Emby 扫描上面挂载的 `./media` 目录，播放器连接 `http://你的设备IP:8090` 即可直接观看。

### 5. 更新版本

```bash
docker compose pull && docker compose up -d
```

### 常用目录与端口说明

| 项目 | 默认值 | 用途 |
| --- | --- | --- |
| 端口 `3005` | `3005:3005` | 网页管理后台与 `.strm` 播放入口 |
| 端口 `8090` | `8090:8090` | 供 Emby 客户端连接观看的地址 |
| 目录 `/config` | `./config` | 配置、账号、历史记录和日志文件 |
| 目录 `/media` | `./media` | 生成的 `.strm` 文件存放目录 |
| 目录 `/watch` | `./watch` | 等待自动上传的本地影片目录 |

### 常用环境变量

大多数设置都可以在网页后台直接修改，以下是最常用的启动项：

| 变量 | 说明 |
| --- | --- |
| `TZ` | 时区，例如 `Asia/Shanghai` |
| `EMBY_UPSTREAM` | 你的 Emby 地址，例如 `http://192.168.1.10:8096` |
| `STRM_BASE_URL` | 写入 `.strm` 文件的访问地址，需保证播放器能够访问 |
| `UPLOAD_WATCH_DIR` | 默认监控上传的本地目录 |
| `UPLOAD_REMOTE_PATH` | 默认上传到 115 网盘的目标目录 |
| `UPLOAD_GENERATE_STRM` | 上传成功后是否自动生成 `.strm`（`true` / `false`） |
| `UPLOAD_DELETE_LOCAL` | 上传成功后是否删除本地文件（`true` / `false`） |
| `SYNC_ENABLED` | 是否开启后台定时同步（`true` / `false`） |
