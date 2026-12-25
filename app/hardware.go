package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Hardware 是很少变化的主机信息，页面只在打开和重新连上时读取。
type Hardware struct {
	Model  string   `json:"model"`
	Cores  int      `json:"cores"`
	MaxMHz *float64 `json:"max_mhz"`
	Kernel string   `json:"kernel"`
	GPU    string   `json:"gpu"` // 驱动名称，读不到使用率时为空
}

func (m *Monitor) Hardware() Hardware {
	kernel, _ := os.ReadFile(filepath.Join(m.procDir, "sys/kernel/osrelease"))
	return Hardware{
		Model:  m.model(),
		Cores:  runtime.NumCPU(),
		MaxMHz: optional(func() (float64, error) { return m.cpuMHz("cpuinfo_max_freq") }),
		Kernel: strings.TrimSpace(string(kernel)),
		GPU:    m.gpuDriver(),
	}
}

// model 在树莓派上是机型，在普通电脑上是 CPU 型号。
func (m *Monitor) model() string {
	data, err := os.ReadFile(filepath.Join(m.procDir, "cpuinfo"))
	if err != nil {
		return ""
	}
	cpu := ""
	for line := range strings.Lines(string(data)) {
		key, value, _ := strings.Cut(line, ":")
		switch strings.TrimSpace(key) {
		case "Model":
			return strings.TrimSpace(value)
		case "model name":
			cpu = strings.TrimSpace(value)
		}
	}
	return cpu
}
