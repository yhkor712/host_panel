package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"sync"
	"time"
)

const (
	minPasswordLength = 6
	maxWrongPasswords = 5           // 连续输错这么多次
	passwordLockTime  = time.Minute // 就要等这么久
)

var (
	errNoPassword       = Text{"PANEL_PASSWORD not set", "未设置 PANEL_PASSWORD"}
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

func (g *passwordGuard) check(want, got, from string, now time.Time) error {
	if want == "" {
		return errNoPassword
	}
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
	// 先算摘要再比较，用时和内容、长度都无关
	a, b := sha256.Sum256([]byte(want)), sha256.Sum256([]byte(got))
	if subtle.ConstantTimeCompare(a[:], b[:]) == 1 {
		delete(g.wrong, from)
		return nil
	}
	if g.wrong == nil {
		g.wrong = map[string]wrongPasswords{}
	}
	g.wrong[from] = wrongPasswords{count: w.count + 1, last: now}
	return errWrongPassword
}
