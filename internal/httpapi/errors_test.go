package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"

	fwllm "github.com/V3teran/liusha/internal/framework/llm"
)

func newCanceledContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.Request = httptest.NewRequest(http.MethodGet, "/api/model-calls/facets", nil).WithContext(ctx)
	return c, w
}

// 客户端先断开（请求 ctx 取消）后查询失败：不写响应、不算服务端故障——写了也没人接收，
// 记成 5xx 会污染错误日志与状态码统计。
func TestRespondErr_ClientGoneWritesNothing(t *testing.T) {
	c, w := newCanceledContext(t)
	respondErr(c, http.StatusInternalServerError, fmt.Errorf("distinct li.role: %w", context.Canceled))
	if c.Writer.Written() || w.Body.Len() != 0 {
		t.Fatalf("客户端已断开时不应写响应: written=%v body=%q", c.Writer.Written(), w.Body.String())
	}
}

// 请求 ctx 没结束时的失败照常记 5xx 并写响应，哪怕错误链里带着 context.Canceled
// （别的 ctx 被取消是调用方的问题，得可见）。
func TestRespondErr_LiveRequestStillWrites(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/x", nil)
	respondErr(c, http.StatusInternalServerError, fmt.Errorf("inner: %w", context.Canceled))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("ctx 未结束的请求应照常 5xx，得 %d", w.Code)
	}
}

// 非 5xx 的 respondErr 不受客户端断开影响（4xx 是业务结论，仍按原样走）。
func TestRespondErr_ClientGoneOnlyAppliesToServerErrors(t *testing.T) {
	c, w := newCanceledContext(t)
	respondErr(c, http.StatusNotFound, errors.New("no such file"))
	if !c.Writer.Written() || w.Code != http.StatusNotFound {
		t.Fatalf("4xx 应照常写: written=%v code=%d", c.Writer.Written(), w.Code)
	}
}

// 一次错误响应只留一条痕，级别按最终状态定：请求被拒（4xx）记警告，5xx 记错误。此前 4xx 也记
// 错误——开发库 88 条「request failed」里 52 条是参数不合法、资源不存在这类预期之中的拒绝，
// 真故障淹没在里面；而按意外失败传入、被收敛成 4xx 的那几类反而不留痕。
func TestLogRequestError_LevelFollowsFinalStatus(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		err       error
		wantLevel string
		wantMsg   string
	}{
		{"参数不合法", http.StatusBadRequest, errors.New(`路径穿越序列: "../x"`), "warn", "请求被拒"},
		{"资源不存在", http.StatusNotFound, errors.New("资源不存在"), "warn", "请求被拒"},
		{"冲突", http.StatusConflict, errors.New("已存在"), "warn", "请求被拒"},
		{"服务故障", http.StatusInternalServerError, errors.New("db down"), "error", "请求失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodDelete, "/api/workspaces?path=..%2Fx", nil)
			var buf bytes.Buffer
			logRequestError(zerolog.New(&buf), c, tc.status, tc.err)
			var got struct {
				Level, Message, Method, Path, Query, Error string
				Status                                     int
			}
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatalf("日志行不是 JSON: %v %s", err, buf.String())
			}
			if got.Level != tc.wantLevel || got.Message != tc.wantMsg || got.Status != tc.status {
				t.Fatalf("级别/消息/状态应为 %s/%s/%d，得 %s/%s/%d", tc.wantLevel, tc.wantMsg, tc.status, got.Level, got.Message, got.Status)
			}
			if got.Method != "DELETE" || got.Path != "/api/workspaces" || got.Query != "path=..%2Fx" || !strings.Contains(got.Error, tc.err.Error()) {
				t.Fatalf("应记下方法、路径、查询串与原始错误，得 %+v", got)
			}
		})
	}
}

// 调用方按意外失败传入的 5xx 里，客户端一侧的问题收敛成 4xx：文案有的固定、有的取错误原文；
// 留下的一条痕按收敛后的状态记（警告），不是按调用方传入的 500 记错误。真故障照旧一条错误。
func TestRespondErr_CollapsedTo4xxLogsOnceByFinalStatus(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantBody   string
		wantLevel  string
	}{
		{"资源不存在", fmt.Errorf("task: %w", pgx.ErrNoRows), http.StatusNotFound, `{"error":"资源不存在"}`, "warn"},
		{"错误文本不等于查无记录", errors.New("upstream: " + pgx.ErrNoRows.Error()), http.StatusInternalServerError, "", "error"},
		{"LLM 未配置", fmt.Errorf("x: %w", fwllm.ErrNotConfigured), http.StatusBadRequest, "", "warn"},
		{"服务故障", errors.New("db down"), http.StatusInternalServerError, `{"error":"db down"}`, "error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			orig := apiLog
			apiLog = zerolog.New(&buf)
			t.Cleanup(func() { apiLog = orig })

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/x", nil)
			respondErr(c, http.StatusInternalServerError, tc.err)
			if w.Code != tc.wantStatus {
				t.Fatalf("状态应为 %d，得 %d", tc.wantStatus, w.Code)
			}
			if tc.wantBody != "" && w.Body.String() != tc.wantBody {
				t.Fatalf("响应体应为 %s，得 %s", tc.wantBody, w.Body.String())
			}
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			if len(lines) != 1 {
				t.Fatalf("一次错误响应应只留一条痕，得 %d 行: %s", len(lines), buf.String())
			}
			var got struct {
				Level, Message string
				Status         int
			}
			if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
				t.Fatalf("日志行不是 JSON: %v", err)
			}
			if got.Level != tc.wantLevel || got.Status != tc.wantStatus {
				t.Fatalf("应按最终状态 %d 记一条 %s，得 %s/%d", tc.wantStatus, tc.wantLevel, got.Level, got.Status)
			}
		})
	}
}

// 访问日志的状态码：没写出响应且请求 ctx 已结束 → 499；写出了 → 实际状态码；ctx 没结束 → 缺省 200。
func TestAccessStatus(t *testing.T) {
	c, _ := newCanceledContext(t)
	if got := accessStatus(c); got != statusClientClosedRequest {
		t.Fatalf("客户端断开且未写响应应记 %d，得 %d", statusClientClosedRequest, got)
	}
	c.JSON(http.StatusForbidden, gin.H{"error": "x"})
	if got := accessStatus(c); got != http.StatusForbidden {
		t.Fatalf("写出了响应应按实际状态码记，得 %d", got)
	}

	w := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w)
	c2.Request = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	if got := accessStatus(c2); got != http.StatusOK {
		t.Fatalf("ctx 未结束的请求按缺省状态码记，得 %d", got)
	}
}
