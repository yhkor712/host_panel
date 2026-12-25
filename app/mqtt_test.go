package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// broker 是测试用的 MQTT 服务器，只记住收到的内容。
type broker struct {
	net.Listener
	password string

	mu       sync.Mutex
	kept     map[string]string // 留着的消息
	log      []string
	sessions int
	left     int // 正常断开的次数
}

func startBroker(t *testing.T, password string) *broker {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	b := &broker{Listener: l, password: password, kept: map[string]string{}}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go b.serve(conn)
		}
	}()
	return b
}

func (b *broker) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		kind, err := r.ReadByte()
		if err != nil {
			return
		}
		size, _ := binary.ReadUvarint(r)
		body := make([]byte, size)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		text := func() string {
			n := binary.BigEndian.Uint16(body)
			s := string(body[2 : 2+n])
			body = body[2+n:]
			return s
		}
		b.mu.Lock()
		switch kind & 0xF0 {
		case packetConnect:
			protocol, flags := text(), body[1]
			body = body[4:]
			client, willTopic, will := text(), text(), text()
			user, password := "", ""
			if flags&0x80 != 0 {
				user = text()
			}
			if flags&0x40 != 0 {
				password = text()
			}
			code := byte(0)
			if password != b.password {
				code = 5
			} else {
				b.sessions++
			}
			b.log = append(b.log, strings.Join([]string{protocol, client[:11], willTopic, will, user}, "|"))
			conn.Write([]byte{packetConnAck, 2, 0, code})
		case packetPublish:
			if kind&1 == 0 {
				b.log = append(b.log, "没有要求留着")
			}
			if topic := text(); len(body) == 0 {
				delete(b.kept, topic)
			} else {
				b.kept[topic] = string(body)
			}
		case packetPing:
			conn.Write([]byte{packetPong, 0})
		case packetDisconnect:
			b.left++
		}
		b.mu.Unlock()
	}
}

func (b *broker) messages() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.kept)
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 300 {
		if done() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("一直等不到：%s", what)
}

func TestPublisher(t *testing.T) {
	seven, no := 7.5, false
	read := func() Status {
		return Status{CPUPercent: &seven, Temperature: &seven, Memory: &Usage{Total: 200, Used: 100, Percent: 50}, LowVoltage: &no, Network: &Network{RxPerSec: 1000}}
	}
	path := mqttPath(t.TempDir())
	p := newPublisher(path, "Zero 2.W", "Pi", read)
	p.start()
	b, secret := startBroker(t, "s3cret"), "s3cret"
	server := b.Addr().String()
	bad := "wrong"

	if err := p.Save(MQTTRequest{Server: server, Username: "u", Password: &bad}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "密码错误", func() bool { return p.State().Error.EN == "Wrong MQTT username or password" })

	if err := p.Save(MQTTRequest{Server: server, Username: "u", Password: &secret, Discovery: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "连上", func() bool { return p.State().Connected })
	got := b.messages()
	var state map[string]any
	if err := json.Unmarshal([]byte(got["host_panel/zero_2_w/state"]), &state); err != nil || state["cpu_percent"] != 7.5 || state["memory_percent"] != 50.0 || state["download"] != 1000.0 || state["reboot_required"] != false {
		t.Errorf("发送的数据 %v %v", state, err)
	}
	if _, found := state["gpu_percent"]; found {
		t.Error("没有显卡时不应发送")
	}
	if got["host_panel/zero_2_w/status"] != "online" {
		t.Errorf("状态 %q", got["host_panel/zero_2_w/status"])
	}
	var sensor map[string]any
	json.Unmarshal([]byte(got["homeassistant/sensor/host_panel_zero_2_w/cpu_percent/config"]), &sensor)
	if sensor["state_topic"] != "host_panel/zero_2_w/state" || sensor["value_template"] != "{{ value_json.cpu_percent }}" || sensor["unique_id"] != "host_panel_zero_2_w_cpu_percent" {
		t.Errorf("Home Assistant 的设置 %v", sensor)
	}
	if _, found := got["homeassistant/binary_sensor/host_panel_zero_2_w/low_voltage/config"]; !found || len(got) != 2+7 {
		t.Errorf("有 %d 条消息：%v", len(got), got)
	}
	if last := b.log[len(b.log)-1]; last != "MQTT|host_panel_|host_panel/zero_2_w/status|offline|u" {
		t.Errorf("连接时送出 %s", last)
	}

	// 密码只有自己能读，也不会送到页面
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("设置文件 %v %v", info, err)
	}
	if shown, _ := json.Marshal(p.State()); strings.Contains(string(shown), secret) || !p.State().HasPassword {
		t.Errorf("页面看到 %s", shown)
	}

	// 不能让人改个地址就拿到密码
	other := startBroker(t, "")
	for _, r := range []MQTTRequest{{Server: other.Addr().String(), Username: "u"}, {Server: server, Username: "someone"}} {
		if err := p.Save(r); err != errPasswordAgain {
			t.Errorf("%+v 得到 %v", r, err)
		}
	}

	// 关掉自动加入：清掉介绍，数据照样发送
	if err := p.Save(MQTTRequest{Server: server, Username: "u"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "清掉介绍并重新连上", func() bool { return p.State().Connected && len(b.messages()) == 2 })

	// 换服务器：旧的不留东西
	empty := ""
	if err := p.Save(MQTTRequest{Server: other.Addr().String(), Password: &empty, Discovery: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "换到新的服务器", func() bool { return p.State().Connected && len(b.messages()) == 0 && len(other.messages()) == 9 })

	// 改主题：旧主题和旧的介绍都清掉
	if err := p.Save(MQTTRequest{Server: other.Addr().String(), Topic: "home/Pi-1", Discovery: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "改主题", func() bool {
		got := other.messages()
		return p.State().Connected && len(got) == 9 && got["home/Pi-1/status"] == "online" && got["homeassistant/sensor/home_pi-1/cpu_percent/config"] != ""
	})
	if err := p.Save(MQTTRequest{Server: other.Addr().String(), Topic: "host_panel/zero_2_w", Discovery: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "改回来", func() bool { return other.messages()["host_panel/zero_2_w/status"] == "online" })

	// 正常停止时说明离线。重新启动后沿用设置
	p.close()
	waitFor(t, "说明离线", func() bool { return other.messages()["host_panel/zero_2_w/status"] == "offline" })
	p = newPublisher(path, "zero 2.w", "Pi", read)
	p.start()
	waitFor(t, "重新启动后连上", func() bool { return other.messages()["host_panel/zero_2_w/status"] == "online" })

	// 清空服务器就停止发送
	if err := p.Save(MQTTRequest{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "停止发送", func() bool { return len(other.messages()) == 0 })
	if s := p.State(); s.Connected || s.Error != (Text{}) || s.HasPassword {
		t.Errorf("停止后 %+v", s)
	}
	p.close()

	// 连不上时说明原因
	b.Close()
	p = newPublisher(mqttPath(t.TempDir()), "x", "", read)
	p.start()
	defer p.close()
	p.Save(MQTTRequest{Server: server})
	waitFor(t, "说明原因", func() bool { return p.State().Error.ZH == "无法连接服务器：连接被拒绝" })
}

func TestMQTTRequests(t *testing.T) {
	for server, want := range map[string]string{
		"192.168.0.10": "192.168.0.10:1883", "host:1884": "host:1884", "mqtt://host": "host:1883", "mqtts://host/": "host:8883 tls", "[fd00::1]:1883": "[fd00::1]:1883",
		"http://host": "", "host:x": "", "user:pass@host": "", "host/topic": "", ":1883": "", "a b": "",
	} {
		got, secure, err := mqttAddress(server)
		if secure {
			got += " tls"
		}
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%s 得到 %q %v", server, got, err)
		}
	}
	for name, want := range map[string]string{"u5b": "u5b", "My Host.local": "my_host_local", "树莓派": "host", "a/+#b": "a_b"} {
		if got := safeName(name); got != want {
			t.Errorf("%s 得到 %s", name, got)
		}
	}

	s := &server{mqtt: newPublisher(filepath.Join(t.TempDir(), "mqtt.json"), "x", "", func() Status { return Status{} })}
	for body, code := range map[string]int{
		`{"server":"","username":"","password":null,"discovery":true}`: 202, `{"server":"http://x"}`: 400,
		`{"server":"x","password":"p"}`: 400, `{"server":1}`: 400, `{"topic":"a/#"}`: 400, `{"topic":"/a"}`: 400, `{"topic":"a b"}`: 400, `{"server":"x","username":"` + strings.Repeat("u", 300) + `"}`: 400,
	} {
		r := httptest.NewRequest("POST", "/api/mqtt", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if s.handleMQTT(w, r); w.Code != code {
			t.Errorf("%.60s 得到 %d %s", body, w.Code, w.Body)
		}
	}
}
