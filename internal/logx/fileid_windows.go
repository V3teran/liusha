//go:build windows

package logx

import (
	"fmt"
	"os"
	"syscall"
)

// fileIdentity 返回打开着的文件的身份（卷序列号 + 文件索引，NTFS 上即文件 ID）：轮转是把旧文件
// 改名、新建同名文件，新文件的索引不同。取不到时返回空串（调用方退回只按长度判断）。
func fileIdentity(f *os.File, _ os.FileInfo) string {
	var d syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &d); err != nil {
		return ""
	}
	return fmt.Sprintf("%x-%x%08x", d.VolumeSerialNumber, d.FileIndexHigh, d.FileIndexLow)
}
