# Host Panel（主机面板）

单台主机的状态和电源面板。每台主机各装一份，只管自己。

- **状态**：CPU、内存、硬盘、温度、网速，以及 1 小时和 24 小时走势
- **网络**：各网卡的 IP、MAC、WiFi 信号、网关和 DNS，还可以切换 WiFi
- **详情**：机型、处理器、供电、风扇、固态硬盘温度等，读不到的不显示
- **电源**：关机、重启

## 特点

- 适用于装了 Docker 的 Ubuntu 和 Raspberry Pi OS，包括 512 MB 内存的 Pi Zero 2 W。
- 没有数据库，也不写硬盘。走势每分钟记一次，只放在内存里，重启后重新开始。
- 关机和重启要先确认，再倒数 10 秒。期间点取消、切到其他应用或锁屏都会取消。

## 快速开始

镜像已经编译好，支持 arm64、armv7（32 位 Pi OS）和 amd64，Docker 会自动选对的。机器上只需要 `docker-compose.yml` 这一个文件。

```bash
docker login ghcr.io -u yhkor712      # 镜像是私有的，每台机器登录一次
docker compose up -d
sudo tailscale serve --bg --https=9443 http://127.0.0.1:9180
```

登录时的密码要填 GitHub 令牌：在 GitHub 的 Settings → Developer settings → Personal access tokens (classic) 建立，只勾选 `read:packages`。

然后在 Tailscale 内打开 `https://<主机名>.<tailnet>.ts.net:9443`。证书只认名字，不能用 IP 打开。

更新到最新版：

```bash
docker compose pull && docker compose up -d
```

## 配置

都可以不设。要设的话，把 `docker-compose.override.example.yml` 复制成 `docker-compose.override.yml`（已加入 `.gitignore`）再修改，`docker compose` 会自动合并。

| 变量 | 说明 |
|------|------|
| `HOST_NAME` | 页面上显示的名称，默认用系统主机名 |
| `LINKS` | 跳转链接，例如 `Dockge=https://a:5001,Cockpit=https://a:9090` |
| `STOP_NOTE` | 关机会停掉的服务，显示在确认弹窗里 |
| `ALLOWED_USERS` | 只允许这些 Tailscale 账号，逗号分隔；不设置就不检查 |
| `DRY_RUN` | 设为 `1` 进入测试模式，按钮不会真的关机或重启 |
| `LISTEN` | 监听地址，默认 `127.0.0.1:9180` |

## WiFi

有 WiFi 网卡的主机会出现“设置 WiFi”按钮。程序会自动判断由谁管理：

| | NetworkManager | wpa_supplicant + netplan |
|---|---|---|
| 常见系统 | Raspberry Pi OS、Ubuntu 桌面版 | Ubuntu Server |
| 切换前 | 建立检查点 | 只临时切换，不改配置 |
| 确认后 | 保存在 NetworkManager | 写进 `/etc/netplan`，不影响有线网络 |
| 主机重启后 | 自动连回最近用的 WiFi | 在保存过的 WiFi 里挑一个，可能是旧的那个 |

页面能通过新网络重新连上主机才会保留，否则最多 2 分钟自动恢复原来的网络。所以切换时**不要关闭页面**。支持 WPA2、WPA3 个人版和没有密码的网络，不支持企业网络。不能设置固定 IP。

第一次使用时，最好人在主机旁边。

## 安全

- 没有登录。能打开页面的人就能关机和换 WiFi，所以只应通过 Tailscale Serve 开放，不要用 Funnel 或其他方式放到公网。
- 程序只提供关机、重启和切换 WiFi，并会拒绝其他网页发来的请求。
- WiFi 密码由系统保存（NetworkManager 或 netplan），不会写进日志。
- 容器能访问宿主机的 D-Bus 和 `/run`，权限接近 root，不要在里面加其他程序。

## 开发（不用装 Go）

```bash
docker run --rm -v "$PWD":/src -w /src golang:1.26-alpine sh -c 'go vet ./app && go test ./app'
docker build -t ghcr.io/yhkor712/host_panel:latest . && docker compose up -d   # 在本机编译并运行
```

上传到 `main` 后，GitHub 会自动测试、编译并更新镜像（见 `.github/workflows/image.yml`）。Pi Zero 内存小，不要在上面编译。

## API

- `GET /api/status`：主机数据
- `GET /api/history?range=1h`：走势，`range` 可以是 `1h` 或 `24h`
- `GET /api/network`：网卡、网关和 DNS
- `GET /api/info`：跳转链接、弹窗说明、是否有关机权限、机型
- `GET /api/wifi`：附近的 WiFi 和切换进度
- `POST /api/wifi/scan`、`/api/wifi/connect`、`/api/wifi/confirm`：重新扫描、切换、确认保留
- `POST /api/power`：`{"action":"poweroff"}` 或 `{"action":"reboot"}`，**会立即执行，没有倒数**
