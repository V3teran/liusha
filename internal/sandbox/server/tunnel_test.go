package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
)

func testRun(seq int64) sandbox.Run {
	return sandbox.Run{AssignmentID: "asg-1", TaskID: "task-1", AgentRunID: "run-" + string(rune('a'+seq)), RunSeq: seq}
}

// 经沙盒出口发出的请求到达目标、响应原样回来：连接从沙盒出去，HTTP 仍在调用方这一侧。
func TestTunnel_EgressReachesTarget(t *testing.T) {
	h := newHarness(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello " + r.URL.Path))
	}))
	defer target.Close()

	client := sandbox.Egress(sandbox.NewClient(h.ts.URL, testToken), testRun(1))
	defer client.CloseIdleConnections()
	resp, err := client.Get(target.URL + "/x")
	if err != nil {
		t.Fatalf("经出口请求: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "hello /x" {
		t.Fatalf("响应不符: %q", body)
	}
}

// 隧道与命令同一套鉴权：没有令牌回 401。
func TestTunnel_RequiresToken(t *testing.T) {
	h := newHarness(t)
	_, err := sandbox.NewClient(h.ts.URL, "wrong").Tunnel(t.Context(), testRun(1), "127.0.0.1:1")
	var se *sandbox.StatusError
	if !errors.Is(err, sandbox.ErrEgressUnavailable) || !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
		t.Fatalf("令牌错误应 401 且标出口不可用，得 %v", err)
	}
}

// 隧道过任务的 run 栅栏：后继 run 来过之后，旧 run 打不通隧道（409，算出口不可用而非目标不可达）。
func TestTunnel_FencedByRunSeq(t *testing.T) {
	h := newHarness(t)
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer target.Close()
	addr := strings.TrimPrefix(target.URL, "http://")
	c := sandbox.NewClient(h.ts.URL, testToken)

	conn, err := c.Tunnel(t.Context(), testRun(2), addr)
	if err != nil {
		t.Fatalf("新 run 应打通: %v", err)
	}
	_ = conn.Close()
	_, err = c.Tunnel(t.Context(), testRun(1), addr)
	var se *sandbox.StatusError
	if !errors.Is(err, sandbox.ErrEgressUnavailable) || !errors.As(err, &se) || se.Code != http.StatusConflict {
		t.Fatalf("旧 run 应被栅栏拒绝（409），得 %v", err)
	}
}

// 沙盒连不上目标回 502，调用方据此认出是目标不可达，不是出口的故障。
func TestTunnel_UnreachableTarget(t *testing.T) {
	h := newHarness(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	_, err = sandbox.NewClient(h.ts.URL, testToken).Tunnel(t.Context(), testRun(1), addr)
	if !errors.Is(err, sandbox.ErrTargetUnreachable) || errors.Is(err, sandbox.ErrEgressUnavailable) {
		t.Fatalf("连不上目标应标目标不可达，得 %v", err)
	}
}

// 连不上沙盒本身：出口不可用。
func TestTunnel_SandboxDown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + ln.Addr().String()
	_ = ln.Close()
	_, err = sandbox.NewClient(url, testToken).Tunnel(t.Context(), testRun(1), "127.0.0.1:80")
	if !errors.Is(err, sandbox.ErrEgressUnavailable) {
		t.Fatalf("沙盒连不上应标出口不可用，得 %v", err)
	}
}

// 隧道身份不全（缺 run 序号、ID 不安全）回 400。
func TestTunnel_RejectsBadIdentity(t *testing.T) {
	h := newHarness(t)
	for name, run := range map[string]sandbox.Run{
		"缺序号":   {AssignmentID: "a", TaskID: "t", AgentRunID: "r"},
		"ID 越界": {AssignmentID: "../x", TaskID: "t", AgentRunID: "r", RunSeq: 1},
	} {
		_, err := sandbox.NewClient(h.ts.URL, testToken).Tunnel(t.Context(), run, "127.0.0.1:80")
		var se *sandbox.StatusError
		if !errors.As(err, &se) || se.Code != http.StatusBadRequest {
			t.Fatalf("%s：应 400，得 %v", name, err)
		}
	}
}

// 任务释放时断开它开着的隧道：被回收的 run 不能留着通往目标的连接。
func TestTunnel_ClosedOnRelease(t *testing.T) {
	h := newHarness(t)
	accepted := make(chan net.Conn, 1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()

	run := testRun(1)
	conn, err := sandbox.NewClient(h.ts.URL, testToken).Tunnel(t.Context(), run, ln.Addr().String())
	if err != nil {
		t.Fatalf("打通隧道: %v", err)
	}
	defer func() { _ = conn.Close() }()
	select {
	case c := <-accepted:
		defer func() { _ = c.Close() }()
	case <-time.After(5 * time.Second):
		t.Fatal("目标没收到连接")
	}

	body, _ := json.Marshal(sandbox.ReleaseRequest{AssignmentID: run.AssignmentID, AgentRunID: run.AgentRunID, RunSeq: run.RunSeq})
	var res sandbox.ReleaseResult
	h.decode(t, http.MethodPost, "/tasks/"+run.TaskID+"/release", bytes.NewReader(body), &res)
	if res.Tunnels != 1 {
		t.Fatalf("释放应断开 1 条隧道，得 %+v", res)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("释放之后隧道应已断开")
	}
}

// 应答「已连通」之前隧道必须已经登记：调用方读到应答就可能释放任务，登记晚于应答的话这次释放
// 断不开它。直接驱动处理函数，在写应答的那一刻看隧道表——不靠与处理协程赛跑。
func TestTunnel_RegisteredBeforeReply(t *testing.T) {
	h := newHarness(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.Close()
		}
	}()

	client, caller := net.Pipe()
	defer func() { _ = caller.Close() }()
	atReply := make(chan int, 1)
	var first sync.Once
	run := testRun(1)
	spy := &spyConn{Conn: client, beforeWrite: func() {
		first.Do(func() {
			h.srv.tunnels.mu.Lock()
			defer h.srv.tunnels.mu.Unlock()
			atReply <- len(h.srv.tunnels.tasks[run.TaskID])
		})
	}}
	req := &http.Request{
		Method: http.MethodConnect,
		Host:   ln.Addr().String(),
		Header: http.Header{
			sandbox.HeaderAssignmentID: {run.AssignmentID},
			sandbox.HeaderTaskID:       {run.TaskID},
			sandbox.HeaderAgentRunID:   {run.AgentRunID},
			sandbox.HeaderRunSeq:       {strconv.FormatInt(run.RunSeq, 10)},
		},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.srv.handleTunnel(&hijacked{conn: spy}, req)
	}()

	select {
	case n := <-atReply:
		if n != 1 {
			t.Fatalf("写应答的那一刻隧道应已登记，表里有 %d 条", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("没有写应答")
	}
	_ = caller.Close() // 调用方离开：写应答失败，隧道关闭
	<-done
	if n := len(h.srv.tunnels.tasks[run.TaskID]); n != 0 {
		t.Fatalf("隧道关闭后应移出表，剩 %d 条", n)
	}
}

// spyConn 在每次写入之前回调。
type spyConn struct {
	net.Conn
	beforeWrite func()
}

func (c *spyConn) Write(b []byte) (int, error) {
	c.beforeWrite()
	return c.Conn.Write(b)
}

// hijacked 是能被接管的应答写入器：接管后把调用方的连接交给处理函数，请求里没有提前写来的字节。
type hijacked struct{ conn net.Conn }

func (h *hijacked) Header() http.Header         { return http.Header{} }
func (h *hijacked) Write(b []byte) (int, error) { return len(b), nil }
func (h *hijacked) WriteHeader(int)             {}
func (h *hijacked) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return h.conn, bufio.NewReadWriter(bufio.NewReader(strings.NewReader("")), bufio.NewWriter(io.Discard)), nil
}
