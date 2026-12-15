package httpapi

import (
	"net/http/httptest"
	"testing"
)

// auditServer 起一个带操作审计的服务，返回服务与发请求的便捷函数（每次发之前清空已收集的审计）。
func auditServer(t *testing.T, d Deps, aud *fakeOpAudit) (*httptest.Server, func(method, path string, body any) (int, map[string]any)) {
	t.Helper()
	d.OpAudit = aud
	srv := newTestServer(t, d)
	t.Cleanup(srv.Close)
	return srv, func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		aud.events = nil
		return doJSON(t, method, srv.URL+"/api"+path, body)
	}
}

// assertOneAudit 核对恰好落了一条审计。
func assertOneAudit(t *testing.T, aud *fakeOpAudit, action, kind, id string, wantMeta map[string]any) {
	t.Helper()
	if len(aud.events) != 1 {
		t.Fatalf("%s %s 应落一条审计，得 %d 条: %+v", action, id, len(aud.events), aud.events)
	}
	assertAuditEvent(t, aud.events[0], action, kind, id, wantMeta)
}

// assertNoAudit 核对什么都没落。
func assertNoAudit(t *testing.T, aud *fakeOpAudit, why string) {
	t.Helper()
	if len(aud.events) != 0 {
		t.Fatalf("%s 不该落审计，得 %+v", why, aud.events)
	}
}

// change 是审计详情里一个字段写入前后的值在测试里的写法（JSON 解开之后的样子）。
func change(from, to any) map[string]any { return map[string]any{"from": from, "to": to} }
