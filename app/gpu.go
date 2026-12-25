package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// gpuCounters 是显卡的一次读数。不同驱动给的东西不一样，只会有其中一种。
type gpuCounters struct {
	busy    map[string]uint64 // 树莓派：每个队列累计忙了多久，单位为纳秒
	clock   uint64            // 上面这些数字的读取时间，单位为纳秒
	idle    *float64          // Intel：累计空闲了多久，单位为毫秒
	percent *float64          // AMD：直接就是使用率
}

// readGPU 找第一张读得到使用率的显卡，没有就返回 nil。NVIDIA 的驱动不提供这些文件，读不到。
func (m *Monitor) readGPU() (c *gpuCounters, card string) {
	cards, _ := filepath.Glob(filepath.Join(m.sysDir, "class/drm/card[0-9]"))
	for _, card := range cards {
		if data, err := os.ReadFile(filepath.Join(card, "device/gpu_stats")); err == nil {
			if c, err := parseGPUStats(string(data)); err == nil {
				return c, card
			}
		}
		if v, err := readNumber(filepath.Join(card, "device/gpu_busy_percent")); err == nil {
			return &gpuCounters{percent: &v}, card
		}
		for _, file := range []string{"gt/gt0/rc6_residency_ms", "power/rc6_residency_ms", "device/tile0/gt0/gtidle/idle_residency_ms"} {
			if v, err := readNumber(filepath.Join(card, file)); err == nil {
				return &gpuCounters{idle: &v}, card
			}
		}
	}
	return nil, ""
}

// gpuDriver 是显卡驱动的名称，例如 v3d、i915、amdgpu。
func (m *Monitor) gpuDriver() string {
	c, card := m.readGPU()
	if c == nil {
		return ""
	}
	link, _ := os.Readlink(filepath.Join(card, "device/driver"))
	return strings.TrimPrefix(filepath.Base(link), ".")
}

// parseGPUStats 解析 v3d 的 gpu_stats：队列、读取时间、任务数、累计时间。
func parseGPUStats(text string) (*gpuCounters, error) {
	c := &gpuCounters{busy: map[string]uint64{}}
	for line := range strings.Lines(text) {
		fields := strings.Fields(line)
		// cpu 队列用的是处理器，不是显卡
		if len(fields) != 4 || fields[0] == "queue" || fields[0] == "cpu" {
			continue
		}
		clock, err1 := strconv.ParseUint(fields[1], 10, 64)
		busy, err2 := strconv.ParseUint(fields[3], 10, 64)
		if err := errors.Join(err1, err2); err != nil {
			return nil, err
		}
		c.clock, c.busy[fields[0]] = clock, busy
	}
	if len(c.busy) == 0 {
		return nil, errors.New("unexpected gpu_stats format")
	}
	return c, nil
}

// gpuBetween 算出两次读数之间的使用率，算不出来时返回 nil。
func gpuBetween(a, b *gpuCounters, elapsed time.Duration) *float64 {
	var used float64
	switch {
	case b == nil:
		return nil
	case b.percent != nil:
		used = *b.percent
	case a == nil:
		return nil
	case b.idle != nil && a.idle != nil && elapsed > 0 && *b.idle >= *a.idle:
		used = 100 - 100*(*b.idle-*a.idle)/(elapsed.Seconds()*1000)
	case b.busy != nil && a.busy != nil && b.clock > a.clock:
		// 队列会同时工作，所以取最忙的一个，不能相加
		for queue, busy := range b.busy {
			if before := a.busy[queue]; busy > before {
				used = max(used, 100*float64(busy-before)/float64(b.clock-a.clock))
			}
		}
	default:
		return nil
	}
	used = round1(min(max(used, 0), 100))
	return &used
}
