# Host Panel（主机面板）

单台主机的状态和电源面板。每台主机各装一份，只管自己。

- **状态**：CPU、显卡、内存、硬盘、温度、网速、电池，以及最近 7 天的走势，可以放大到每 5 秒
- **网络**：各网卡的 IP、MAC、WiFi 信号、网关和 DNS，还可以切换 WiFi
- **详情**：机型、处理器、供电、风扇、固态硬盘温度等，读不到的不显示
- **电源**：关机、重启
- **设置**：中英文、配色、MQTT，以及 Dockge 和 Cockpit 的端口
- **MQTT**：把数据送到 MQTT 服务器，可以自动加入 Home Assistant
- **更新**：显示版本号，有新版本时可以在网页上更新

## 特点

- 适用于装了 Docker 的 Ubuntu 和 Raspberry Pi OS，包括 512 MB 内存的 Pi Zero 2 W。apt 和 snap 版的 Docker 都可以。
- 走势每 5 秒采集一次，存在 `data/history.db`（SQLite，不用另外装数据库），保留 7 天，约 3 MB。每分钟才写一次硬盘，减少 SD 卡磨损。正常关机、重启和更新前会先写完，突然断电最多丢 1 分钟。
- 关机和重启要先输入密码（默认是主机的 sudo 密码），再倒数 5 秒，不想等就按 Shut down now（立即关机）或 Reboot now（立即重启）。期间点取消、切到其他应用或锁屏都会取消。

## 快速开始

镜像已经编译好，支持 arm64、armv7（32 位 Pi OS）和 amd64，Docker 会自动选对的。镜像是公开的，不用登录。机器上只需要 `docker-compose.yml` 这一个文件。

1. 在 `docker-compose.yml` 里填允许打开面板的网段：

   ```yaml
   ALLOWED_NETWORKS: "192.168.0.0/24"
   ```

2. 运行 `docker compose up -d`。
3. 在这个网段的设备上打开 `http://<主机 IP>:9180`。关机等操作用主机的 sudo 密码，也可以[另外设一个](#密码)。

用 snap 装的 Docker（`snap list docker` 看得到）只能读取家目录里的文件，所以 `docker-compose.yml` 要放在家目录下面。日志里出现 `exec /host_panel: operation not permitted` 的话，删掉 `docker-compose.yml` 里的 `- no-new-privileges:true`，再运行 `docker compose up -d`。

## 更新

打开页面时会到 ghcr.io 查有没有新版本，最多 6 小时查一次，也可以按 Check for updates（检查更新）。有新版本时按 Update to x.y.z（更新到 x.y.z），输入密码，几秒后页面会自动刷新。

这等于在主机上运行下面的命令，所以也可以自己运行：

```bash
docker compose pull && docker compose up -d
```

- 主机要有 `docker compose`，面板也要用它启动（Dockge 也是）。
- 只更新镜像，不会改 `docker-compose.yml`。新版本需要新设置时，要自己加上。
- 新版本有问题时，把 `docker-compose.yml` 里的 `:latest` 改成旧的版本号，例如 `:1.0.0`，再运行 `docker compose up -d`。

## 谁可以打开

看状态不用密码，所以默认只有本机能打开。用 `ALLOWED_NETWORKS` 设置可以打开的网段，多个用逗号分隔，也可以只写一个 IP：

| 想从哪里打开 | 填什么 | 地址 |
|------|------|------|
| 家里的网络 | `192.168.0.0/24`（按自己的网段改） | `http://<主机 IP>:9180` |
| Tailscale | `100.64.0.0/10` | `http://<主机的 Tailscale IP>:9180` |
| 两边都要 | `192.168.0.0/24,100.64.0.0/10` | 以上两种 |
| Tailscale，要 HTTPS | 留空 | 见下面 |

不在网段里的设备会看到 403 和自己的 IP。

- **防火墙**：主机开了 ufw 的话，还要放行这个网段，例如 `sudo ufw allow from 192.168.0.0/24 to any port 9180 proto tcp`。
- **密码**：在家里的网络用 `http://` 打开时没有加密，输入的密码可能被同一个网络里的人看到。这样用的话最好另外设 `PANEL_PASSWORD`，不要输入 sudo 密码。Tailscale 的两种方式都有加密。
- **换 WiFi**：不要用主机的 WiFi IP 打开再换，因为 IP 可能会变，页面连不回来就会恢复原来的网络。

要用 HTTPS 的话，让 Tailscale 转发，每台机器运行一次：

```bash
sudo tailscale serve --bg --https=9443 http://127.0.0.1:9180
```

然后在 Tailscale 内打开 `https://<主机名>.<tailnet>.ts.net:9443`。证书只认名字，不能用 IP 打开。这种方式从本机转发进来，不受 `ALLOWED_NETWORKS` 限制，可以用 `ALLOWED_USERS` 限制账号。

## 密码

关机、重启、换 WiFi 和更新每次都要输入密码。连续输错 5 次，那台设备要等 1 分钟。

| `PANEL_PASSWORD` | 要输入的密码 |
|------|------|
| 留空（默认） | 主机 `sudo` 组里任何一个账号的密码。在主机上改了密码会马上生效 |
| 有设置 | 只认这个，sudo 密码不能用 |

- **sudo 密码**：就算 sudo 设成免密，也要输入账号的密码。账号都没有密码时（例如只用 SSH 密钥登录的云镜像），这些按钮不能用，要用 `sudo passwd <账号>` 设一个，或者设 `PANEL_PASSWORD`。
- **`PANEL_PASSWORD`**：至少 6 个字符，密码里有 `$` 要写成 `$$`，改完运行 `docker compose up -d`。它以明文保存在 compose 文件里，不要用和其他地方相同的密码。

## 走势

指到曲线上，竖线旁边是那个时间的数值，左边的大数字一直是现在的。

右上角选 1 小时、24 小时或 7 天，左右箭头前后移动。放大有两种方式，最细看到每 5 秒：

- 点一下曲线上的位置，再按 +。手机和电脑都可以。
- 用鼠标在曲线上拖选一段。

时间范围比较长时，线是平均值，上方的浅色是那段时间里的最高值。虚线是提醒的界线。

显卡能读到使用率才会显示：树莓派 4 和 5、AMD、Intel（用没有休眠的时间估算）。Pi Zero 2 W 和 NVIDIA 读不到。

## 设置页面

按右上角的齿轮打开，不用密码。配色和端口改完要按保存，内容在主机的 `data/settings.json`，所以每台设备看到的一样。

- **语言**：默认英文，可以切换成中文，马上生效。记在浏览器里，每台设备分开。
- **配色**：选一组预设，或者自己填主色和背景色。深色和浅色分开设。文字会看不清楚的颜色不能保存。
- **端口**：Dockge 和 Cockpit 的端口，留空就不显示链接。`LINKS` 里有同名的网址时只换端口，没有的话用打开面板的地址。

- **MQTT**：填服务器就开始发送，清空就停止，见下面。
- **电池**：接了 INA226 电压模块才需要打开，见下面。

旧的 `docker-compose.yml` 要在 `volumes` 里加上 `- ./data:/data` 才能保存。走势也存在这里，没有加的话重启后会消失。

## 电池

接了 INA226 的树莓派可以显示电池的电压和电量，走势和 MQTT 里也会有。默认关闭，没有接模块也不影响。

1. 主机启用 I2C：`sudo raspi-config nonint do_i2c 0`。只支持排针上的 `i2c-1`。
2. 1.6.0 以前的 `docker-compose.yml` 要加上下面的内容，再运行 `docker compose up -d`。在页面上按更新不会改这个文件。

   ```yaml
       volumes:
         # 加在原来的 volumes 最后
         - type: bind
           source: /dev
           target: /host/dev
           read_only: true
           bind:
             recursive: disabled
       # 只能打开 I2C，其他设备会被挡住
       device_cgroup_rules:
         - "c 89:* rw"
   ```

3. 在设置页面勾选 Read INA226（读取 INA226），选电池类型和串联节数，按保存。

- **校正**：用万用表量电池，把读数填进 Measured voltage（实测电压），会算出校正系数，再按保存。改回 1 就是不校正。
- **电量**：从电压估算，用最近 1 分钟的平均电压。充电时会偏高，负载大时会偏低。磷酸铁锂的电压很平，误差比较大。
- **充满和用完的电压**：留空用一般数值。充满后到不了 100% 的话，填充满时实际的电压；主机在某个电压就会断电的话，填在 0% 那一格。

只读电压，不改模块的设置，可以和其他读取程序一起用。设置保存在 `data/battery.json`。

## MQTT

在设置页面填服务器，例如 `192.168.0.10:1883`，要加密就写 `mqtts://主机名`。每 30 秒发送一次，下面的 `u5b` 是页面上显示的主机名称，可以改主题。多台主机送到同一个服务器时，主题要不一样。

| 主题 | 内容 |
|------|------|
| `host_panel/u5b/state` | 所有数据，JSON，例如 `{"cpu_percent":7,"temperature":52.1,…}` |
| `host_panel/u5b/status` | `online` 或 `offline`，断线时由服务器改成 `offline` |

勾选 Add to Home Assistant automatically（自动加入 Home Assistant）的话，Home Assistant 接了同一个 MQTT 服务器，就会自动出现这台主机。取消勾选会移除。

只会发送数据，不能用 MQTT 关机。密码保存在 `data/mqtt.json`，不会显示在页面上。打开设置不用密码，所以改服务器或用户名时要重新输入 MQTT 密码，避免被送到别的地方。

## 配置

除了网段，其他都可以不设。可以直接写在 `docker-compose.yml`，也可以把 `docker-compose.override.example.yml` 复制成 `docker-compose.override.yml`（已加入 `.gitignore`）再修改，`docker compose` 会自动合并。

| 变量 | 说明 |
|------|------|
| `ALLOWED_NETWORKS` | 可以直接打开的网段，见上面 |
| `PANEL_PASSWORD` | 关机、重启、换 WiFi 和更新要输入的密码，留空就用 sudo 密码，见上面 |
| `HOST_NAME` | 页面上显示的名称，默认用系统主机名 |
| `LINKS` | 跳转链接，例如 `Dockge=https://a:5001,Cockpit=https://a:9090` |
| `STOP_NOTE` | 关机会停掉的服务，显示在确认弹窗里 |
| `ALLOWED_USERS` | 用 Tailscale Serve 打开时，只允许这些账号，逗号分隔；不设置就不检查 |
| `DRY_RUN` | 设为 `1` 进入测试模式，按钮不会真的关机或重启 |
| `LISTEN` | 监听地址和端口。设了网段默认是 `0.0.0.0:9180`，没设是 `127.0.0.1:9180` |

## WiFi

有 WiFi 网卡的主机会出现 WiFi settings（WiFi 设置）按钮。程序会自动判断由谁管理：

| | NetworkManager | wpa_supplicant + netplan |
|---|---|---|
| 常见系统 | Raspberry Pi OS、Ubuntu 桌面版 | Ubuntu Server |
| 切换前 | 建立检查点 | 只临时切换，不改配置 |
| 确认后 | 保存在 NetworkManager | 写进 `/etc/netplan`，不影响有线网络 |
| 主机重启后 | 自动连回最近用的 WiFi | 在保存过的 WiFi 里挑一个，可能是旧的那个 |

页面能通过新网络重新连上主机才会保留，否则最多 2 分钟自动恢复原来的网络。所以切换时**不要关闭页面**。支持 WPA2、WPA3 个人版和没有密码的网络，不支持企业网络。不能设置固定 IP。

第一次使用时，最好人在主机旁边。

## 安全

- 能打开页面的人都能看到状态，知道密码的人才能关机、换 WiFi 和更新。网段只填自己信任的，不要用 Funnel 或端口转发放到公网。
- 程序只提供关机、重启、切换 WiFi 和更新自己，并会拒绝其他网页发来的请求。
- sudo 密码由主机自己的 `unix_chkpwd` 检查，面板不保存，也不会写进日志或命令行。
- WiFi 密码由系统保存（NetworkManager 或 netplan），不会写进日志。
- 容器能访问宿主机的 D-Bus 和 `/run`（包括 Docker），权限等于 root，不要在里面加其他程序。

## 开发（不用装 Go）

```bash
docker run --rm -v "$PWD":/src -w /src golang:1.26-alpine sh -c 'go vet ./app && go test ./app'
docker build -t ghcr.io/yhkor712/host_panel:latest . && docker compose up -d   # 在本机编译并运行
```

**每次修改都要改 `app/VERSION`**，面板靠它判断有没有新版本。上传到 `main` 后，GitHub 会自动测试、编译并更新镜像（见 `.github/workflows/image.yml`），版本号已经发布过的话会失败。改网页时不用每次编译：把 `app/static` 挂进容器，再用 `STATIC_DIR` 指向它，刷新页面就能看到。加上 `DRY_RUN: "1"` 就不会真的关机。

页面文字在代码里写英文，中文对照放在 `app/static/lang.js`，漏了的话测试会报错。后端返回给页面的文字用 `Text`，中英文写在一起。日志只用英文。

Pi Zero 内存小，不要在上面编译。镜像是公开的，不要把密码或私人地址写进代码。

## API

`panel_password` 是要输入的密码，没有设 `PANEL_PASSWORD` 时填 sudo 密码。出错时返回 `{"error":{"en":"…","zh":"…"}}`。

- `GET /api/status`：主机数据
- `GET /api/history?range=1h`：最近的走势，`range` 可以是 `10m`、`1h`、`6h`、`24h` 或 `7d`
- `GET /api/history?from=…&to=…`：某一段的走势，Unix 秒，最多 7 天
- `GET /api/network`：网卡、网关和 DNS
- `GET /api/info`：设置、跳转链接、弹窗说明、是否有关机权限、机型
- `GET /api/wifi`：附近的 WiFi 和切换进度
- `POST /api/wifi/scan`、`/api/wifi/connect`、`/api/wifi/confirm`：重新扫描、切换（要带 `panel_password`）、确认保留
- `POST /api/settings`：保存设置
- `GET /api/mqtt`、`POST /api/mqtt`：MQTT 的连接情况、保存设置，`password` 为 `null` 表示不改
- `GET /api/battery`、`POST /api/battery`：电池的设置和读数、保存设置
- `GET /api/update`、`POST /api/update/check`：有没有新版本、马上检查
- `POST /api/update`：`{"panel_password":"…"}`，开始更新
- `POST /api/check-password`：`{"panel_password":"…"}`，只检查密码
- `POST /api/power`：`{"action":"poweroff","panel_password":"…"}` 或 `reboot`，**会立即执行，没有倒数**
