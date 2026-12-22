package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// run 栅栏：每个任务记着见过的最大 run 序号（sandbox.ExecRequest.RunSeq，数据库序列给出、严格
// 递增），比它小的 run 已被更新的 run 接手。
//
// 同一任务可能先后有多个 run：运行恢复器回收停摆的 run 后重投新的，被回收的旧 run 察觉之后才
// 退出，它的释放会结束任务的全部进程——包括后继 run 正在跑的命令；旧 run 在察觉之前还可能再
// 执行命令，甚至它的第一条命令晚于后继到达沙盒。runner 释放前查过数据库里有没有后继 run，查完
// 到释放之间仍有窗口。所以沙盒自己判定，先后只认序号、不认到达顺序：
//
//   - /exec：序号比栅栏小 → 409，不启动进程；比栅栏大 → 先落盘推进栅栏，再启动；相等照常。
//   - 释放：序号比栅栏小 → 不结束任何东西，响应写明接手的 run；否则照常释放，比栅栏大时先推进。
//
// 推进与释放对同一任务串行（taskLocks）：推进发生在命令的进程启动之前，释放从判定到结束进程
// 持有同一把锁——释放进行期间到达的新 run 的命令等释放做完才推进、才启动，不会被这次释放结束。
//
// 栅栏落在任务目录的 state/ 下（fenceFile），沙盒重启后照样生效，随任务目录按工作区留存清理。
// state/ 是命令的 HOME：任务自己的命令删掉它只影响本任务（栅栏回到零，之后的推进重新立起）。

// fenceFile 是栅栏文件名（任务的 state/ 下）。点前缀：不与工具按 $HOME 落盘的文件混在一起。
const fenceFile = ".liusha-run-fence.json"

// runFence 是落盘的栅栏：见过的最大 run 序号与对应的 run。零值 = 还没有 run 来过。
type runFence struct {
	RunSeq     int64  `json:"run_seq"`
	AgentRunID string `json:"agent_run_id"`
}

// readFence 读任务的栅栏。没有文件是零值；读不了或内容损坏时记日志并按零值处理——拒绝执行会让
// 任务再也跑不下去，按零值处理的代价只是这一次放行，随后的推进把栅栏重新写对。
func readFence(stateDir string) runFence {
	b, err := os.ReadFile(filepath.Join(stateDir, fenceFile)) // #nosec G304 // 目录由已校验的 ID 拼成
	if errors.Is(err, fs.ErrNotExist) {
		return runFence{}
	}
	var f runFence
	if err == nil {
		err = json.Unmarshal(b, &f)
	}
	if err != nil {
		releaseLog.Warn().Err(err).Str("dir", stateDir).Msg("读取 run 栅栏失败，按尚无栅栏处理")
		return runFence{}
	}
	return f
}

// writeFence 原子地写任务的栅栏：先写临时文件，再改名覆盖——中途崩溃留下的是旧栅栏或新栅栏，
// 不会是半个文件。
func writeFence(stateDir string, f runFence) error {
	b, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("编码 run 栅栏: %w", err)
	}
	tmp, err := os.CreateTemp(stateDir, fenceFile+".tmp-*")
	if err != nil {
		return fmt.Errorf("写 run 栅栏: %w", err)
	}
	_, werr := tmp.Write(b)
	if serr := tmp.Sync(); werr == nil {
		werr = serr
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), filepath.Join(stateDir, fenceFile))
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("写 run 栅栏: %w", werr)
	}
	return nil
}

// taskLocks 串行化同一任务的栅栏推进与释放。只有正被使用的任务占一项，用完即删。
type taskLocks struct {
	mu    sync.Mutex
	tasks map[string]*taskLock
	// waitHook 在等候任务锁之前调用（测试固定交错用；生产为空）。
	waitHook func()
}

type taskLock struct {
	mu   sync.Mutex
	refs int // 持有或等候这把锁的请求数（受 taskLocks.mu 保护）
}

func newTaskLocks() *taskLocks {
	return &taskLocks{tasks: map[string]*taskLock{}}
}

// lock 取得任务的锁，返回解锁函数。
func (l *taskLocks) lock(taskID string) (unlock func()) {
	l.mu.Lock()
	tl, ok := l.tasks[taskID]
	if !ok {
		tl = &taskLock{}
		l.tasks[taskID] = tl
	}
	tl.refs++
	l.mu.Unlock()
	if l.waitHook != nil {
		l.waitHook()
	}
	tl.mu.Lock()
	return func() {
		tl.mu.Unlock()
		l.mu.Lock()
		if tl.refs--; tl.refs == 0 {
			delete(l.tasks, taskID)
		}
		l.mu.Unlock()
	}
}

// errHandedOver 表示请求的 run 比任务的栅栏旧：任务已被更新的 run 接手。
type errHandedOver struct{ to runFence }

func (e *errHandedOver) Error() string {
	return fmt.Sprintf("本 run 已被更新的 run 接手（%s，序号 %d）", e.to.AgentRunID, e.to.RunSeq)
}

// admitRun 按栅栏判定 run 能否在任务上继续（调用方持任务锁）：比栅栏旧返回 *errHandedOver；
// 比栅栏新先落盘推进，落盘失败返回错误（不能在栅栏没立住时放行）；相等照常。
func admitRun(stateDir, runID string, seq int64) error {
	f := readFence(stateDir)
	switch {
	case seq < f.RunSeq:
		return &errHandedOver{to: f}
	case seq > f.RunSeq:
		return writeFence(stateDir, runFence{RunSeq: seq, AgentRunID: runID})
	}
	return nil
}
