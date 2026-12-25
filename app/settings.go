package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
			return inputError{Text{"Ports must be 1–65535", "端口范围为 1–65535"}}
		}
	}
	for _, c := range []ThemeColors{s.Colors.Dark, s.Colors.Light} {
		if !colorPattern.MatchString(c.Accent) || !colorPattern.MatchString(c.Background) {
			return inputError{Text{"Colors must be in #RRGGBB format", "颜色格式应为 #RRGGBB"}}
		}
	}
	return nil
}

var (
	errCannotSave  = Text{"Can't save: ./data:/data is not mounted in docker-compose.yml", "无法保存：docker-compose.yml 未挂载 ./data:/data"}
	errDataNoWrite = Text{"Can't save: data folder is not writable, run sudo chown root data", "无法保存：data 目录不可写，请运行 sudo chown root data"}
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
		log.Printf("cannot read settings, using defaults: %v", err)
	}
	return store
}

func (s *settingsStore) get() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// writeSettings 先写到旁边再换过去，这样中途断电也不会留下半个文件。
func writeSettings(path string, data []byte, mode fs.FileMode) error {
	temporary := filepath.Join(filepath.Dir(path), "."+strings.TrimSuffix(filepath.Base(path), ".json")+".tmp")
	err := os.WriteFile(temporary, append(data, '\n'), mode)
	if err == nil {
		err = os.Rename(temporary, path)
	}
	if err != nil {
		log.Printf("save settings: %v", err)
		if errors.Is(err, fs.ErrPermission) {
			return errDataNoWrite
		}
		return errCannotSave
	}
	return nil
}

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
	if err := writeSettings(s.path, data, 0o644); err != nil {
		return err
	}
	s.current = next
	return nil
}
