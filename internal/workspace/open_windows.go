//go:build windows

package workspace

// openNonBlock：Windows 上文件系统里没有会阻塞打开的命名管道，不需要额外标志。
const openNonBlock = 0
