package httpapi

import (
	"net/http"
	"testing"

	"github.com/V3teran/liusha/internal/leaktest"
)

func TestMain(m *testing.M) {
	// 用例经 DefaultClient 打本地 httptest 服务，keep-alive 的空闲连接在用例结束后还挂着
	// readLoop/writeLoop，泄漏检查看到的只是连接池；测试不需要连接复用，直接关掉。
	http.DefaultTransport.(*http.Transport).DisableKeepAlives = true
	leaktest.TestMain(m)
}
