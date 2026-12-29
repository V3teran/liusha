package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
)

// 目标流量的出口：runner 发往目标的请求（发请求的工具、评估者的机器复现）不从 runner 的网络直连，
// 而是请沙盒在自己的网络里打通到目标的 TCP 隧道（CONNECT <host:port>），TLS 与 HTTP 仍在 runner
// 那一侧。于是一个任务发往目标的全部流量——命令、浏览器、请求——都从同一台机器出去：目标看到的
// 是同一个来源，只有沙盒需要能到达目标的网络，持有数据库与密钥的 runner 也不必替模型去连它写下的
// 任意地址。
//
// 隧道以 run 的名义打通（run 的身份在请求头里，见 sandbox.HeaderRunSeq 等），与命令一样过任务的
// run 栅栏：比栅栏旧的 run 回 409。隧道归属任务，任务释放时一并断开（与进程、浏览器会话同一口径）。

// targetDialTimeout 是沙盒连目标的上限。
const targetDialTimeout = 30 * time.Second

// handleTunnel 处理 CONNECT：校验身份与目标地址、过栅栏、连目标，连上后接管连接双向转发。
func (s *Server) handleTunnel(w http.ResponseWriter, r *http.Request) {
	run, err := tunnelRun(r.Header)
	if err != nil {
		writeError(w, http.StatusBadRequest, "%v", err)
		return
	}
	addr := r.Host
	if host, port, err := net.SplitHostPort(addr); err != nil || host == "" || port == "" {
		writeError(w, http.StatusBadRequest, "隧道目标须是 host:port，收到 %q", addr)
		return
	}
	dirs, err := s.ensureTaskDirs(run.AssignmentID, run.TaskID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}
	unlock := s.taskLocks.lock(run.TaskID)
	err = admitRun(dirs.state, run.AgentRunID, run.RunSeq)
	unlock()
	var handedOver *errHandedOver
	switch {
	case errors.As(err, &handedOver):
		writeError(w, http.StatusConflict, "%v", err)
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}

	dialCtx, cancel := context.WithTimeout(r.Context(), targetDialTimeout)
	var d net.Dialer
	target, err := d.DialContext(dialCtx, "tcp", addr)
	cancel()
	if err != nil {
		writeError(w, http.StatusBadGateway, "连接 %s: %v", addr, err)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = target.Close()
		writeError(w, http.StatusInternalServerError, "连接不支持接管")
		return
	}
	client, rw, err := hj.Hijack()
	if err != nil {
		_ = target.Close()
		return
	}
	// 接管之后连接的时限归这里管：读请求头时设的时限不能留到隧道里
	_ = client.SetDeadline(time.Time{})
	t := &tunnel{client: client, target: target}
	// 先登记、再应答。调用方读到「已连通」就可能紧接着释放任务：登记晚于应答的话，这中间的释放
	// 断不开这条隧道，它随后还会登记进去、一直挂到转发结束。
	if !s.tunnels.add(run.TaskID, t) {
		t.close() // 服务正在停止
		return
	}
	defer s.tunnels.remove(run.TaskID, t)
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		t.close()
		return
	}
	// 调用方在收到应答之前就写来的字节（不该有，有也照转）。读写两侧都有 Buffered，要写全名。
	if n := rw.Reader.Buffered(); n > 0 { //nolint:staticcheck // QF1008：Bufio 的 Writer 也有 Buffered，不能省
		pending, _ := rw.Peek(n)
		if _, err := target.Write(pending); err != nil {
			t.close()
			return
		}
	}
	t.pipe()
}

// tunnelRun 从隧道请求头取 run 的身份：ID 都要路径安全（拼进任务目录），序号为正。
func tunnelRun(h http.Header) (sandbox.Run, error) {
	run := sandbox.Run{
		AssignmentID: h.Get(sandbox.HeaderAssignmentID),
		TaskID:       h.Get(sandbox.HeaderTaskID),
		AgentRunID:   h.Get(sandbox.HeaderAgentRunID),
	}
	for _, f := range []struct{ name, value string }{
		{sandbox.HeaderAssignmentID, run.AssignmentID},
		{sandbox.HeaderTaskID, run.TaskID},
		{sandbox.HeaderAgentRunID, run.AgentRunID},
	} {
		if !isPathSafe(f.value) {
			return sandbox.Run{}, fmt.Errorf("%s must be [A-Za-z0-9._-]{1,64}", f.name)
		}
	}
	seq, err := strconv.ParseInt(h.Get(sandbox.HeaderRunSeq), 10, 64)
	if err != nil || seq <= 0 {
		return sandbox.Run{}, fmt.Errorf("%s must be > 0", sandbox.HeaderRunSeq)
	}
	run.RunSeq = seq
	return run, nil
}

// tunnel 是一条打通的隧道：调用方的连接与到目标的连接。
type tunnel struct {
	client, target net.Conn
	once           sync.Once
}

func (t *tunnel) close() {
	t.once.Do(func() {
		_ = t.client.Close()
		_ = t.target.Close()
	})
}

// pipe 双向转发直到任一方向结束，然后断开两端：隧道里跑的是 HTTP（及其上的 TLS），一方关了这条
// 连接就不会再用；只关一个方向等对端，对端不关时两个转发协程会一直挂着。
func (t *tunnel) pipe() {
	done := make(chan struct{}, 2)
	relay := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		done <- struct{}{}
	}
	go relay(t.target, t.client)
	go relay(t.client, t.target)
	<-done
	t.close()
	<-done
}

// tunnelSet 记着每个任务开着的隧道：任务释放时断开该任务的，服务停止时全部断开。
type tunnelSet struct {
	mu     sync.Mutex
	tasks  map[string]map[*tunnel]struct{}
	closed bool
}

func newTunnelSet() *tunnelSet {
	return &tunnelSet{tasks: map[string]map[*tunnel]struct{}{}}
}

// add 登记隧道；服务已在停止时返回 false，调用方自行断开。
func (s *tunnelSet) add(taskID string, t *tunnel) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	set, ok := s.tasks[taskID]
	if !ok {
		set = map[*tunnel]struct{}{}
		s.tasks[taskID] = set
	}
	set[t] = struct{}{}
	return true
}

func (s *tunnelSet) remove(taskID string, t *tunnel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if set, ok := s.tasks[taskID]; ok {
		delete(set, t)
		if len(set) == 0 {
			delete(s.tasks, taskID)
		}
	}
}

// closeTask 断开任务的全部隧道，返回断开的条数。
func (s *tunnelSet) closeTask(taskID string) int {
	s.mu.Lock()
	set := s.tasks[taskID]
	delete(s.tasks, taskID)
	s.mu.Unlock()
	for t := range set {
		t.close()
	}
	return len(set)
}

// closeAll 断开全部隧道，此后不再接受新的。
func (s *tunnelSet) closeAll() {
	s.mu.Lock()
	s.closed = true
	tasks := s.tasks
	s.tasks = map[string]map[*tunnel]struct{}{}
	s.mu.Unlock()
	for _, set := range tasks {
		for t := range set {
			t.close()
		}
	}
}
