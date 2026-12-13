package logx

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

// ── 编号：同名组件在同一个日志目录里各写各的文件 ─────────────────────────────────────
// 同一个日志目录里同时跑着几份同名组件（多副本、沙盒池里的几台、同机起两个 runner）时，每份占一个
// 编号，各写一个日志文件。占法是给 <日志目录>/.locks/<日志名>.lock 加操作系统的独占锁，从 1 号往后
// 取第一个没被锁着的：锁随进程结束（含被强杀、崩溃）由系统释放，重启后拿回原来的编号，不会每次
// 重启多出一个文件、也不用部署方给每份起名。
//
// 锁文件用完不删：先删后锁的话，两个进程可能各锁住新旧两个同名文件、拿到同一个编号。
// 锁只在同一个内核、同一个文件系统上可靠；几台机器经网络盘共用一个日志目录时，各挂各的目录。

// slot 是本进程占着的编号：name 是日志名（组件名，或组件名接 -编号），lock 持有它的锁。
type slot struct {
	dir, component, name string
	lock                 io.Closer
}

func (s *slot) close() error {
	if s.lock == nil {
		return nil
	}
	return s.lock.Close()
}

// maxSlots 是一个组件在同一个日志目录里至多占的编号数；远多于任何合理的副本数。
const maxSlots = 64

// errSlotTaken 是「这个编号的锁被别的进程（或本进程的另一个句柄）持有」。
var errSlotTaken = errors.New("编号已被占用")

// slotName 是第 n 号的日志名：1 号就是组件名（只有一份时日志文件名与组件名一致），其后接 -n。
func slotName(component string, n int) string {
	if n == 1 {
		return component
	}
	return component + "-" + strconv.Itoa(n)
}

// claimSlot 在 dir 里给 component 占第一个空着的编号。锁目录建不出、锁加不上（文件系统不支持）或
// 编号用尽时，退回组件名、不持锁，并在标准错误上说明——日志照写，只是不再保证不与别的份共写。
func claimSlot(dir, component string) *slot {
	s := &slot{dir: dir, component: component, name: component}
	lockDir := filepath.Join(dir, ".locks")
	if err := os.MkdirAll(lockDir, 0o750); err != nil {
		fmt.Fprintf(os.Stderr, "logx: 创建锁目录 %s 失败，写 %s.log、不与别的份区分: %v\n", lockDir, component, err)
		return s
	}
	for n := 1; n <= maxSlots; n++ {
		name := slotName(component, n)
		lock, err := lockFile(filepath.Join(lockDir, name+".lock"))
		if err == nil {
			s.name, s.lock = name, lock
			return s
		}
		if !errors.Is(err, errSlotTaken) {
			fmt.Fprintf(os.Stderr, "logx: 给 %s 占编号失败，写 %s.log、不与别的份区分: %v\n", name, component, err)
			return s
		}
	}
	fmt.Fprintf(os.Stderr, "logx: %s 的 %d 个编号都被占着，写 %s.log、不与别的份区分\n", component, maxSlots, component)
	return s
}
