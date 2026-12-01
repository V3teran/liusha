package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func newCanceledContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx, cancel := context.WithCancel(context.Background())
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
