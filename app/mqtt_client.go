package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// 只发送数据的 MQTT 3.1.1 客户端。只用到其中几种消息，所以不用另外加程序库。

const (
	mqttTimeout   = 10 * time.Second
	mqttKeepAlive = 90 // 秒。这么久没有消息，服务器就当作离线
)

const (
	packetConnect    = 0x10
	packetConnAck    = 0x20
	packetPublish    = 0x30
	packetPing       = 0xC0
	packetPong       = 0xD0
	packetDisconnect = 0xE0
)

type mqttClient struct {
	conn   net.Conn
	reader *bufio.Reader
}

type mqttMessage struct {
	topic   string
	payload []byte
}

// mqttAddress 解析服务器地址，可以写 192.168.0.10、host:1883 或 mqtts://host。
func mqttAddress(server string) (address string, secure bool, err error) {
	wrong := inputError{Text{"Server must be an address like 192.168.0.10:1883", "服务器格式应为 192.168.0.10:1883"}}
	if !strings.Contains(server, "://") {
		server = "mqtt://" + server
	}
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" || len(server) > 255 || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false, wrong
	}
	port := u.Port()
	switch u.Scheme {
	case "mqtt":
		port = orDefault(port, "1883")
	case "mqtts":
		port, secure = orDefault(port, "8883"), true
	default:
		return "", false, wrong
	}
	return net.JoinHostPort(u.Hostname(), port), secure, nil
}

// dialMQTT 连上服务器。will 是断线时由服务器代发的消息。
func dialMQTT(ctx context.Context, cfg MQTTConfig, clientID string, will mqttMessage) (*mqttClient, error) {
	address, secure, err := mqttAddress(cfg.Server)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, mqttTimeout)
	defer cancel()
	var conn net.Conn
	if secure {
		conn, err = (&tls.Dialer{}).DialContext(ctx, "tcp", address)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, Text{"Can't reach the server", "无法连接服务器"}.because(networkReason(err))
	}
	c := &mqttClient{conn: conn, reader: bufio.NewReader(conn)}
	if err := c.connect(cfg, clientID, will); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *mqttClient) connect(cfg MQTTConfig, clientID string, will mqttMessage) error {
	const cleanSession, hasWill, retainWill, hasPassword, hasUser = 0x02, 0x04, 0x20, 0x40, 0x80
	flags := byte(cleanSession | hasWill | retainWill)
	fields := append(mqttText(clientID), append(mqttText(will.topic), mqttText(string(will.payload))...)...)
	if cfg.Username != "" {
		flags |= hasUser
		fields = append(fields, mqttText(cfg.Username)...)
		if cfg.Password != "" {
			flags |= hasPassword
			fields = append(fields, mqttText(cfg.Password)...)
		}
	}
	body := append(mqttText("MQTT"), 4, flags)
	body = binary.BigEndian.AppendUint16(body, mqttKeepAlive)
	if err := c.send(packetConnect, append(body, fields...)); err != nil {
		return mqttLost(err)
	}
	answer, err := c.wait(packetConnAck)
	if err != nil {
		return mqttLost(err)
	}
	if len(answer) != 2 {
		return Text{"Not an MQTT server", "不是 MQTT 服务器"}
	}
	switch answer[1] {
	case 0:
		return nil
	case 4, 5:
		return Text{"Wrong MQTT username or password", "MQTT 用户名或密码错误"}
	default:
		return Text{"Server refused the connection", "服务器拒绝连接"}
	}
}

// publish 发送一条消息，服务器会留着最新的一份。内容为空时表示清掉它。
func (c *mqttClient) publish(m mqttMessage) error {
	const retain = 0x01
	return c.send(packetPublish|retain, append(mqttText(m.topic), m.payload...))
}

// ping 确认服务器还在，并且收到了前面的消息。
func (c *mqttClient) ping() error {
	if err := c.send(packetPing, nil); err != nil {
		return err
	}
	_, err := c.wait(packetPong)
	return err
}

func (c *mqttClient) close() {
	_ = c.send(packetDisconnect, nil)
	c.conn.Close()
}

func (c *mqttClient) send(kind byte, body []byte) error {
	packet := []byte{kind}
	for n := len(body); ; {
		digit := byte(n % 128)
		if n /= 128; n == 0 {
			packet = append(packet, digit)
			break
		}
		packet = append(packet, digit|0x80)
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(mqttTimeout))
	_, err := c.conn.Write(append(packet, body...))
	return err
}

// wait 等某一种回应，其他的略过。
func (c *mqttClient) wait(kind byte) ([]byte, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(mqttTimeout))
	for {
		got, err := c.reader.ReadByte()
		if err != nil {
			return nil, err
		}
		size, err := binary.ReadUvarint(c.reader)
		if err != nil {
			return nil, err
		}
		if size > 1024 {
			return nil, Text{"Not an MQTT server", "不是 MQTT 服务器"}
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(c.reader, body); err != nil {
			return nil, err
		}
		if got&0xF0 == kind {
			return body, nil
		}
	}
}

func mqttText(s string) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...)
}

func mqttLost(err error) error {
	var known Text
	if errors.As(err, &known) {
		return known
	}
	return Text{"Connection lost", "连接中断"}.because(networkReason(err))
}

// networkReason 只留下原因，不重复地址和“dial tcp”这些字。
func networkReason(err error) error {
	var notFound *net.DNSError
	var timeout net.Error
	var code syscall.Errno
	switch {
	case errors.As(err, &notFound):
		return Text{"host not found", "找不到主机"}
	case errors.As(err, &timeout) && timeout.Timeout():
		return Text{"no response", "没有回应"}
	case errors.Is(err, syscall.ECONNREFUSED):
		return Text{"connection refused", "连接被拒绝"}
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return Text{"closed by the server", "被服务器关闭"}
	case errors.As(err, &code):
		return code
	}
	return err
}
