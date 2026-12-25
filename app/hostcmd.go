package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	systemdService = "org.freedesktop.systemd1"
	systemdManager = systemdService + ".Manager"
)

// runOnHost 请宿主机的 systemd 执行一个命令，等它结束。
func runOnHost(ctx context.Context, conn *dbus.Conn, program string, args ...string) error {
	unit, err := startOnHost(ctx, conn, true, program, args...)
	if err != nil {
		return err
	}
	defer func() {
		systemd := conn.Object(systemdService, "/org/freedesktop/systemd1")
		_ = systemd.CallWithContext(ctx, systemdManager+".StopUnit", 0, unit, "replace").Err
		_ = systemd.CallWithContext(ctx, systemdManager+".ResetFailedUnit", 0, unit).Err
	}()
	return waitOnHost(ctx, conn, unit, program, args...)
}

// startOnHost 开始执行一个命令。它属于宿主机，所以这个容器停掉也不会中断。
// remain 表示成功后保留状态，这时要由调用的人清理；否则成功后 systemd 会自己清掉。
func startOnHost(ctx context.Context, conn *dbus.Conn, remain bool, program string, args ...string) (string, error) {
	unit := fmt.Sprintf("host-panel-%d.service", time.Now().UnixNano())
	type property struct {
		Name  string
		Value dbus.Variant
	}
	type command struct {
		Path          string
		Argv          []string
		IgnoreFailure bool
	}
	type auxiliary struct {
		Name       string
		Properties []property
	}
	properties := []property{
		{"Description", dbus.MakeVariant("Host Panel")},
		{"Type", dbus.MakeVariant("oneshot")},
		{"RemainAfterExit", dbus.MakeVariant(remain)},
		{"ExecStart", dbus.MakeVariant([]command{{program, append([]string{program}, args...), false}})},
	}
	var job dbus.ObjectPath
	err := conn.Object(systemdService, "/org/freedesktop/systemd1").
		CallWithContext(ctx, systemdManager+".StartTransientUnit", 0, unit, "fail", properties, []auxiliary{}).Store(&job)
	return unit, err
}

func waitOnHost(ctx context.Context, conn *dbus.Conn, unit, program string, args ...string) error {
	systemd := conn.Object(systemdService, "/org/freedesktop/systemd1")
	for {
		var path dbus.ObjectPath
		err := systemd.CallWithContext(ctx, systemdManager+".GetUnit", 0, unit).Store(&path)
		var dbusErr dbus.Error
		if errors.As(err, &dbusErr) && dbusErr.Name == systemdService+".NoSuchUnit" {
			return nil // 成功后已经清掉了，失败的会留着
		}
		if err != nil {
			return err
		}
		// 先看任务是否结束，再看状态。刚排队还没执行时，状态和成功后一样是 inactive
		object := conn.Object(systemdService, path)
		job, err := object.GetProperty(systemdService + ".Unit.Job")
		if err != nil {
			return err
		}
		state, err := object.GetProperty(systemdService + ".Unit.ActiveState")
		if err != nil {
			return err
		}
		if number, _ := job.Value().([]any); len(number) == 2 && number[0] == uint32(0) {
			if state.Value() != "failed" {
				return nil
			}
			_ = systemd.CallWithContext(ctx, systemdManager+".ResetFailedUnit", 0, unit).Err
			command := filepath.Base(program) + " " + args[0]
			return Text{command + " failed", command + " 执行失败"}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
