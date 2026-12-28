package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	batteryBus     = "i2c-1"          // 树莓派排针上的 I2C
	batteryKeep    = 20 * time.Second // 偶尔读不到时沿用上一次的
	batterySmooth  = 12               // 电量用最近 1 分钟的平均电压算，免得负载一变就跳
	batteryAverage = 8                // 每次连续读几遍取平均
	ina226Voltage  = 0x02             // 电压寄存器，每格 1.25 mV
	ina226Step     = 0.00125
)

// BatteryConfig 是设置页面里的电池设置，单独保存在 battery.json。
type BatteryConfig struct {
	Enabled bool   `json:"enabled"`
	Address int    `json:"address"`
	Type    string `json:"type"`
	Cells   int    `json:"cells"` // 几节串联
	// 整组电池充满和用完时的电压，0 表示用这种电池的一般数值
	Full  float64 `json:"full"`
	Empty float64 `json:"empty"`
	// 校正：实际电压 = 读到的电压 × 这个数
	Correction float64 `json:"correction"`
}

// Battery 是给页面看的数值，读不到时为 null。
type Battery struct {
	Voltage *float64 `json:"voltage"`
	Percent *float64 `json:"percent"`
}

// BatteryState 是设置页面要的内容。
type BatteryState struct {
	BatteryConfig
	Battery
	Raw   *float64 `json:"raw"` // 校正前的电压
	Error Text     `json:"error,omitzero"`
}

// 每节电池静置时的电压和剩余电量，由低到高。
var batteryCurves = map[string][][2]float64{
	"li-ion":    {{3.00, 0}, {3.45, 5}, {3.68, 10}, {3.74, 20}, {3.77, 30}, {3.79, 40}, {3.82, 50}, {3.87, 60}, {3.92, 70}, {3.98, 80}, {4.06, 90}, {4.20, 100}},
	"lifepo4":   {{2.50, 0}, {3.00, 10}, {3.20, 20}, {3.22, 30}, {3.25, 40}, {3.26, 50}, {3.27, 60}, {3.30, 70}, {3.32, 80}, {3.35, 90}, {3.40, 100}},
	"lead-acid": {{1.75, 0}, {1.918, 10}, {1.943, 20}, {1.968, 30}, {1.993, 40}, {2.017, 50}, {2.040, 60}, {2.062, 70}, {2.083, 80}, {2.103, 90}, {2.122, 100}},
}

// charge 用曲线查一节电池的电量，超出两头时停在 0 或 100。
func charge(curve [][2]float64, volts float64) float64 {
	if volts <= curve[0][0] {
		return 0
	}
	for i := 1; i < len(curve); i++ {
		if a, b := curve[i-1], curve[i]; volts <= b[0] {
			return a[1] + (b[1]-a[1])*(volts-a[0])/(b[0]-a[0])
		}
	}
	return 100
}

// limits 是整组电池用完和充满的电压。
func (c BatteryConfig) limits() (empty, full float64) {
	curve, cells := batteryCurves[c.Type], float64(c.Cells)
	empty, full = curve[0][0]*cells, curve[len(curve)-1][0]*cells
	if c.Empty > 0 {
		empty = c.Empty
	}
	if c.Full > 0 {
		full = c.Full
	}
	return empty, full
}

// percent 从电压估算剩余电量。用完和充满的电压改过的话，中间按曲线重新分配。
func (c BatteryConfig) percent(volts float64) float64 {
	curve, cells := batteryCurves[c.Type], float64(c.Cells)
	empty, full := c.limits()
	low, high := charge(curve, empty/cells), charge(curve, full/cells)
	switch {
	case volts <= empty:
		return 0
	case volts >= full:
		return 100
	case high <= low:
		return round1(100 * (volts - empty) / (full - empty))
	}
	return round1(min(max(100*(charge(curve, volts/cells)-low)/(high-low), 0), 100))
}

func (c BatteryConfig) validate() error {
	curve, ok := batteryCurves[c.Type]
	switch {
	case !ok:
		return inputError{Text{"Unknown battery type", "未知的电池类型"}}
	case c.Address < 0x40 || c.Address > 0x4f:
		return inputError{Text{"INA226 address must be 0x40–0x4F", "INA226 地址范围为 0x40–0x4F"}}
	case c.Cells < 1 || c.Cells > 16:
		return inputError{Text{"Cells in series must be 1–16", "串联节数范围为 1–16"}}
	case c.Correction < 0.8 || c.Correction > 1.25:
		return inputError{Text{"Correction must be 0.8–1.25, check the wiring if it is further off", "校正系数范围为 0.8–1.25，相差更多时请检查接线"}}
	case c.Empty < 0 || c.Full < 0 || c.Full > 60 || c.Empty > 60:
		return inputError{Text{"Voltages must be 0–60 V", "电压范围为 0–60 V"}}
	}
	empty, full := c.limits()
	if empty >= full {
		return inputError{Text{"Full voltage must be higher than empty voltage", "充满电压应高于用完电压"}}
	}
	// 电压和节数对不上的话，电量会一直是 0% 或 100%
	cells := float64(c.Cells)
	if full/cells < curve[0][0] || empty/cells > curve[len(curve)-1][0] {
		return inputError{Text{"Full and empty voltages don't match the cell count", "充满和用完电压与串联节数不符"}}
	}
	return nil
}

// batteryMonitor 每 5 秒读一次 INA226。没有打开时完全不碰 I2C。
type batteryMonitor struct {
	path   string
	device string
	read   func(device string, address int) (float64, error) // 测试时可以替换

	reading sync.Mutex // 一次只读一遍
	mu      sync.Mutex
	config  BatteryConfig
	recent  []float64 // 最近的电压，校正前
	at      time.Time
	problem error
}

func newBatteryMonitor(path, hostDir string) *batteryMonitor {
	b := &batteryMonitor{
		path: path, device: filepath.Join(hostDir, "dev", batteryBus), read: readINA226,
		config: BatteryConfig{Address: 0x44, Type: "li-ion", Cells: 1, Correction: 1},
	}
	data, err := os.ReadFile(path)
	if err == nil {
		saved := b.config
		if err = json.Unmarshal(data, &saved); err == nil {
			err = saved.validate()
		}
		if err == nil {
			b.config = saved
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("cannot read battery settings: %v", err)
	}
	return b
}

// sample 读一次电压。同样的错误只写一次日志。
func (b *batteryMonitor) sample() {
	b.reading.Lock()
	defer b.reading.Unlock()
	b.mu.Lock()
	cfg := b.config
	b.mu.Unlock()
	if !cfg.Enabled {
		return
	}
	volts, err := b.read(b.device, cfg.Address)

	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.config.Enabled || b.config.Address != cfg.Address {
		return // 设置刚改过，这是旧的结果
	}
	if err != nil {
		if b.problem == nil || b.problem.Error() != err.Error() {
			log.Printf("battery: %v", err)
		}
		b.problem = err
		if time.Since(b.at) > batteryKeep {
			b.recent = nil
		}
		return
	}
	if b.recent == nil || b.problem != nil {
		log.Printf("battery: reading INA226 at 0x%x", cfg.Address)
	}
	b.recent = append(b.recent, volts)
	if len(b.recent) > batterySmooth {
		b.recent = slices.Delete(b.recent, 0, 1)
	}
	b.at, b.problem = time.Now(), nil
}

// current 返回现在的电压和电量。没有打开时返回 nil。
func (b *batteryMonitor) current() *Battery {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.config.Enabled {
		return nil
	}
	return b.values()
}

func (b *batteryMonitor) values() *Battery {
	if len(b.recent) == 0 || time.Since(b.at) > batteryKeep {
		return &Battery{}
	}
	sum := 0.0
	for _, v := range b.recent {
		sum += v
	}
	volts := round2(b.recent[len(b.recent)-1] * b.config.Correction)
	percent := b.config.percent(sum / float64(len(b.recent)) * b.config.Correction)
	return &Battery{Voltage: &volts, Percent: &percent}
}

func (b *batteryMonitor) State() BatteryState {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := BatteryState{BatteryConfig: b.config}
	if !b.config.Enabled {
		return s
	}
	s.Battery = *b.values()
	if s.Voltage != nil {
		raw := b.recent[len(b.recent)-1]
		s.Raw = &raw
		curve, cells := batteryCurves[b.config.Type], float64(b.config.Cells)
		if v := *s.Voltage / cells; v < curve[0][0]*0.8 || v > curve[len(curve)-1][0]*1.15 {
			s.Error = Text{"Voltage doesn't match the battery type and cell count", "电压与电池类型和串联节数不符"}
		}
	}
	if b.problem != nil {
		s.Error = textOf(b.problem)
	}
	return s
}

// Save 保存设置，并马上读一次，这样页面立刻知道有没有接好。
func (b *batteryMonitor) Save(next BatteryConfig) error {
	if err := next.validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	b.mu.Lock()
	if err := writeSettings(b.path, data, 0o644); err != nil {
		b.mu.Unlock()
		return err
	}
	if !next.Enabled || !b.config.Enabled || next.Address != b.config.Address {
		b.recent, b.problem = nil, nil
	}
	b.config = next
	b.mu.Unlock()
	b.sample()
	return nil
}

/* ---------- I2C ---------- */

var (
	errNoI2CAccess = Text{"No access to I2C, add /dev and device_cgroup_rules to docker-compose.yml, see README", "无法访问 I2C，请在 docker-compose.yml 加入 /dev 和 device_cgroup_rules，见 README"}
	errNoI2C       = Text{"I2C is off, run sudo raspi-config nonint do_i2c 0 on the host", "I2C 未启用，请在主机运行 sudo raspi-config nonint do_i2c 0"}
	errNoINA226    = Text{"No INA226 at this address, check the wiring", "此地址没有 INA226，请检查接线"}
	errI2CBusy     = Text{"INA226 is used by a kernel driver", "INA226 被内核驱动占用"}
)

const (
	i2cSlave     = 0x0703
	i2cSMBus     = 0x0720
	smbusRead    = 1
	smbusI2CData = 8 // I2C_SMBUS_I2C_BLOCK_DATA，和 smbus2 的 read_i2c_block_data 一样
)

type smbusRequest struct {
	direction, register uint8
	size                uint32
	data                unsafe.Pointer
}

// readINA226 只读电压，不改模块的设置，所以不影响其他也在读它的程序。
func readINA226(device string, address int) (float64, error) {
	file, err := os.OpenFile(device, os.O_RDWR, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if _, err := os.Stat(filepath.Dir(device)); err != nil {
			return 0, errNoI2CAccess
		}
		return 0, errNoI2C
	case errors.Is(err, fs.ErrPermission):
		return 0, errNoI2CAccess
	case err != nil:
		return 0, err
	}
	defer file.Close()
	fd := file.Fd()
	if _, _, code := syscall.Syscall(syscall.SYS_IOCTL, fd, i2cSlave, uintptr(address)); code != 0 {
		return 0, i2cProblem(code)
	}
	total := 0
	for range batteryAverage {
		data := new([34]byte) // 第一个字节是长度
		data[0] = 2
		request := &smbusRequest{direction: smbusRead, register: ina226Voltage, size: smbusI2CData, data: unsafe.Pointer(data)}
		_, _, code := syscall.Syscall(syscall.SYS_IOCTL, fd, i2cSMBus, uintptr(unsafe.Pointer(request)))
		runtime.KeepAlive(data)
		if code != 0 {
			return 0, i2cProblem(code)
		}
		total += int(data[1])<<8 | int(data[2])
		time.Sleep(3 * time.Millisecond) // 模块约 2 毫秒更新一次
	}
	return float64(total) / batteryAverage * ina226Step, nil
}

func i2cProblem(code syscall.Errno) error {
	switch code {
	case syscall.EREMOTEIO, syscall.ENXIO, syscall.ENODEV, syscall.EIO, syscall.ETIMEDOUT:
		return errNoINA226
	case syscall.EBUSY:
		return errI2CBusy
	}
	return code
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
