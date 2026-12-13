//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly) && !windows

package logx

import "io"

// lockFile 在没有文件锁可用的平台上不加锁：每份都拿 1 号（写组件名的文件），与不区分副本时一样。
func lockFile(string) (io.Closer, error) { return noLock{}, nil }

type noLock struct{}

func (noLock) Close() error { return nil }
