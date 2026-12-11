//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// instance 是一个运行着的 serve：Linux、macOS 上照部署说明直接运行，停止发 SIGTERM（systemd、launchd
// 停服务发的也是它）。标准输出与标准错误各写一个文件，失败时打印。
type instance struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error // Wait 的结果，done 关闭后可读
}

func launch(exe, envFile, work string, n int) (*instance, error) {
	stdout, err := os.Create(filepath.Join(work, fmt.Sprintf("serve-%d.out", n))) // #nosec G304 // 冒烟自己的工作目录
	if err != nil {
		return nil, err
	}
	stderr, err := os.Create(filepath.Join(work, fmt.Sprintf("serve-%d.err", n))) // #nosec G304 // 冒烟自己的工作目录
	if err != nil {
		_ = stdout.Close()
		return nil, err
	}
	cmd := exec.Command(exe, "serve", "-env-file", envFile) // #nosec G204 // 解开的发布包里的程序
	cmd.Env = scrubbedEnv()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}
	in := &instance{cmd: cmd, done: make(chan struct{})}
	go func() {
		in.err = cmd.Wait()
		_ = stdout.Close()
		_ = stderr.Close()
		close(in.done)
	}()
	return in, nil
}

// scrubbedEnv 是给被测程序的环境：去掉继承来的全部 LIUSHA_ 变量。进程环境里的值盖过 .env，shell 里残留的
// 连接串、数据目录会让冒烟连到别的库、写到别的目录上。
func scrubbedEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "LIUSHA_") {
			env = append(env, kv)
		}
	}
	return env
}

func (in *instance) exited() (string, bool) {
	select {
	case <-in.done:
		return "程序自己退出了（" + exitText(in.err) + "）", true
	default:
		return "", false
	}
}

func (in *instance) shutdown(timeout time.Duration) (string, error) {
	begin := time.Now()
	if err := in.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return "", fmt.Errorf("发停止信号：%w", err)
	}
	select {
	case <-in.done:
	case <-time.After(timeout):
		in.kill()
		return "", fmt.Errorf("收到停止信号 %s 后仍在运行，已强杀", timeout)
	}
	if in.err != nil {
		return "", fmt.Errorf("收到停止信号后以%s结束", exitText(in.err))
	}
	return fmt.Sprintf("收到停止信号后 %d 秒内正常退出（退出码 0）", seconds(time.Since(begin))), nil
}

func (in *instance) kill() {
	select {
	case <-in.done:
	default:
		_ = in.cmd.Process.Kill()
		<-in.done
	}
}

func exitText(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return fmt.Sprintf("退出码 %d", ee.ExitCode())
	}
	if err != nil {
		return err.Error()
	}
	return "退出码 0"
}
