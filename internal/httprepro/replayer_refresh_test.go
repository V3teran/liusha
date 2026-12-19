package httprepro

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/credential"
	"github.com/V3teran/liusha/internal/httpreplay"
)

func TestAuthBounced(t *testing.T) {
	cases := []struct {
		name string
		res  httpreplay.Result
		want bool
	}{
		{"401 未认证", httpreplay.Result{StatusCode: 401, URL: "http://t/app"}, true},
		{"302 跳登录页", httpreplay.Result{StatusCode: 302, URL: "http://t/app", ResponseHeaders: map[string]string{"location": "/login.php"}}, true},
		{"302 跳非认证页", httpreplay.Result{StatusCode: 302, URL: "http://t/app", ResponseHeaders: map[string]string{"location": "/home"}}, false},
		{"200 登录表单", httpreplay.Result{StatusCode: 200, URL: "http://t/app", ResponseBody: []byte(`<form><input type="password" name="pass"></form>`)}, true},
		{"配方即登录页不算弹跳", httpreplay.Result{StatusCode: 200, URL: "http://t/login.php", ResponseBody: []byte(`<input type="password">`)}, false},
		{"403 是越权信号非弹跳", httpreplay.Result{StatusCode: 403, URL: "http://t/admin"}, false},
		{"200 无登录形态", httpreplay.Result{StatusCode: 200, URL: "http://t/app", ResponseBody: []byte(`<html>ok</html>`)}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := authBounced(c.res); got != c.want {
				t.Errorf("authBounced(%d %s) = %v, want %v", c.res.StatusCode, c.res.URL, got, c.want)
			}
		})
	}
}

func TestReplaceSessionHeaders(t *testing.T) {
	recipe := json.RawMessage(`{
		"request": {
			"method": "POST",
			"url": "http://t/xss",
			"headers": {"Cookie": "PHPSESSID=stale; security=impossible", "Authorization": "Bearer old", "X-Custom": "keep"},
			"body": "a=1"
		},
		"baseline": {
			"method": "GET",
			"url": "http://t/xss",
			"headers": {"Cookie": "PHPSESSID=stale"}
		}
	}`)
	fresh := map[string]string{"cookie": "PHPSESSID=fresh; security=low"}

	out := replaceSessionHeaders(recipe, fresh, "t")

	var got struct {
		Request struct {
			Headers map[string]string `json:"headers"`
		} `json:"request"`
		Baseline struct {
			Headers map[string]string `json:"headers"`
		} `json:"baseline"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal replaced recipe: %v", err)
	}
	if got.Request.Headers["cookie"] != "PHPSESSID=fresh; security=low" {
		t.Errorf("request cookie 未替换: %q", got.Request.Headers["cookie"])
	}
	if v, ok := got.Request.Headers["authorization"]; ok {
		t.Errorf("authorization 应被移除（候选未提供新值），得 %q", v)
	}
	if got.Request.Headers["X-Custom"] != "keep" {
		t.Errorf("非会话头应保留: %q", got.Request.Headers["X-Custom"])
	}
	if got.Baseline.Headers["cookie"] != "PHPSESSID=fresh; security=low" {
		t.Errorf("baseline cookie 未同步替换: %q", got.Baseline.Headers["cookie"])
	}
}

func TestReplaceSessionHeaders_NoSessionKeys(t *testing.T) {
	// recipe 无任何会话头且候选也无会话头 → 原样返回（无变化不加轮次）
	recipe := json.RawMessage(`{"request": {"method": "GET", "url": "http://t/a", "headers": {"Accept": "text/html"}}}`)
	out := replaceSessionHeaders(recipe, map[string]string{"x-api-key": "v"}, "t")
	if string(out) != string(recipe) {
		t.Errorf("无会话键时不应改写 recipe")
	}
}

// 会话失效后的换身份重试走一遍完整链路。首轮弹回登录页，断言自然一条都不命中；换上池里的身份
// 之后的某一轮才命中了一部分——交出的应是这一轮的证据（护栏与评估者据它判断），每一轮都记进
// 证据链。总交首轮等于让登录页替后面的轮次说话，换会话后已经出现的特征被当成没出现；并列时也交
// 换过会话的那一轮——登录页不是主张的证据，评估者该看的是带上有效会话之后的响应。
func TestReplay_SessionRefreshHandsBackTheBestAttempt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") == "PHPSESSID=fresh" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("uid=33(www-data)"))
			return
		}
		w.Header().Set("X-Login-Form", "1")
		_, _ = w.Write([]byte(`<form><input type="password" name="pass"></form>`))
	}))
	defer srv.Close()

	r := NewReplayer(srv.Client()).WithCredentials(&stubCredProvider{identities: []credential.Identity{{
		Username:    "admin",
		Credentials: []credential.Credential{{Type: credential.TypeHeaders, Key: "Cookie", Value: "PHPSESSID=fresh"}},
	}}}, strings.TrimPrefix(srv.URL, "http://"))
	envelope := func(assert string) json.RawMessage {
		return json.RawMessage(`{"kind":"http","recipe":{"request":{"method":"GET","url":"` + srv.URL + `/x","headers":{"Cookie":"PHPSESSID=stale"},"body":""}},"assert":` + assert + `}`)
	}

	cases := []struct {
		name       string
		assert     string
		wantPassed bool
		wantHit    int
		wantTotal  int
		wantBody   string // 交出的那一轮的响应体片段
	}{
		{
			name:       "换会话后命中了一部分：交这一轮",
			assert:     `{"body_contains":["uid=33(www-data)","root:x:0:0"],"header_not_contains":{"X-Login-Form":""}}`,
			wantPassed: false, wantHit: 2, wantTotal: 3, wantBody: "uid=33(www-data)",
		},
		{
			name:       "换会话后全部命中：交这一轮",
			assert:     `{"body_contains":["uid=33(www-data)"],"header_not_contains":{"X-Login-Form":""}}`,
			wantPassed: true, wantHit: 2, wantTotal: 2, wantBody: "uid=33(www-data)",
		},
		{
			name:       "换会话后仍一条都没命中：并列时换过会话的优先",
			assert:     `{"body_contains":["root:x:0:0"]}`,
			wantPassed: false, wantHit: 0, wantTotal: 1, wantBody: "uid=33(www-data)",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := r.Replay(context.Background(), envelope(c.assert))
			if err != nil {
				t.Fatalf("重放应成功: %v", err)
			}
			var ev struct {
				Body           string `json:"response_body_snippet"`
				AssertPassed   bool   `json:"assert_passed"`
				AssertHit      int    `json:"assert_hit"`
				AssertTotal    int    `json:"assert_total"`
				SessionRefresh []struct {
					Source       string `json:"source"`
					AssertPassed bool   `json:"assert_passed"`
				} `json:"session_refresh"`
			}
			if err := json.Unmarshal(res.Evidence, &ev); err != nil {
				t.Fatalf("解析证据: %v（%s）", err, res.Evidence)
			}
			if ev.AssertPassed != c.wantPassed || ev.AssertHit != c.wantHit || ev.AssertTotal != c.wantTotal || !strings.Contains(ev.Body, c.wantBody) {
				t.Fatalf("证据 = %s，期望 passed=%v hit=%d total=%d 响应体含 %q", res.Evidence, c.wantPassed, c.wantHit, c.wantTotal, c.wantBody)
			}
			if len(ev.SessionRefresh) != 1 || ev.SessionRefresh[0].Source != "admin" || ev.SessionRefresh[0].AssertPassed != c.wantPassed {
				t.Fatalf("换身份的那一轮应记进证据链: %s", res.Evidence)
			}
		})
	}
}
