package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// Link 是页面底部的跳转链接。
type Link struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Config 全部来自环境变量，每台主机在 docker-compose.override.yml 里各自设置。
type Config struct {
	Listen       string          // 监听地址，默认只听本机，由 Tailscale Serve 转发进来
	HostDir      string          // 宿主机文件在容器内的挂载位置
	HostName     string          // 页面上显示的名称，不设置就用系统主机名
	Links        []Link          // 跳转链接
	StopNote     string          // 关机会停掉哪些服务，显示在确认弹窗里
	AllowedUsers map[string]bool // 允许的 Tailscale 账号，空表示不检查
	DryRun       bool            // 测试模式：只记录，不执行关机和重启
}

func loadConfig(getenv func(string) string) (Config, error) {
	cfg := Config{
		Listen:       orDefault(getenv("LISTEN"), "127.0.0.1:9180"),
		HostDir:      orDefault(getenv("HOST_DIR"), "/host"),
		HostName:     strings.TrimSpace(getenv("HOST_NAME")),
		StopNote:     strings.TrimSpace(getenv("STOP_NOTE")),
		AllowedUsers: map[string]bool{},
	}

	links, err := parseLinks(getenv("LINKS"))
	if err != nil {
		return cfg, err
	}
	cfg.Links = links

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
		return cfg, fmt.Errorf("DRY_RUN 只能是 1 或 0，现在是 %q", v)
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
			return nil, fmt.Errorf("LINKS 格式不对：%q，应为 名称=https://地址", item)
		}
		links = append(links, Link{Name: name, URL: target})
	}
	return links, nil
}

func orDefault(value, fallback string) string {
	if value = strings.TrimSpace(value); value != "" {
		return value
	}
	return fallback
}

func configFromEnv() (Config, error) { return loadConfig(os.Getenv) }
