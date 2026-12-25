package main

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"unicode/utf8"
)

// Link 是页面底部的跳转链接。
type Link struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Config 全部来自环境变量，每台主机在 docker-compose.override.yml 里各自设置。
type Config struct {
	Listen          string          // 监听地址，没有设置网段时只听本机
	HostDir         string          // 宿主机文件在容器内的挂载位置
	DataDir         string          // 保存设置的位置
	StaticDir       string          // 开发用：直接读这里的网页文件，改了不用重新编译
	HostName        string          // 页面上显示的名称，不设置就用系统主机名
	Links           []Link          // 跳转链接
	StopNote        string          // 关机会停掉哪些服务，显示在确认弹窗里
	AllowedNetworks []netip.Prefix  // 可以直接打开的网段，本机总是可以
	AllowedUsers    map[string]bool // 允许的 Tailscale 账号，空表示不检查
	Password        string          // 面板密码，空表示不能关机、重启和换 WiFi
	DryRun          bool            // 测试模式：只记录，不执行关机和重启
}

func loadConfig(getenv func(string) string) (Config, error) {
	cfg := Config{
		HostDir:      orDefault(getenv("HOST_DIR"), "/host"),
		DataDir:      orDefault(getenv("DATA_DIR"), "/data"),
		StaticDir:    strings.TrimSpace(getenv("STATIC_DIR")),
		HostName:     strings.TrimSpace(getenv("HOST_NAME")),
		StopNote:     strings.TrimSpace(getenv("STOP_NOTE")),
		AllowedUsers: map[string]bool{},
		Password:     getenv("PANEL_PASSWORD"),
	}
	if n := utf8.RuneCountInString(cfg.Password); n > 0 && n < minPasswordLength {
		return cfg, fmt.Errorf("PANEL_PASSWORD is too short, use at least %d characters", minPasswordLength)
	}
	if cfg.Password != strings.TrimSpace(cfg.Password) {
		return cfg, fmt.Errorf("PANEL_PASSWORD can't start or end with a space")
	}

	links, err := parseLinks(getenv("LINKS"))
	if err != nil {
		return cfg, err
	}
	cfg.Links = links

	if cfg.AllowedNetworks, err = parseNetworks(getenv("ALLOWED_NETWORKS")); err != nil {
		return cfg, err
	}
	if cfg.Listen, err = listenAddress(getenv("LISTEN"), len(cfg.AllowedNetworks) > 0); err != nil {
		return cfg, err
	}

	for _, user := range strings.Split(getenv("ALLOWED_USERS"), ",") {
		if user = strings.ToLower(strings.TrimSpace(user)); user != "" {
			cfg.AllowedUsers[user] = true
		}
	}

	// 写错的值不能当成“关闭测试模式”，否则测试时会真的关机
	switch v := strings.ToLower(strings.TrimSpace(getenv("DRY_RUN"))); v {
	case "", "0", "false":
	case "1", "true":
		cfg.DryRun = true
	default:
		return cfg, fmt.Errorf("DRY_RUN must be 1 or 0, got %q", v)
	}
	return cfg, nil
}

// parseLinks 解析 "Dockge=https://a:5001,Cockpit=https://a:9090"。
func parseLinks(raw string) ([]Link, error) {
	links := []Link{}
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		name, target, ok := strings.Cut(item, "=")
		name, target = strings.TrimSpace(name), strings.TrimSpace(target)
		u, err := url.Parse(target)
		if !ok || name == "" || err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, fmt.Errorf("invalid LINKS item %q, use name=https://address", item)
		}
		links = append(links, Link{Name: name, URL: target})
	}
	return links, nil
}

// parseNetworks 解析 "192.168.0.0/24,100.64.0.0/10"，也可以只写一个 IP。
func parseNetworks(raw string) ([]netip.Prefix, error) {
	networks := []netip.Prefix{}
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(item)
		if addr, addrErr := netip.ParseAddr(item); addrErr == nil {
			prefix, err = addr.Prefix(addr.BitLen())
		}
		if err != nil {
			return nil, fmt.Errorf("invalid ALLOWED_NETWORKS item %q, use a range like 192.168.0.0/24 or a single IP", item)
		}
		networks = append(networks, prefix.Masked())
	}
	return networks, nil
}

// listenAddress 决定监听地址。没有设置网段就不能对外监听，否则谁都能关机。
func listenAddress(raw string, hasNetworks bool) (string, error) {
	listen := strings.TrimSpace(raw)
	if listen == "" && hasNetworks {
		return ":9180", nil
	}
	if listen == "" {
		return "127.0.0.1:9180", nil
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("invalid LISTEN %q, use address:port, for example 0.0.0.0:9180", listen)
	}
	ip := net.ParseIP(host)
	if !hasNetworks && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return "", fmt.Errorf("LISTEN %q is open to other devices, set ALLOWED_NETWORKS as well", listen)
	}
	return listen, nil
}

func orDefault(value, fallback string) string {
	if value = strings.TrimSpace(value); value != "" {
		return value
	}
	return fallback
}

func configFromEnv() (Config, error) { return loadConfig(os.Getenv) }
