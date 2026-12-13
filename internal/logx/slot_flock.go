//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package logx

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// lockFile 打开（没有就建）path 并加非阻塞的独占锁。锁挂在这次打开上：同一进程再打开一次同样
// 加不上，进程结束时系统释放。文件以 close-on-exec 打开，沙盒派生的命令进程不会继承它、替它占着编号。
func lockFile(path string) (io.Closer, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 // 路径由日志目录与组件名拼成，非外部输入
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errSlotTaken
		}
		return nil, err
	}
	return f, nil
}
