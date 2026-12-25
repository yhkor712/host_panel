package main

import (
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// NIC 是一张实体网卡。
type NIC struct {
	Name      string   `json:"name"`
	WiFi      bool     `json:"wifi"`
	Connected bool     `json:"connected"`
	IPs       []string `json:"ips"`
	MAC       string   `json:"mac"`
	SpeedMbps *float64 `json:"speed_mbps"` // 只有网线才有
	SSID      string   `json:"ssid"`       // 以下只有 WiFi 才有
	SignalDBm *float64 `json:"signal_dbm"`
}

// NetworkInfo 是网络连接情况，速度在 Status 里。
type NetworkInfo struct {
	NICs         []NIC    `json:"nics"`
	Gateway      string   `json:"gateway"`
	DNS          []string `json:"dns"`
	TailscaleIPs []string `json:"tailscale_ips"`
}

func (m *Monitor) NetworkInfo() NetworkInfo {
	info := NetworkInfo{
		NICs:         []NIC{},
		Gateway:      m.gateway(),
		DNS:          m.dns(),
		TailscaleIPs: addresses("tailscale0"),
	}
	for _, dir := range m.physicalNICs() {
		info.NICs = append(info.NICs, m.nic(dir))
	}
	return info
}

func (m *Monitor) nic(dir string) NIC {
	n := NIC{Name: filepath.Base(dir)}
	n.IPs = addresses(n.Name)
	n.MAC = readText(filepath.Join(dir, "address"))
	n.Connected = readText(filepath.Join(dir, "operstate")) == "up"
	_, err := os.Stat(filepath.Join(dir, "phy80211"))
	n.WiFi = err == nil

	if n.WiFi {
		n.SignalDBm = optional(func() (float64, error) { return m.signal(n.Name) })
		if n.Connected {
			n.SSID = currentSSID(n.Name)
		}
	} else if speed, err := readNumber(filepath.Join(dir, "speed")); err == nil && speed > 0 {
		n.SpeedMbps = &speed
	}
	return n
}

func readText(path string) string {
	data, _ := os.ReadFile(path)
	return strings.TrimSpace(string(data))
}

// addresses 返回一张网卡的 IPv4 地址，没有这张网卡时为空。
func addresses(name string) []string {
	ips := []string{}
	nic, err := net.InterfaceByName(name)
	if err != nil {
		return ips
	}
	addrs, _ := nic.Addrs()
	for _, addr := range addrs {
		if n, ok := addr.(*net.IPNet); ok && n.IP.To4() != nil {
			ips = append(ips, n.IP.String())
		}
	}
	return ips
}

// signal 解析 /proc/net/wireless：wlan0: 0000 58. -52. …，第三列是信号强度。
func (m *Monitor) signal(name string) (float64, error) {
	data, err := os.ReadFile(filepath.Join(m.procDir, "net/wireless"))
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) > 3 && fields[0] == name+":" {
			return strconv.ParseFloat(strings.TrimSuffix(fields[3], "."), 64)
		}
	}
	return 0, os.ErrNotExist
}

// gateway 从 /proc/net/route 找优先级最高的默认路由。地址是小端序的十六进制。
func (m *Monitor) gateway() string {
	data, err := os.ReadFile(filepath.Join(m.procDir, "net/route"))
	if err != nil {
		return ""
	}
	best, lowest := "", 0
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		raw, err := hex.DecodeString(f[2])
		metric, _ := strconv.Atoi(f[6])
		if err != nil || len(raw) != 4 || (best != "" && metric >= lowest) {
			continue
		}
		best, lowest = net.IPv4(raw[3], raw[2], raw[1], raw[0]).String(), metric
	}
	return best
}

// dns 优先读宿主机的真实 DNS，而不是 127.0.0.53 这种本机转发地址。
func (m *Monitor) dns() []string {
	servers := []string{}
	for _, path := range []string{
		filepath.Join(m.hostDir, "run/systemd/resolve/resolv.conf"),
		filepath.Join(m.hostDir, "run/NetworkManager/resolv.conf"),
		"/etc/resolv.conf",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		seen := map[string]bool{}
		for line := range strings.Lines(string(data)) {
			if f := strings.Fields(line); len(f) >= 2 && f[0] == "nameserver" && !seen[f[1]] {
				seen[f[1]] = true
				servers = append(servers, f[1])
			}
		}
		if len(servers) > 0 {
			break
		}
	}
	return servers
}

// currentSSID 用 SIOCGIWESSID 直接问内核，不管 WiFi 由谁管理都能读到。
func currentSSID(name string) string {
	const getESSID = 0x8B1B
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return ""
	}
	defer syscall.Close(fd)

	ssid := make([]byte, 33)
	// struct iwreq：16 字节网卡名，然后是指针、长度和标志，共 32 字节
	var req struct {
		name   [16]byte
		buffer unsafe.Pointer
		length uint16
		flags  uint16
		_      [8]byte
	}
	copy(req.name[:15], name)
	req.buffer = unsafe.Pointer(&ssid[0])
	req.length = 32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), getESSID, uintptr(unsafe.Pointer(&req))); errno != 0 {
		return ""
	}
	return strings.TrimRight(string(ssid[:min(int(req.length), 32)]), "\x00")
}
