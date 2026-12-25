package main

import (
	"embed"
	"encoding/json"
	"flag"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed static
var staticFiles embed.FS

type server struct {
	cfg     Config
	monitor *Monitor
	power   Power
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "检查服务是否正常，供 Docker 使用")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.LUTC)

	cfg, err := configFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	if *healthcheck {
		os.Exit(checkHealth(cfg.Listen))
	}

	s := &server{cfg: cfg, monitor: newMonitor(cfg.HostDir)}
	if cfg.DryRun {
		s.power = dryRun{}
		log.Print("测试模式：不会真的关机或重启")
	} else {
		s.power = logind{socket: filepath.Join(cfg.HostDir, "run/dbus/system_bus_socket")}
	}
	for action := range powerMethods {
		if err := s.power.Can(action); err != nil {
			log.Printf("%s 不可用：%v", action, err)
		}
	}

	log.Printf("主机面板已启动：http://%s", cfg.Listen)
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           s.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}

func (s *server) routes() http.Handler {
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		log.Fatal(err)
	}

	app := http.NewServeMux()
	app.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	app.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, static, "index.html")
	})
	app.HandleFunc("GET /api/info", s.handleInfo)
	app.HandleFunc("GET /api/status", s.handleStatus)
	app.HandleFunc("POST /api/power", s.handlePower)

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	// 没有登录，所以必须挡住别的网页偷偷发来的关机请求
	root.Handle("/", http.NewCrossOriginProtection().Handler(s.onlyAllowed(withHeaders(app))))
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

// onlyAllowed 在设置了 ALLOWED_USERS 时检查账号。账号由 Tailscale Serve 写入，浏览器无法伪造。
func (s *server) onlyAllowed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(s.cfg.AllowedUsers) > 0 && !s.cfg.AllowedUsers[strings.ToLower(tailscaleUser(r))] {
			http.Error(w, "这个 Tailscale 账号没有权限", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func tailscaleUser(r *http.Request) string { return r.Header.Get("Tailscale-User-Login") }

func (s *server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	powerErrors := map[string]string{}
	for action := range powerMethods {
		if err := s.power.Can(action); err != nil {
			powerErrors[action] = err.Error()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"links":        s.cfg.Links,
		"stop_note":    s.cfg.StopNote,
		"dry_run":      s.cfg.DryRun,
		"power_errors": powerErrors,
	})
}

func (s *server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	status := s.monitor.Read()
	if s.cfg.HostName != "" {
		status.Host = s.cfg.HostName
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *server) handlePower(w http.ResponseWriter, r *http.Request) {
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "只接受 JSON")
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式不对")
		return
	}
	if _, ok := powerMethods[body.Action]; !ok {
		writeError(w, http.StatusBadRequest, "只支持 poweroff 和 reboot")
		return
	}

	who := tailscaleUser(r)
	if who == "" {
		who = "未知账号"
	}
	log.Printf("%s 请求 %s", who, body.Action)
	if err := s.power.Do(body.Action); err != nil {
		log.Printf("%s 失败：%v", body.Action, err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]string{"error": message})
}

func checkHealth(listen string) int {
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + listen + "/healthz")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return 1
	}
	return 0
}
