# Host Panel（主机面板）

单台主机的状态和电源面板：看 CPU、内存、硬盘、温度，关机、重启。每台主机各装一份，只管自己。

- 适用于装了 Docker 的 Ubuntu 和 Raspberry Pi OS，包括 512 MB 内存的 Pi Zero 2 W。
- 没有数据库，也没有后台任务，只在页面打开时读取数据。
- 关机和重启要先确认，再倒数 10 秒。期间点取消、切到其他应用或锁屏都会取消。

## 快速开始

```bash
cp docker-compose.override.example.yml docker-compose.override.yml   # 按本机情况修改
docker compose up -d --build
tailscale serve --bg --https=9443 http://127.0.0.1:9180
```

然后在 Tailscale 内打开 `https://<主机名>.<tailnet>.ts.net:9443`。证书只认名字，不能用 IP 打开。

## 配置

本机专用配置放在 `docker-compose.override.yml`（已加入 `.gitignore`），`docker compose` 会自动合并。

| 变量 | 说明 |
|------|------|
| `HOST_NAME` | 页面上显示的名称，默认用系统主机名 |
| `LINKS` | 跳转链接，例如 `Dockge=https://a:5001,Cockpit=https://a:9090` |
| `STOP_NOTE` | 关机会停掉的服务，显示在确认弹窗里 |
| `ALLOWED_USERS` | 只允许这些 Tailscale 账号，逗号分隔；不设置就不检查 |
| `DRY_RUN` | 设为 `1` 进入测试模式，按钮不会真的关机或重启 |
| `LISTEN` | 监听地址，默认 `127.0.0.1:9180` |

## 安装到 Pi Zero

Zero 内存小，不要在上面编译。先在性能较好的机器上编好镜像文件：

```bash
mkdir -p dist
docker buildx build --platform linux/arm64  -t host_panel:latest --output type=docker,dest=dist/host_panel-arm64.tar .
docker buildx build --platform linux/arm/v7 -t host_panel:latest --output type=docker,dest=dist/host_panel-armv7.tar .
```

在 Zero 上运行 `dpkg --print-architecture`：显示 `arm64` 用第一个文件，`armhf` 用第二个。把镜像文件、`docker-compose.yml` 和 `docker-compose.override.example.yml` 复制到 Zero 的同一个文件夹，然后在那里运行：

```bash
docker load -i host_panel-arm64.tar
cp docker-compose.override.example.yml docker-compose.override.yml   # 按 Zero 的情况修改
docker compose up -d --no-build
sudo tailscale serve --bg --https=9443 http://127.0.0.1:9180
```

## 安全

- 没有登录。能打开页面的人就能关机，所以只应通过 Tailscale Serve 开放，不要用 Funnel 或其他方式放到公网。
- 程序只提供关机和重启两个动作，并会拒绝其他网页发来的请求。
- 容器能访问宿主机的 D-Bus 和 `/run`，权限接近 root，不要在里面加其他程序。

## 开发（不用装 Go）

```bash
docker run --rm -v "$PWD":/src -w /src golang:1.26-alpine sh -c 'go vet ./app && go test ./app'
```

## API

- `GET /api/status`：主机数据
- `GET /api/info`：跳转链接、弹窗说明、是否有关机权限
- `POST /api/power`：`{"action":"poweroff"}` 或 `{"action":"reboot"}`，**会立即执行，没有倒数**
