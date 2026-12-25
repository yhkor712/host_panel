package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed static
var staticFiles embed.FS

var started = time.Now()

type server struct {
	cfg      Config
	monitor  *Monitor
	history  *History
	power    Power
	wifi     wifiControl
	password passwordGuard
	sudo     hostPassword
	update   updateControl
	settings *settingsStore
}

// wifiControl 由 WiFi 实现，测试时可以替换。
type wifiControl interface {
	State() WiFiState
	Scan() error
	Connect(WiFiRequest) error
	Confirm() error
}

// updateControl 由 Updater 实现，测试时可以替换。
type updateControl interface {
	State() UpdateState
	Check(ctx context.Context, force bool) UpdateState
	Start() error
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "check whether the service is up, used by Docker")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.LUTC)

	cfg, err := configFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	if *healthcheck {
		os.Exit(checkHealth(cfg.Listen))
	}

	busSocket := filepath.Join(cfg.HostDir, "run/dbus/system_bus_socket")
	s := &server{
		cfg:      cfg,
		monitor:  newMonitor(cfg.HostDir),
		history:  &History{},
		wifi:     &WiFi{busSocket: busSocket, wpaDir: filepath.Join(cfg.HostDir, "run/wpa_supplicant")},
		settings: openSettings(filepath.Join(cfg.DataDir, "settings.json")),
		sudo:     newSudoPassword(busSocket),
		update:   newUpdater(filepath.Join(cfg.HostDir, "run/docker.sock"), busSocket),
	}
	if s.monitor.system, err = hostSystem(busSocket); err != nil {
		log.Printf("cannot ask the host for its OS name, reading os-release: %v", err)
	}
	go s.history.run(s.monitor)
	if cfg.DryRun {
		s.power = dryRun{}
		log.Print("test mode: shutdown and reboot are not executed")
	} else {
		s.power = logind{socket: busSocket}
	}
	for action := range powerMethods {
		if err := s.power.Can(action); err != nil {
			log.Printf("%s unavailable: %v", action, err)
		}
	}

	if cfg.Password == "" {
		if err := s.sudo.ready(); err != nil {
			log.Printf("shutdown, reboot, WiFi and update are disabled: %v", err)
		} else {
			log.Print("PANEL_PASSWORD not set, using the sudo password")
		}
	}
	log.Printf("Host Panel %s started: http://%s", version, localAddress(cfg.Listen))
	if len(cfg.AllowedNetworks) > 0 {
		log.Printf("allowed networks: %v", cfg.AllowedNetworks)
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           s.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}

func (s *server) routes() http.Handler {
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		log.Fatal(err)
	}
	if s.cfg.StaticDir != "" {
		static = os.DirFS(s.cfg.StaticDir)
	}

	app := http.NewServeMux()
	app.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	app.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, static, "index.html")
	})
	app.HandleFunc("GET /api/info", s.handleInfo)
	app.HandleFunc("GET /api/status", s.handleStatus)
	app.HandleFunc("GET /api/history", s.handleHistory)
	app.HandleFunc("GET /api/network", s.handleNetwork)
	app.HandleFunc("GET /api/wifi", s.handleWiFi)
	app.HandleFunc("POST /api/wifi/scan", s.handleWiFiScan)
	app.HandleFunc("POST /api/wifi/connect", s.handleWiFiConnect)
	app.HandleFunc("POST /api/wifi/confirm", s.handleWiFiConfirm)
	app.HandleFunc("POST /api/power", s.handlePower)
	app.HandleFunc("POST /api/settings", s.handleSettings)
	app.HandleFunc("GET /api/update", s.handleUpdateState)
	app.HandleFunc("POST /api/update/check", s.handleUpdateCheck)
	app.HandleFunc("POST /api/update", s.handleUpdate)
	app.HandleFunc("POST /api/check-password", s.handleCheckPassword)

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	// 没有登录，所以必须挡住别的网页偷偷发来的关机请求
	root.Handle("/", s.onlyAllowed(http.NewCrossOriginProtection().Handler(withHeaders(app))))
	return root
}

func withHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		// 每次都取最新版本，避免新 HTML 配旧 JS
		h.Set("Cache-Control", "no-cache")
		next.ServeHTTP(w, r)
	})
}

// onlyAllowed 决定谁能打开。有两种进来的方式：
//   - 从本机转发，例如 Tailscale Serve：可以再用 ALLOWED_USERS 限制账号
//   - 从其他设备直接打开：要在 ALLOWED_NETWORKS 的网段里
func (s *server) onlyAllowed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client := clientAddr(r)
		switch {
		case client.IsLoopback():
			if len(s.cfg.AllowedUsers) > 0 && !s.cfg.AllowedUsers[strings.ToLower(tailscaleUser(r))] {
				http.Error(w, "This Tailscale account is not allowed", http.StatusForbidden)
				return
			}
		case !s.inAllowedNetwork(client):
			http.Error(w, "IP "+client.String()+" is not in ALLOWED_NETWORKS", http.StatusForbidden)
			return
		case !isLocalName(r.Host):
			http.Error(w, "Open this page with an IP or host name", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) inAllowedNetwork(client netip.Addr) bool {
	for _, network := range s.cfg.AllowedNetworks {
		if network.Contains(client) {
			return true
		}
	}
	return false
}

// clientAddr 是直接连进来的地址。不看 X-Forwarded-For，因为它可以伪造。
func clientAddr(r *http.Request) netip.Addr {
	addr, _ := netip.ParseAddrPort(r.RemoteAddr)
	return addr.Addr().Unmap().WithZone("")
}

// isLocalName 判断打开面板用的是不是内网的地址。
// 外面的网站可以把自己的域名指向内网 IP，冒充成同一个网站来发关机请求，所以要挡住。
func isLocalName(host string) bool {
	name := strings.ToLower(strings.TrimSuffix((&url.URL{Host: host}).Hostname(), "."))
	if _, err := netip.ParseAddr(name); err == nil {
		return true
	}
	if !strings.Contains(name, ".") {
		return name != ""
	}
	for _, suffix := range []string{".local", ".lan", ".home", ".home.arpa", ".internal", ".ts.net"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// tailscaleUser 由 Tailscale Serve 写入。直接连进来的人可以自己填，所以只相信本机转发的。
func tailscaleUser(r *http.Request) string {
	if !clientAddr(r).IsLoopback() {
		return ""
	}
	return r.Header.Get("Tailscale-User-Login")
}

func (s *server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	powerErrors := map[string]Text{}
	for action := range powerMethods {
		if err := s.power.Can(action); err != nil {
			powerErrors[action] = textOf(err)
		}
	}
	// 要输入哪一种密码。空的表示都不能用，这时按钮停用
	kind, passwordError := "panel", Text{}
	if s.cfg.Password == "" {
		kind = "sudo"
		if err := s.sudo.ready(); err != nil {
			kind, passwordError = "", textOf(err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"links":          s.cfg.Links,
		"stop_note":      s.cfg.StopNote,
		"dry_run":        s.cfg.DryRun,
		"password_kind":  kind,
		"password_error": passwordError,
		"power_errors":   powerErrors,
		"hardware":       s.monitor.Hardware(),
		"settings":       s.settings.get(),
	})
}

func (s *server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	status := s.monitor.Read()
	if s.cfg.HostName != "" {
		status.Host = s.cfg.HostName
	}
	// 页面靠这两项知道面板更新过，或者重新启动过
	writeJSON(w, http.StatusOK, struct {
		Status
		Version string `json:"version"`
		Started int64  `json:"started"`
	}{status, version, started.UnixNano()})
}

func (s *server) handleHistory(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Query().Get("range") {
	case "1h":
		writeJSON(w, http.StatusOK, s.history.view(time.Now(), time.Hour, time.Minute))
	case "24h":
		writeJSON(w, http.StatusOK, s.history.view(time.Now(), 24*time.Hour, 5*time.Minute))
	default:
		writeError(w, http.StatusBadRequest, Text{"range must be 1h or 24h", "range 仅支持 1h 和 24h"})
	}
}

func (s *server) handleNetwork(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.monitor.NetworkInfo())
}

func (s *server) handleWiFi(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.wifi.State())
}

func (s *server) handleWiFiScan(w http.ResponseWriter, _ *http.Request) {
	finish(w, s.wifi.Scan())
}

func (s *server) handleWiFiConnect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WiFiRequest
		PanelPassword string `json:"panel_password"`
	}
	if !readJSON(w, r, &body) || !s.passwordOK(w, r, body.PanelPassword) {
		return
	}
	// 只记名称，密码不能写进日志
	log.Printf("%s requested WiFi %q", who(r), body.SSID)
	if s.cfg.DryRun {
		writeError(w, http.StatusConflict, Text{"Test mode: WiFi not switched", "测试模式：未切换 WiFi"})
		return
	}
	finish(w, s.wifi.Connect(body.WiFiRequest))
}

func (s *server) handleWiFiConfirm(w http.ResponseWriter, _ *http.Request) {
	finish(w, s.wifi.Confirm())
}

func (s *server) handlePower(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action        string `json:"action"`
		PanelPassword string `json:"panel_password"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if _, ok := powerMethods[body.Action]; !ok {
		writeError(w, http.StatusBadRequest, Text{"Only poweroff and reboot are supported", "仅支持 poweroff 和 reboot"})
		return
	}
	if !s.passwordOK(w, r, body.PanelPassword) {
		return
	}

	log.Printf("%s requested %s", who(r), body.Action)
	err := s.power.Do(body.Action)
	if err != nil {
		log.Printf("%s failed: %v", body.Action, err)
	}
	finish(w, err)
}

// handleSettings 只改配色和链接，不影响主机，所以不用密码。
func (s *server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var next Settings
	if readJSON(w, r, &next) {
		finish(w, s.settings.save(next))
	}
}

func (s *server) handleUpdateState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.update.Check(r.Context(), false))
}

func (s *server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.update.Check(r.Context(), true))
}

func (s *server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PanelPassword string `json:"panel_password"`
	}
	if !readJSON(w, r, &body) || !s.passwordOK(w, r, body.PanelPassword) {
		return
	}
	log.Printf("%s requested a panel update", who(r))
	switch {
	case s.cfg.DryRun:
		writeError(w, http.StatusConflict, Text{"Test mode: not updated", "测试模式：未更新"})
	case s.wifi.State().Switching != nil:
		finish(w, errBusy) // 换掉程序后，就没有人负责恢复原来的 WiFi 了
	default:
		finish(w, s.update.Start())
	}
}

// handleCheckPassword 让页面在倒数之前就知道密码对不对。真正执行时还会再检查一次。
func (s *server) handleCheckPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PanelPassword string `json:"panel_password"`
	}
	if readJSON(w, r, &body) && s.passwordOK(w, r, body.PanelPassword) {
		finish(w, nil)
	}
}

// passwordOK 检查密码，不对时直接回应错误。设了 PANEL_PASSWORD 就只认它，没设才用 sudo 密码。
func (s *server) passwordOK(w http.ResponseWriter, r *http.Request, password string) bool {
	verify := s.sudo.check
	if s.cfg.Password != "" {
		verify = isPassword(s.cfg.Password)
	}
	err := s.password.check(verify, password, who(r), time.Now())
	if err == nil {
		return true
	}
	log.Printf("%s: %v", who(r), err)
	code := http.StatusForbidden
	if errors.Is(err, errTooManyPasswords) {
		code = http.StatusTooManyRequests
	}
	writeError(w, code, textOf(err))
	return false
}

func who(r *http.Request) string {
	if user := tailscaleUser(r); user != "" {
		return user
	}
	if client := clientAddr(r); !client.IsLoopback() {
		return client.String()
	}
	return "unknown account"
}

// readJSON 只接受 JSON，这样别的网页就不能用普通表单提交。
func readJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, Text{"Only JSON is accepted", "仅接受 JSON"})
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, Text{"Malformed request", "请求格式错误"})
		return false
	}
	return true
}

// finish 回应一个操作的结果。
func finish(w http.ResponseWriter, err error) {
	var invalid inputError
	switch {
	case err == nil:
		writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
	case errors.As(err, &invalid):
		writeError(w, http.StatusBadRequest, textOf(err))
	case errors.Is(err, errBusy), errors.Is(err, errNotManaged), errors.Is(err, errNoWiFi),
		errors.Is(err, errUpdating), errors.Is(err, errNotCompose):
		writeError(w, http.StatusConflict, textOf(err))
	default:
		writeError(w, http.StatusInternalServerError, textOf(err))
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, message Text) {
	writeJSON(w, code, map[string]Text{"error": message})
}

func checkHealth(listen string) int {
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + localAddress(listen) + "/healthz")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return 1
	}
	return 0
}

// localAddress 把 ":9180" 或 "0.0.0.0:9180" 换成在本机能打开的地址。
func localAddress(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if ip := net.ParseIP(host); err == nil && (host == "" || ip != nil && ip.IsUnspecified()) {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return listen
}
