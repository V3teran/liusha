//go:build windows

package logx

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// errorSharingViolation 是 Windows 的 ERROR_SHARING_VIOLATION：文件正被别的句柄以不共享的方式打开着。
const errorSharingViolation syscall.Errno = 32

// lockFile 以不共享的方式打开（没有就建）path：别的句柄（含本进程再打开一次）都打不开它，句柄
// 关闭或进程结束时系统释放。句柄不可继承，沙盒派生的命令进程不会替它占着编号。
func lockFile(path string) (io.Closer, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, errorSharingViolation) {
			return nil, errSlotTaken
		}
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}
