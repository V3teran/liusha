package runner

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/proxy"
)

// refusingSink 按需拒收快照（队列满 / 正在停机的替身）。
type refusingSink struct {
	accepted []*proxy.TrafficSnapshot
	accept   bool
}

func (s *refusingSink) SubmitInternal(snap *proxy.TrafficSnapshot) bool {
	if !s.accept {
		return false
	}
	s.accepted = append(s.accepted, snap)
	return true
}

// 回灌端点的边界：非 POST 拒绝（405）、载荷不是 JSON 拒绝（400）、ingestor 没有收下
// （队列满或正在停机）回 503 让沙盒退避重试。
func TestIngestHandler_EdgeResponses(t *testing.T) {
	sink := &refusingSink{accept: true}
	h := NewIngestHandler(sink, "s3cret", zerolog.Nop())

	// 非 POST：405。
	req := httptest.NewRequest(http.MethodGet, "/internal/v1/traffic/ingest", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 应 405，得 %d", rec.Code)
	}

	// 载荷不是 JSON：400。
	if code := postIngestBody(h, "Bearer s3cret", "{oops"); code != http.StatusBadRequest {
		t.Fatalf("坏载荷应 400，得 %d", code)
	}

	// ingestor 没有收下：503。
	sink.accept = false
	if code := postIngest(h, "Bearer s3cret"); code != http.StatusServiceUnavailable {
		t.Fatalf("队列满应 503，得 %d", code)
	}
}
