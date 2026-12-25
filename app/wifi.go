package main

import (
	"errors"
	"log"
	"sort"
	"sync"
	"time"
)

// 用变量是为了让测试能缩短时间
var (
	// 切换后这么久没有确认，就恢复原来的网络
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
	Error Text   `json:"error,omitzero"`
	Note  Text   `json:"note,omitzero"` // 成功了，但有需要留意的事
}

type WiFiState struct {
	Available bool          `json:"available"`
	Reason    Text          `json:"reason,omitzero"` // 不能设置的原因，没有 WiFi 网卡时为空
	Note      Text          `json:"note,omitzero"`
	Networks  []WiFiNetwork `json:"networks"`
	Switching *WiFiSwitch   `json:"switching"`
	Last      *WiFiResult   `json:"last"`
}

// wifiBackend 是主机管理 WiFi 的一种方式。
type wifiBackend interface {
	networks() ([]WiFiNetwork, error)
	scan() error
	note() Text
	// start 做好随时能恢复的准备，但还不切换
	start(req WiFiRequest, security string, useSaved bool) (wifiAttempt, error)
}

// wifiAttempt 是一次切换。
type wifiAttempt interface {
	connect() error      // 切换，等到连上才返回
	keep() (Text, error) // 保留新网络，可以带一句说明
	undo() error         // 恢复原来的网络
}

// WiFi 负责切换流程：先连上，页面确认后才保留，否则恢复。
type WiFi struct {
	busSocket string // 宿主机的 D-Bus
	wpaDir    string // wpa_supplicant 的控制接口目录

	mu        sync.Mutex
	switching *WiFiSwitch
	attempt   wifiAttempt
	last      *WiFiResult
}

var (
	errNotManaged = Text{"NetworkManager or wpa_supplicant not found", "未找到 NetworkManager 或 wpa_supplicant"}
	errNoWiFi     = Text{"No WiFi adapter", "未检测到 WiFi 网卡"}
	errBusy       = Text{"Network switch in progress", "网络切换中"}
)

// inputError 是用户填错的内容。
type inputError struct{ Text }

// backend 判断这台主机的 WiFi 由谁管理。
func (w *WiFi) backend() (wifiBackend, error) {
	err := withNM(w.busSocket, 10*time.Second, func(n nm) error {
		_, err := n.device()
		return err
	})
	if err == nil {
		return nmBackend{socket: w.busSocket}, nil
	}
	if b, found := findWPA(w.wpaDir, w.busSocket); found {
		return b, nil
	}
	return nil, err
}

// State 返回可用网络和切换进度。
func (w *WiFi) State() WiFiState {
	state := WiFiState{Networks: []WiFiNetwork{}}
	b, err := w.backend()
	if err == nil {
		state.Available, state.Note = true, b.note()
		var list []WiFiNetwork
		if list, err = b.networks(); err == nil {
			state.Networks = list
		}
	}
	if err != nil && !errors.Is(err, errNoWiFi) {
		state.Reason = textOf(err)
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

// Scan 请求重新扫描，结果稍后出现在 State 里。切换期间不扫描，以免干扰。
func (w *WiFi) Scan() error {
	w.mu.Lock()
	busy := w.switching != nil
	w.mu.Unlock()
	if busy {
		return errBusy
	}
	b, err := w.backend()
	if err != nil {
		return err
	}
	return b.scan()
}

// WiFiRequest 是页面提交的内容。密码为空表示用已保存的配置，或者网络没有密码。
type WiFiRequest struct {
	SSID     string `json:"ssid"`
	Password string `json:"password"`
	Hidden   bool   `json:"hidden"`
}

func (r WiFiRequest) validate() error {
	if r.SSID == "" || len(r.SSID) > 32 {
		return inputError{Text{"Network name must be 1–32 bytes", "网络名称长度应为 1–32 字节"}}
	}
	if n := len(r.Password); n > 0 && (n < 8 || n > 63) {
		return inputError{Text{"WiFi password must be 8–63 characters", "WiFi 密码长度应为 8–63 个字符"}}
	}
	for _, c := range []byte(r.Password) {
		if c < 0x20 || c > 0x7e {
			return inputError{Text{"WiFi password can only use letters, digits and symbols", "WiFi 密码仅支持英文、数字和符号"}}
		}
	}
	return nil
}

// Connect 做好恢复准备后，在后台切换。返回时还没有开始切换，这样页面能收到回应。
func (w *WiFi) Connect(req WiFiRequest) error {
	if err := req.validate(); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.switching != nil {
		return errBusy
	}
	b, err := w.backend()
	if err != nil {
		return err
	}
	networks, err := b.networks()
	if err != nil {
		return err
	}
	security, useSaved, err := choose(req, networks)
	if err != nil {
		return err
	}
	attempt, err := b.start(req, security, useSaved)
	if err != nil {
		return err
	}
	w.switching, w.attempt, w.last = &WiFiSwitch{SSID: req.SSID}, attempt, nil
	go w.run(attempt, req.SSID, time.Now().Add(rollbackAfter))
	return nil
}

// choose 决定用已保存的密码还是新填的。
func choose(req WiFiRequest, networks []WiFiNetwork) (security string, useSaved bool, err error) {
	security = securityPSK
	if req.Password == "" {
		security = securityOpen
	}
	saved := false
	for _, network := range networks {
		if network.SSID == req.SSID {
			security, saved = network.Security, network.Saved
		}
	}
	switch {
	case security == securityUnsupported:
		return "", false, inputError{Text{"Security type not supported", "不支持该加密方式"}}
	case req.Password == "" && saved:
		return security, true, nil
	case req.Password == "" && security != securityOpen:
		return "", false, inputError{Text{"Enter the WiFi password", "请输入 WiFi 密码"}}
	}
	return security, false, nil
}

func (w *WiFi) run(attempt wifiAttempt, ssid string, deadline time.Time) {
	time.Sleep(switchDelay)
	if err := attempt.connect(); err != nil {
		w.giveUp(attempt, ssid, textOf(err))
		return
	}

	w.mu.Lock()
	if w.attempt == attempt {
		w.switching.Connected = true
	}
	w.mu.Unlock()

	time.Sleep(time.Until(deadline))
	w.giveUp(attempt, ssid, Text{"Panel not reachable on the new network", "新网络下无法访问面板"})
}

// giveUp 恢复原来的网络。已经确认过的切换不受影响。
func (w *WiFi) giveUp(attempt wifiAttempt, ssid string, reason Text) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.attempt != attempt {
		return
	}
	if err := attempt.undo(); err != nil {
		// NetworkManager 到期会自己恢复，这时检查点已经不在，也会走到这里
		log.Printf("restore the previous network: %v", err)
	}
	w.finish(WiFiResult{SSID: ssid, Error: Text{reason.EN + ", previous network restored", reason.ZH + "，已恢复原网络"}})
}

// Confirm 由页面在重新连上主机后调用，保留新网络。写配置要花点时间，所以在后台做。
func (w *WiFi) Confirm() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.attempt == nil || !w.switching.Connected {
		return inputError{Text{"No switch to confirm", "没有待确认的切换"}}
	}
	attempt, ssid := w.attempt, w.switching.SSID
	w.attempt = nil // 到期时不再恢复
	w.switching.Connected = false

	go func() {
		note, err := attempt.keep()
		w.mu.Lock()
		defer w.mu.Unlock()
		if err != nil {
			w.finish(WiFiResult{SSID: ssid, Error: textOf(Text{"Not saved, the previous network will be restored", "保存失败，将恢复原网络"}.because(err))})
			return
		}
		w.finish(WiFiResult{SSID: ssid, OK: true, Note: note})
	}()
	return nil
}

// finish 记下结果，调用时要持有锁。
func (w *WiFi) finish(result WiFiResult) {
	outcome := "connected"
	if !result.OK {
		outcome = result.Error.EN
	} else if result.Note != (Text{}) {
		outcome += ", " + result.Note.EN
	}
	log.Printf("WiFi switch to %q: %s", result.SSID, outcome)
	w.switching, w.attempt, w.last = nil, nil, &result
}

// mergeNetworks 合并同名网络，保留信号最强的，并排好顺序。
func mergeNetworks(all []WiFiNetwork) []WiFiNetwork {
	bySSID := map[string]WiFiNetwork{}
	for _, network := range all {
		if old, ok := bySSID[network.SSID]; ok {
			network.Active = network.Active || old.Active
			if old.Signal > network.Signal {
				network.Signal, network.Security = old.Signal, old.Security
			}
		}
		bySSID[network.SSID] = network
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
	return list
}

func signalPercent(dbm int) int { return min(max(2*(dbm+100), 0), 100) }
