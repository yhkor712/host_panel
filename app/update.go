package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// 每次修改程序都要改 VERSION，否则 GitHub 不会发布镜像。
//
//go:embed VERSION
var versionFile string

var version = strings.TrimSpace(versionFile)

const (
	registryHost = "ghcr.io"
	checkEvery   = 6 * time.Hour    // 页面打开时，隔这么久才会再查一次
	retryEvery   = 10 * time.Minute // 上次没查到时
	recheckAfter = 5 * time.Second  // 手动检查也不能连着查
)

// UpdateState 是给页面看的更新情况。
type UpdateState struct {
	Latest    string `json:"latest"` // 没查到时为空
	Available bool   `json:"available"`
	Running   bool   `json:"running"`
	Error     Text   `json:"error,omitzero"`
}

// Updater 检查和安装新镜像。安装等同于在主机上执行 docker compose pull 和 up -d。
type Updater struct {
	dockerSocket string
	mountInfo    string // 用来找出自己是哪个容器
	registry     string // 镜像仓库的地址
	// compose 在主机上执行 docker compose。last 表示执行完这个容器就会被换掉
	compose func(ctx context.Context, last bool, args []string) error

	checking sync.Mutex // 同一时间只查一次
	mu       sync.Mutex
	state    UpdateState
	checked  time.Time
}

// hostDocker 是主机上 docker 命令的位置。snap 版的数据放在 /var/snap/docker 下面，命令也不在 /usr/bin。
func hostDocker(mountInfo string) string {
	mounts, _ := os.ReadFile(mountInfo)
	if snapContainer.Match(mounts) {
		return "/snap/bin/docker"
	}
	return "/usr/bin/docker"
}

func newUpdater(dockerSocket, busSocket string) *Updater {
	return &Updater{
		dockerSocket: dockerSocket,
		mountInfo:    "/proc/self/mountinfo",
		registry:     "https://" + registryHost,
		compose: func(ctx context.Context, last bool, args []string) error {
			conn, err := dbus.Connect("unix:path="+busSocket, dbus.WithContext(ctx))
			if err != nil {
				return Text{"Can't reach D-Bus", "无法连接 D-Bus"}.because(err)
			}
			defer conn.Close()
			docker := hostDocker("/proc/self/mountinfo")
			if !last {
				return runOnHost(ctx, conn, docker, args...)
			}
			unit, err := startOnHost(ctx, conn, false, docker, args...)
			if err != nil {
				return err
			}
			return waitOnHost(ctx, conn, unit, docker, args...)
		},
	}
}

func (u *Updater) State() UpdateState {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.state
}

// Check 查最新版本。force 表示用户按了按钮，否则隔一段时间才真的去查。
func (u *Updater) Check(ctx context.Context, force bool) UpdateState {
	u.checking.Lock()
	defer u.checking.Unlock()

	u.mu.Lock()
	state, age := u.state, time.Since(u.checked)
	u.mu.Unlock()
	wait := checkEvery
	if force {
		wait = recheckAfter
	} else if state.Error != (Text{}) {
		wait = retryEvery
	}
	if state.Running || age < wait {
		return state
	}

	latest, err := u.latest(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.state.Running {
		return u.state
	}
	u.checked = time.Now()
	u.state = UpdateState{Latest: latest, Available: newer(latest, version)}
	if err != nil {
		u.state.Error = textOf(err)
		log.Printf("check for updates: %v", err)
	}
	return u.state
}

// Start 在后台更新。成功的话，这个程序会在途中被换掉。
func (u *Updater) Start() error {
	c, err := u.self()
	if err != nil {
		return err
	}
	base, service, err := c.composeArgs()
	if err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.state.Running {
		return errUpdating
	}
	u.state.Running, u.state.Error = true, Text{}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		err := u.install(ctx, base, service)
		log.Printf("not updated: %v", err)
		u.mu.Lock()
		defer u.mu.Unlock()
		u.state.Running, u.state.Error = false, textOf(err)
	}()
	return nil
}

func (u *Updater) install(ctx context.Context, base []string, service string) error {
	args := func(more ...string) []string { return append(append([]string{}, base...), more...) }
	if err := u.compose(ctx, false, args("pull", service)); err != nil {
		return Text{"Image download failed", "镜像下载失败"}.because(err)
	}
	log.Print("new image downloaded, starting it")
	if err := u.compose(ctx, true, args("up", "--detach", service)); err != nil {
		return Text{"Image failed to start", "镜像启动失败"}.because(err)
	}
	return Text{"No new image", "没有新镜像"}
}

var (
	errUpdating   = Text{"Update in progress", "更新进行中"}
	errNotCompose = Text{"Only docker compose installs are supported", "仅支持 docker compose 部署"}
	errOtherImage = Text{"Can't check for updates, image is not from " + registryHost, "非 " + registryHost + " 镜像，无法检查更新"}
)

// panelContainer 是运行这个程序的容器。
type panelContainer struct {
	Config struct {
		Image  string
		Labels map[string]string
	}
}

var (
	containerID   = regexp.MustCompile(`/containers/([0-9a-f]{64})/`)
	snapContainer = regexp.MustCompile(`/snap/docker/\S+/containers/[0-9a-f]{64}/`)
)

func (u *Updater) self() (panelContainer, error) {
	var c panelContainer
	mounts, _ := os.ReadFile(u.mountInfo)
	id := containerID.FindSubmatch(mounts)
	if id == nil {
		return c, errNotCompose
	}
	client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", u.dockerSocket)
		},
	}}
	resp, err := client.Get("http://docker/containers/" + string(id[1]) + "/json")
	if err != nil {
		return c, Text{"Can't reach Docker", "无法连接 Docker"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return c, badStatus("Docker", resp.StatusCode)
	}
	return c, json.NewDecoder(resp.Body).Decode(&c)
}

// composeArgs 用启动这个容器时的文件和项目名称，组成 docker compose 的参数。
func (c panelContainer) composeArgs() (args []string, service string, err error) {
	const prefix = "com.docker.compose."
	labels := c.Config.Labels
	project, dir := labels[prefix+"project"], labels[prefix+"project.working_dir"]
	files, service := labels[prefix+"project.config_files"], labels[prefix+"service"]
	if project == "" || dir == "" || files == "" || service == "" {
		return nil, "", errNotCompose
	}
	args = []string{"compose", "--project-name", project, "--project-directory", dir}
	for _, file := range strings.Split(files, ",") {
		args = append(args, "--file", file)
	}
	if env := labels[prefix+"project.environment_file"]; env != "" {
		for _, file := range strings.Split(env, ",") {
			args = append(args, "--env-file", file)
		}
	}
	return args, service, nil
}

// latest 从镜像仓库读取版本号，它写在镜像清单的注解里。
func (u *Updater) latest(ctx context.Context) (string, error) {
	c, err := u.self()
	if err != nil {
		return "", err
	}
	name, ok := strings.CutPrefix(c.Config.Image, registryHost+"/")
	if !ok || strings.Contains(name, "@") {
		return "", errOtherImage
	}
	repo, tag, hasTag := strings.Cut(name, ":")
	if !hasTag {
		tag = "latest"
	}

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var auth struct{ Token string }
	query := url.Values{"scope": {"repository:" + repo + ":pull"}}
	if err := u.fetch(ctx, "/token?"+query.Encode(), "", &auth); err != nil {
		return "", err
	}
	var index struct{ Annotations map[string]string }
	if err := u.fetch(ctx, "/v2/"+repo+"/manifests/"+tag, auth.Token, &index); err != nil {
		return "", err
	}
	latest := index.Annotations["org.opencontainers.image.version"]
	if _, ok := versionNumbers(latest); !ok {
		return "", Text{"Image has no version number", "镜像缺少版本号"}
	}
	return latest, nil
}

func (u *Updater) fetch(ctx context.Context, path, token string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.registry+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("connect to %s: %v", registryHost, err)
		return Text{"Can't reach " + registryHost, "无法连接 " + registryHost}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return badStatus(registryHost, resp.StatusCode)
	}
	return json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(into)
}

func badStatus(server string, code int) error {
	return Text{fmt.Sprintf("%s returned %d", server, code), fmt.Sprintf("%s 返回 %d", server, code)}
}

func versionNumbers(v string) (n [3]int, ok bool) {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return n, false
	}
	for i, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 {
			return n, false
		}
		n[i] = number
	}
	return n, true
}

// newer 按数字比较，所以 1.10.0 比 1.9.0 新。
func newer(a, b string) bool {
	x, okA := versionNumbers(a)
	y, okB := versionNumbers(b)
	if !okA || !okB {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}
