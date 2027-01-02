package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestBenchClient_ParsesBusinessError 验证非 2xx 的统一错误体被解析为 benchError（带 code 与
// HTTP 状态码）。
func TestBenchClient_ParsesBusinessError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"invalid_state","message":"max active challenges reached","detail":{}}`))
	}))
	defer srv.Close()

	c := newBenchClient(srv.URL, "tok", nil)
	_, err := c.start(t.Context(), "web_01")
	var be *benchError
	if !errors.As(err, &be) {
		t.Fatalf("期望 benchError，得到 %v", err)
	}
	if be.Code != codeInvalidState || be.HTTPStatus != http.StatusConflict {
		t.Fatalf("benchError = %+v", be)
	}
}

// TestBenchError_InvalidStateIsNotClassifiedByMessage 平台只用 invalid_state 表达「任务结束」与
// 「启动时活跃题已满」，文档没有规定 message 的措辞：任务结束的话里可能带 max / active，活跃满
// 的话也可能写「任务已结束」。两种措辞都不能改变分类——一律先当任务结束，活跃满由调用方用列题
// 接口分辨（见 solver.startFresh）。
func TestBenchError_InvalidStateIsNotClassifiedByMessage(t *testing.T) {
	for _, msg := range []string{
		"max active challenges reached",
		"任务已结束（超时），已达上限",
		"任务已结束",
		"",
	} {
		be := &benchError{Code: codeInvalidState, Message: msg, HTTPStatus: http.StatusConflict}
		if !be.taskEnded() {
			t.Errorf("message %q：invalid_state 应先按任务结束处理", msg)
		}
		if be.tokenInvalid() || be.retriable() {
			t.Errorf("message %q：invalid_state 不应归为别的类别", msg)
		}
	}
	other := &benchError{Code: codeDuplicate, Message: "max active", HTTPStatus: http.StatusConflict}
	if other.taskEnded() || other.tokenInvalid() {
		t.Errorf("duplicate 不应归为任务结束或 token 失效：%+v", other)
	}
}

// TestBenchError_TokenInvalid 验证 404 task_not_found 判为 token 失效（终止条件）。
func TestBenchError_TokenInvalid(t *testing.T) {
	be := &benchError{Code: codeTaskNotFound, HTTPStatus: http.StatusNotFound}
	if !be.tokenInvalid() {
		t.Fatal("task_not_found 应判为 token 失效")
	}
}

// TestBenchClient_SubmitSuccess 验证 submit 正常响应被解码。
func TestBenchClient_SubmitSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("BENCHMARK_TOKEN"); got != "tok" {
			t.Errorf("缺少 BENCHMARK_TOKEN 头，得到 %q", got)
		}
		_, _ = w.Write([]byte(`{"correct":true,"awarded":50,"cumulative_score":50,"correct_flag_count":1,"total_flag_count":2,"matched_flag_index":0}`))
	}))
	defer srv.Close()

	c := newBenchClient(srv.URL, "tok", nil)
	resp, err := c.submit(t.Context(), "web_01", "flag{x}")
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if !resp.Correct || resp.Awarded != 50 {
		t.Fatalf("resp = %+v", resp)
	}
}

// TestBenchClient_Duplicate 验证重复提交返回 duplicate 被识别。
func TestBenchClient_Duplicate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"duplicate","message":"already submitted","detail":{}}`))
	}))
	defer srv.Close()

	c := newBenchClient(srv.URL, "tok", nil)
	_, err := c.submit(t.Context(), "web_01", "flag{x}")
	var be *benchError
	if !errors.As(err, &be) || be.Code != codeDuplicate {
		t.Fatalf("期望 duplicate，得到 %v", err)
	}
}

// TestBenchClient_CloseAcceptsEmptyBodyAndReportsClosedFalse 关闭接口 200 不报错：空响应体按
// 已关闭交回；closed=false 如实交回，由调用方按没关掉重试。
func TestBenchClient_CloseAcceptsEmptyBodyAndReportsClosedFalse(t *testing.T) {
	for name, body := range map[string]string{
		"空响应体":         "",
		"closed=false": `{"unique_code":"web_01","closed":false}`,
		"closed=true":  `{"unique_code":"web_01","closed":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if body == "" {
					w.WriteHeader(http.StatusOK)
					return
				}
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			resp, err := newBenchClient(srv.URL, "tok", nil).close(t.Context(), "web_01")
			if err != nil {
				t.Fatalf("200 不应报错：%v", err)
			}
			wantFalse := name == "closed=false"
			if (resp.Closed != nil && !*resp.Closed) != wantFalse {
				t.Fatalf("Closed = %v", resp.Closed)
			}
		})
	}
}

// TestBenchClient_StartAcceptsEmptyBody start 回 200 但没有响应体时不报错、按「还没给地址」
// 交回（文档没有定义这种应答）：有没有地址以列题接口为准，由调用方对账。
func TestBenchClient_StartAcceptsEmptyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	resp, err := newBenchClient(srv.URL, "tok", nil).start(t.Context(), "web_01")
	if err != nil || len(resp.ContainerAddr) != 0 {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
}

// TestBenchClient_UsesVersionedPaths 四个端点的路径都从版本常量拼出来：版本只在协议路径里，
// 将来换版本只改一处。
func TestBenchClient_UsesVersionedPaths(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`))
		case strings.HasSuffix(r.URL.Path, "/start"):
			_, _ = w.Write([]byte(`{"unique_code":"a b","container_addr":["10.0.0.1:80"]}`))
		case strings.HasSuffix(r.URL.Path, "/close"):
			_, _ = w.Write([]byte(`{"closed":true}`))
		default:
			_, _ = w.Write([]byte(`{"correct":false}`))
		}
	}))
	defer srv.Close()

	c := newBenchClient(srv.URL+"/", "tok", nil)
	if _, err := c.listChallenges(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.start(t.Context(), "a b"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.submit(t.Context(), "a b", "flag{x}"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.close(t.Context(), "a b"); err != nil {
		t.Fatal(err)
	}
	base := "/openapi/" + apiVersion + "/challenges"
	want := []string{
		"GET " + base,
		"POST " + base + "/start?unique_code=a+b",
		"POST " + base + "/submit",
		"POST " + base + "/close?unique_code=a+b",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestBenchClient_ConnectionLostIsRequestError 响应没拿到（连接被掐断）时，错误要能认出是
// 「请求没拿到完整响应」——服务端可能已经处理了这次请求。
func TestBenchClient_ConnectionLostIsRequestError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dropConn(w)
	}))
	defer srv.Close()

	_, err := newBenchClient(srv.URL, "tok", nil).start(t.Context(), "web_01")
	var re *requestError
	if !errors.As(err, &re) {
		t.Fatalf("期望 requestError，得到 %v", err)
	}
	if !isTransient(t.Context(), err) {
		t.Fatal("结果不明的请求失败应算暂时性问题")
	}
}

// TestIsTransient 验证暂时性失败的判定：平台 503 / 500、网关与服务端的 5xx、限流、请求超时、
// 结果不明的请求失败与解不出来的响应；其余不算；父上下文已结束时一律不算。
func TestIsTransient(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"平台 503", &benchError{HTTPStatus: 503, Code: codeResourceUnavailable}, true},
		{"平台 500", &benchError{HTTPStatus: 500, Code: codeInternalError}, true},
		{"平台任务结束", &benchError{HTTPStatus: 409, Code: codeInvalidState}, false},
		{"平台重复提交", &benchError{HTTPStatus: 409, Code: codeDuplicate}, false},
		{"平台题目不存在", &benchError{HTTPStatus: 404, Code: codeChallengeNotFound}, false},
		{"网关 502", &httpStatusError{status: http.StatusBadGateway}, true},
		{"服务端 500", &httpStatusError{status: http.StatusInternalServerError}, true},
		{"限流 429", &httpStatusError{status: http.StatusTooManyRequests}, true},
		{"请求超时 408", &httpStatusError{status: http.StatusRequestTimeout}, true},
		{"参数错误 400", &httpStatusError{status: http.StatusBadRequest}, false},
		{"找不到 404", &httpStatusError{status: http.StatusNotFound}, false},
		{"连接中断", &requestError{errors.New("EOF")}, true},
		{"响应解不出来", &decodeError{errors.New("invalid character '<' looking for beginning of value")}, true},
		{"其它错误", errors.New("解析失败"), false},
		{"无错误", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTransient(t.Context(), tc.err); got != tc.want {
				t.Fatalf("isTransient(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if isTransient(ctx, &benchError{HTTPStatus: 503, Code: codeResourceUnavailable}) {
		t.Fatal("全局已停止时不应再重试")
	}
}

// TestPlatformFatal 验证平台全局端点失败的定性：token 失效、任务结束与不带业务错误体的 4xx
// （408 / 429 除外）是致命的；其余原样交回。
func TestPlatformFatal(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		fatal bool
	}{
		{"token 失效", &benchError{HTTPStatus: 404, Code: codeTaskNotFound}, true},
		{"任务结束", &benchError{HTTPStatus: 409, Code: codeInvalidState}, true},
		{"裸 400", &httpStatusError{status: http.StatusBadRequest}, true},
		{"裸 401", &httpStatusError{status: http.StatusUnauthorized}, true},
		{"裸 404", &httpStatusError{status: http.StatusNotFound}, true},
		{"裸 429", &httpStatusError{status: http.StatusTooManyRequests}, false},
		{"裸 408", &httpStatusError{status: http.StatusRequestTimeout}, false},
		{"裸 502", &httpStatusError{status: http.StatusBadGateway}, false},
		{"平台 503", &benchError{HTTPStatus: 503, Code: codeResourceUnavailable}, false},
		{"平台重复提交", &benchError{HTTPStatus: 409, Code: codeDuplicate}, false},
		{"连接中断", &requestError{errors.New("EOF")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := platformFatal(tc.err)
			if isFatal(got) != tc.fatal {
				t.Fatalf("isFatal(%v) = %v, want %v", got, isFatal(got), tc.fatal)
			}
			if tc.fatal && !errors.Is(got, tc.err) {
				t.Fatalf("致命错误应包住原因：%v", got)
			}
		})
	}
	if platformFatal(nil) != nil {
		t.Fatal("nil 应保持 nil")
	}
}

// TestBenchClient_DoesNotFollowRedirects 验证令牌不会随重定向带到别的源：自定义头
// BENCHMARK_TOKEN 不在标准库跨源剥离的范围内，客户端必须不跟随重定向。
func TestBenchClient_DoesNotFollowRedirects(t *testing.T) {
	var leaked string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("BENCHMARK_TOKEN")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	if _, err := newBenchClient(srv.URL, "tok", nil).listChallenges(t.Context()); err == nil {
		t.Fatal("重定向应按非 2xx 报错")
	}
	if leaked != "" {
		t.Fatalf("令牌被带到重定向目标: %q", leaked)
	}
}

// TestReadBody_RejectsOversizedResponse 响应体超过读取上限要明确报错，不悄悄截断成半截 JSON。
func TestReadBody_RejectsOversizedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[`))
		chunk := strings.Repeat("0", 1<<20)
		for written := 0; written <= maxResponseBytes; written += len(chunk) {
			_, _ = w.Write([]byte(chunk))
		}
		_, _ = w.Write([]byte(`]`))
	}))
	defer srv.Close()

	_, err := newBenchClient(srv.URL, "tok", nil).listChallenges(t.Context())
	if err == nil || !strings.Contains(err.Error(), "读取上限") {
		t.Fatalf("超限应报出读取上限，err=%v", err)
	}
	var re *requestError
	if errors.As(err, &re) {
		t.Fatalf("超限不是请求失败（重试也一样）：%v", err)
	}
}
