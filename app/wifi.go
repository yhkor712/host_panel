package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

const (
	nmService  = "org.freedesktop.NetworkManager"
	nmPath     = dbus.ObjectPath("/org/freedesktop/NetworkManager")
	nmSettings = dbus.ObjectPath("/org/freedesktop/NetworkManager/Settings")

	checkpointDeleteNew = 0x02 // 恢复时删掉刚加的网络，以后不会再自动去连它
)

// 用变量是为了让测试能缩短时间
var (
	// 切换后这么久没有确认，NetworkManager 就自己恢复原来的网络。
	// 计时在 NetworkManager 里，所以这个程序崩溃或断线也会恢复。
	rollbackAfter = 120 * time.Second
	// 连接新网络最多等这么久，失败就提前恢复
	connectTimeout = 45 * time.Second
	// 开始切换前稍等，让“已开始”的回应先送到页面
	switchDelay = time.Second
)

// WiFiNetwork 是扫描到的一个网络，同名的合并成一个。
type WiFiNetwork struct {
	SSID     string `json:"ssid"`
	Signal   int    `json:"signal"` // 0–100
	Security string `json:"security"`
	Saved    bool   `json:"saved"`
	Active   bool   `json:"active"`
}

// 加密方式。企业网络、WEP 和 OWE 归为不支持。
const (
	securityOpen        = "open"
	securityPSK         = "wpa-psk"
	securitySAE         = "sae"
	securityUnsupported = "unsupported"
)

// WiFiSwitch 是正在进行的切换。Connected 表示已连上新网络，等页面确认。
type WiFiSwitch struct {
	SSID      string `json:"ssid"`
	Connected bool   `json:"connected"`
}

// WiFiResult 是上一次切换的结果。
type WiFiResult struct {
	SSID  string `json:"ssid"`
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

type WiFiState struct {
	Available bool          `json:"available"`
	Reason    string        `json:"reason"` // 不能设置的原因
	Networks  []WiFiNetwork `json:"networks"`
	Switching *WiFiSwitch   `json:"switching"`
	Last      *WiFiResult   `json:"last"`
}

// WiFi 通过 NetworkManager 查看和切换无线网络。
type WiFi struct {
	socket string

	mu         sync.Mutex
	switching  *WiFiSwitch
	checkpoint dbus.ObjectPath
	last       *WiFiResult
}

var (
	errNotManaged = errors.New("这台主机的 WiFi 不是由 NetworkManager 管理，不能在这里设置")
	errNoWiFi     = errors.New("没有 WiFi 网卡")
	errBusy       = errors.New("正在切换网络，请稍等")
)

// inputError 是用户填错的内容。
type inputError struct{ message string }

func (e inputError) Error() string { return e.message }

// nm 是一次 D-Bus 连接。每次操作单独连接，平时不占资源。
type nm struct {
	conn *dbus.Conn
	ctx  context.Context
}

func (w *WiFi) withNM(timeout time.Duration, do func(nm) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := dbus.Connect("unix:path="+w.socket, dbus.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("连不上宿主机的 D-Bus：%w", err)
	}
	defer conn.Close()
	return do(nm{conn, ctx})
}

func (n nm) call(path dbus.ObjectPath, method string, args []any, out ...any) error {
	return n.conn.Object(nmService, path).CallWithContext(n.ctx, nmService+method, 0, args...).Store(out...)
}

func (n nm) properties(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	var props map[string]dbus.Variant
	err := n.conn.Object(nmService, path).
		CallWithContext(n.ctx, "org.freedesktop.DBus.Properties.GetAll", 0, nmService+iface).Store(&props)
	return props, err
}

// value 取出属性，类型不对时返回零值。
func value[T any](props map[string]dbus.Variant, key string) T {
	v, _ := props[key].Value().(T)
	return v
}

// device 找到由 NetworkManager 管理的 WiFi 网卡。
func (n nm) device() (dbus.ObjectPath, error) {
	var devices []dbus.ObjectPath
	if err := n.call(nmPath, ".GetDevices", nil, &devices); err != nil {
		var dbusErr dbus.Error
		if errors.As(err, &dbusErr) && dbusErr.Name == "org.freedesktop.DBus.Error.ServiceUnknown" {
			return "", errNotManaged
		}
		return "", err
	}
	found := errNoWiFi
	for _, path := range devices {
		props, err := n.properties(path, ".Device")
		if err != nil || value[uint32](props, "DeviceType") != 2 {
			continue
		}
		if value[bool](props, "Managed") {
			return path, nil
		}
		found = errNotManaged
	}
	return "", found
}

// State 返回可用网络和切换进度。
func (w *WiFi) State() WiFiState {
	state := WiFiState{Networks: []WiFiNetwork{}}
	err := w.withNM(10*time.Second, func(n nm) error {
		device, err := n.device()
		if err != nil {
			return err
		}
		state.Available = true
		state.Networks, err = n.networks(device)
		return err
	})
	if err != nil {
		state.Reason = err.Error()
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.switching != nil {
		copied := *w.switching
		state.Switching = &copied
	}
	state.Last = w.last
	return state
}

// Scan 请求重新扫描。扫描太频繁时 NetworkManager 会拒绝，这时用现有结果就好。
func (w *WiFi) Scan() error {
	return w.withNM(10*time.Second, func(n nm) error {
		device, err := n.device()
		if err != nil {
			return err
		}
		_ = n.call(device, ".Device.Wireless.RequestScan", []any{map[string]dbus.Variant{}})
		return nil
	})
}

func (n nm) networks(device dbus.ObjectPath) ([]WiFiNetwork, error) {
	var points []dbus.ObjectPath
	if err := n.call(device, ".Device.Wireless.GetAllAccessPoints", nil, &points); err != nil {
		return []WiFiNetwork{}, err
	}
	wireless, err := n.properties(device, ".Device.Wireless")
	if err != nil {
		return []WiFiNetwork{}, err
	}
	active := value[dbus.ObjectPath](wireless, "ActiveAccessPoint")
	saved, err := n.savedNetworks()
	if err != nil {
		return []WiFiNetwork{}, err
	}

	bySSID := map[string]WiFiNetwork{}
	for _, path := range points {
		props, err := n.properties(path, ".AccessPoint")
		if err != nil {
			continue // 扫描期间网络可能刚好消失
		}
		ssid := string(value[[]byte](props, "Ssid"))
		if ssid == "" || !utf8.ValidString(ssid) {
			continue
		}
		network := WiFiNetwork{
			SSID:   ssid,
			Signal: int(value[byte](props, "Strength")),
			Security: securityOf(value[uint32](props, "Flags"),
				value[uint32](props, "WpaFlags")|value[uint32](props, "RsnFlags")),
			Saved:  saved[ssid] != "",
			Active: path == active,
		}
		if old, ok := bySSID[ssid]; ok {
			network.Active = network.Active || old.Active
			if old.Signal > network.Signal {
				network.Signal, network.Security = old.Signal, old.Security
			}
		}
		bySSID[ssid] = network
	}

	list := make([]WiFiNetwork, 0, len(bySSID))
	for _, network := range bySSID {
		list = append(list, network)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Active != b.Active {
			return a.Active
		}
		if a.Signal != b.Signal {
			return a.Signal > b.Signal
		}
		return a.SSID < b.SSID
	})
	return list, nil
}

// securityOf 解析 NM80211ApSecurityFlags。同时支持 WPA2 和 WPA3 时用兼容性更好的 WPA2。
func securityOf(flags, key uint32) string {
	const privacy, psk, sae, otherKeys = 0x1, 0x100, 0x400, 0x200 | 0x800 | 0x2000
	switch {
	case key&psk != 0:
		return securityPSK
	case key&sae != 0:
		return securitySAE
	case key&otherKeys != 0, flags&privacy != 0:
		return securityUnsupported
	default:
		return securityOpen
	}
}

// savedNetworks 返回已保存的 WiFi 名称和对应的配置。
func (n nm) savedNetworks() (map[string]dbus.ObjectPath, error) {
	var paths []dbus.ObjectPath
	if err := n.call(nmSettings, ".Settings.ListConnections", nil, &paths); err != nil {
		return nil, err
	}
	saved := map[string]dbus.ObjectPath{}
	for _, path := range paths {
		var settings map[string]map[string]dbus.Variant
		if err := n.call(path, ".Settings.Connection.GetSettings", nil, &settings); err != nil {
			continue
		}
		wireless := settings["802-11-wireless"]
		mode := value[string](wireless, "mode")
		if ssid := string(value[[]byte](wireless, "ssid")); ssid != "" && (mode == "" || mode == "infrastructure") {
			saved[ssid] = path
		}
	}
	return saved, nil
}

// WiFiRequest 是页面提交的内容。密码为空表示用已保存的配置，或者网络没有密码。
type WiFiRequest struct {
	SSID     string `json:"ssid"`
	Password string `json:"password"`
	Hidden   bool   `json:"hidden"`
}

func (r WiFiRequest) validate() error {
	if r.SSID == "" || len(r.SSID) > 32 {
		return inputError{"WiFi 名称不能为空，也不能超过 32 字节"}
	}
	if n := len(r.Password); n > 0 && (n < 8 || n > 63) {
		return inputError{"WiFi 密码应为 8 到 63 个字符"}
	}
	for _, c := range []byte(r.Password) {
		if c < 0x20 || c > 0x7e {
			return inputError{"WiFi 密码只能用英文、数字和符号"}
		}
	}
	return nil
}

// profile 生成新网络的配置。
func (r WiFiRequest) profile(security string) map[string]map[string]dbus.Variant {
	v := dbus.MakeVariant
	settings := map[string]map[string]dbus.Variant{
		"connection": {
			"id": v(r.SSID), "type": v("802-11-wireless"), "autoconnect": v(true),
		},
		"802-11-wireless": {
			"ssid": v([]byte(r.SSID)), "mode": v("infrastructure"), "hidden": v(r.Hidden),
		},
		"ipv4": {"method": v("auto")},
		"ipv6": {"method": v("auto")},
	}
	if security != securityOpen {
		settings["802-11-wireless-security"] = map[string]dbus.Variant{
			"key-mgmt": v(security), "psk": v(r.Password),
		}
	}
	return settings
}

// Connect 先建立检查点，再在后台切换。返回时还没有开始切换，这样页面能收到回应。
func (w *WiFi) Connect(req WiFiRequest) error {
	if err := req.validate(); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.switching != nil {
		return errBusy
	}

	return w.withNM(20*time.Second, func(n nm) error {
		device, err := n.device()
		if err != nil {
			return err
		}
		networks, err := n.networks(device)
		if err != nil {
			return err
		}
		saved, err := n.savedNetworks()
		if err != nil {
			return err
		}
		security, existing, err := choose(req, networks, saved[req.SSID])
		if err != nil {
			return err
		}

		var checkpoint dbus.ObjectPath
		if err := n.call(nmPath, ".CheckpointCreate", []any{
			[]dbus.ObjectPath{device}, uint32(rollbackAfter.Seconds()), uint32(checkpointDeleteNew),
		}, &checkpoint); err != nil {
			return fmt.Errorf("不能建立自动恢复点，所以没有切换：%w", err)
		}
		w.checkpoint = checkpoint
		w.switching = &WiFiSwitch{SSID: req.SSID}
		w.last = nil
		go w.run(req, device, security, existing, checkpoint, time.Now().Add(rollbackAfter))
		return nil
	})
}

// choose 决定用已保存的配置还是新建一个。
func choose(req WiFiRequest, networks []WiFiNetwork, saved dbus.ObjectPath) (security string, existing dbus.ObjectPath, err error) {
	security = securityPSK
	if req.Password == "" {
		security = securityOpen
	}
	for _, network := range networks {
		if network.SSID == req.SSID {
			security = network.Security
		}
	}
	switch {
	case security == securityUnsupported:
		return "", "", inputError{"不支持这种加密方式"}
	case req.Password == "" && saved != "":
		return security, saved, nil
	case req.Password == "" && security != securityOpen:
		return "", "", inputError{"这个 WiFi 需要密码"}
	}
	return security, "", nil
}

func (w *WiFi) run(req WiFiRequest, device dbus.ObjectPath, security string, existing, checkpoint dbus.ObjectPath, deadline time.Time) {
	time.Sleep(switchDelay)

	err := w.withNM(connectTimeout+10*time.Second, func(n nm) error {
		var active, created dbus.ObjectPath
		var err error
		if existing != "" {
			err = n.call(nmPath, ".ActivateConnection", []any{existing, device, dbus.ObjectPath("/")}, &active)
		} else {
			err = n.call(nmPath, ".AddAndActivateConnection",
				[]any{req.profile(security), device, dbus.ObjectPath("/")}, &created, &active)
		}
		if err != nil {
			return err
		}
		return n.waitActive(device, active)
	})
	if err != nil {
		w.rollback(checkpoint, "连不上："+err.Error())
		return
	}

	w.mu.Lock()
	if w.checkpoint == checkpoint {
		w.switching.Connected = true
	}
	w.mu.Unlock()

	// 等页面确认。没有确认的话，NetworkManager 会在到期时自己恢复
	time.Sleep(time.Until(deadline) + 2*time.Second)
	w.finish(checkpoint, WiFiResult{SSID: req.SSID, Error: "页面没能通过新网络连回主机，已恢复原来的网络"})
}

func (n nm) waitActive(device, active dbus.ObjectPath) error {
	const activated, deactivating = 2, 3
	for deadline := time.Now().Add(connectTimeout); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		props, err := n.properties(active, ".Connection.Active")
		state := value[uint32](props, "State")
		if err == nil && state == activated {
			return nil
		}
		// 连接失败后，这个对象会变成断开状态或直接消失
		if err != nil || state >= deactivating {
			return n.failure(device)
		}
	}
	return errors.New("等太久没有连上")
}

func (n nm) failure(device dbus.ObjectPath) error {
	props, _ := n.properties(device, ".Device")
	reason := value[[]any](props, "StateReason")
	if len(reason) == 2 {
		switch reason[1] {
		case uint32(7), uint32(8), uint32(9), uint32(10):
			return errors.New("密码可能不对")
		case uint32(5), uint32(6), uint32(15), uint32(16), uint32(17):
			return errors.New("没有拿到 IP 地址")
		case uint32(53):
			return errors.New("找不到这个 WiFi")
		}
	}
	return errors.New("密码可能不对，或者信号太弱")
}

func (w *WiFi) rollback(checkpoint dbus.ObjectPath, reason string) {
	err := w.withNM(30*time.Second, func(n nm) error {
		var result map[string]uint32
		return n.call(nmPath, ".CheckpointRollback", []any{checkpoint}, &result)
	})
	if err != nil {
		log.Printf("提前恢复网络失败，等 NetworkManager 到期自动恢复：%v", err)
	}
	w.mu.Lock()
	ssid := w.switching.SSID
	w.mu.Unlock()
	w.finish(checkpoint, WiFiResult{SSID: ssid, Error: reason + "。已恢复原来的网络"})
}

// Confirm 由页面在重新连上主机后调用，保留新网络。
func (w *WiFi) Confirm() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.switching == nil || !w.switching.Connected {
		return inputError{"没有等待确认的切换"}
	}
	if err := w.withNM(10*time.Second, func(n nm) error {
		return n.call(nmPath, ".CheckpointDestroy", []any{w.checkpoint})
	}); err != nil {
		return fmt.Errorf("确认失败，网络会自动恢复：%w", err)
	}
	w.finishLocked(WiFiResult{SSID: w.switching.SSID, OK: true})
	return nil
}

func (w *WiFi) finish(checkpoint dbus.ObjectPath, result WiFiResult) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.checkpoint == checkpoint { // 已经确认过的就不用再处理
		w.finishLocked(result)
	}
}

func (w *WiFi) finishLocked(result WiFiResult) {
	outcome := "成功"
	if !result.OK {
		outcome = strings.TrimSuffix(result.Error, "。")
	}
	log.Printf("切换 WiFi 到 %q：%s", result.SSID, outcome)
	w.switching, w.checkpoint, w.last = nil, "", &result
}
