package main

import (
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakePower struct {
	done []string
	err  error
}

func (f *fakePower) Can(string) error { return f.err }

func (f *fakePower) Do(action string) error {
	if f.err != nil {
		return f.err
	}
	f.done = append(f.done, action)
	return nil
}

type fakeWiFi struct {
	connected []WiFiRequest
	err       error
}

func (f *fakeWiFi) State() WiFiState { return WiFiState{Available: true} }
func (f *fakeWiFi) Scan() error      { return f.err }
func (f *fakeWiFi) Confirm() error   { return f.err }
func (f *fakeWiFi) Connect(r WiFiRequest) error {
	f.connected = append(f.connected, r)
	return f.err
}

func request(t *testing.T, cfg Config, power Power, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	s := &server{cfg: cfg, monitor: newMonitor(t.TempDir()), history: &History{}, power: power, wifi: &fakeWiFi{}}
	r := httptest.NewRequest(method, "https://panel.test"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1234" // 和 Tailscale Serve 转发进来时一样
	for k, v := range headers {
		switch k {
		case "RemoteAddr":
			r.RemoteAddr = v
		case "Host":
			r.Host = v
		default:
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	return w
}

func TestPowerRequests(t *testing.T) {
	const json = "application/json"
	cases := []struct {
		name, method, body string
		headers            map[string]string
		code               int
		done               string
	}{
		{"关机", "POST", `{"action":"poweroff"}`, map[string]string{"Content-Type": json, "Sec-Fetch-Site": "same-origin"}, 202, "poweroff"},
		{"重启", "POST", `{"action":"reboot"}`, map[string]string{"Content-Type": json}, 202, "reboot"},
		{"其他网站", "POST", `{"action":"poweroff"}`, map[string]string{"Content-Type": json, "Sec-Fetch-Site": "cross-site"}, 403, ""},
		{"同主机的其他端口", "POST", `{"action":"poweroff"}`, map[string]string{"Content-Type": json, "Sec-Fetch-Site": "same-site"}, 403, ""},
		{"旧浏览器的跨站请求", "POST", `{"action":"poweroff"}`, map[string]string{"Content-Type": json, "Origin": "https://evil.test"}, 403, ""},
		{"表单提交", "POST", `{"action":"poweroff"}`, map[string]string{"Content-Type": "text/plain"}, 415, ""},
		{"未知动作", "POST", `{"action":"halt"}`, map[string]string{"Content-Type": json}, 400, ""},
		{"空内容", "POST", ``, map[string]string{"Content-Type": json}, 400, ""},
		{"用 GET", "GET", ``, nil, 405, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			power := &fakePower{}
			w := request(t, Config{}, power, c.method, "/api/power", c.body, c.headers)
			if w.Code != c.code {
				t.Errorf("状态码 %d，应为 %d：%s", w.Code, c.code, w.Body)
			}
			if got := strings.Join(power.done, ","); got != c.done {
				t.Errorf("执行了 %q，应为 %q", got, c.done)
			}
		})
	}
}

func TestPowerFailureIsReported(t *testing.T) {
	w := request(t, Config{}, &fakePower{err: errors.New("没有权限")}, "POST", "/api/power",
		`{"action":"reboot"}`, map[string]string{"Content-Type": "application/json"})
	if w.Code != 500 || !strings.Contains(w.Body.String(), "没有权限") {
		t.Errorf("得到 %d %s", w.Code, w.Body)
	}
}

func TestAllowedUsers(t *testing.T) {
	cfg := Config{AllowedUsers: map[string]bool{"me@example.com": true}}
	for user, code := range map[string]int{"": 403, "other@example.com": 403, "Me@Example.com": 200} {
		for _, path := range []string{"/", "/api/info", "/static/app.js"} {
			w := request(t, cfg, &fakePower{}, "GET", path, "", map[string]string{"Tailscale-User-Login": user})
			if w.Code != code {
				t.Errorf("%q 打开 %s：%d，应为 %d", user, path, w.Code, code)
			}
		}
	}
	if w := request(t, cfg, &fakePower{}, "GET", "/healthz", "", nil); w.Code != http.StatusNoContent {
		t.Errorf("健康检查 %d", w.Code)
	}
}

func TestAllowedNetworks(t *testing.T) {
	cfg, err := loadConfig(func(k string) string {
		return map[string]string{
			"ALLOWED_NETWORKS": "192.168.0.80/24, 100.64.0.0/10,10.1.2.3,fd7a:115c:a1e0::/48",
			"ALLOWED_USERS":    "me@example.com",
		}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	const me = "me@example.com"
	for _, c := range []struct {
		name, from, host, user string
		code                   int
	}{
		{"局域网", "192.168.0.23:5000", "192.168.0.80:9180", "", 200},
		{"Tailscale 直接打开", "100.100.1.9:5000", "100.100.1.25:9180", "", 200},
		{"IPv6", "[fd7a:115c:a1e0::1]:5000", "[fd7a:115c:a1e0::2]:9180", "", 200},
		{"IPv4 写成 IPv6", "[::ffff:192.168.0.23]:5000", "u5b:9180", "", 200},
		{"单一 IP", "10.1.2.3:5000", "pi.local:9180", "", 200},
		{"单一 IP 旁边的", "10.1.2.4:5000", "pi.local:9180", "", 403},
		{"其他网段", "192.168.1.23:5000", "192.168.0.80:9180", "", 403},
		{"外网", "203.0.113.5:5000", "192.168.0.80:9180", "", 403},
		{"其他网段冒充账号", "192.168.1.23:5000", "192.168.0.80:9180", me, 403},
		{"域名指向内网 IP", "192.168.0.23:5000", "evil.example:9180", "", 403},
		{"假装是本机名称", "192.168.0.23:5000", "ts.net.evil.example", "", 403},
		{"没有 Host", "192.168.0.23:5000", "", "", 403},
		{"看不懂的来源", "???", "192.168.0.80:9180", me, 403},
		{"本机转发，账号对", "127.0.0.1:5000", "u5b.example.ts.net:9443", me, 200},
		{"本机转发，账号不对", "127.0.0.1:5000", "u5b.example.ts.net:9443", "other@example.com", 403},
	} {
		headers := map[string]string{"RemoteAddr": c.from, "Host": c.host, "Tailscale-User-Login": c.user, "X-Forwarded-For": "127.0.0.1", "Content-Type": "application/json"}
		if w := request(t, cfg, &fakePower{}, "GET", "/", "", headers); w.Code != c.code {
			t.Errorf("%s 打开页面：%d，应为 %d", c.name, w.Code, c.code)
		}
		power, code := &fakePower{}, c.code
		if code == 200 {
			code = 202
		}
		w := request(t, cfg, power, "POST", "/api/power", `{"action":"poweroff"}`, headers)
		if w.Code != code || (len(power.done) > 0) != (c.code == 200) {
			t.Errorf("%s 关机：%d %v，应为 %d", c.name, w.Code, power.done, code)
		}
	}
	// 没有设置网段时，直接连进来的都不行
	if w := request(t, Config{}, &fakePower{}, "GET", "/", "", map[string]string{"RemoteAddr": "192.168.0.23:5000", "Host": "192.168.0.80"}); w.Code != 403 {
		t.Errorf("没有设置网段：%d", w.Code)
	}
}

func TestListen(t *testing.T) {
	for _, c := range []struct{ listen, networks, want, local string }{
		{"", "", "127.0.0.1:9180", "127.0.0.1:9180"},
		{"", "192.168.0.0/24", ":9180", "127.0.0.1:9180"},
		{"0.0.0.0:8000", "192.168.0.0/24", "0.0.0.0:8000", "127.0.0.1:8000"},
		{"[::]:8000", "192.168.0.0/24", "[::]:8000", "127.0.0.1:8000"},
		{"192.168.0.80:9180", "192.168.0.0/24", "192.168.0.80:9180", "192.168.0.80:9180"},
		{"127.0.0.1:8000", "", "127.0.0.1:8000", "127.0.0.1:8000"},
		// 对外监听却没有设置网段，或者写错，都不能启动
		{"0.0.0.0:9180", "", "", ""},
		{":9180", " , ", "", ""},
		{"192.168.0.80:9180", "", "", ""},
		{"9180", "192.168.0.0/24", "", ""},
		{"", "192.168.0.0/33", "", ""},
		{"", "192.168.0", "", ""},
		{"", "192.168.0.0/24 100.64.0.0/10", "", ""},
	} {
		cfg, err := loadConfig(func(k string) string {
			return map[string]string{"LISTEN": c.listen, "ALLOWED_NETWORKS": c.networks}[k]
		})
		if c.want == "" {
			if err == nil {
				t.Errorf("%+v 应该报错，得到 %s", c, cfg.Listen)
			}
			continue
		}
		if err != nil || cfg.Listen != c.want || localAddress(cfg.Listen) != c.local {
			t.Errorf("%+v 得到 %s %v", c, cfg.Listen, err)
		}
	}
}

func TestHostNameOverride(t *testing.T) {
	w := request(t, Config{HostName: "u5b"}, &fakePower{}, "GET", "/api/status", "", nil)
	if !strings.Contains(w.Body.String(), `"host":"u5b"`) {
		t.Errorf("得到 %s", w.Body)
	}
}

func TestConfig(t *testing.T) {
	load := func(env map[string]string) (Config, error) {
		return loadConfig(func(k string) string { return env[k] })
	}
	cfg, err := load(map[string]string{"LINKS": "Dockge=https://a:5001/?x=1, Cockpit=https://a:9090,", "DRY_RUN": "true"})
	if err != nil || len(cfg.Links) != 2 || cfg.Links[0].URL != "https://a:5001/?x=1" || !cfg.DryRun {
		t.Errorf("得到 %+v %v", cfg, err)
	}
	if cfg.Listen != "127.0.0.1:9180" {
		t.Errorf("默认监听 %s", cfg.Listen)
	}
	for _, bad := range []map[string]string{
		{"LINKS": "Dockge"}, {"LINKS": "x=javascript:alert(1)"}, {"LINKS": "=https://a"}, {"DRY_RUN": "yes"},
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("%v 应该报错", bad)
		}
	}
}

func TestCPU(t *testing.T) {
	a, err := parseCPU("cpu  100 0 100 700 100 0 0 0 50 0")
	if err != nil || a.total != 1000 || a.idle != 800 {
		t.Fatalf("得到 %+v %v", a, err)
	}
	b, _ := parseCPU("cpu  150 0 125 775 150 0 0 0 80 0")
	if got := ratesBetween(a, b).cpu; got != 37.5 {
		t.Errorf("使用率 %v，应为 37.5", got)
	}
	if got := ratesBetween(b, b).cpu; got != 0 {
		t.Errorf("没有变化时应为 0，得到 %v", got)
	}
	if _, err := parseCPU("intr 1 2 3 4 5 6"); err == nil {
		t.Error("格式不对应该报错")
	}
}

func TestReadHostFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(path, text string) {
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("host/hostname", "zero\n")
	write("host/os-release", "ID=debian\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n")
	write("proc/uptime", "3600.5 100\n")
	write("proc/loadavg", "0.25 0.1 0.1 1/100 1\n")
	write("proc/stat", "cpu  1 1 1 1 1 1 1 1 0 0\n")
	write("proc/meminfo", "MemTotal: 400000 kB\nMemFree: 1 kB\nMemAvailable: 100000 kB\nSwapTotal: 1000 kB\nSwapFree: 750 kB\n")
	write("proc/cpuinfo", "processor : 0\nmodel name : ARM\n\nModel : Raspberry Pi Zero 2 W Rev 1.0\n")
	write("proc/sys/kernel/osrelease", "6.12.47+rpt-rpi-v8\n")
	write("sys/class/net/wlan0/device/x", "")
	write("sys/class/net/wlan0/statistics/rx_bytes", "5000\n")
	write("sys/class/net/wlan0/statistics/tx_bytes", "700\n")
	write("sys/class/net/docker0/statistics/rx_bytes", "999999\n")
	write("sys/class/net/docker0/statistics/tx_bytes", "999999\n")
	write("sys/class/net/wlan0/phy80211/x", "")
	write("sys/class/net/wlan0/operstate", "up\n")
	write("sys/class/net/wlan0/address", "aa:bb:cc:dd:ee:ff\n")
	write("proc/net/wireless", "Inter-| sta-|\n face | tus |\n wlan0: 0000   58.  -52.  -256  0 0 0 0 0 0\n")
	write("proc/net/route", "Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT\n"+
		"wlan0 00000000 0101A8C0 0003 0 0 600 00000000 0 0 0\n"+
		"eth0 00000000 0100A8C0 0003 0 0 100 00000000 0 0 0\n"+
		"eth0 0000A8C0 00000000 0001 0 0 100 00FFFFFF 0 0 0\n")
	write("host/run/systemd/resolve/resolv.conf", "# x\nnameserver 192.168.0.1\nnameserver 8.8.8.8\nnameserver 8.8.8.8\n")
	write("sys/class/hwmon/hwmon1/name", "rpi_volt\n")
	write("sys/class/hwmon/hwmon1/in0_lcrit_alarm", "1\n")
	write("sys/class/thermal/thermal_zone0/type", "acpitz\n")
	write("sys/class/thermal/thermal_zone0/temp", "90000\n")
	write("sys/class/thermal/thermal_zone1/type", "x86_pkg_temp\n")
	write("sys/class/thermal/thermal_zone1/temp", "51234\n")

	m := &Monitor{procDir: dir + "/proc", sysDir: dir + "/sys", hostDir: dir + "/host"}
	s := m.Read()
	if s.Host != "zero" || s.OS != "Debian GNU/Linux 13 (trixie)" || s.RebootRequired {
		t.Errorf("主机信息 %+v", s)
	}
	if s.Memory == nil || s.Memory.Percent != 75 || *s.UptimeSeconds != 3600.5 || *s.Load1 != 0.25 {
		t.Errorf("内存 %+v 开机 %v 负载 %v", s.Memory, *s.UptimeSeconds, *s.Load1)
	}
	if s.Temperature == nil || *s.Temperature != 51.2 {
		t.Errorf("应优先取 CPU 传感器，得到 %v", s.Temperature)
	}
	if s.Disk == nil || s.Disk.Total == 0 {
		t.Errorf("硬盘 %+v", s.Disk)
	}
	if s.Network == nil || s.Network.RxTotal != 5000 || s.Network.TxTotal != 700 {
		t.Errorf("只应计算实体网卡，得到 %+v", s.Network)
	}
	if s.Swap == nil || s.Swap.Percent != 25 || s.LowVoltage == nil || !*s.LowVoltage {
		t.Errorf("交换分区 %+v 电压过低 %v", s.Swap, s.LowVoltage)
	}
	if s.FanRPM != nil || s.SSDTemp != nil || s.CPUMHz != nil {
		t.Error("没有的传感器应为空")
	}
	net := m.NetworkInfo()
	if net.Gateway != "192.168.0.1" || strings.Join(net.DNS, " ") != "192.168.0.1 8.8.8.8" || len(net.NICs) != 1 {
		t.Errorf("网络 %+v", net)
	}
	if n := net.NICs[0]; !n.WiFi || !n.Connected || n.SignalDBm == nil || *n.SignalDBm != -52 || n.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Errorf("网卡 %+v", n)
	}
	if h := m.Hardware(); h.Model != "Raspberry Pi Zero 2 W Rev 1.0" || h.Kernel != "6.12.47+rpt-rpi-v8" {
		t.Errorf("硬件 %+v", h)
	}

	write("host/run/reboot-required", "")
	os.RemoveAll(dir + "/sys")
	if s = m.Read(); !s.RebootRequired || s.Temperature != nil {
		t.Errorf("重启标记 %v，没有传感器时温度应为空：%v", s.RebootRequired, s.Temperature)
	}
}

func TestNetworkRates(t *testing.T) {
	start := time.Now()
	a := counters{rx: 1000, tx: 5000, hasNet: true, at: start}
	b := counters{rx: 5000, tx: 1000, hasNet: true, at: start.Add(2 * time.Second)}
	n := ratesBetween(a, b).network
	if n == nil || n.RxPerSec != 2000 || n.TxPerSec != 0 {
		t.Errorf("得到 %+v，网卡重置后不应出现负数或巨大的速度", n)
	}
	if ratesBetween(counters{at: start}, b).network != nil {
		t.Error("没有网卡数据时应为空")
	}
}

func TestHistory(t *testing.T) {
	nan := float32(math.NaN())
	now := time.Unix(1_800_000_000, 0)
	h := &History{}
	if v := h.view(now, time.Hour, time.Minute); len(v.Points) != 0 || v.Max[seriesCPU] != nil {
		t.Errorf("没有数据时 %+v", v)
	}

	// 记 30 小时，只应保留最近 24 小时
	for i := 30 * 60; i >= 0; i-- {
		cpu := float32(10)
		if i == 7 {
			cpu = 90
		}
		h.add(point{at: now.Unix() - int64(i)*60, values: [seriesCount]float32{cpu, 40, nan, 1000, nan}})
	}
	if len(h.points) != historySize {
		t.Errorf("保存了 %d 个点", len(h.points))
	}
	hour := h.view(now, time.Hour, time.Minute)
	if len(hour.Points) != 60 || *hour.Points[59][0] != float64(now.Unix()) {
		t.Errorf("1 小时有 %d 个点", len(hour.Points))
	}
	day := h.view(now, 24*time.Hour, 5*time.Minute)
	if n := len(day.Points); n < 288 || n > 289 {
		t.Errorf("24 小时有 %d 个点", n)
	}
	for i := 1; i < len(day.Points); i++ {
		if *day.Points[i][0] <= *day.Points[i-1][0] {
			t.Fatal("时间顺序不对")
		}
	}
	if *day.Max[seriesCPU] != 90 || *day.Average[seriesMemory] != 40 {
		t.Errorf("最高 %v 平均 %v", *day.Max[seriesCPU], *day.Average[seriesMemory])
	}
	if day.Points[0][1+seriesTemperature] != nil || day.Max[seriesTemperature] != nil {
		t.Error("没有温度时应为空")
	}

	if w := request(t, Config{}, &fakePower{}, "GET", "/api/history?range=9d", "", nil); w.Code != 400 {
		t.Errorf("不支持的范围返回 %d", w.Code)
	}
	if w := request(t, Config{}, &fakePower{}, "GET", "/api/history?range=1h", "", nil); w.Code != 200 {
		t.Errorf("返回 %d %s", w.Code, w.Body)
	}
}

func TestWiFiRequests(t *testing.T) {
	const good = `{"ssid":"home","password":"12345678"}`
	json := map[string]string{"Content-Type": "application/json"}
	do := func(cfg Config, wifi *fakeWiFi, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		s := &server{cfg: cfg, monitor: newMonitor(t.TempDir()), history: &History{}, power: &fakePower{}, wifi: wifi}
		r := httptest.NewRequest("POST", "https://panel.test"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		return w
	}
	wifi := &fakeWiFi{}
	if w := do(Config{}, wifi, "/api/wifi/connect", good, json); w.Code != 202 || len(wifi.connected) != 1 || wifi.connected[0].SSID != "home" {
		t.Errorf("得到 %d %+v", w.Code, wifi.connected)
	}
	wifi = &fakeWiFi{}
	crossSite := map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"}
	for _, path := range []string{"/api/wifi/connect", "/api/wifi/scan", "/api/wifi/confirm"} {
		if w := do(Config{}, wifi, path, good, crossSite); w.Code != 403 {
			t.Errorf("跨站请求 %s 得到 %d", path, w.Code)
		}
	}
	if w := do(Config{DryRun: true}, wifi, "/api/wifi/connect", good, json); w.Code != 409 {
		t.Errorf("测试模式得到 %d", w.Code)
	}
	if len(wifi.connected) != 0 {
		t.Error("不应该切换 WiFi")
	}
	for err, code := range map[error]int{errBusy: 409, errNotManaged: 409, inputError{"x"}: 400, errors.New("x"): 500} {
		if w := do(Config{}, &fakeWiFi{err: err}, "/api/wifi/connect", good, json); w.Code != code {
			t.Errorf("%v 得到 %d，应为 %d", err, w.Code, code)
		}
	}
}

func TestWiFiChoice(t *testing.T) {
	networks := []WiFiNetwork{
		{SSID: "home", Security: securityPSK}, {SSID: "new", Security: securitySAE},
		{SSID: "cafe", Security: securityOpen}, {SSID: "corp", Security: securityUnsupported},
	}
	cases := []struct {
		ssid, password string
		saved          bool
		security       string
		useSaved       bool
		fails          bool
	}{
		{"home", "12345678", false, securityPSK, false, false},
		{"home", "", true, securityPSK, true, false},
		{"home", "12345678", true, securityPSK, false, false}, // 填了新密码就不用旧配置
		{"home", "", false, "", false, true},
		{"new", "12345678", false, securitySAE, false, false},
		{"cafe", "", false, securityOpen, false, false},
		{"corp", "12345678", false, "", false, true},
		{"hidden", "12345678", false, securityPSK, false, false},
		{"hidden", "", false, securityOpen, false, false},
	}
	for _, c := range cases {
		for i := range networks {
			networks[i].Saved = c.saved && networks[i].SSID == c.ssid
		}
		security, useSaved, err := choose(WiFiRequest{SSID: c.ssid, Password: c.password}, networks)
		if (err != nil) != c.fails || security != c.security || useSaved != c.useSaved {
			t.Errorf("%+v 得到 %q %v %v", c, security, useSaved, err)
		}
	}
	for _, bad := range []WiFiRequest{{}, {SSID: strings.Repeat("x", 33)}, {SSID: "a", Password: "short"}, {SSID: "a", Password: "密码密码密码"}} {
		if bad.validate() == nil {
			t.Errorf("%+v 应该报错", bad)
		}
	}
	for flags, want := range map[[2]uint32]string{
		{0, 0}: securityOpen, {1, 0x188}: securityPSK, {1, 0x588}: securityPSK, {1, 0x488}: securitySAE,
		{1, 0x288}: securityUnsupported, {1, 0}: securityUnsupported, {0, 0x888}: securityUnsupported,
	} {
		if got := securityOf(flags[0], flags[1]); got != want {
			t.Errorf("%x 得到 %s，应为 %s", flags, got, want)
		}
	}
}

func TestWPAText(t *testing.T) {
	scan := "bssid / frequency / signal level / flags / ssid\n" +
		"aa:00\t5180\t-40\t[WPA2-PSK-CCMP][ESS]\tHome\n" +
		"aa:01\t2437\t-60\t[WPA2-PSK-CCMP][ESS]\tHome\n" +
		"bb:00\t2437\t-70\t[WPA2-PSK+SAE-CCMP][ESS]\t\\xe5\\x92\\x96 \\\"x\\\"\n" +
		"cc:00\t2437\t-55\t[WPA2-SAE-CCMP][ESS]\tThree\n" +
		"dd:00\t2437\t-80\t[ESS]\tFree\n" +
		"ee:00\t2437\t-80\t[WPA2-EAP-CCMP][ESS]\tCorp\n" +
		"ff:00\t2437\t-80\t[WPA2-PSK-CCMP][ESS]\t\n"
	got := mergeNetworks(parseScan(scan, map[string]string{"Home": "0"}, "aa:01"))
	want := []WiFiNetwork{
		{"Home", 100, securityPSK, true, true}, {"Three", 90, securitySAE, false, false},
		{`咖 "x"`, 60, securityPSK, false, false}, {"Corp", 40, securityUnsupported, false, false},
		{"Free", 40, securityOpen, false, false},
	}
	if !slices.Equal(got, want) {
		t.Errorf("得到\n%+v，应为\n%+v", got, want)
	}
	list := "network id / ssid / bssid / flags\n0\tHome\tany\t[DISABLED]\n1\tNew\tany\t[TEMP-DISABLED]\n"
	if !wrongPassword(list, "1") || wrongPassword(list, "0") {
		t.Error("没有认出密码错误")
	}
	// IEEE 802.11i 附录里的标准例子
	a := &wpaAttempt{backend: wpaBackend{iface: "wlan0"}, security: securityPSK,
		req: WiFiRequest{SSID: "IEEE", Password: "password"}}
	if key := a.accessPoint()["password"]; key != "f42c6fc52df0ebef9ebb4b90b38a5f902e83fe1b135a70e23aed762e9710a12e" {
		t.Errorf("密钥换算不对：%v", key)
	}
	a.req = WiFiRequest{SSID: `a.b="c`, Hidden: true}
	a.security = securityOpen
	if s := a.netplanSetting(a.accessPoint()); s != `network.wifis.wlan0={"access-points":{"a.b=\"c":{"hidden":true}}}` {
		t.Errorf("得到 %s", s)
	}
	if s := a.netplanSetting(nil); s != `network.wifis.wlan0={"access-points":{"a.b=\"c":null}}` {
		t.Errorf("得到 %s", s)
	}
}
