package main

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	defer cleanUnit(ctx, conn, unit)
	return waitOnHost(ctx, conn, unit, program, args...)
}

// askHost 在宿主机上执行一个命令，等它结束，返回它的输出。
// input 只经过管道，不会出现在命令行、日志或 systemd 的状态里，所以可以用来传密码。
func askHost(ctx context.Context, conn *dbus.Conn, input, program string, args ...string) (string, error) {
	inRead, inWrite, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer inRead.Close()
	// 内容很短，管道放得下，不用等对方来读
	_, err = inWrite.WriteString(input)
	inWrite.Close()
	if err != nil {
		return "", err
	}
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer outRead.Close()
	defer outWrite.Close()

	unit, err := startUnit(ctx, conn, true, program, args,
		unitProperty{"StandardInputFileDescriptor", dbus.MakeVariant(dbus.UnixFD(inRead.Fd()))},
		unitProperty{"StandardOutputFileDescriptor", dbus.MakeVariant(dbus.UnixFD(outWrite.Fd()))})
	if err != nil {
		return "", err
	}
	defer cleanUnit(ctx, conn, unit)
	state, err := unitResult(ctx, conn, unit)
	if err != nil {
		return "", err
	}
	if state != "active" { // 成功后会保留状态，所以其他情况都不算成功
		return "", commandFailed(program, args)
	}
	// 命令已经结束，输出都在管道里，读一次就够。没有输出时不要一直等
	buffer := make([]byte, 64*1024)
	_ = outRead.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	n, err := outRead.Read(buffer)
	if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		return "", err
	}
	return string(buffer[:n]), nil
}

func cleanUnit(ctx context.Context, conn *dbus.Conn, unit string) {
	systemd := conn.Object(systemdService, "/org/freedesktop/systemd1")
	_ = systemd.CallWithContext(ctx, systemdManager+".StopUnit", 0, unit, "replace").Err
	_ = systemd.CallWithContext(ctx, systemdManager+".ResetFailedUnit", 0, unit).Err
}

func commandFailed(program string, args []string) error {
	command := filepath.Base(program) + " " + args[0]
	return Text{command + " failed", command + " 执行失败"}
}

// startOnHost 开始执行一个命令。它属于宿主机，所以这个容器停掉也不会中断。
// remain 表示成功后保留状态，这时要由调用的人清理；否则成功后 systemd 会自己清掉。
func startOnHost(ctx context.Context, conn *dbus.Conn, remain bool, program string, args ...string) (string, error) {
	return startUnit(ctx, conn, remain, program, args)
}

type unitProperty struct {
	Name  string
	Value dbus.Variant
}

func startUnit(ctx context.Context, conn *dbus.Conn, remain bool, program string, args []string, extra ...unitProperty) (string, error) {
	unit := fmt.Sprintf("host-panel-%d.service", time.Now().UnixNano())
	type command struct {
		Path          string
		Argv          []string
		IgnoreFailure bool
	}
	type auxiliary struct {
		Name       string
		Properties []unitProperty
	}
	properties := append([]unitProperty{
		{"Description", dbus.MakeVariant("Host Panel")},
		{"Type", dbus.MakeVariant("oneshot")},
		{"RemainAfterExit", dbus.MakeVariant(remain)},
		{"ExecStart", dbus.MakeVariant([]command{{program, append([]string{program}, args...), false}})},
	}, extra...)
	var job dbus.ObjectPath
	err := conn.Object(systemdService, "/org/freedesktop/systemd1").
		CallWithContext(ctx, systemdManager+".StartTransientUnit", 0, unit, "fail", properties, []auxiliary{}).Store(&job)
	return unit, err
}

func waitOnHost(ctx context.Context, conn *dbus.Conn, unit, program string, args ...string) error {
	state, err := unitResult(ctx, conn, unit)
	if err != nil {
		return err
	}
	if state == "failed" {
		cleanUnit(ctx, conn, unit)
		return commandFailed(program, args)
	}
	return nil
}

// unitResult 等命令结束，返回 systemd 里的状态。已经清掉时返回空的，失败的会留着，所以那是成功。
func unitResult(ctx context.Context, conn *dbus.Conn, unit string) (string, error) {
	systemd := conn.Object(systemdService, "/org/freedesktop/systemd1")
	for {
		var path dbus.ObjectPath
		err := systemd.CallWithContext(ctx, systemdManager+".GetUnit", 0, unit).Store(&path)
		var dbusErr dbus.Error
		if errors.As(err, &dbusErr) && dbusErr.Name == systemdService+".NoSuchUnit" {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		// 先看任务是否结束，再看状态。刚排队还没执行时，状态和成功后一样是 inactive
		object := conn.Object(systemdService, path)
		job, err := object.GetProperty(systemdService + ".Unit.Job")
		if err != nil {
			return "", err
		}
		state, err := object.GetProperty(systemdService + ".Unit.ActiveState")
		if err != nil {
			return "", err
		}
		if number, _ := job.Value().([]any); len(number) == 2 && number[0] == uint32(0) {
			result, _ := state.Value().(string)
			return result, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
