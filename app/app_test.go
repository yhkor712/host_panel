package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	switching *WiFiSwitch
	err       error
}

func (f *fakeWiFi) State() WiFiState { return WiFiState{Available: true, Switching: f.switching} }
func (f *fakeWiFi) Scan() error      { return f.err }
func (f *fakeWiFi) Confirm() error   { return f.err }
func (f *fakeWiFi) Connect(r WiFiRequest) error {
	f.connected = append(f.connected, r)
	return f.err
}

type fakeUpdate struct{ checks, forced, started int }

func (f *fakeUpdate) State() UpdateState { return UpdateState{} }
func (f *fakeUpdate) Check(_ context.Context, force bool) UpdateState {
	f.checks++
	if force {
		f.forced++
	}
	return UpdateState{Latest: "9.0.0", Available: true}
}
func (f *fakeUpdate) Start() error { f.started++; return nil }

const testPassword = "test-pass"

// fakeSudo 是宿主机 sudo 账号的密码，空表示没有可用的账号
type fakeSudo string

const noSudo = fakeSudo("")

func (f fakeSudo) ready() error {
	if f == "" {
		return errNoSudoPassword
	}
	return nil
}

func (f fakeSudo) check(password string) error {
	if f == "" {
		return errNoSudoPassword
	}
	if password != string(f) {
		return errWrongSudoPassword
	}
	return nil
}

func request(t *testing.T, cfg Config, power Power, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	s := &server{cfg: cfg, monitor: newMonitor(t.TempDir()), history: &History{}, power: power, wifi: &fakeWiFi{}, update: &fakeUpdate{}, settings: &settingsStore{}, sudo: noSudo}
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
		{"关机", "POST", `{"action":"poweroff","panel_password":"test-pass"}`, map[string]string{"Content-Type": json, "Sec-Fetch-Site": "same-origin"}, 202, "poweroff"},
		{"重启", "POST", `{"action":"reboot","panel_password":"test-pass"}`, map[string]string{"Content-Type": json}, 202, "reboot"},
		{"其他网站", "POST", `{"action":"poweroff","panel_password":"test-pass"}`, map[string]string{"Content-Type": json, "Sec-Fetch-Site": "cross-site"}, 403, ""},
		{"同主机的其他端口", "POST", `{"action":"poweroff","panel_password":"test-pass"}`, map[string]string{"Content-Type": json, "Sec-Fetch-Site": "same-site"}, 403, ""},
		{"旧浏览器的跨站请求", "POST", `{"action":"poweroff","panel_password":"test-pass"}`, map[string]string{"Content-Type": json, "Origin": "https://evil.test"}, 403, ""},
		{"表单提交", "POST", `{"action":"poweroff","panel_password":"test-pass"}`, map[string]string{"Content-Type": "text/plain"}, 415, ""},
		{"未知动作", "POST", `{"action":"halt"}`, map[string]string{"Content-Type": json}, 400, ""},
		{"空内容", "POST", ``, map[string]string{"Content-Type": json}, 400, ""},
		{"用 GET", "GET", ``, nil, 405, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			power := &fakePower{}
			w := request(t, Config{Password: testPassword}, power, c.method, "/api/power", c.body, c.headers)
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
	w := request(t, Config{Password: testPassword}, &fakePower{err: errors.New("没有权限")}, "POST", "/api/power",
		`{"action":"reboot","panel_password":"test-pass"}`, map[string]string{"Content-Type": "application/json"})
	if w.Code != 500 || !strings.Contains(w.Body.String(), "没有权限") {
		t.Errorf("得到 %d %s", w.Code, w.Body)
	}
}

func TestPassword(t *testing.T) {
	json := map[string]string{"Content-Type": "application/json"}
	bodies := map[string]string{
		"/api/power":          `{"action":"poweroff","panel_password":%q}`,
		"/api/wifi/connect":   `{"ssid":"home","password":"12345678","panel_password":%q}`,
		"/api/check-password": `{"panel_password":%q}`,
	}
	for path, body := range bodies {
		for _, c := range []struct {
			set  string
			sudo fakeSudo
			got  string
			code int
		}{
			{testPassword, noSudo, testPassword, 202}, {testPassword, noSudo, "", 403}, {testPassword, noSudo, "Test-pass", 403},
			{testPassword, noSudo, "test-pass ", 403}, {"密码密码密码", noSudo, "密码密码密码", 202},
			{"", noSudo, "", 403}, {"", noSudo, testPassword, 403}, // 两种密码都没有时一律不行
			{"", "sudo-pass", "sudo-pass", 202}, {"", "sudo-pass", testPassword, 403}, {"", "sudo-pass", "", 403},
			{testPassword, "sudo-pass", "sudo-pass", 403}, {testPassword, "sudo-pass", testPassword, 202}, // 设了就只认它
		} {
			power, wifi := &fakePower{}, &fakeWiFi{}
			s := &server{cfg: Config{Password: c.set}, monitor: newMonitor(t.TempDir()), history: &History{}, power: power, wifi: wifi, update: &fakeUpdate{}, settings: &settingsStore{}, sudo: c.sudo}
			r := httptest.NewRequest("POST", "https://panel.test"+path, strings.NewReader(fmt.Sprintf(body, c.got)))
			r.RemoteAddr = "127.0.0.1:1234"
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			if w.Code != c.code {
				t.Errorf("%s 设为 %q，sudo 是 %q，输入 %q：%d，应为 %d", path, c.set, c.sudo, c.got, w.Code, c.code)
			}
			if c.code != 202 && len(power.done)+len(wifi.connected) > 0 {
				t.Errorf("%s 密码不对却执行了", path)
			}
		}
	}
	// 没有带密码的旧页面
	if w := request(t, Config{Password: testPassword}, &fakePower{}, "POST", "/api/power", `{"action":"reboot"}`, json); w.Code != 403 {
		t.Errorf("没有带密码：%d", w.Code)
	}
	// 只看状态不用密码
	if w := request(t, Config{Password: testPassword}, &fakePower{}, "GET", "/api/info", "", nil); w.Code != 200 || strings.Contains(w.Body.String(), testPassword) {
		t.Errorf("查看信息：%d %s", w.Code, w.Body)
	}
}

func TestPasswordLock(t *testing.T) {
	for _, c := range []struct {
		verify func(string) error
		wrong  error
	}{{isPassword(testPassword), errWrongPassword}, {fakeSudo(testPassword).check, errWrongSudoPassword}} {
		testPasswordLock(t, c.verify, c.wrong)
	}

	// 没法验证时不算输错，恢复后马上能用
	var g passwordGuard
	broken := func(string) error { return cannotCheckSudo.because(errors.New("x")) }
	for range maxWrongPasswords + 1 {
		if err := g.check(broken, testPassword, "a", time.Now()); err == nil || errors.Is(err, errTooManyPasswords) {
			t.Fatalf("得到 %v", err)
		}
	}
}

func testPasswordLock(t *testing.T, verify func(string) error, wrong error) {
	t.Helper()
	var g passwordGuard
	now := time.Now()
	try := func(from, got string, want error) {
		t.Helper()
		if err := g.check(verify, got, from, now); err != want {
			t.Errorf("%s 输入 %q：%v，应为 %v", from, got, err, want)
		}
	}
	for range maxWrongPasswords - 1 {
		try("a", "x", wrong)
	}
	try("a", testPassword, nil) // 输对后重新计算
	for range maxWrongPasswords {
		try("a", "x", wrong)
	}
	try("a", testPassword, errTooManyPasswords)
	try("b", testPassword, nil) // 不影响其他人
	now = now.Add(passwordLockTime - time.Second)
	try("a", testPassword, errTooManyPasswords)
	now = now.Add(time.Second)
	try("a", testPassword, nil)
	if len(g.wrong) != 0 {
		t.Errorf("没有清掉旧记录：%v", g.wrong)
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
			"PANEL_PASSWORD":   testPassword,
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
		w := request(t, cfg, power, "POST", "/api/power", `{"action":"poweroff","panel_password":"test-pass"}`, headers)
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

func TestPasswordConfig(t *testing.T) {
	for password, ok := range map[string]bool{"": true, "123456": true, "密码密码密码": true, "12345": false, " 123456": false, "123456 ": false} {
		cfg, err := loadConfig(func(k string) string { return map[string]string{"PANEL_PASSWORD": password}[k] })
		if (err == nil) != ok || ok && cfg.Password != password {
			t.Errorf("%q 得到 %v", password, err)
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

	m.system = "Ubuntu 24.04.5 LTS"
	if got := m.Read().OS; got != m.system {
		t.Errorf("应优先用主机报告的系统名称，得到 %q", got)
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
	nan, now := math.NaN(), int64(1_800_000_000)
	path := filepath.Join(t.TempDir(), "history.db")
	h := openHistory(path)
	view := func(span int64) HistoryView {
		t.Helper()
		v, err := h.view(now, now-span, now)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := view(3600); len(v.Points) != 0 || v.Max[seriesCPU] != nil {
		t.Errorf("没有数据时 %+v", v)
	}

	// 记 8 天，只应保留 7 天。最后一小时每 5 秒一笔，之前每分钟一笔就够测试
	var old []point
	for at := now - 8*86400; at < now-3600; at += 60 {
		old = append(old, point{at: at, values: [seriesCount]float64{10, 40, nan, 1000, nan}})
	}
	if err := h.write(old); err != nil {
		t.Fatal(err)
	}
	for at := now - 3600; at <= now; at += 5 {
		cpu := 20.0
		if at == now-1000 {
			cpu = 90.4
		}
		h.add(point{at: at, values: [seriesCount]float64{cpu, 40, nan, 1000, nan}})
	}
	if len(h.pending) != 721%12 {
		t.Errorf("每分钟写一次，还没写的有 %d 笔", len(h.pending))
	}
	var first int64
	h.db.QueryRow("SELECT min(at) FROM samples").Scan(&first)
	if age := now - first; age > 7*86400 || age < 7*86400-120 {
		t.Errorf("最早的一笔是 %d 秒前", age)
	}

	for _, c := range []struct{ span, step, points int64 }{{600, 5, 120}, {3600, 15, 240}, {6 * 3600, 120, 180}, {86400, 300, 288}, {7 * 86400, 1800, 336}} {
		v := view(c.span)
		if n := int64(len(v.Points)); v.Step != c.step || n < c.points || n > c.points+1 || len(v.Peaks) != len(v.Points) {
			t.Errorf("%d 秒的图：间隔 %d，%d 个点", c.span, v.Step, n)
		}
		if last := v.Points[len(v.Points)-1]; *last[0] != float64(now) {
			t.Errorf("%d 秒的图没有最新的一笔：%v", c.span, *last[0])
		}
		for i := 1; i < len(v.Points); i++ {
			if *v.Points[i][0] <= *v.Points[i-1][0] {
				t.Fatal("时间顺序不对")
			}
		}
	}
	week := view(7 * 86400)
	if *week.Max[seriesCPU] != 90.4 || *week.Average[seriesMemory] != 40 {
		t.Errorf("最高 %v 平均 %v", *week.Max[seriesCPU], *week.Average[seriesMemory])
	}
	if week.Points[0][1+seriesTemperature] != nil || week.Max[seriesTemperature] != nil || week.Max[seriesTx] != nil {
		t.Error("没有温度时应为空")
	}
	peak := 0.0
	for i, p := range week.Peaks {
		if *p[1] > peak {
			peak = *p[1]
			if *week.Points[i][1] > 25 {
				t.Errorf("平均值 %v", *week.Points[i][1])
			}
		}
	}
	if peak != 90.4 {
		t.Errorf("合并后看不到最高值，只有 %v", peak)
	}

	// 重新打开后还在，没写完的也在
	h.close()
	h = openHistory(path)
	if got := view(7 * 86400); len(got.Points) != len(week.Points) || *got.Max[seriesCPU] != 90.4 || *got.Points[len(got.Points)-1][0] != float64(now) {
		t.Error("重新打开后数据不一样")
	}
	h.close()

	// 文件坏了就重新开始，坏的留着
	if err := os.WriteFile(path, bytes.Repeat([]byte("broken "), 2000), 0o644); err != nil {
		t.Fatal(err)
	}
	h = openHistory(path)
	h.add(point{at: now})
	if v := view(3600); len(v.Points) != 1 {
		t.Errorf("文件坏了之后有 %d 个点", len(v.Points))
	}
	if _, err := os.Stat(path + ".damaged"); err != nil {
		t.Error(err)
	}
	h.close()

	// 不能写的时候只放在内存里
	h = openHistory(filepath.Join(t.TempDir(), "missing", "history.db"))
	for i := range int64(30) {
		h.add(point{at: now - i})
	}
	if v := view(3600); len(v.Points) == 0 || h.failing {
		t.Error("不能写硬盘时应改用内存")
	}
	// 写入失败时先留着，但不能一直变多
	h.db.Close()
	for i := range int64(maxPending + 100) {
		h.add(point{at: now + i})
	}
	if n := len(h.pending); !h.failing || n < maxPending || n > maxPending+12 {
		t.Errorf("写入失败时留了 %d 笔", n)
	}
}

func TestHistoryRequests(t *testing.T) {
	now := time.Now().Unix()
	h := openHistory(filepath.Join(t.TempDir(), "history.db"))
	defer h.close()
	h.add(point{at: now - 7200, values: [seriesCount]float64{50}})
	h.add(point{at: now - 1, values: [seriesCount]float64{10}})
	s := &server{history: h}
	for _, c := range []struct {
		query        string
		code, points int
	}{
		{"range=1h", 200, 1}, {"range=24h", 200, 2}, {"range=7d", 200, 2}, {"range=9d", 400, 0}, {"", 400, 0},
		{fmt.Sprintf("from=%d&to=%d", now-7300, now-7100), 200, 1},
		{fmt.Sprintf("from=%d&to=%d", now-100, now-200), 400, 0},
		{fmt.Sprintf("from=%d&to=%d", now-8*86400, now), 400, 0},
		{"from=9223372036854775000&to=9223372036854775807", 400, 0},
		{"from=-5&to=100", 400, 0}, {"from=a&to=b", 400, 0},
	} {
		w := httptest.NewRecorder()
		s.handleHistory(w, httptest.NewRequest("GET", "/api/history?"+c.query, nil))
		var v HistoryView
		json.Unmarshal(w.Body.Bytes(), &v)
		if w.Code != c.code || len(v.Points) != c.points {
			t.Errorf("%s：返回 %d，%d 个点", c.query, w.Code, len(v.Points))
		}
	}
}

// 1.4.0 的数据库没有显卡一栏，更新后原来的走势要还在。
func TestHistoryFromOldVersion(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), "history.db"), time.Now().Unix()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE samples (at INTEGER PRIMARY KEY, cpu INTEGER, memory INTEGER, temperature INTEGER, rx INTEGER, tx INTEGER);
		INSERT INTO samples VALUES (?, 123, 456, 500, 7, 8)`, now-600); err != nil {
		t.Fatal(err)
	}
	db.Close()
	h := openHistory(path)
	h.add(point{at: now, values: [seriesCount]float64{1, 2, 3, 4, 5, 66.6}})
	h.close()
	h = openHistory(path)
	defer h.close()
	v, err := h.view(now, now-3600, now)
	if err != nil || len(v.Points) != 2 || *v.Points[0][1] != 12.3 || v.Points[0][1+seriesGPU] != nil || *v.Points[1][1+seriesGPU] != 66.6 {
		t.Errorf("得到 %+v %v", v.Points, err)
	}
}

func TestGPU(t *testing.T) {
	dir := t.TempDir()
	m := &Monitor{sysDir: dir}
	write := func(path, text string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755)
		os.WriteFile(filepath.Join(dir, path), []byte(text), 0o644)
	}
	if c, _ := m.readGPU(); c != nil || m.gpuDriver() != "" || gpuBetween(c, c, time.Second) != nil {
		t.Error("没有显卡时应为空")
	}
	use := func(change func()) float64 {
		t.Helper()
		a, _ := m.readGPU()
		change()
		b, _ := m.readGPU()
		v := gpuBetween(a, b, 5*time.Second)
		if v == nil {
			t.Fatal("读不到使用率")
		}
		return *v
	}
	// AMD
	write("class/drm/card1/device/gpu_busy_percent", "37\n")
	if v := use(func() {}); v != 37 {
		t.Errorf("AMD 得到 %v", v)
	}
	// Intel：5 秒里空闲了 4 秒
	write("class/drm/card0/gt/gt0/rc6_residency_ms", "1000\n")
	if v := use(func() { write("class/drm/card0/gt/gt0/rc6_residency_ms", "5000\n") }); v != 20 {
		t.Errorf("Intel 得到 %v", v)
	}
	// 树莓派：几个队列同时工作时取最忙的，cpu 队列不算
	const head = "queue\ttimestamp\tjobs\truntime\n"
	write("class/drm/card0/device/gpu_stats", head+"bin\t1000\t1\t100\nrender\t1000\t1\t200\ncpu\t1000\t0\t0\n")
	os.Symlink("/x/drivers/v3d", filepath.Join(dir, "class/drm/card0/device/driver"))
	if v := use(func() {
		write("class/drm/card0/device/gpu_stats", head+"bin\t2000\t2\t200\nrender\t2000\t3\t700\ncpu\t2000\t9\t1000\n")
	}); v != 50 {
		t.Errorf("树莓派得到 %v", v)
	}
	if name := m.gpuDriver(); name != "v3d" {
		t.Errorf("驱动 %q", name)
	}
}

// 后台一直在采集，打开页面不能让采集的间隔变短。
func TestRatesAreShared(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "stat"), []byte("cpu  1 1 1 1 1 1 1 1 0 0\n"), 0o644)
	m := &Monitor{procDir: dir, sysDir: dir, hostDir: dir}
	m.measure()
	sampled := m.last.at
	if _, err := m.rates(); err != nil || m.last.at != sampled {
		t.Errorf("页面重新采样了：%v", err)
	}
	if m.measure(); m.last.at == sampled {
		t.Error("后台没有重新采样")
	}
}

func TestWiFiRequests(t *testing.T) {
	const good = `{"ssid":"home","password":"12345678","panel_password":"test-pass"}`
	json := map[string]string{"Content-Type": "application/json"}
	do := func(cfg Config, wifi *fakeWiFi, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		s := &server{cfg: cfg, monitor: newMonitor(t.TempDir()), history: &History{}, power: &fakePower{}, wifi: wifi, update: &fakeUpdate{}, settings: &settingsStore{}, sudo: noSudo}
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
	if w := do(Config{Password: testPassword}, wifi, "/api/wifi/connect", good, json); w.Code != 202 || len(wifi.connected) != 1 || wifi.connected[0].SSID != "home" {
		t.Errorf("得到 %d %+v", w.Code, wifi.connected)
	}
	wifi = &fakeWiFi{}
	crossSite := map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"}
	for _, path := range []string{"/api/wifi/connect", "/api/wifi/scan", "/api/wifi/confirm"} {
		if w := do(Config{Password: testPassword}, wifi, path, good, crossSite); w.Code != 403 {
			t.Errorf("跨站请求 %s 得到 %d", path, w.Code)
		}
	}
	if w := do(Config{Password: testPassword, DryRun: true}, wifi, "/api/wifi/connect", good, json); w.Code != 409 {
		t.Errorf("测试模式得到 %d", w.Code)
	}
	if len(wifi.connected) != 0 {
		t.Error("不应该切换 WiFi")
	}
	for err, code := range map[error]int{errBusy: 409, errNotManaged: 409, inputError{Text{"x", "x"}}: 400, errors.New("x"): 500} {
		if w := do(Config{Password: testPassword}, &fakeWiFi{err: err}, "/api/wifi/connect", good, json); w.Code != code {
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

func TestUpdateRequests(t *testing.T) {
	const good = `{"panel_password":"test-pass"}`
	for _, c := range []struct {
		name, method, path, body string
		cfg                      Config
		wifi                     *fakeWiFi
		site                     string
		code, started            int
	}{
		{"更新", "POST", "/api/update", good, Config{Password: testPassword}, &fakeWiFi{}, "same-origin", 202, 1},
		{"密码不对", "POST", "/api/update", `{"panel_password":"x"}`, Config{Password: testPassword}, &fakeWiFi{}, "", 403, 0},
		{"没有设置密码", "POST", "/api/update", `{"panel_password":""}`, Config{}, &fakeWiFi{}, "", 403, 0},
		{"其他网站", "POST", "/api/update", good, Config{Password: testPassword}, &fakeWiFi{}, "cross-site", 403, 0},
		{"测试模式", "POST", "/api/update", good, Config{Password: testPassword, DryRun: true}, &fakeWiFi{}, "", 409, 0},
		{"正在换 WiFi", "POST", "/api/update", good, Config{Password: testPassword}, &fakeWiFi{switching: &WiFiSwitch{}}, "", 409, 0},
		{"检查不用密码", "POST", "/api/update/check", "", Config{}, &fakeWiFi{}, "", 200, 0},
		{"查看", "GET", "/api/update", "", Config{}, &fakeWiFi{}, "", 200, 0},
	} {
		update := &fakeUpdate{}
		s := &server{cfg: c.cfg, monitor: newMonitor(t.TempDir()), history: &History{}, power: &fakePower{}, wifi: c.wifi, update: update, settings: &settingsStore{}, sudo: noSudo}
		r := httptest.NewRequest(c.method, "https://panel.test"+c.path, strings.NewReader(c.body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", c.site)
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != c.code || update.started != c.started {
			t.Errorf("%s：%d，开始了 %d 次", c.name, w.Code, update.started)
		}
	}
	if w := request(t, Config{}, &fakePower{}, "GET", "/api/status", "", nil); !strings.Contains(w.Body.String(), `"version":"`+version+`"`) {
		t.Errorf("状态里没有版本号：%s", w.Body)
	}
}

func TestVersion(t *testing.T) {
	if _, ok := versionNumbers(version); !ok {
		t.Errorf("VERSION 应为 1.2.3 这种格式，现在是 %q", version)
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1.0.1", "1.0.0", true}, {"1.10.0", "1.9.9", true}, {"2.0.0", "1.99.99", true}, {"1.0.0", "1.0.0", false},
		{"1.0.0", "1.0.1", false}, {"", "1.0.0", false}, {"1.0", "0.9.0", false}, {"1.0.x", "1.0.0", false}, {"1.0.-1", "0.0.0", false},
	} {
		if newer(c.a, c.b) != c.want {
			t.Errorf("%q 比 %q 新：应为 %v", c.a, c.b, c.want)
		}
	}
}

func TestUpdater(t *testing.T) {
	dir := t.TempDir()
	const id = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	image, labels := "ghcr.io/me/panel:latest", map[string]string{
		"com.docker.compose.project": "panel", "com.docker.compose.service": "host_panel",
		"com.docker.compose.project.working_dir":      "/srv/my panel",
		"com.docker.compose.project.config_files":     "/srv/my panel/a.yml,/srv/my panel/b.yml",
		"com.docker.compose.project.environment_file": "/srv/my panel/.env",
	}
	docker, err := net.Listen("unix", filepath.Join(dir, "docker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(docker, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/"+id+"/json" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, 200, map[string]any{"Config": map[string]any{"Image": image, "Labels": labels}})
	}))
	defer docker.Close()

	latest, fetched := "99.0.0", 0
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token" && r.URL.Query().Get("scope") == "repository:me/panel:pull":
			writeJSON(w, 200, map[string]string{"token": "abc"})
		case r.URL.Path == "/v2/me/panel/manifests/latest" && r.Header.Get("Authorization") == "Bearer abc":
			fetched++
			writeJSON(w, 200, map[string]any{"annotations": map[string]string{"org.opencontainers.image.version": latest}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer registry.Close()

	mounts := filepath.Join(dir, "mountinfo")
	os.WriteFile(mounts, []byte("1 2 8:2 /var/lib/docker/containers/"+id+"/resolv.conf /etc/resolv.conf ro - ext4 /dev/sda2 rw\n"), 0o644)
	if got := hostDocker(mounts); got != "/usr/bin/docker" {
		t.Errorf("apt 版 Docker 的命令 %s", got)
	}
	snap := filepath.Join(dir, "mountinfo-snap")
	os.WriteFile(snap, []byte("1 2 8:2 /var/snap/docker/common/var-lib-docker/containers/"+id+"/resolv.conf /etc/resolv.conf ro - ext4 /dev/sda2 rw\n"), 0o644)
	if got := hostDocker(snap); got != "/snap/bin/docker" {
		t.Errorf("snap 版 Docker 的命令 %s", got)
	}
	var ran []string
	fail := map[string]error{}
	done := make(chan bool, 10)
	create := func() *Updater {
		u := newUpdater(filepath.Join(dir, "docker.sock"), "")
		u.mountInfo, u.registry = mounts, registry.URL
		u.compose = func(_ context.Context, last bool, args []string) error {
			ran = append(ran, strings.Join(args, "|"))
			step := args[len(args)-2]
			if last {
				step = "up"
			}
			if last || fail[step] != nil {
				defer func() { done <- true }()
			}
			return fail[step]
		}
		return u
	}
	ctx := context.Background()

	u := create()
	if s := u.Check(ctx, false); !s.Available || s.Latest != "99.0.0" || s.Error != (Text{}) {
		t.Errorf("有新版本时 %+v", s)
	}
	u.Check(ctx, false)
	u.Check(ctx, true)
	if fetched != 1 {
		t.Errorf("短时间内查了 %d 次", fetched)
	}
	latest = version
	if s := create().Check(ctx, false); s.Available || s.Latest != version {
		t.Errorf("已是最新时 %+v", s)
	}
	latest = ""
	if s := create().Check(ctx, false); s.Available || s.Error == (Text{}) {
		t.Errorf("没有版本号时 %+v", s)
	}
	image = "host_panel:dev"
	if s := create().Check(ctx, false); s.Error != errOtherImage {
		t.Errorf("本机编译的镜像 %+v", s)
	}

	finished := func(u *Updater) UpdateState {
		<-done
		for range 100 {
			if s := u.State(); !s.Running {
				return s
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("一直没有结束")
		return UpdateState{}
	}
	const base = "compose|--project-name|panel|--project-directory|/srv/my panel|--file|/srv/my panel/a.yml|--file|/srv/my panel/b.yml|--env-file|/srv/my panel/.env|"
	u = create()
	if err := u.Start(); err != nil {
		t.Fatal(err)
	}
	if s := finished(u); s.Error != (Text{"No new image", "没有新镜像"}) || strings.Join(ran, "\n") != base+"pull|host_panel\n"+base+"up|--detach|host_panel" {
		t.Errorf("得到 %+v，执行了\n%s", s, strings.Join(ran, "\n"))
	}
	ran, fail["pull"] = nil, errors.New("x")
	u = create()
	u.Start()
	if s := finished(u); !strings.HasPrefix(s.Error.EN, "Image download failed: ") || !strings.HasPrefix(s.Error.ZH, "镜像下载失败：") || len(ran) != 1 {
		t.Errorf("下载失败时 %+v %v", s, ran)
	}
	u.state.Running = true
	if err := u.Start(); err != errUpdating {
		t.Errorf("重复更新：%v", err)
	}
	labels = nil
	if err := create().Start(); err != errNotCompose {
		t.Errorf("不是 compose 启动的：%v", err)
	}
	os.WriteFile(mounts, nil, 0o644)
	if err := create().Start(); err != errNotCompose {
		t.Errorf("不在容器里：%v", err)
	}
}

func TestSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	send := func(store *settingsStore, body, site string) int {
		s := &server{monitor: newMonitor(t.TempDir()), history: &History{}, power: &fakePower{}, wifi: &fakeWiFi{}, update: &fakeUpdate{}, settings: store, sudo: noSudo}
		r := httptest.NewRequest("POST", "https://panel.test/api/settings", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", site)
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		return w.Code
	}
	const good = `{"dockge_port":5002,"cockpit_port":0,"colors":{"dark":{"accent":"#33aa77","background":""},"light":{"accent":"","background":"#f0f0f0"}}}`
	store := openSettings(path)
	if code := send(store, good, "same-origin"); code != 202 {
		t.Fatalf("保存得到 %d", code)
	}
	for _, bad := range []string{
		`{"dockge_port":70000}`, `{"cockpit_port":-1}`, `{"dockge_port":"5001"}`,
		`{"colors":{"dark":{"accent":"red"}}}`, `{"colors":{"light":{"background":"#fff;}"}}}`,
	} {
		if code := send(store, bad, "same-origin"); code != 400 {
			t.Errorf("%s 得到 %d", bad, code)
		}
	}
	if code := send(store, `{}`, "cross-site"); code != 403 {
		t.Errorf("跨站得到 %d", code)
	}
	// 重新启动后还在，而且没有被上面的错误内容改掉
	saved := openSettings(path).get()
	if saved.DockgePort == nil || *saved.DockgePort != 5002 || *saved.CockpitPort != 0 || saved.Colors.Dark.Accent != "#33aa77" || saved.Colors.Light.Background != "#f0f0f0" {
		t.Errorf("读回来是 %+v", saved)
	}
	// 没有挂载 /data 时说明原因，并保留原来的设置
	missing := openSettings(filepath.Join(t.TempDir(), "none", "settings.json"))
	if err := missing.save(saved); err != errCannotSave || missing.get().DockgePort != nil {
		t.Errorf("不能保存时得到 %v %+v", err, missing.get())
	}
	os.WriteFile(path, []byte(`{"dockge_port":`), 0o644)
	if broken := openSettings(path).get(); broken.DockgePort != nil {
		t.Errorf("文件坏掉时得到 %+v", broken)
	}
}

func TestText(t *testing.T) {
	inner := Text{"No new image", "没有新镜像"}
	err := Text{"Update failed", "更新失败"}.because(Text{"Download failed", "下载失败"}.because(inner))
	if got := textOf(err); got != (Text{"Update failed: Download failed: No new image", "更新失败：下载失败：没有新镜像"}) {
		t.Errorf("得到 %+v", got)
	}
	if !errors.Is(err, inner) || err.Error() != textOf(err).EN {
		t.Errorf("得到 %v", err)
	}
	if got := textOf(errors.New("permission denied")); got != (Text{"permission denied", "permission denied"}) {
		t.Errorf("系统给的错误 %+v", got)
	}

	w := request(t, Config{Password: testPassword}, &fakePower{}, "POST", "/api/check-password",
		`{"panel_password":"x"}`, map[string]string{"Content-Type": "application/json"})
	if want := `{"error":{"en":"Wrong panel password","zh":"面板密码错误"}}`; strings.TrimSpace(w.Body.String()) != want {
		t.Errorf("得到 %s", w.Body)
	}
	// 没有错误时不返回这一项，页面靠这个判断
	if data, _ := json.Marshal(UpdateState{}); strings.Contains(string(data), "error") {
		t.Errorf("得到 %s", data)
	}
}

// 页面上的每句英文都要有中文对照，对照表里也不留没用到的。
func TestPageLanguages(t *testing.T) {
	han := regexp.MustCompile(`\p{Han}.*`)
	comment := regexp.MustCompile(`(?s:/\*.*?\*/)|(?m:(^|\s)//.*$)`)
	uses := []*regexp.Regexp{
		regexp.MustCompile(`\b(?:t|both)\("([^"]*)"`),
		regexp.MustCompile(`data-t(?:="")?>([^<]*)<`),
		regexp.MustCompile(`aria-label="([^"]*)" data-t-label`),
	}
	used, known := map[string]bool{}, map[string]bool{}
	files, _ := filepath.Glob("static/*")
	for _, file := range files {
		ext := filepath.Ext(file)
		if ext != ".js" && ext != ".html" && ext != ".json" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if file == "static/lang.js" {
			for _, m := range regexp.MustCompile(`(?m)^  "([^"]*)":`).FindAllStringSubmatch(string(data), -1) {
				known[m[1]] = true
			}
			continue
		}
		text := string(data)
		if ext == ".js" {
			text = comment.ReplaceAllString(text, "")
		}
		if left := han.FindString(strings.ReplaceAll(text, ">中文<", "")); left != "" {
			t.Errorf("%s 里还有中文：%s", file, left)
		}
		for _, use := range uses {
			for _, m := range use.FindAllStringSubmatch(text, -1) {
				used[m[1]] = true
			}
		}
	}
	if len(known) < 100 || len(used) < 100 {
		t.Fatalf("只找到 %d 句对照、%d 句文字", len(known), len(used))
	}
	for text := range used {
		if !known[text] {
			t.Errorf("没有中文对照：%q", text)
		}
	}
	for text := range known {
		if !used[text] {
			t.Errorf("没有用到：%q", text)
		}
	}
}

func TestSudoPassword(t *testing.T) {
	for _, c := range []struct {
		output string
		err    error
		check  error
		ready  error
	}{
		{"ubuntu 0\n", nil, nil, errNoSudoPassword},
		{"ubuntu 7\nme 0\n", nil, nil, errNoSudoPassword},
		{"ubuntu 7\n", nil, errWrongSudoPassword, errNoSudoPassword},
		{"ubuntu 9\nme 7\n", nil, errWrongSudoPassword, errNoSudoPassword},
		// 没有 unix_chkpwd、没有账号、看不懂的输出都不能算对
		{"/bin/sh: 1: unix_chkpwd: not found\nubuntu 127\n", nil, errNoSudoPassword, errNoSudoPassword},
		{"", nil, errNoSudoPassword, errNoSudoPassword},
		{"0\n", nil, errNoSudoPassword, errNoSudoPassword},
		{"ubuntu 0\n", errors.New("x"), cannotCheckSudo, cannotCheckSudo},
		{"ubuntu P 2026-02-10 0 99999 7 -1\n", nil, errNoSudoPassword, nil},
		{"pi L 2026-02-10 0 99999 7 -1\nme P 2026-02-10 0 99999 7 -1\n", nil, errNoSudoPassword, nil},
		{"pi L 2026-02-10 0 99999 7 -1\nme NP 2026-02-10 0 99999 7 -1\n", nil, errNoSudoPassword, errNoSudoPassword},
		{"me P 2026-02-10 0 99999 7 -1\n", errors.New("x"), cannotCheckSudo, cannotCheckSudo},
	} {
		s := &sudoPassword{ask: func(string, string) (string, error) { return c.output, c.err }}
		same := func(got, want error) bool {
			var e explained
			return got == want || errors.As(got, &e) && e.Text == want
		}
		if err := s.check("x"); !same(err, c.check) {
			t.Errorf("%q 检查得到 %v，应为 %v", c.output, err, c.check)
		}
		if err := s.ready(); !same(err, c.ready) {
			t.Errorf("%q 能不能用得到 %v，应为 %v", c.output, err, c.ready)
		}
	}
	never := &sudoPassword{ask: func(string, string) (string, error) { t.Error("空密码不应该去问"); return "me 0", nil }}
	if err := never.check(""); err != errWrongSudoPassword {
		t.Errorf("空密码得到 %v", err)
	}
}

// 用假的系统命令执行脚本，确认密码原样传到，而且不会出现在命令的参数里。
func TestSudoScripts(t *testing.T) {
	dir := t.TempDir()
	const secret = `a b$HOME"c\d'%s*;#é密`
	for name, script := range map[string]string{
		"getent":      `echo "sudo:x:27:pi,me"`,
		"passwd":      `echo "$2 P 2026-02-10 0 99999 7 -1"`,
		"unix_chkpwd": `echo "$@" >> "$TEST_DIR/args"; cat > "$TEST_DIR/$1"; [ "$1" = me ] && [ "$2" = nonull ] || exit 7`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, script := range []string{listSudoUsers, checkSudoUsers} {
		if strings.Contains(script, "${") || strings.Contains(script, "$$") {
			t.Errorf("systemd 会改掉这个脚本：%s", script)
		}
	}
	s := &sudoPassword{ask: func(input, script string) (string, error) {
		c := exec.Command("/bin/sh", "-c", script)
		c.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "TEST_DIR=" + dir}
		c.Stdin = strings.NewReader(input)
		output, err := c.CombinedOutput()
		return string(output), err
	}}
	if err := s.ready(); err != nil {
		t.Error(err)
	}
	if err := s.check(secret); err != nil {
		t.Error(err)
	}
	for _, user := range []string{"pi", "me"} {
		if got, _ := os.ReadFile(filepath.Join(dir, user)); string(got) != secret+"\x00" {
			t.Errorf("%s 收到 %q", user, got)
		}
	}
	if args, _ := os.ReadFile(filepath.Join(dir, "args")); string(args) != "pi nonull\nme nonull\n" {
		t.Errorf("参数是 %q", args)
	}
}

func TestPasswordKind(t *testing.T) {
	for _, c := range []struct {
		set  string
		sudo fakeSudo
		want string
	}{
		{testPassword, "sudo-pass", `"password_kind":"panel"`}, {"", "sudo-pass", `"password_kind":"sudo"`}, {"", noSudo, `"password_kind":""`},
	} {
		s := &server{cfg: Config{Password: c.set}, monitor: newMonitor(t.TempDir()), power: &fakePower{}, settings: &settingsStore{}, sudo: c.sudo}
		w := httptest.NewRecorder()
		s.handleInfo(w, nil)
		if body := w.Body.String(); !strings.Contains(body, c.want) || strings.Contains(body, "-pass") ||
			strings.Contains(body, errNoSudoPassword.EN) != (c.want == `"password_kind":""`) {
			t.Errorf("得到 %s", body)
		}
	}
}
