package main

import (
	"context"
	"log"
	"time"

	"github.com/godbus/dbus/v5"
)

// 页面能执行的只有这两个动作，左边是接口里的名字，右边是 systemd-logind 的方法。
var powerMethods = map[string]string{
	"poweroff": "PowerOff",
	"reboot":   "Reboot",
}

// Power 执行关机和重启。
type Power interface {
	Can(action string) error // 查询是否允许，不会执行
	Do(action string) error
}

// logind 通过 D-Bus 请 systemd 正常关机，等同于在主机上执行 poweroff / reboot。
type logind struct{ socket string }

func (l logind) call(method string, args []any, out ...any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := dbus.Connect("unix:path="+l.socket, dbus.WithContext(ctx))
	if err != nil {
		return Text{"Can't reach D-Bus", "无法连接 D-Bus"}.because(err)
	}
	defer conn.Close()
	return conn.Object("org.freedesktop.login1", "/org/freedesktop/login1").
		CallWithContext(ctx, "org.freedesktop.login1.Manager."+method, 0, args...).
		Store(out...)
}

func (l logind) Can(action string) error {
	var answer string
	if err := l.call("Can"+powerMethods[action], nil, &answer); err != nil {
		return err
	}
	if answer != "yes" {
		return Text{"Denied by the system (" + answer + ")", "系统拒绝（" + answer + "）"}
	}
	return nil
}

func (l logind) Do(action string) error {
	return l.call(powerMethods[action], []any{false})
}

// dryRun 用于测试：只写日志。
type dryRun struct{}

func (dryRun) Can(string) error { return nil }

func (dryRun) Do(action string) error {
	log.Printf("test mode: %s received, not executed", action)
	return nil
}
