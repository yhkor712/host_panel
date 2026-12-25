package main

import (
	"context"
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

// netplan + wpa_supplicant：Ubuntu Server 的方式。
//
// 切换时只在 wpa_supplicant 里临时改，不写配置，所以让它重新读配置就能恢复。
// 确认能用之后才写进 netplan，而且只写入、不执行 netplan apply，
// 因为 apply 会重新设置所有网卡，有线网络也会断一下。

type wpaBackend struct {
	iface     string
	control   string // 控制接口的 socket
	busSocket string
}

// findWPA 找正在运行的 wpa_supplicant。目录里的 p2p-dev-* 不是网卡。
func findWPA(dir, busSocket string) (wpaBackend, bool) {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		b := wpaBackend{iface: entry.Name(), control: filepath.Join(dir, entry.Name()), busSocket: busSocket}
		if strings.HasPrefix(b.iface, "p2p-") || entry.Type()&os.ModeSocket == 0 {
			continue
		}
		if answer, err := b.ask("PING"); err == nil && answer == "PONG" {
			return b, true
		}
	}
	return wpaBackend{}, false
}

var controlCounter atomic.Uint64

// ask 发一条命令并等回应，和 wpa_cli 用的是同一个接口。
func (b wpaBackend) ask(command string) (string, error) {
	// 用抽象地址收回应，因为容器里的 /run 是只读的
	local := fmt.Sprintf("@host_panel-%d-%d", os.Getpid(), controlCounter.Add(1))
	conn, err := net.DialUnix("unixgram",
		&net.UnixAddr{Name: local, Net: "unixgram"}, &net.UnixAddr{Name: b.control, Net: "unixgram"})
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte(command)); err != nil {
		return "", err
	}
	buffer := make([]byte, 64*1024)
	n, err := conn.Read(buffer)
	return strings.TrimRight(string(buffer[:n]), "\n"), err
}

// do 发一条应该回应 OK 的命令。错误里只写命令名称，不带密码。
func (b wpaBackend) do(command string) error {
	answer, err := b.ask(command)
	if err == nil && answer != "OK" {
		err = errors.New(answer)
	}
	if err != nil {
		name, _, _ := strings.Cut(command, " ")
		return fmt.Errorf("wpa_supplicant %s：%w", name, err)
	}
	return nil
}

func (wpaBackend) note() string {
	return "重启主机后，会在保存过的 WiFi 里自动选信号好的。"
}

func (b wpaBackend) scan() error {
	answer, err := b.ask("SCAN")
	if err != nil || answer == "OK" || answer == "FAIL-BUSY" {
		return err
	}
	return errors.New("扫描失败：" + answer)
}

func (b wpaBackend) networks() ([]WiFiNetwork, error) {
	scan, err := b.ask("SCAN_RESULTS")
	if err != nil {
		return nil, err
	}
	saved, err := b.saved()
	if err != nil {
		return nil, err
	}
	status, err := b.status()
	if err != nil {
		return nil, err
	}
	return mergeNetworks(parseScan(scan, saved, status["bssid"])), nil
}

// parseScan 解析 SCAN_RESULTS：BSSID、频率、信号、标志、名称，用制表符分隔。
func parseScan(text string, saved map[string]string, activeBSSID string) []WiFiNetwork {
	list := []WiFiNetwork{}
	for line := range strings.Lines(text) {
		f := strings.SplitN(strings.TrimRight(line, "\n"), "\t", 5)
		if len(f) != 5 {
			continue
		}
		dbm, err := strconv.Atoi(f[2])
		ssid := unescapeSSID(f[4])
		if err != nil || ssid == "" || ssid[0] == 0 || !utf8.ValidString(ssid) {
			continue
		}
		list = append(list, WiFiNetwork{
			SSID: ssid, Signal: signalPercent(dbm), Security: securityOfFlags(f[3]),
			Saved: saved[ssid] != "", Active: activeBSSID != "" && f[0] == activeBSSID,
		})
	}
	return list
}

func securityOfFlags(flags string) string {
	switch {
	case strings.Contains(flags, "PSK"):
		return securityPSK
	case strings.Contains(flags, "SAE"):
		return securitySAE
	case strings.Contains(flags, "EAP"), strings.Contains(flags, "OWE"), strings.Contains(flags, "WEP"):
		return securityUnsupported
	default:
		return securityOpen
	}
}

// unescapeSSID 还原 wpa_supplicant 的转义，例如中文会写成 \xe5\x92\x96。
func unescapeSSID(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			out.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		case 'e':
			out.WriteByte(0x1b)
		case 'x':
			if i+2 < len(s) {
				if b, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
					out.WriteByte(b[0])
					i += 2
				}
			}
		default:
			out.WriteByte(s[i])
		}
	}
	return out.String()
}

// saved 返回 wpa_supplicant 已有的网络：名称 → 编号。
func (b wpaBackend) saved() (map[string]string, error) {
	text, err := b.ask("LIST_NETWORKS")
	if err != nil {
		return nil, err
	}
	saved := map[string]string{}
	for line := range strings.Lines(text) {
		if f := strings.Split(strings.TrimRight(line, "\n"), "\t"); len(f) >= 4 {
			saved[unescapeSSID(f[1])] = f[0]
		}
	}
	return saved, nil
}

func (b wpaBackend) status() (map[string]string, error) {
	text, err := b.ask("STATUS")
	if err != nil {
		return nil, err
	}
	status := map[string]string{}
	for line := range strings.Lines(text) {
		if key, value, ok := strings.Cut(strings.TrimRight(line, "\n"), "="); ok {
			status[key] = value
		}
	}
	return status, nil
}

func (b wpaBackend) start(req WiFiRequest, security string, useSaved bool) (wifiAttempt, error) {
	if security == securitySAE && strings.ContainsAny(req.Password, `"#\`) {
		// netplan 不会转义这些字符，写进去会让整个 WiFi 配置失效
		return nil, inputError{`这台主机上，WPA3 的密码不能包含 " # \`}
	}
	status, err := b.status()
	if err != nil {
		return nil, err
	}
	return &wpaAttempt{
		backend: b, req: req, security: security, useSaved: useSaved,
		previous: unescapeSSID(status["ssid"]),
	}, nil
}

type wpaAttempt struct {
	backend  wpaBackend
	req      WiFiRequest
	security string
	useSaved bool
	previous string // 切换前连着的网络
}

func (a *wpaAttempt) connect() error {
	b := a.backend
	id := ""
	if a.useSaved {
		saved, err := b.saved()
		if err != nil {
			return err
		}
		id = saved[a.req.SSID]
	} else {
		var err error
		if id, err = b.ask("ADD_NETWORK"); err != nil {
			return err
		}
		if _, err := strconv.Atoi(id); err != nil {
			return errors.New("不能添加网络：" + id)
		}
		for _, setting := range a.settings() {
			if err := b.do("SET_NETWORK " + id + " " + setting); err != nil {
				return err
			}
		}
	}
	return a.selectAndWait(id)
}

func (a *wpaAttempt) settings() []string {
	list := []string{"ssid " + hex.EncodeToString([]byte(a.req.SSID))}
	if a.req.Hidden {
		list = append(list, "scan_ssid 1")
	}
	switch a.security {
	case securityOpen:
		return append(list, "key_mgmt NONE")
	case securitySAE:
		return append(list, "key_mgmt SAE", "ieee80211w 2", `psk "`+a.req.Password+`"`)
	default:
		return append(list, "key_mgmt WPA-PSK", `psk "`+a.req.Password+`"`)
	}
}

// selectAndWait 切到指定网络，等连上并拿到 IP。
func (a *wpaAttempt) selectAndWait(id string) error {
	b := a.backend
	if err := b.do("SELECT_NETWORK " + id); err != nil {
		return err
	}
	associated := false
	settled := time.Time{}
	for deadline := time.Now().Add(connectTimeout); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		status, err := b.status()
		if err != nil {
			continue
		}
		if status["wpa_state"] != "COMPLETED" || status["id"] != id {
			settled = time.Time{}
			if text, _ := b.ask("LIST_NETWORKS"); wrongPassword(text, id) {
				return errors.New("密码可能不对")
			}
			continue
		}
		associated = true
		if settled.IsZero() {
			// 原来的 IP 会留几秒才换掉，等一下再看
			settled = time.Now().Add(4 * time.Second)
		}
		if time.Now().After(settled) && len(addresses(b.iface)) > 0 {
			return nil
		}
	}
	if associated {
		return errors.New("没有拿到 IP 地址")
	}
	return errors.New("找不到这个 WiFi，或者信号太弱")
}

// wrongPassword 看 wpa_supplicant 是不是因为验证失败暂停了这个网络。
func wrongPassword(list, id string) bool {
	for line := range strings.Lines(list) {
		if strings.HasPrefix(line, id+"\t") && strings.Contains(line, "[TEMP-DISABLED]") {
			return true
		}
	}
	return false
}

// undo 重新读取原来的配置，临时加的网络会一起清掉，然后回到切换前的网络。
func (a *wpaAttempt) undo() error {
	if err := a.backend.do("RECONFIGURE"); err != nil {
		return err
	}
	saved, err := a.backend.saved()
	if id := saved[a.previous]; err == nil && id != "" {
		return a.backend.do("SELECT_NETWORK " + id)
	}
	return a.backend.do("REASSOCIATE")
}

func (a *wpaAttempt) keep() (string, error) {
	if a.useSaved {
		return "", nil
	}
	const notSaved = "已连上，但没能保存，重启主机后会回到原来的网络："
	if err := a.writeNetplan(a.accessPoint()); err != nil {
		return notSaved + err.Error(), nil
	}
	// 让 wpa_supplicant 读一次新配置。读不了就撤销，否则下次开机整个 WiFi 都会连不上
	if err := a.backend.do("RECONFIGURE"); err != nil {
		if undoErr := a.writeNetplan(nil); undoErr != nil {
			err = fmt.Errorf("%w；撤销也失败了：%v", err, undoErr)
		}
		return notSaved + err.Error(), nil
	}
	saved, err := a.backend.saved()
	if err == nil {
		err = a.selectAndWait(saved[a.req.SSID])
	}
	if err != nil {
		return "已经保存，但重新连接时出错：" + err.Error(), nil
	}
	return "", nil
}

// accessPoint 是写进 netplan 的内容。
func (a *wpaAttempt) accessPoint() map[string]any {
	point := map[string]any{}
	if a.req.Hidden {
		point["hidden"] = true
	}
	switch a.security {
	case securityOpen:
	case securitySAE:
		point["auth"] = map[string]any{"key-management": "sae", "password": a.req.Password}
	default:
		// 存换算后的 64 位密钥：不含特殊字符，也不留下明文密码
		key, err := pbkdf2.Key(sha1.New, a.req.Password, []byte(a.req.SSID), 4096, 32)
		if err == nil {
			point["password"] = hex.EncodeToString(key)
		}
	}
	return point
}

func (a *wpaAttempt) netplanSetting(point map[string]any) string {
	var value any // nil 表示删除这个网络
	if point != nil {
		value = point
	}
	// JSON 也是合法的 YAML，名称里的特殊字符会正确转义
	text, _ := json.Marshal(map[string]any{"access-points": map[string]any{a.req.SSID: value}})
	return "network.wifis." + a.backend.iface + "=" + string(text)
}

// writeNetplan 在宿主机上执行 netplan set 和 netplan generate，只写文件，不改动正在用的网络。
func (a *wpaAttempt) writeNetplan(point map[string]any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := dbus.Connect("unix:path="+a.backend.busSocket, dbus.WithContext(ctx))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := runOnHost(ctx, conn, "/usr/sbin/netplan", "set", a.netplanSetting(point)); err != nil {
		return err
	}
	return runOnHost(ctx, conn, "/usr/sbin/netplan", "generate")
}

// runOnHost 请宿主机的 systemd 执行一个命令，等它结束。
func runOnHost(ctx context.Context, conn *dbus.Conn, program string, args ...string) error {
	const service, manager = "org.freedesktop.systemd1", "org.freedesktop.systemd1.Manager"
	systemd := conn.Object(service, "/org/freedesktop/systemd1")
	unit := fmt.Sprintf("host-panel-%d.service", time.Now().UnixNano())

	type property struct {
		Name  string
		Value dbus.Variant
	}
	type command struct {
		Path          string
		Argv          []string
		IgnoreFailure bool
	}
	type auxiliary struct {
		Name       string
		Properties []property
	}
	properties := []property{
		{"Description", dbus.MakeVariant("主机面板：保存 WiFi")},
		{"Type", dbus.MakeVariant("oneshot")},
		{"RemainAfterExit", dbus.MakeVariant(true)}, // 结束后保留状态，才能查结果
		{"ExecStart", dbus.MakeVariant([]command{{program, append([]string{program}, args...), false}})},
	}
	var job dbus.ObjectPath
	if err := systemd.CallWithContext(ctx, manager+".StartTransientUnit", 0,
		unit, "fail", properties, []auxiliary{}).Store(&job); err != nil {
		return err
	}
	defer func() {
		_ = systemd.CallWithContext(ctx, manager+".StopUnit", 0, unit, "replace").Err
		_ = systemd.CallWithContext(ctx, manager+".ResetFailedUnit", 0, unit).Err
	}()

	var path dbus.ObjectPath
	if err := systemd.CallWithContext(ctx, manager+".GetUnit", 0, unit).Store(&path); err != nil {
		return err
	}
	for {
		state, err := conn.Object(service, path).GetProperty("org.freedesktop.systemd1.Unit.ActiveState")
		if err != nil {
			return err
		}
		switch state.Value() {
		case "active":
			return nil
		case "failed":
			return fmt.Errorf("%s %s 执行失败", filepath.Base(program), args[0])
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
