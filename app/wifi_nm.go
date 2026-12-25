package main

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

// NetworkManager：Raspberry Pi OS 和 Ubuntu 桌面版的方式。

const (
	nmService  = "org.freedesktop.NetworkManager"
	nmPath     = dbus.ObjectPath("/org/freedesktop/NetworkManager")
	nmSettings = dbus.ObjectPath("/org/freedesktop/NetworkManager/Settings")

	checkpointDeleteNew = 0x02 // 恢复时删掉刚加的网络，以后不会再自动去连它
)

type nmBackend struct{ socket string }

func (b nmBackend) with(timeout time.Duration, do func(n nm, device dbus.ObjectPath) error) error {
	return withNM(b.socket, timeout, func(n nm) error {
		device, err := n.device()
		if err != nil {
			return err
		}
		return do(n, device)
	})
}

func (b nmBackend) networks() (list []WiFiNetwork, err error) {
	err = b.with(10*time.Second, func(n nm, device dbus.ObjectPath) error {
		list, err = n.networks(device)
		return err
	})
	return list, err
}

// scan 请求重新扫描。太频繁时 NetworkManager 会拒绝，这时用现有结果就好。
func (b nmBackend) scan() error {
	return b.with(10*time.Second, func(n nm, device dbus.ObjectPath) error {
		_ = n.call(device, ".Device.Wireless.RequestScan", []any{map[string]dbus.Variant{}})
		return nil
	})
}

func (nmBackend) note() Text { return Text{} }

// start 建立检查点。计时在 NetworkManager 里，所以这个程序崩溃或断线也会恢复。
func (b nmBackend) start(req WiFiRequest, security string, useSaved bool) (wifiAttempt, error) {
	a := &nmAttempt{backend: b, req: req, security: security}
	err := b.with(20*time.Second, func(n nm, device dbus.ObjectPath) error {
		if useSaved {
			saved, err := n.savedNetworks()
			if err != nil {
				return err
			}
			a.saved = saved[req.SSID]
		}
		if err := n.call(nmPath, ".CheckpointCreate", []any{
			[]dbus.ObjectPath{device}, uint32(rollbackAfter.Seconds()), uint32(checkpointDeleteNew),
		}, &a.checkpoint); err != nil {
			return Text{"Can't create a restore point, not switched", "无法创建恢复点，未切换"}.because(err)
		}
		return nil
	})
	return a, err
}

type nmAttempt struct {
	backend    nmBackend
	req        WiFiRequest
	security   string
	saved      dbus.ObjectPath
	checkpoint dbus.ObjectPath
}

func (a *nmAttempt) connect() error {
	return a.backend.with(connectTimeout+10*time.Second, func(n nm, device dbus.ObjectPath) error {
		var active, created dbus.ObjectPath
		var err error
		if a.saved != "" {
			err = n.call(nmPath, ".ActivateConnection", []any{a.saved, device, dbus.ObjectPath("/")}, &active)
		} else {
			err = n.call(nmPath, ".AddAndActivateConnection",
				[]any{a.req.profile(a.security), device, dbus.ObjectPath("/")}, &created, &active)
		}
		if err != nil {
			return err
		}
		return n.waitActive(device, active)
	})
}

func (a *nmAttempt) keep() (Text, error) {
	return Text{}, withNM(a.backend.socket, 10*time.Second, func(n nm) error {
		return n.call(nmPath, ".CheckpointDestroy", []any{a.checkpoint})
	})
}

func (a *nmAttempt) undo() error {
	return withNM(a.backend.socket, 30*time.Second, func(n nm) error {
		var result map[string]uint32
		return n.call(nmPath, ".CheckpointRollback", []any{a.checkpoint}, &result)
	})
}

// nm 是一次 D-Bus 连接。每次操作单独连接，平时不占资源。
type nm struct {
	conn *dbus.Conn
	ctx  context.Context
}

func withNM(socket string, timeout time.Duration, do func(nm) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := dbus.Connect("unix:path="+socket, dbus.WithContext(ctx))
	if err != nil {
		return Text{"Can't reach D-Bus", "无法连接 D-Bus"}.because(err)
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

	list := []WiFiNetwork{}
	for _, path := range points {
		props, err := n.properties(path, ".AccessPoint")
		if err != nil {
			continue // 扫描期间网络可能刚好消失
		}
		ssid := string(value[[]byte](props, "Ssid"))
		if ssid == "" || !utf8.ValidString(ssid) {
			continue
		}
		list = append(list, WiFiNetwork{
			SSID:   ssid,
			Signal: int(value[byte](props, "Strength")),
			Security: securityOf(value[uint32](props, "Flags"),
				value[uint32](props, "WpaFlags")|value[uint32](props, "RsnFlags")),
			Saved:  saved[ssid] != "",
			Active: path == active,
		})
	}
	return mergeNetworks(list), nil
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
	return Text{"Connection timed out", "连接超时"}
}

func (n nm) failure(device dbus.ObjectPath) error {
	props, _ := n.properties(device, ".Device")
	reason := value[[]any](props, "StateReason")
	if len(reason) == 2 {
		switch reason[1] {
		case uint32(7), uint32(8), uint32(9), uint32(10):
			return Text{"Password may be wrong", "密码可能有误"}
		case uint32(5), uint32(6), uint32(15), uint32(16), uint32(17):
			return Text{"No IP address received", "无法获取 IP 地址"}
		case uint32(53):
			return Text{"Network not found", "未找到该网络"}
		}
	}
	return Text{"Password may be wrong or signal too weak", "密码可能有误或信号过弱"}
}
