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

镜像已经编译好，支持 arm64、armv7（32 位 Pi OS）和 amd64，Docker 会自动选对的。镜像是公开的，不用登录。机器上只需要 `docker-compose.yml` 这一个文件。

1. 在 `docker-compose.yml` 里填允许打开面板的网段：

   ```yaml
   ALLOWED_NETWORKS: "192.168.0.0/24"
   ```

2. 运行 `docker compose up -d`。
3. 在这个网段的设备上打开 `http://<主机 IP>:9180`。

更新到最新版：

```bash
docker compose pull && docker compose up -d
```

## 谁可以打开

面板没有登录，能打开的人就能关机，所以默认只有本机能打开。用 `ALLOWED_NETWORKS` 设置可以打开的网段，多个用逗号分隔，也可以只写一个 IP：

| 想从哪里打开 | 填什么 | 地址 |
|------|------|------|
| 家里的网络 | `192.168.0.0/24`（按自己的网段改） | `http://<主机 IP>:9180` |
| Tailscale | `100.64.0.0/10` | `http://<主机的 Tailscale IP>:9180` |
| 两边都要 | `192.168.0.0/24,100.64.0.0/10` | 以上两种 |
| Tailscale，要 HTTPS | 留空 | 见下面 |

不在网段里的设备会看到 403 和自己的 IP。

- **防火墙**：主机开了 ufw 的话，还要放行这个网段，例如 `sudo ufw allow from 192.168.0.0/24 to any port 9180 proto tcp`。
- **密码**：在家里的网络用 `http://` 打开时没有加密，换 WiFi 时填的密码可能被同一个网络里的人看到。Tailscale 的两种方式都有加密。
- **换 WiFi**：不要用主机的 WiFi IP 打开再换，因为 IP 可能会变，页面连不回来就会恢复原来的网络。

要用 HTTPS 的话，让 Tailscale 转发，每台机器运行一次：

```bash
sudo tailscale serve --bg --https=9443 http://127.0.0.1:9180
```

然后在 Tailscale 内打开 `https://<主机名>.<tailnet>.ts.net:9443`。证书只认名字，不能用 IP 打开。这种方式从本机转发进来，不受 `ALLOWED_NETWORKS` 限制，可以用 `ALLOWED_USERS` 限制账号。

## 配置

除了网段，其他都可以不设。可以直接写在 `docker-compose.yml`，也可以把 `docker-compose.override.example.yml` 复制成 `docker-compose.override.yml`（已加入 `.gitignore`）再修改，`docker compose` 会自动合并。

| 变量 | 说明 |
|------|------|
| `ALLOWED_NETWORKS` | 可以直接打开的网段，见上面 |
| `HOST_NAME` | 页面上显示的名称，默认用系统主机名 |
| `LINKS` | 跳转链接，例如 `Dockge=https://a:5001,Cockpit=https://a:9090` |
| `STOP_NOTE` | 关机会停掉的服务，显示在确认弹窗里 |
| `ALLOWED_USERS` | 用 Tailscale Serve 打开时，只允许这些账号，逗号分隔；不设置就不检查 |
| `DRY_RUN` | 设为 `1` 进入测试模式，按钮不会真的关机或重启 |
| `LISTEN` | 监听地址和端口。设了网段默认是 `0.0.0.0:9180`，没设是 `127.0.0.1:9180` |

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

- 没有登录。能打开页面的人就能关机和换 WiFi，所以网段只填自己信任的，不要用 Funnel 或端口转发放到公网。
- 程序只提供关机、重启和切换 WiFi，并会拒绝其他网页发来的请求。
- WiFi 密码由系统保存（NetworkManager 或 netplan），不会写进日志。
- 容器能访问宿主机的 D-Bus 和 `/run`，权限接近 root，不要在里面加其他程序。

## 开发（不用装 Go）

```bash
docker run --rm -v "$PWD":/src -w /src golang:1.26-alpine sh -c 'go vet ./app && go test ./app'
docker build -t ghcr.io/yhkor712/host_panel:latest . && docker compose up -d   # 在本机编译并运行
```

上传到 `main` 后，GitHub 会自动测试、编译并更新镜像（见 `.github/workflows/image.yml`）。Pi Zero 内存小，不要在上面编译。镜像是公开的，不要把密码或私人地址写进代码。

## API

- `GET /api/status`：主机数据
- `GET /api/history?range=1h`：走势，`range` 可以是 `1h` 或 `24h`
- `GET /api/network`：网卡、网关和 DNS
- `GET /api/info`：跳转链接、弹窗说明、是否有关机权限、机型
- `GET /api/wifi`：附近的 WiFi 和切换进度
- `POST /api/wifi/scan`、`/api/wifi/connect`、`/api/wifi/confirm`：重新扫描、切换、确认保留
- `POST /api/power`：`{"action":"poweroff"}` 或 `{"action":"reboot"}`，**会立即执行，没有倒数**
