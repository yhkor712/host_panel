package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBatteryPercent(t *testing.T) {
	for _, c := range []struct {
		config BatteryConfig
		volts  float64
		want   float64
	}{
		{BatteryConfig{Type: "li-ion", Cells: 1}, 4.2, 100},
		{BatteryConfig{Type: "li-ion", Cells: 1}, 4.35, 100},
		{BatteryConfig{Type: "li-ion", Cells: 1}, 3.82, 50},
		{BatteryConfig{Type: "li-ion", Cells: 2}, 7.64, 50},
		{BatteryConfig{Type: "li-ion", Cells: 3}, 9, 0},
		{BatteryConfig{Type: "li-ion", Cells: 1}, 0, 0},
		{BatteryConfig{Type: "lifepo4", Cells: 4}, 13.04, 50},
		{BatteryConfig{Type: "lead-acid", Cells: 6}, 12.732, 100},
		// 充满只到 4.06 V、3.68 V 就关机：两头是 100% 和 0%，中间照曲线
		{BatteryConfig{Type: "li-ion", Cells: 1, Full: 4.06, Empty: 3.68}, 4.06, 100},
		{BatteryConfig{Type: "li-ion", Cells: 1, Full: 4.06, Empty: 3.68}, 3.68, 0},
		{BatteryConfig{Type: "li-ion", Cells: 1, Full: 4.06, Empty: 3.68}, 3.82, 50},
	} {
		if got := c.config.percent(c.volts); got != c.want {
			t.Errorf("%+v %.2f V：%v%%，应为 %v%%", c.config, c.volts, got, c.want)
		}
	}
	for name, curve := range batteryCurves {
		for i := 1; i < len(curve); i++ {
			if curve[i][0] <= curve[i-1][0] || curve[i][1] <= curve[i-1][1] {
				t.Errorf("%s 的曲线没有由低到高", name)
			}
		}
	}
}

func TestBatteryMonitor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "battery.json")
	b := newBatteryMonitor(path, t.TempDir())
	calls, volts, problem := 0, 7.5, error(nil)
	b.read = func(string, int) (float64, error) { calls++; return volts, problem }

	// 默认关闭，不碰 I2C
	b.sample()
	if calls != 0 || b.current() != nil || (*batteryMonitor)(nil).current() != nil {
		t.Fatal("没有打开时不应读取")
	}
	cfg := b.config
	cfg.Enabled, cfg.Cells, cfg.Correction = true, 2, 1.02
	if err := b.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if got := b.current(); calls != 1 || *got.Voltage != 7.65 || *b.State().Raw != 7.5 {
		t.Errorf("读了 %d 次，%+v", calls, got)
	}

	// 电压马上变，电量慢慢变
	before := *b.current().Percent
	volts = 7.0
	b.sample()
	if got := b.current(); *got.Voltage != 7.14 || *got.Percent <= cfg.percent(7.14) || *got.Percent >= before {
		t.Errorf("%v V %v%%", *got.Voltage, *got.Percent)
	}
	for range batterySmooth {
		b.sample()
	}
	if got := b.current(); *got.Percent != cfg.percent(7.14) || len(b.recent) != batterySmooth {
		t.Errorf("一分钟后 %v%%", *got.Percent)
	}

	// 走势和 MQTT 里都有
	m := newMonitor(t.TempDir())
	m.battery = b
	if p := m.measure(); p.values[seriesVoltage] != 7.14 {
		t.Errorf("走势里是 %v", p.values[seriesVoltage])
	}
	if data := mqttData(m.Read()); data["battery_voltage"] != 7.14 || data["battery_percent"] == nil {
		t.Errorf("MQTT 里是 %v", data)
	}

	// 偶尔读不到时沿用，一直读不到才没有
	problem = errNoINA226
	b.sample()
	if b.current().Voltage == nil || b.State().Error != errNoINA226 {
		t.Error("读不到一次就没有了")
	}
	b.at = time.Now().Add(-time.Minute)
	b.sample()
	if got := b.current(); got == nil || got.Voltage != nil {
		t.Errorf("一直读不到：%+v", got)
	}
	if data := mqttData(m.Read()); data["battery_voltage"] != nil {
		t.Error("读不到时不应发送")
	}

	// 节数设错时提醒
	problem, volts = nil, 12.3
	b.sample()
	if b.State().Error == (Text{}) {
		t.Error("电压和节数不符时没有提醒")
	}

	// 重新启动后还在，文件坏了就关掉
	if got := newBatteryMonitor(path, "").config; got != cfg {
		t.Errorf("重新读到 %+v", got)
	}
	os.WriteFile(path, []byte(`{"enabled":true,"cells":99}`), 0o644)
	if newBatteryMonitor(path, "").config.Enabled {
		t.Error("设置不对时应关闭")
	}

	for name, change := range map[string]func(*BatteryConfig){
		"type":    func(c *BatteryConfig) { c.Type = "x" },
		"address": func(c *BatteryConfig) { c.Address = 0x50 },
		"cells":   func(c *BatteryConfig) { c.Cells = 0 },
		"correct": func(c *BatteryConfig) { c.Correction = 1.5 },
		"swapped": func(c *BatteryConfig) { c.Full, c.Empty = 6, 8 },
		"other":   func(c *BatteryConfig) { c.Full, c.Empty = 16.8, 12 },
	} {
		bad := cfg
		change(&bad)
		if err := b.Save(bad); !errors.As(err, new(inputError)) {
			t.Errorf("%s 应该不能保存：%v", name, err)
		}
	}
	cfg.Enabled = false
	if err := b.Save(cfg); err != nil || b.current() != nil {
		t.Error("关不掉")
	}
}

func TestReadINA226Problems(t *testing.T) {
	dir := t.TempDir()
	if _, err := readINA226(filepath.Join(dir, "dev", batteryBus), 0x44); err != errNoI2CAccess {
		t.Errorf("没有挂载：%v", err)
	}
	if _, err := readINA226(filepath.Join(dir, batteryBus), 0x44); err != errNoI2C {
		t.Errorf("没有启用：%v", err)
	}
	os.WriteFile(filepath.Join(dir, batteryBus), nil, 0o600)
	if _, err := readINA226(filepath.Join(dir, batteryBus), 0x44); err == nil || strings.Contains(err.Error(), "INA226") {
		t.Errorf("不是 I2C：%v", err)
	}
}
