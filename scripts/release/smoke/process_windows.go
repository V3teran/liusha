//go:build windows

package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// instance 是一个运行着的 serve：Windows 上照部署说明注册成服务、经服务控制管理器启停（要管理员权限）。
// 服务没有控制台，程序的输出只在数据目录的日志里（失败时打印它的末尾）。
type instance struct {
	m *mgr.Mgr
	s *mgr.Service
}

func launch(exe, envFile, work string, n int) (*instance, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, fmt.Errorf("连接服务控制管理器（要以管理员身份运行）：%w", err)
	}
	// 服务名带上这次运行的工作目录后缀：同一台机器先后跑两遍时，上一遍删掉的服务可能还没删干净
	name := fmt.Sprintf("liusha-smoke-%s-%d", strings.TrimPrefix(filepath.Base(work), "liusha-release-smoke-"), n)
	s, err := m.CreateService(name, exe, mgr.Config{DisplayName: name, StartType: mgr.StartManual}, "serve", "-env-file", envFile)
	if err != nil {
		_ = m.Disconnect()
		return nil, fmt.Errorf("注册服务：%w", err)
	}
	in := &instance{m: m, s: s}
	if err := s.Start(); err != nil {
		in.remove()
		return nil, fmt.Errorf("启动服务：%w", err)
	}
	return in, nil
}

func (in *instance) exited() (string, bool) {
	st, err := in.s.Query()
	if err != nil {
		return "查不到服务状态：" + err.Error(), true
	}
	if st.State != svc.Stopped {
		return "", false
	}
	return "服务自己停了（" + exitText(st) + "）", true
}

func (in *instance) shutdown(timeout time.Duration) (string, error) {
	defer in.remove()
	begin := time.Now()
	if _, err := in.s.Control(svc.Stop); err != nil {
		return "", fmt.Errorf("停止服务：%w", err)
	}
	for time.Since(begin) < timeout {
		st, err := in.s.Query()
		if err != nil {
			return "", fmt.Errorf("查服务状态：%w", err)
		}
		if st.State == svc.Stopped {
			if st.Win32ExitCode != 0 {
				return "", fmt.Errorf("服务停止后以%s结束", exitText(st))
			}
			return fmt.Sprintf("停止服务后 %d 秒内正常退出（退出码 0）", seconds(time.Since(begin))), nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	in.terminate()
	return "", fmt.Errorf("停止服务 %s 后仍在运行，已强行结束", timeout)
}

func (in *instance) kill() {
	in.terminate()
	in.remove()
}

// terminate 结束服务进程（停不下来时的兜底）。
func (in *instance) terminate() {
	st, err := in.s.Query()
	if err != nil || st.State == svc.Stopped || st.ProcessId == 0 {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, st.ProcessId)
	if err != nil {
		return
	}
	_ = windows.TerminateProcess(h, 1)
	_, _ = windows.WaitForSingleObject(h, 10_000)
	_ = windows.CloseHandle(h)
}

// remove 删掉服务注册（停止之后才会真正删掉）。
func (in *instance) remove() {
	_ = in.s.Delete()
	_ = in.s.Close()
	_ = in.m.Disconnect()
}

// exitText 读服务的退出码：liusha 正常收尾为 0，出错时以服务自定义退出码 1 结束。
func exitText(st svc.Status) string {
	if errors.Is(windows.Errno(st.Win32ExitCode), windows.ERROR_SERVICE_SPECIFIC_ERROR) {
		return fmt.Sprintf("服务自定义退出码 %d", st.ServiceSpecificExitCode)
	}
	return fmt.Sprintf("退出码 %d", st.Win32ExitCode)
}
