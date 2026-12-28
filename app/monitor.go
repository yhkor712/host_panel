package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	rateReuse = 2 * sampleEvery        // 后台一直在采集，页面直接用最近一次的结果
	rateStale = 30 * time.Second       // 上次采样太旧就重新采两次
	rateGap   = 300 * time.Millisecond // 重新采样时两次之间的间隔
)

// Usage 是一项容量数据，单位为字节。
type Usage struct {
	Total   uint64  `json:"total"`
	Used    uint64  `json:"used"`
	Percent float64 `json:"percent"`
}

// Network 是所有实体网卡的合计，单位为字节。
type Network struct {
	RxPerSec float64 `json:"rx_per_sec"`
	TxPerSec float64 `json:"tx_per_sec"`
	RxTotal  uint64  `json:"rx_total"`
	TxTotal  uint64  `json:"tx_total"`
}

// Status 是页面每次刷新拿到的数据。读不到的项目为 null，页面显示“—”。
type Status struct {
	Host           string   `json:"host"`
	OS             string   `json:"os"`
	UptimeSeconds  *float64 `json:"uptime_seconds"`
	RebootRequired bool     `json:"reboot_required"`
	CPUPercent     *float64 `json:"cpu_percent"`
	Load1          *float64 `json:"load1"`
	Memory         *Usage   `json:"memory"`
	Disk           *Usage   `json:"disk"`
	Temperature    *float64 `json:"temperature"`
	Network        *Network `json:"network"`

	// 以下不是每台主机都有，没有时页面不显示
	GPUPercent *float64 `json:"gpu_percent"`
	Swap       *Usage   `json:"swap"`
	CPUMHz     *float64 `json:"cpu_mhz"`
	FanRPM     *float64 `json:"fan_rpm"`
	SSDTemp    *float64 `json:"ssd_temperature"`
	LowVoltage *bool    `json:"low_voltage"`
	Battery    *Battery `json:"battery"` // 设置里没有打开时为 null
}

// counters 是一次采样得到的累计值，两次之间的差值才是使用率和速度。
type counters struct {
	idle, total uint64
	rx, tx      uint64
	hasNet      bool
	gpu         *gpuCounters
	at          time.Time
}

type rates struct {
	cpu     float64
	gpu     *float64
	network *Network
}

// Monitor 读取主机数据。CPU 和网速由后台定时采集，其他的在有人请求时读取。
type Monitor struct {
	procDir, sysDir, hostDir string
	system                   string // 主机报告的系统名称，空的就读 os-release

	battery *batteryMonitor

	mu        sync.Mutex
	last      counters
	lastRates rates

	logged sync.Map // 每种错误只记一次，避免每 5 秒写一行日志
}

func newMonitor(hostDir string) *Monitor {
	return &Monitor{procDir: "/proc", sysDir: "/sys", hostDir: hostDir}
}

func (m *Monitor) Read() Status {
	s := Status{
		Host: m.hostName(),
		OS:   m.osName(),
	}
	_, err := os.Stat(filepath.Join(m.hostDir, "run", "reboot-required"))
	s.RebootRequired = err == nil

	s.UptimeSeconds = keep(m, "uptime", func() (float64, error) { return m.firstNumber("uptime") })
	s.Load1 = keep(m, "load", func() (float64, error) { return m.firstNumber("loadavg") })
	if r := keep(m, "CPU", m.rates); r != nil {
		s.CPUPercent, s.GPUPercent, s.Network = &r.cpu, r.gpu, r.network
	}
	s.Memory = keep(m, "memory", m.memory)
	s.Disk = keep(m, "disk", m.disk)
	s.Temperature = keep(m, "temperature", m.temperature)

	s.Swap = optional(m.swap)
	s.CPUMHz = optional(func() (float64, error) { return m.cpuMHz("scaling_cur_freq") })
	s.FanRPM = optional(func() (float64, error) { return m.hwmon("pwmfan", "fan1_input") })
	s.SSDTemp = optional(func() (float64, error) {
		v, err := m.hwmon("nvme", "temp1_input")
		return round1(v / 1000), err
	})
	s.LowVoltage = optional(func() (bool, error) {
		v, err := m.hwmon("rpi_volt", "in0_lcrit_alarm")
		return v > 0, err
	})
	s.Battery = m.battery.current()
	return s
}

// optional 用于本来就不一定有的数据，读不到不算错误。
func optional[T any](read func() (T, error)) *T {
	v, err := read()
	if err != nil {
		return nil
	}
	return &v
}

func keep[T any](m *Monitor, name string, read func() (T, error)) *T {
	v, err := read()
	if err != nil {
		if _, seen := m.logged.LoadOrStore(name, true); !seen {
			log.Printf("cannot read %s: %v", name, err)
		}
		return nil
	}
	return &v
}

func (m *Monitor) hostName() string {
	data, err := os.ReadFile(filepath.Join(m.hostDir, "hostname"))
	if name := strings.TrimSpace(string(data)); err == nil && name != "" {
		return name
	}
	name, _ := os.Hostname()
	return name
}

// hostSystem 向主机询问系统名称。snap 版 Docker 挂进来的 os-release 是 snap 自己的，会显示成 Ubuntu Core。
func hostSystem(busSocket string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := dbus.Connect("unix:path="+busSocket, dbus.WithContext(ctx))
	if err != nil {
		return "", err
	}
	defer conn.Close()
	const service = "org.freedesktop.hostname1"
	var name string
	err = conn.Object(service, "/org/freedesktop/hostname1").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, service, "OperatingSystemPrettyName").Store(&name)
	return name, err
}

func (m *Monitor) osName() string {
	if m.system != "" {
		return m.system
	}
	data, err := os.ReadFile(filepath.Join(m.hostDir, "os-release"))
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "PRETTY_NAME="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

// firstNumber 读取 /proc 下某个文件的第一个数字。
func (m *Monitor) firstNumber(file string) (float64, error) {
	data, err := os.ReadFile(filepath.Join(m.procDir, file))
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, fmt.Errorf("%s is empty", file)
	}
	return strconv.ParseFloat(fields[0], 64)
}

// rates 返回最近一次的 CPU 使用率和网速。
func (m *Monitor) rates() (rates, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.last.at.IsZero() && time.Since(m.last.at) < rateReuse {
		return m.lastRates, nil
	}
	return m.resample()
}

// refresh 马上重新采样，由后台定时执行。
func (m *Monitor) refresh() (rates, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.resample()
}

// resample 用两次采样之间的差值算 CPU 使用率和网速。
func (m *Monitor) resample() (rates, error) {
	if m.last.at.IsZero() || time.Since(m.last.at) > rateStale {
		first, err := m.sample()
		if err != nil {
			return rates{}, err
		}
		m.last = first
		time.Sleep(rateGap)
	}
	now, err := m.sample()
	if err != nil {
		m.last = counters{}
		return rates{}, err
	}
	m.lastRates = ratesBetween(m.last, now)
	m.last = now
	return m.lastRates, nil
}

func (m *Monitor) sample() (counters, error) {
	data, err := os.ReadFile(filepath.Join(m.procDir, "stat"))
	if err != nil {
		return counters{}, err
	}
	line, _, _ := bytes.Cut(data, []byte("\n"))
	c, err := parseCPU(string(line))
	c.rx, c.tx, c.hasNet = m.networkBytes()
	c.gpu, _ = m.readGPU()
	c.at = time.Now()
	return c, err
}

// networkBytes 只算实体网卡。Docker 和 Tailscale 的虚拟网卡走的也是实体网卡，再加会重复。
func (m *Monitor) networkBytes() (rx, tx uint64, found bool) {
	for _, nic := range m.physicalNICs() {
		r, err1 := readNumber(filepath.Join(nic, "statistics/rx_bytes"))
		t, err2 := readNumber(filepath.Join(nic, "statistics/tx_bytes"))
		if err1 == nil && err2 == nil {
			rx, tx, found = rx+uint64(r), tx+uint64(t), true
		}
	}
	return rx, tx, found
}

func (m *Monitor) physicalNICs() []string {
	devices, _ := filepath.Glob(filepath.Join(m.sysDir, "class/net/*/device"))
	for i, d := range devices {
		devices[i] = filepath.Dir(d)
	}
	return devices
}

func readNumber(path string) (float64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
}

// parseCPU 解析 /proc/stat 第一行：cpu user nice system idle iowait irq softirq steal …
// 后面的 guest 已经算在 user 里，不能重复加。
func parseCPU(line string) (counters, error) {
	fields := strings.Fields(line)
	if len(fields) < 6 || fields[0] != "cpu" {
		return counters{}, errors.New("unexpected /proc/stat format")
	}
	var s counters
	for i, f := range fields[1:min(len(fields), 9)] {
		n, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return counters{}, err
		}
		s.total += n
		if i == 3 || i == 4 {
			s.idle += n
		}
	}
	return s, nil
}

func ratesBetween(a, b counters) rates {
	var r rates
	if total := float64(b.total) - float64(a.total); total > 0 {
		busy := total - (float64(b.idle) - float64(a.idle))
		r.cpu = round1(min(max(100*busy/total, 0), 100))
	}
	r.gpu = gpuBetween(a.gpu, b.gpu, b.at.Sub(a.at))
	if a.hasNet && b.hasNet {
		r.network = &Network{RxTotal: b.rx, TxTotal: b.tx}
		// 网卡被拔掉或重置时累计值会变小，这一次就当作没有流量
		if seconds := b.at.Sub(a.at).Seconds(); seconds > 0 {
			if b.rx >= a.rx {
				r.network.RxPerSec = math.Round(float64(b.rx-a.rx) / seconds)
			}
			if b.tx >= a.tx {
				r.network.TxPerSec = math.Round(float64(b.tx-a.tx) / seconds)
			}
		}
	}
	return r
}

func (m *Monitor) memory() (Usage, error) {
	info, err := m.meminfo()
	if err != nil {
		return Usage{}, err
	}
	return usage(info["MemTotal:"], info["MemAvailable:"])
}

func (m *Monitor) swap() (Usage, error) {
	info, err := m.meminfo()
	if err != nil {
		return Usage{}, err
	}
	return usage(info["SwapTotal:"], info["SwapFree:"])
}

func usage(total, available uint64) (Usage, error) {
	if total == 0 || available > total {
		return Usage{}, errors.New("no data")
	}
	used := total - available
	return Usage{Total: total, Used: used, Percent: percent(used, total)}, nil
}

// meminfo 返回 /proc/meminfo 的内容，单位换算成字节。
func (m *Monitor) meminfo() (map[string]uint64, error) {
	data, err := os.ReadFile(filepath.Join(m.procDir, "meminfo"))
	if err != nil {
		return nil, err
	}
	info := map[string]uint64{}
	for line := range strings.Lines(string(data)) {
		if fields := strings.Fields(line); len(fields) >= 2 {
			if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				info[fields[0]] = kb * 1024
			}
		}
	}
	return info, nil
}

// disk 对从宿主机挂进来的文件查容量，得到的就是宿主机系统盘。算法和 df 一致。
func (m *Monitor) disk() (Usage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(filepath.Join(m.hostDir, "hostname"), &st); err != nil {
		return Usage{}, err
	}
	block := uint64(st.Bsize)
	used := (st.Blocks - st.Bfree) * block
	usable := used + st.Bavail*block
	if usable == 0 {
		return Usage{}, errors.New("disk size is 0")
	}
	return Usage{Total: st.Blocks * block, Used: used, Percent: percent(used, usable)}, nil
}

// temperature 优先取 CPU 的传感器，没有就取最高的一个。
func (m *Monitor) temperature() (float64, error) {
	zones, _ := filepath.Glob(filepath.Join(m.sysDir, "class/thermal/thermal_zone*"))
	best, found := 0.0, false
	for _, zone := range zones {
		raw, err := os.ReadFile(filepath.Join(zone, "temp"))
		if err != nil {
			continue
		}
		milli, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
		if err != nil || milli <= 0 {
			continue
		}
		value := round1(milli / 1000)
		kind, _ := os.ReadFile(filepath.Join(zone, "type"))
		switch strings.TrimSpace(string(kind)) {
		case "cpu-thermal", "cpu_thermal", "x86_pkg_temp":
			return value, nil
		}
		best, found = max(best, value), true
	}
	if !found {
		return 0, errors.New("no temperature sensor")
	}
	return best, nil
}

// hwmon 按传感器名称读取数值，例如 pwmfan 的 fan1_input。
func (m *Monitor) hwmon(sensor, file string) (float64, error) {
	names, _ := filepath.Glob(filepath.Join(m.sysDir, "class/hwmon/hwmon*/name"))
	for _, path := range names {
		if name, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(name)) == sensor {
			return readNumber(filepath.Join(filepath.Dir(path), file))
		}
	}
	return 0, errors.New("no such sensor: " + sensor)
}

func (m *Monitor) cpuMHz(file string) (float64, error) {
	khz, err := readNumber(filepath.Join(m.sysDir, "devices/system/cpu/cpu0/cpufreq", file))
	return khz / 1000, err
}

func percent(used, total uint64) float64 { return round1(100 * float64(used) / float64(total)) }

func round1(v float64) float64 { return math.Round(v*10) / 10 }
