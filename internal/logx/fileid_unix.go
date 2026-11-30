//go:build unix

package logx

import (
	"fmt"
	"os"
	"syscall"
)

// fileIdentity 返回打开着的文件的身份（设备号 + inode）：轮转是把旧文件改名、新建同名文件，
// 新文件的 inode 不同。取不到时返回空串（调用方退回只按长度判断）。
// Dev 与 Ino 的类型随平台不同（darwin 的 Dev 是 int32），按格式化输出拼接，只作身份比较。
func fileIdentity(_ *os.File, fi os.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%x-%x", st.Dev, st.Ino)
}
