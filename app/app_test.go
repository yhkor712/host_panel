package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func request(t *testing.T, cfg Config, power Power, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	s := &server{cfg: cfg, monitor: newMonitor(t.TempDir()), power: power}
	r := httptest.NewRequest(method, "https://panel.test"+path, strings.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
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
	if got := cpuBetween(a, b); got != 37.5 {
		t.Errorf("使用率 %v，应为 37.5", got)
	}
	if got := cpuBetween(b, b); got != 0 {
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
	write("proc/meminfo", "MemTotal: 400000 kB\nMemFree: 1 kB\nMemAvailable: 100000 kB\n")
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

	write("host/run/reboot-required", "")
	os.RemoveAll(dir + "/sys")
	if s = m.Read(); !s.RebootRequired || s.Temperature != nil {
		t.Errorf("重启标记 %v，没有传感器时温度应为空：%v", s.RebootRequired, s.Temperature)
	}
}
