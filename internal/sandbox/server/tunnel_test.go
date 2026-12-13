package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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
	_, err := sandbox.NewClient(h.ts.URL, "wrong").Tunnel(context.Background(), testRun(1), "127.0.0.1:1")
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

	conn, err := c.Tunnel(context.Background(), testRun(2), addr)
	if err != nil {
		t.Fatalf("新 run 应打通: %v", err)
	}
	_ = conn.Close()
	_, err = c.Tunnel(context.Background(), testRun(1), addr)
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

	_, err = sandbox.NewClient(h.ts.URL, testToken).Tunnel(context.Background(), testRun(1), addr)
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
	_, err = sandbox.NewClient(url, testToken).Tunnel(context.Background(), testRun(1), "127.0.0.1:80")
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
		_, err := sandbox.NewClient(h.ts.URL, testToken).Tunnel(context.Background(), run, "127.0.0.1:80")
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
	conn, err := sandbox.NewClient(h.ts.URL, testToken).Tunnel(context.Background(), run, ln.Addr().String())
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
