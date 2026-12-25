package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"sync"
	"time"
)

const (
	minPasswordLength = 6
	maxWrongPasswords = 5           // 连续输错这么多次
	passwordLockTime  = time.Minute // 就要等这么久
)

var (
	errWrongPassword    = Text{"Wrong panel password", "面板密码错误"}
	errTooManyPasswords = Text{"Too many wrong attempts, try again in 1 minute", "错误次数过多，请 1 分钟后重试"}
)

// passwordGuard 检查面板密码。每个来源分开计算输错次数，这样别人乱试不会锁住你。
type passwordGuard struct {
	mu    sync.Mutex
	wrong map[string]wrongPasswords
}

type wrongPasswords struct {
	count int
	last  time.Time
}

// verify 决定密码对不对。检查期间不放开锁，这样同时发很多请求也不能多试几次。
func (g *passwordGuard) check(verify func(got string) error, got, from string, now time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, w := range g.wrong {
		if now.Sub(w.last) >= passwordLockTime {
			delete(g.wrong, key)
		}
	}
	w := g.wrong[from]
	if w.count >= maxWrongPasswords {
		return errTooManyPasswords
	}
	err := verify(got)
	switch {
	case err == nil:
		delete(g.wrong, from)
	case errors.Is(err, errWrongPassword), errors.Is(err, errWrongSudoPassword):
		if g.wrong == nil {
			g.wrong = map[string]wrongPasswords{}
		}
		g.wrong[from] = wrongPasswords{count: w.count + 1, last: now}
	}
	return err
}

// isPassword 和 PANEL_PASSWORD 比较。先算摘要，用时和内容、长度都无关。
func isPassword(want string) func(got string) error {
	return func(got string) error {
		a, b := sha256.Sum256([]byte(want)), sha256.Sum256([]byte(got))
		if subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
			return errWrongPassword
		}
		return nil
	}
}
