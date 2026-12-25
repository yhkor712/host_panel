package main

import (
	"bufio"
	"bytes"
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
)

const (
	cpuReuse = time.Second            // 这么短时间内重复读取，直接用上次的结果
	cpuStale = 30 * time.Second       // 上次采样太旧就重新采两次
	cpuGap   = 300 * time.Millisecond // 重新采样时两次之间的间隔
)

// Usage 是一项容量数据，单位为字节。
type Usage struct {
	Total   uint64  `json:"total"`
	Used    uint64  `json:"used"`
	Percent float64 `json:"percent"`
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
}

type cpuSample struct {
	idle, total uint64
	at          time.Time
}

// Monitor 只在有人请求时读取数据，没有后台任务。
type Monitor struct {
	procDir, sysDir, hostDir string

	mu         sync.Mutex
	last       cpuSample
	cpuPercent float64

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

	s.UptimeSeconds = keep(m, "开机时间", func() (float64, error) { return m.firstNumber("uptime") })
	s.Load1 = keep(m, "负载", func() (float64, error) { return m.firstNumber("loadavg") })
	s.CPUPercent = keep(m, "CPU", m.cpu)
	s.Memory = keep(m, "内存", m.memory)
	s.Disk = keep(m, "硬盘", m.disk)
	s.Temperature = keep(m, "温度", m.temperature)
	return s
}

func keep[T any](m *Monitor, name string, read func() (T, error)) *T {
	v, err := read()
	if err != nil {
		if _, seen := m.logged.LoadOrStore(name, true); !seen {
			log.Printf("读不到%s：%v", name, err)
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

func (m *Monitor) osName() string {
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
		return 0, fmt.Errorf("%s 是空的", file)
	}
	return strconv.ParseFloat(fields[0], 64)
}

// cpu 用两次采样之间的差值算使用率。
func (m *Monitor) cpu() (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	age := time.Since(m.last.at)
	if !m.last.at.IsZero() && age < cpuReuse {
		return m.cpuPercent, nil
	}
	if m.last.at.IsZero() || age > cpuStale {
		first, err := m.sampleCPU()
		if err != nil {
			return 0, err
		}
		m.last = first
		time.Sleep(cpuGap)
	}
	now, err := m.sampleCPU()
	if err != nil {
		m.last = cpuSample{}
		return 0, err
	}
	m.cpuPercent = cpuBetween(m.last, now)
	m.last = now
	return m.cpuPercent, nil
}

func (m *Monitor) sampleCPU() (cpuSample, error) {
	data, err := os.ReadFile(filepath.Join(m.procDir, "stat"))
	if err != nil {
		return cpuSample{}, err
	}
	line, _, _ := bytes.Cut(data, []byte("\n"))
	s, err := parseCPU(string(line))
	s.at = time.Now()
	return s, err
}

// parseCPU 解析 /proc/stat 第一行：cpu user nice system idle iowait irq softirq steal …
// 后面的 guest 已经算在 user 里，不能重复加。
func parseCPU(line string) (cpuSample, error) {
	fields := strings.Fields(line)
	if len(fields) < 6 || fields[0] != "cpu" {
		return cpuSample{}, errors.New("/proc/stat 格式不对")
	}
	var s cpuSample
	for i, f := range fields[1:min(len(fields), 9)] {
		n, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return cpuSample{}, err
		}
		s.total += n
		if i == 3 || i == 4 {
			s.idle += n
		}
	}
	return s, nil
}

func cpuBetween(a, b cpuSample) float64 {
	total := float64(b.total) - float64(a.total)
	idle := float64(b.idle) - float64(a.idle)
	if total <= 0 {
		return 0
	}
	return round1(min(max(100*(total-idle)/total, 0), 100))
}

func (m *Monitor) memory() (Usage, error) {
	f, err := os.Open(filepath.Join(m.procDir, "meminfo"))
	if err != nil {
		return Usage{}, err
	}
	defer f.Close()

	var total, available uint64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total, _ = strconv.ParseUint(fields[1], 10, 64)
		case "MemAvailable:":
			available, _ = strconv.ParseUint(fields[1], 10, 64)
		}
	}
	if total == 0 || available > total {
		return Usage{}, errors.New("/proc/meminfo 格式不对")
	}
	used := total - available
	return Usage{Total: total * 1024, Used: used * 1024, Percent: percent(used, total)}, nil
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
		return Usage{}, errors.New("硬盘容量为 0")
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
		return 0, errors.New("没有可用的温度传感器")
	}
	return best, nil
}

func percent(used, total uint64) float64 { return round1(100 * float64(used) / float64(total)) }

func round1(v float64) float64 { return math.Round(v*10) / 10 }
