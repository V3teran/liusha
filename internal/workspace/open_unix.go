//go:build !windows

package workspace

import "syscall"

// openNonBlock 加在只读打开的标志上：打开的若是命名管道（沙盒命令建在工作区里的），打开
// 不会阻塞在等写方上；普通文件不受这个标志影响。
const openNonBlock = syscall.O_NONBLOCK
