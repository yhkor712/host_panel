package main

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// hostPassword 由 sudoPassword 实现，测试时可以替换。
type hostPassword interface {
	ready() error                // 能不能用，不能用时返回原因
	check(password string) error // 密码对不对
}

var (
	errWrongSudoPassword = Text{"Wrong sudo password", "sudo 密码错误"}
	errNoSudoPassword    = Text{"No sudo account with a password, set PANEL_PASSWORD", "没有带密码的 sudo 账号，请设置 PANEL_PASSWORD"}
	cannotCheckSudo      = Text{"Can't check the sudo password", "无法验证 sudo 密码"}
)

// 在宿主机上执行的命令。systemd 会替换 ${…} 和 $$，所以不要用这两种写法。
//
// 不用 sudo 来验证：默认账号常常设成免密，那样随便什么密码都会通过。
// unix_chkpwd 是系统登录时检查密码的程序，密码从标准输入给它，以 \0 结尾。
const (
	eachSudoUser   = `for u in $(getent group sudo | cut -d: -f4 | tr , ' '); do `
	listSudoUsers  = eachSudoUser + `passwd -S "$u"; done`
	checkSudoUsers = `p=$(cat); ` + eachSudoUser + `printf '%s\0' "$p" | unix_chkpwd "$u" nonull; echo "$u $?"; done`
)

// sudoPassword 用宿主机 sudo 组里的账号的密码。没有设置 PANEL_PASSWORD 时用它。
type sudoPassword struct {
	ask func(input, script string) (output string, err error) // 在宿主机上执行

	mu      sync.Mutex
	asked   time.Time
	problem error
}

func newSudoPassword(busSocket string) *sudoPassword {
	return &sudoPassword{ask: func(input, script string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		conn, err := dbus.Connect("unix:path="+busSocket, dbus.WithContext(ctx))
		if err != nil {
			return "", Text{"Can't reach D-Bus", "无法连接 D-Bus"}.because(err)
		}
		defer conn.Close()
		return askHost(ctx, conn, input, "/bin/sh", "-c", script)
	}}
}

// ready 每次打开页面都会问，所以结果留半分钟。
func (s *sudoPassword) ready() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.asked) < 30*time.Second {
		return s.problem
	}
	output, err := s.ask("", listSudoUsers)
	s.asked, s.problem = time.Now(), errNoSudoPassword
	if err != nil {
		s.problem = cannotCheckSudo.because(err)
	}
	for line := range strings.Lines(output) {
		// 第二栏：P 有密码，L 已锁定，NP 没有密码
		if f := strings.Fields(line); err == nil && len(f) > 1 && f[1] == "P" {
			s.problem = nil
		}
	}
	return s.problem
}

// check 只要和其中一个账号的密码一样就行。没有明确的“正确”就一律当作不对。
func (s *sudoPassword) check(password string) error {
	if password == "" {
		return errWrongSudoPassword
	}
	output, err := s.ask(password, checkSudoUsers)
	if err != nil {
		return cannotCheckSudo.because(err)
	}
	result := error(errNoSudoPassword)
	for line := range strings.Lines(output) {
		f := strings.Fields(line)
		switch {
		case len(f) != 2:
		case f[1] == "0":
			return nil
		case f[1] == "7": // PAM_AUTH_ERR
			result = errWrongSudoPassword
		}
	}
	return result
}
