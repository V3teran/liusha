package httpapi

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// /api 的请求体缺省上限：超过它的内容在读取时即报错（不先读进内存），回 413；需要更大请求体的
// 端点经 limitBody 取回原请求体、按自己的上限另包一层。

// mountBodyLimit 挂上与 NewServer 同一道缺省上限，另注册一个把上限放大到 8 MiB 的端点。
func mountBodyLimit() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api", limitRequestBody(defaultMaxBodyBytes))
	api.POST("/things", func(c *gin.Context) {
		var body struct {
			Text string `json:"text"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		c.String(http.StatusOK, strconv.Itoa(len(body.Text)))
	})
	api.POST("/big", func(c *gin.Context) {
		limitBody(c, 8<<20)
		data, err := io.ReadAll(c.Request.Body)
		if err != nil {
			respondErr(c, http.StatusBadRequest, err)
			return
		}
		c.String(http.StatusOK, strconv.Itoa(len(data)))
	})
	return r
}

func postBody(r http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestLimitRequestBody_WithinDefaultPasses(t *testing.T) {
	// 缺省之内的 JSON 请求照常处理
	text := strings.Repeat("a", defaultMaxBodyBytes-1024)
	w := postBody(mountBodyLimit(), "/api/things", `{"text":"`+text+`"}`)
	if w.Code != http.StatusOK || w.Body.String() != strconv.Itoa(len(text)) {
		t.Fatalf("缺省之内应照常处理，得 %d %q", w.Code, w.Body.String())
	}
}

func TestLimitRequestBody_OverDefaultIs413(t *testing.T) {
	// 超过缺省上限：读请求体时即报错，经统一错误出口收敛成 413，不是 400「请求不合法」
	text := strings.Repeat("a", defaultMaxBodyBytes+1)
	w := postBody(mountBodyLimit(), "/api/things", `{"text":"`+text+`"}`)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超过缺省上限应 413，得 %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "请求体过大") {
		t.Fatalf("应说明是请求体过大: %s", w.Body.String())
	}
}

func TestLimitBody_LargerEndpointsReadTheOriginalBody(t *testing.T) {
	// limitBody 从原请求体起算：超过缺省上限的 3 MiB 照常读完（在已受限的请求体上再包一层的话，
	// 生效的仍是较小的缺省上限）。
	body := strings.Repeat("b", 3<<20)
	w := postBody(mountBodyLimit(), "/api/big", body)
	if w.Code != http.StatusOK || w.Body.String() != strconv.Itoa(len(body)) {
		t.Fatalf("放大后的端点应能收到超过缺省上限的请求体，得 %d %q", w.Code, w.Body.String())
	}
}

func TestLimitBody_LargerEndpointsStillEnforceTheirOwnLimit(t *testing.T) {
	// 放大不等于放开：端点自己的 8 MiB 上限照常生效
	w := postBody(mountBodyLimit(), "/api/big", strings.Repeat("b", (8<<20)+1))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超过端点自己的上限应 413，得 %d: %s", w.Code, w.Body.String())
	}
}

func TestRespondErr_MaxBytesErrorBecomes413(t *testing.T) {
	// 调用方按「请求不合法」交来的超限错误也收敛成 413：客户端据此知道该发小一点，而不是改格式
	newContext := func() (*gin.Context, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/things", nil)
		return c, w
	}
	c, w := newContext()
	respondErr(c, http.StatusBadRequest, &http.MaxBytesError{Limit: 10})
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限应收敛成 413，得 %d", w.Code)
	}

	// 包在别的错误里的超限也认得出
	c, w = newContext()
	respondErr(c, http.StatusBadRequest, errors.Join(errors.New("decode"), &http.MaxBytesError{Limit: 10}))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("错误链里的超限也应收敛成 413，得 %d", w.Code)
	}
}
