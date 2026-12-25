package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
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
	Error     string `json:"error"`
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

func newUpdater(dockerSocket, busSocket string) *Updater {
	return &Updater{
		dockerSocket: dockerSocket,
		mountInfo:    "/proc/self/mountinfo",
		registry:     "https://" + registryHost,
		compose: func(ctx context.Context, last bool, args []string) error {
			conn, err := dbus.Connect("unix:path="+busSocket, dbus.WithContext(ctx))
			if err != nil {
				return fmt.Errorf("连不上宿主机的 D-Bus：%w", err)
			}
			defer conn.Close()
			const docker = "/usr/bin/docker"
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
	} else if state.Error != "" {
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
		u.state.Error = err.Error()
		log.Printf("检查更新：%v", err)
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
	u.state.Running, u.state.Error = true, ""

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		err := u.install(ctx, base, service)
		log.Printf("没有更新：%v", err)
		u.mu.Lock()
		defer u.mu.Unlock()
		u.state.Running, u.state.Error = false, err.Error()
	}()
	return nil
}

func (u *Updater) install(ctx context.Context, base []string, service string) error {
	args := func(more ...string) []string { return append(append([]string{}, base...), more...) }
	if err := u.compose(ctx, false, args("pull", service)); err != nil {
		return fmt.Errorf("新镜像没有下载成功：%w", err)
	}
	log.Print("新镜像已下载，正在换上")
	if err := u.compose(ctx, true, args("up", "--detach", service)); err != nil {
		return fmt.Errorf("新镜像已下载，但没有换上：%w", err)
	}
	return errors.New("下载到的镜像和现在的一样")
}

var (
	errUpdating   = errors.New("正在更新，请稍等")
	errNotCompose = errors.New("面板不是用 docker compose 启动的，不能在网页上更新")
	errOtherImage = errors.New("现在用的不是 " + registryHost + " 上的镜像，不能检查更新")
)

// panelContainer 是运行这个程序的容器。
type panelContainer struct {
	Config struct {
		Image  string
		Labels map[string]string
	}
}

var containerID = regexp.MustCompile(`/containers/([0-9a-f]{64})/`)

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
		return c, errors.New("连不上主机的 Docker")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return c, fmt.Errorf("Docker 返回 %d", resp.StatusCode)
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
		return "", errors.New("最新的镜像没有版本号")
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
		log.Printf("连接 %s：%v", registryHost, err)
		return errors.New("连不上 " + registryHost)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s 返回 %d", registryHost, resp.StatusCode)
	}
	return json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(into)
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
