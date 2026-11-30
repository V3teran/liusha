package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// clientIPOf 经 trustProxies 设好的引擎处理一个来自 remoteAddr、带着 xff 的请求，返回 ClientIP。
func clientIPOf(t *testing.T, trusted []string, remoteAddr, xff string) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	trustProxies(r, trusted)
	r.GET("/ip", func(c *gin.Context) { c.String(http.StatusOK, c.ClientIP()) })
	req := httptest.NewRequest(http.MethodGet, "/ip", nil)
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Body.String()
}

// 客户端地址只采信名单内对端追加的 X-Forwarded-For：名单外的对端（直连客户端、同网段的其它机器
// 或容器）自己写的 XFF 不算，否则谁都能伪造来源地址绕过登录限流、写假审计。
func TestTrustProxies(t *testing.T) {
	loopback := []string{"127.0.0.0/8", "::1/128"}
	for _, c := range []struct {
		name       string
		trusted    []string
		remoteAddr string
		xff        string
		want       string
	}{
		{"名单内的反代转来：采信 XFF", loopback, "127.0.0.1:40000", "198.51.100.7", "198.51.100.7"},
		{"名单内的单个 IP 也认", []string{"172.30.80.2"}, "172.30.80.2:40000", "198.51.100.7", "198.51.100.7"},
		{"局域网直连伪造 XFF：不采信", loopback, "192.168.1.20:40000", "198.51.100.7", "192.168.1.20"},
		{"空名单：一个反代都不信", nil, "127.0.0.1:40000", "198.51.100.7", "127.0.0.1"},
		// 名单写坏了不能退回 gin 的缺省（信任全部来源）：一个都不信
		{"名单无效：一个都不信", []string{"not-an-ip"}, "192.168.1.20:40000", "198.51.100.7", "192.168.1.20"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := clientIPOf(t, c.trusted, c.remoteAddr, c.xff); got != c.want {
				t.Fatalf("ClientIP = %q，期望 %q", got, c.want)
			}
		})
	}
}
