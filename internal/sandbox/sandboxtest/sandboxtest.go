// Package sandboxtest 起真实的沙盒服务（httptest）组成沙盒池，供测试经真实协议读写任务文件。
package sandboxtest

import (
	"net/http/httptest"
	"testing"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/sandbox/server"
)

// Token 是测试沙盒的令牌。
const Token = "sandboxtest-token"

// Pool 起 names 指定的几台沙盒（各自一个临时工作区），返回沙盒池与各台的工作区根。
func Pool(tb testing.TB, names ...string) (*sandbox.Pool, map[string]string) {
	tb.Helper()
	urls := map[string]string{}
	roots := map[string]string{}
	for _, name := range names {
		root := tb.TempDir()
		srv := server.New(server.Config{Token: Token, WorkspaceDir: root})
		ts := httptest.NewServer(srv.Handler())
		// 先关服务再放临时目录：文件接口的工作区根句柄开着时，Windows 上删不掉那个目录
		// （Linux / macOS 上删得掉，所以这条只在 Windows 的作业上暴露）。
		tb.Cleanup(func() { _ = srv.Close() })
		tb.Cleanup(ts.Close)
		urls[name], roots[name] = ts.URL, root
	}
	return sandbox.NewPool(urls, Token), roots
}
