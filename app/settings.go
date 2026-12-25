package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

// Settings 是在设置页面里改的内容，保存在主机上，所以每台设备看到的一样。
type Settings struct {
	// 空表示没有设置过，沿用 LINKS；0 表示不显示这个链接
	DockgePort  *int `json:"dockge_port"`
	CockpitPort *int `json:"cockpit_port"`
	Colors      struct {
		Dark  ThemeColors `json:"dark"`
		Light ThemeColors `json:"light"`
	} `json:"colors"`
}

// ThemeColors 里空的颜色表示用默认值。
type ThemeColors struct {
	Accent     string `json:"accent"`
	Background string `json:"background"`
}

var colorPattern = regexp.MustCompile(`^(#[0-9a-f]{6})?$`)

func (s Settings) validate() error {
	for _, port := range []*int{s.DockgePort, s.CockpitPort} {
		if port != nil && (*port < 0 || *port > 65535) {
			return inputError{"端口应为 1 到 65535"}
		}
	}
	for _, c := range []ThemeColors{s.Colors.Dark, s.Colors.Light} {
		if !colorPattern.MatchString(c.Accent) || !colorPattern.MatchString(c.Background) {
			return inputError{"颜色应为 #4f8cff 这种格式"}
		}
	}
	return nil
}

var (
	errCannotSave  = errors.New("设置不能保存。请在 docker-compose.yml 的 volumes 里加上 ./data:/data，再重新启动面板")
	errDataNoWrite = errors.New("设置不能保存。请在主机上运行 sudo chown root data，让面板能写入 data 文件夹")
)

type settingsStore struct {
	path    string
	mu      sync.Mutex
	current Settings
}

// openSettings 读取设置。读不懂就用默认值，不能因为颜色写错而看不到主机状态。
func openSettings(path string) *settingsStore {
	store := &settingsStore{path: path}
	data, err := os.ReadFile(path)
	if err == nil {
		var saved Settings
		if err = json.Unmarshal(data, &saved); err == nil {
			err = saved.validate()
		}
		if err == nil {
			store.current = saved
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("读不了设置，先用默认值：%v", err)
	}
	return store
}

func (s *settingsStore) get() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// save 先写到旁边再换过去，这样中途断电也不会留下半个文件。
func (s *settingsStore) save(next Settings) error {
	if err := next.validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	temporary := filepath.Join(filepath.Dir(s.path), ".settings.tmp")
	if err = os.WriteFile(temporary, append(data, '\n'), 0o644); err == nil {
		err = os.Rename(temporary, s.path)
	}
	if err != nil {
		log.Printf("保存设置：%v", err)
		if errors.Is(err, fs.ErrPermission) {
			return errDataNoWrite
		}
		return errCannotSave
	}
	s.current = next
	return nil
}
