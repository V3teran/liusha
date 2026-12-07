package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// 轮询对多半瞬时的失败（没拿到响应、5xx）宽容：记日志、接着轮询；请求本身不对的（4xx）立即失败。
func TestWaitFor_ToleratesTransientFailures(t *testing.T) {
	every, log := approvalPollEvery, zerolog.Nop()
	approvalPollEvery = 5 * time.Millisecond
	defer func() { approvalPollEvery = every }()

	calls := 0
	got, err := waitFor(context.Background(), time.Second, &log, func() (*int, error) {
		calls++
		switch calls {
		case 1:
			return nil, &apiError{status: http.StatusBadGateway, msg: "GET /x: HTTP 502"}
		case 2:
			return nil, &apiError{msg: "GET /x: timeout"}
		}
		v := 7
		return &v, nil
	})
	if err != nil || got == nil || *got != 7 {
		t.Fatalf("瞬时的失败之后应接着轮询到结果，得 %v %v", got, err)
	}
	if calls != 3 {
		t.Fatalf("应探测 3 次，得 %d", calls)
	}
}

// 到期限仍没结果：报错带上最后一次的失败，排障看得到接口当时怎么了。
func TestWaitFor_ReportsLastFailureOnTimeout(t *testing.T) {
	every, log := approvalPollEvery, zerolog.Nop()
	approvalPollEvery = 5 * time.Millisecond
	defer func() { approvalPollEvery = every }()

	_, err := waitFor(context.Background(), 30*time.Millisecond, &log, func() (*int, error) {
		return nil, &apiError{status: http.StatusServiceUnavailable, msg: "GET /x: HTTP 503"}
	})
	var ae *apiError
	if !errors.As(err, &ae) || ae.status != http.StatusServiceUnavailable || !strings.Contains(err.Error(), "没有等到") {
		t.Fatalf("超时的错误应带着最后一次的失败，得 %v", err)
	}
}

func TestWaitFor_FailsFastOnClientError(t *testing.T) {
	every, log := approvalPollEvery, zerolog.Nop()
	approvalPollEvery = 5 * time.Millisecond
	defer func() { approvalPollEvery = every }()

	calls := 0
	_, err := waitFor(context.Background(), time.Second, &log, func() (*int, error) {
		calls++
		return nil, fmt.Errorf("决定审批 ap-1: %w", &apiError{status: http.StatusConflict, msg: "HTTP 409"})
	})
	var ae *apiError
	if !errors.As(err, &ae) || ae.status != http.StatusConflict {
		t.Fatalf("4xx 应原样报出，得 %v", err)
	}
	if calls != 1 {
		t.Fatalf("4xx 等下去也不会变好，不应再试：探测了 %d 次", calls)
	}
}

func TestSameJSON(t *testing.T) {
	if !sameJSON(`{"url":"http://t/login.php","method":"POST"}`, json.RawMessage(`{ "method": "POST", "url": "http://t/login.php" }`)) {
		t.Fatal("键的先后与空白不影响意思")
	}
	if sameJSON(`{"id":1}`, json.RawMessage(`{"id":2}`)) {
		t.Fatal("参数不同就是不同的调用")
	}
	if sameJSON(`读不出`, json.RawMessage(`{}`)) || sameJSON(`{}`, json.RawMessage(`读不出`)) {
		t.Fatal("读不出 JSON 的按不同算")
	}
}

// 数的是执行者执行这一次调用的次数：按工具名与参数的意思比，别的智能体的同名调用、别的工具、
// 不是调用的事件都不算；被拦下挂起的（结果带 suspended）与执行出错的（结果带 err）那一回没有
// 执行，不算；消息按页回看，翻到最后一页为止。
func TestCountCalls(t *testing.T) {
	const pageSize = 500
	const login = `{"method":"POST","url":"http://t/login.php","body":"a=1"}`
	event := func(seq int, callID, kind, agent, tool, args string, extra ...string) string {
		fields := map[string]any{"kind": kind, "call_id": callID, "agent_name": agent, "tool_name": tool, "args": args}
		for _, e := range extra {
			k, v, _ := strings.Cut(e, "=")
			var raw json.RawMessage
			raw = append(raw, v...)
			fields[k] = raw // 额外字段按 JSON 原文给：布尔就是布尔，字符串带引号
		}
		meta, _ := json.Marshal(fields)
		return fmt.Sprintf(`{"seq":%d,"metadata":%s}`, seq, meta)
	}
	var page1 []string
	for i := 0; i < pageSize; i++ {
		page1 = append(page1, event(i+1, fmt.Sprintf("noise-%d", i), "tool_result", "executor", "http_request", `{}`))
	}
	page2 := []string{
		event(pageSize+1, "c1", "tool_call", "executor", "http_request", login),
		event(pageSize+2, "c1", "tool_result", "executor", "http_request", login),
		event(pageSize+3, "c2", "tool_call", "executor", "http_request", `{"body":"a=1","url":"http://t/login.php","method":"POST"}`),
		event(pageSize+4, "c2", "tool_result", "executor", "http_request", ""),
		event(pageSize+5, "c3", "tool_call", "evaluator", "http_request", login),
		event(pageSize+6, "c4", "tool_call", "executor", "command_run", login),
		event(pageSize+7, "c5", "tool_call", "executor", "http_request", `{"method":"GET","url":"http://t/login.php"}`),
		// 被判定拦下、运行挂起的那一回：调用发生了，没有执行
		event(pageSize+8, "c6", "tool_call", "executor", "http_request", login),
		event(pageSize+9, "c6", "tool_result", "executor", "http_request", "", "suspended=true"),
		// 执行出错的那一回
		event(pageSize+10, "c7", "tool_call", "executor", "http_request", login),
		event(pageSize+11, "c7", "tool_result", "executor", "http_request", "", `err="工具执行失败"`),
		event(pageSize+12, "", "approval", "executor", "", ``),
	}
	var offsets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offsets = append(offsets, r.URL.Query().Get("after_seq"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("after_seq") == "0" {
			_, _ = io.WriteString(w, `{"messages":[`+strings.Join(page1, ",")+`]}`)
			return
		}
		_, _ = io.WriteString(w, `{"messages":[`+strings.Join(page2, ",")+`]}`)
	}))
	defer srv.Close()

	api := taskAPI{base: srv.URL, session: &http.Cookie{Name: "liusha_session", Value: "t"}}
	call := approvalCall{Tool: "http_request", Arguments: json.RawMessage(`{"url":"http://t/login.php","method":"POST","body":"a=1"}`)}
	got, err := api.countCalls(context.Background(), "conv-1", call)
	if err != nil {
		t.Fatal(err)
	}
	if got != 2 {
		t.Fatalf("执行者执行了 2 次（挂起的那一回与出错的那一回不算），得 %d", got)
	}
	if len(offsets) != 2 || offsets[1] != strconv.Itoa(pageSize) {
		t.Fatalf("第一页满了应接着翻，从上一页末尾的序号往下取，得 %v", offsets)
	}
}
