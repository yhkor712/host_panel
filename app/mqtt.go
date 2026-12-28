package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	publishEvery = 30 * time.Second
	mqttRetry    = 30 * time.Second // 连不上时，隔这么久再试
)

// MQTTConfig 单独保存，因为里面有密码。Server 为空表示不发送。
type MQTTConfig struct {
	Server    string `json:"server"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	Topic     string `json:"topic"`     // 同一个服务器上，每台主机要不一样
	Discovery bool   `json:"discovery"` // 让 Home Assistant 自动加入这台主机
}

// MQTTState 是给页面看的，不包含密码。
type MQTTState struct {
	Server      string `json:"server"`
	Username    string `json:"username"`
	HasPassword bool   `json:"has_password"`
	Discovery   bool   `json:"discovery"`
	Topic       string `json:"topic"`
	Connected   bool   `json:"connected"`
	Error       Text   `json:"error,omitzero"`
}

// MQTTRequest 是页面送来的设置。Password 为 null 表示沿用保存过的。
type MQTTRequest struct {
	Server    string  `json:"server"`
	Username  string  `json:"username"`
	Password  *string `json:"password"`
	Topic     string  `json:"topic"`
	Discovery bool    `json:"discovery"`
}

// Publisher 定时把主机数据发送到 MQTT 服务器。
type Publisher struct {
	path  string
	name  string // Home Assistant 里显示的名称，默认的主题也用它
	model string
	read  func() Status

	mu        sync.Mutex
	config    MQTTConfig
	connected bool
	problem   error
	changed   chan struct{} // 设置改过
	stopped   chan struct{} // run 已经结束
	stop      context.CancelFunc
}

func newPublisher(path, name, model string, read func() Status) *Publisher {
	p := &Publisher{path: path, name: name, model: model, read: read, changed: make(chan struct{}, 1), stopped: make(chan struct{})}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &p.config)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("cannot read MQTT settings: %v", err)
		p.config = MQTTConfig{}
	}
	p.config.Topic = orDefault(p.config.Topic, "host_panel/"+safeName(name))
	return p
}

var notInTopic = regexp.MustCompile(`[^a-z0-9_-]+`)

// safeName 只留下主题里能用的字。
func safeName(name string) string {
	return orDefault(strings.Trim(notInTopic.ReplaceAllString(strings.ToLower(name), "_"), "_"), "host")
}

var topicPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$`)

func (c MQTTConfig) state() string  { return c.Topic + "/state" }
func (c MQTTConfig) status() string { return c.Topic + "/status" }

// id 是 Home Assistant 用来分辨主机的名称。
func (c MQTTConfig) id() string { return safeName(c.Topic) }

func (p *Publisher) State() MQTTState {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := MQTTState{
		Server: p.config.Server, Username: p.config.Username, HasPassword: p.config.Password != "", Discovery: p.config.Discovery,
		Topic: p.config.Topic, Connected: p.connected,
	}
	if p.problem != nil {
		s.Error = textOf(p.problem)
	}
	return s
}

var errPasswordAgain = inputError{Text{"Enter the MQTT password again", "请重新输入 MQTT 密码"}}

// Save 保存设置并马上重新连接。
func (p *Publisher) Save(r MQTTRequest) error {
	next := MQTTConfig{Server: strings.TrimSpace(r.Server), Username: strings.TrimSpace(r.Username), Topic: strings.TrimSpace(r.Topic), Discovery: r.Discovery}
	if next.Server != "" {
		if _, _, err := mqttAddress(next.Server); err != nil {
			return err
		}
	}
	if r.Password != nil {
		next.Password = *r.Password
	}
	if len(next.Username) > 255 || len(next.Password) > 255 {
		return inputError{Text{"MQTT username or password is too long", "MQTT 用户名或密码过长"}}
	}
	if next.Password != "" && next.Username == "" {
		return inputError{Text{"Enter the MQTT username", "请输入 MQTT 用户名"}}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	next.Topic = orDefault(next.Topic, p.config.Topic)
	if !topicPattern.MatchString(next.Topic) || len(next.Topic) > 100 {
		return inputError{Text{"Topic can only use letters, digits, _, - and /", "主题仅支持英文、数字、_、- 和 /"}}
	}
	if r.Password == nil && next.Server != "" && next.Username != "" && p.config.Password != "" {
		// 打开设置不用密码，所以不能让人改个地址就把保存过的密码送到别的服务器
		if next.Server != p.config.Server || next.Username != p.config.Username {
			return errPasswordAgain
		}
		next.Password = p.config.Password
	}
	if next == p.config {
		return nil
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := writeSettings(p.path, data, 0o600); err != nil {
		return err
	}
	p.config, p.connected, p.problem = next, false, nil
	select {
	case p.changed <- struct{}{}:
	default:
	}
	return nil
}

func (p *Publisher) current() MQTTConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.config
}

// setState 记下连接情况，同样的错误只写一次日志。
func (p *Publisher) setState(cfg MQTTConfig, connected bool, problem error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cfg != p.config {
		return // 设置刚改过，这是旧的结果
	}
	switch {
	case connected && !p.connected:
		log.Printf("MQTT connected, publishing to %s", cfg.state())
	case problem != nil && (p.problem == nil || p.problem.Error() != problem.Error()):
		log.Printf("MQTT: %v", problem)
	}
	p.connected, p.problem = connected, problem
}

func (p *Publisher) start() {
	ctx, cancel := context.WithCancel(context.Background())
	p.stop = cancel
	go p.run(ctx)
}

// close 告诉服务器这台主机离线了。
func (p *Publisher) close() {
	p.stop()
	select {
	case <-p.stopped:
	case <-time.After(3 * time.Second):
	}
}

func (p *Publisher) run(ctx context.Context) {
	defer close(p.stopped)
	for ctx.Err() == nil {
		cfg := p.current()
		var retry <-chan time.Time // 没有设置服务器时一直等
		if cfg.Server != "" {
			err := p.session(ctx, cfg)
			if err == nil {
				continue // 设置改过，或者要停止
			}
			p.setState(cfg, false, err)
			retry = time.After(mqttRetry)
		}
		select {
		case <-ctx.Done():
		case <-p.changed:
		case <-retry:
		}
	}
}

// session 连上后一直发送，直到出错、设置改变或停止。
func (p *Publisher) session(ctx context.Context, cfg MQTTConfig) error {
	status := cfg.status()
	// 用随机名称，两边同名时服务器会一直踢掉另一个
	c, err := dialMQTT(ctx, cfg, "host_panel_"+rand.Text()[:12], mqttMessage{status, []byte("offline")})
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer c.close()

	announced := map[string]bool{}
	ticker := time.NewTicker(publishEvery)
	defer ticker.Stop()
	first := true
	for {
		data := mqttData(p.read())
		var messages []mqttMessage
		if cfg.Discovery {
			messages = p.discovery(cfg, data, announced)
		}
		payload, err := json.Marshal(data)
		if err != nil {
			return err
		}
		messages = append(messages, mqttMessage{cfg.state(), payload})
		if first {
			messages = append(messages, mqttMessage{status, []byte("online")})
			first = false
		}
		for _, m := range messages {
			if err := c.publish(m); err != nil {
				return mqttLost(err)
			}
		}
		if err := c.ping(); err != nil {
			return mqttLost(err)
		}
		p.setState(cfg, true, nil)

		select {
		case <-ctx.Done():
			_ = c.publish(mqttMessage{status, []byte("offline")})
			return nil
		case <-p.changed:
			p.leave(c, cfg, p.current())
			return nil
		case <-ticker.C:
		}
	}
}

// leave 在改设置后清掉不再需要的内容，否则会一直留在服务器和 Home Assistant 里。
func (p *Publisher) leave(c *mqttClient, old, next MQTTConfig) {
	moved := next.Server != old.Server || next.Topic != old.Topic
	if old.Discovery && (moved || !next.Discovery) {
		for _, e := range mqttEntities {
			_ = c.publish(mqttMessage{topic: old.discoveryTopic(e)})
		}
	}
	if moved {
		_ = c.publish(mqttMessage{topic: old.state()})
		_ = c.publish(mqttMessage{topic: old.status()})
	}
	_ = c.ping() // 等服务器收完再断开
}

/* ---------- 发送的内容 ---------- */

// mqttData 是发送出去的数据，这台主机没有的项目不会出现。
func mqttData(s Status) map[string]any {
	data := map[string]any{"reboot_required": s.RebootRequired}
	number := func(name string, v *float64) {
		if v != nil {
			data[name] = *v
		}
	}
	number("cpu_percent", s.CPUPercent)
	number("gpu_percent", s.GPUPercent)
	number("load1", s.Load1)
	number("temperature", s.Temperature)
	number("ssd_temperature", s.SSDTemp)
	number("fan_rpm", s.FanRPM)
	number("uptime_seconds", s.UptimeSeconds)
	for name, u := range map[string]*Usage{"memory": s.Memory, "swap": s.Swap, "disk": s.Disk} {
		if u != nil {
			data[name+"_percent"], data[name+"_used"], data[name+"_total"] = u.Percent, u.Used, u.Total
		}
	}
	if s.Network != nil {
		data["download"], data["upload"] = s.Network.RxPerSec, s.Network.TxPerSec
	}
	if s.Battery != nil {
		number("battery_percent", s.Battery.Percent)
		number("battery_voltage", s.Battery.Voltage)
	}
	if s.LowVoltage != nil {
		data["low_voltage"] = *s.LowVoltage
	}
	return data
}

type mqttEntity struct {
	key, name, unit, class, icon string
	yesNo                        bool
}

// Home Assistant 里会出现的项目
var mqttEntities = []mqttEntity{
	{key: "cpu_percent", name: "CPU", unit: "%", icon: "mdi:cpu-64-bit"},
	{key: "gpu_percent", name: "GPU", unit: "%", icon: "mdi:expansion-card"},
	{key: "memory_percent", name: "Memory", unit: "%", icon: "mdi:memory"},
	{key: "disk_percent", name: "Disk", unit: "%", icon: "mdi:harddisk"},
	{key: "temperature", name: "Temperature", unit: "°C", class: "temperature"},
	{key: "ssd_temperature", name: "SSD temperature", unit: "°C", class: "temperature"},
	{key: "fan_rpm", name: "Fan", unit: "rpm", icon: "mdi:fan"},
	{key: "download", name: "Download", unit: "B/s", class: "data_rate"},
	{key: "upload", name: "Upload", unit: "B/s", class: "data_rate"},
	{key: "battery_percent", name: "Battery", unit: "%", class: "battery"},
	{key: "battery_voltage", name: "Battery voltage", unit: "V", class: "voltage"},
	{key: "reboot_required", name: "Reboot required", icon: "mdi:restart-alert", yesNo: true},
	{key: "low_voltage", name: "Low voltage", class: "problem", yesNo: true},
}

func (c MQTTConfig) discoveryTopic(e mqttEntity) string {
	kind := "sensor"
	if e.yesNo {
		kind = "binary_sensor"
	}
	return "homeassistant/" + kind + "/" + c.id() + "/" + e.key + "/config"
}

// discovery 返回还没有介绍过的项目，读得到的才介绍。
func (p *Publisher) discovery(cfg MQTTConfig, data map[string]any, announced map[string]bool) []mqttMessage {
	var messages []mqttMessage
	for _, e := range mqttEntities {
		if _, found := data[e.key]; !found || announced[e.key] {
			continue
		}
		config := map[string]any{
			"name": e.name, "unique_id": cfg.id() + "_" + e.key,
			"state_topic": cfg.state(), "availability_topic": cfg.status(),
			"value_template": "{{ value_json." + e.key + " }}",
			"device":         map[string]any{"identifiers": []string{cfg.id()}, "name": p.name, "model": p.model, "sw_version": "Host Panel " + version},
			"origin":         map[string]any{"name": "Host Panel", "sw_version": version},
		}
		if e.yesNo {
			config["value_template"] = "{{ 'ON' if value_json." + e.key + " else 'OFF' }}"
		} else {
			config["unit_of_measurement"], config["state_class"] = e.unit, "measurement"
		}
		if e.class != "" {
			config["device_class"] = e.class
		}
		if e.class == "data_rate" {
			config["suggested_unit_of_measurement"], config["suggested_display_precision"] = "kB/s", 1
		}
		if e.icon != "" {
			config["icon"] = e.icon
		}
		payload, err := json.Marshal(config)
		if err != nil {
			continue
		}
		announced[e.key] = true
		messages = append(messages, mqttMessage{cfg.discoveryTopic(e), payload})
	}
	return messages
}

func mqttPath(dataDir string) string { return filepath.Join(dataDir, "mqtt.json") }
