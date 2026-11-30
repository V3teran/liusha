//go:build !windows

package server

import "syscall"

// openNonBlock 加在只读打开的标志上：打开路径若在检查之后被换成命名管道，打开不会阻塞在
// 等写方上（普通文件不受这个标志影响）。
const openNonBlock = syscall.O_NONBLOCK
