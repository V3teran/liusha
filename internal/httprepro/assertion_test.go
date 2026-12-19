package httprepro

import (
	"testing"

	"github.com/V3teran/liusha/internal/httpreplay"
)

// 响应头谓词：header_contains 要求头存在且含子串（子串为空即只要求存在）；
// header_not_contains 要求头不存在，或存在但不含子串（子串为空即要求不存在）。
// 后者表达「缺失安全头」「Cookie 缺 HttpOnly」这类配置弱点。
func TestAssertion_HeaderPredicates(t *testing.T) {
	res := httpreplay.Result{ResponseHeaders: map[string]string{
		"set-cookie": "sid=1; Path=/",
		"server":     "BaseHTTP/0.6 Python/3.12",
	}}
	cases := []struct {
		name string
		a    Assertion
		want bool
	}{
		{"头存在且含子串", Assertion{HeaderContains: map[string]string{"Server": "Python"}}, true},
		{"头存在但不含子串", Assertion{HeaderContains: map[string]string{"Server": "nginx"}}, false},
		{"只要求头存在", Assertion{HeaderContains: map[string]string{"Set-Cookie": ""}}, true},
		{"要求存在的头缺失", Assertion{HeaderContains: map[string]string{"Content-Security-Policy": ""}}, false},
		{"要求缺失的头确实缺失", Assertion{HeaderNotContains: map[string]string{"Content-Security-Policy": ""}}, true},
		{"要求缺失的头却存在", Assertion{HeaderNotContains: map[string]string{"Server": ""}}, false},
		{"头存在但不含子串（缺 HttpOnly）", Assertion{HeaderNotContains: map[string]string{"Set-Cookie": "HttpOnly"}}, true},
		{"头存在且含不应含的子串", Assertion{HeaderNotContains: map[string]string{"Set-Cookie": "Path"}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.a.empty() {
				t.Fatal("带响应头谓词的断言不是空断言")
			}
			if got := c.a.eval(res, 0); got.Passed != c.want {
				t.Fatalf("eval = %v，期望 %v（%v）", got.Passed, c.want, got.Reasons)
			}
		})
	}
}

// 响应体被截断时「不含某串」无从确认：后面没读到的部分可能就有。
func TestAssertionEval_BodyNotContainsOnTruncatedBodyFails(t *testing.T) {
	a := Assertion{BodyNotContains: []string{"error-marker"}}
	if got := a.eval(httpreplay.Result{StatusCode: 200, ResponseBody: []byte("ok"), Truncated: true}, 1); got.Passed {
		t.Fatalf("截断的响应上 body_not_contains 不应判通过: %v", got.Reasons)
	}
}

// 逐条计数：全部通过才成立；命中几条、共几条随判定给出——复现门据它区分「一条都没命中」
// （直接证伪）与「命中了一部分」（交评估者）。
func TestAssertionEval_CountsHitAndTotal(t *testing.T) {
	res := httpreplay.Result{
		StatusCode:      200,
		ResponseBody:    []byte(`uid=33(www-data) <pre>root`),
		ResponseHeaders: map[string]string{"content-type": "text/html", "x-frame-options": "SAMEORIGIN"},
	}
	cases := []struct {
		name       string
		a          Assertion
		wantPassed bool
		wantHit    int
		wantTotal  int
	}{
		{
			name:       "全部命中",
			a:          Assertion{StatusCode: ptr(200), BodyContains: []string{"uid=33(www-data)"}, HeaderContains: map[string]string{"X-Frame-Options": "SAMEORIGIN"}},
			wantPassed: true, wantHit: 3, wantTotal: 3,
		},
		{
			name:       "部分命中：核心证据在，只差一条辅助谓词",
			a:          Assertion{StatusCode: ptr(200), BodyContains: []string{"uid=33(www-data)"}, HeaderContains: map[string]string{"Content-Type": "php"}},
			wantPassed: false, wantHit: 2, wantTotal: 3,
		},
		{
			name:       "一条都没命中",
			a:          Assertion{StatusCode: ptr(500), BodyContains: []string{"not-there"}},
			wantPassed: false, wantHit: 0, wantTotal: 2,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.a.eval(res, 0)
			if got.Passed != c.wantPassed || got.Hit != c.wantHit || got.Total != c.wantTotal || len(got.Reasons) != c.wantTotal {
				t.Fatalf("eval = %+v，期望 passed=%v hit=%d total=%d", got, c.wantPassed, c.wantHit, c.wantTotal)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }
