package httprepro

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/credential"
)

// 漏写 kind 的配方按 recipe 内的 request 嗅探成 http 形状（顶层与 recipe 内两种写法都认）。
func TestKind_RecognizesRequestInsideRecipe(t *testing.T) {
	k := Kind{}
	assert.True(t, k.Recognizes(map[string]json.RawMessage{
		"recipe": json.RawMessage(`{"request":{"method":"GET","url":"http://t/"}}`)}), "recipe 内有 request 即认")
	assert.False(t, k.Recognizes(map[string]json.RawMessage{"recipe": json.RawMessage(`{}`)}))
	assert.False(t, k.Recognizes(map[string]json.RawMessage{"recipe": json.RawMessage(`不是 JSON`)}))
}

// http 形状的自描述齐备：示例、契约、证据判读条目都非空。
func TestKind_SelfDescription(t *testing.T) {
	k := Kind{}
	assert.NotEmpty(t, k.Example())
	assert.NotEmpty(t, k.RecipeContract())
	assert.NotEmpty(t, k.EvidenceContract())
}

// 形状护栏：既没有 recipe.request 也没有顶层 request、请求四字段不齐、断言不是对象，都在
// 写入侧被拒并给出怎么改。
func TestNormalize_GuardsForRequestShape(t *testing.T) {
	_, _, err := Kind{}.Normalize(map[string]json.RawMessage{"assert": json.RawMessage(`{"status_code":200}`)})
	require.ErrorContains(t, err, "缺少 recipe.request", "既没有 recipe.request 也没有顶层 request 时给正确写法")

	_, _, err = Kind{}.Normalize(map[string]json.RawMessage{
		"recipe": json.RawMessage(`{"request":{"url":"http://t/","headers":{},"body":""}}`),
		"assert": json.RawMessage(`{"status_code":200}`)})
	require.ErrorContains(t, err, "缺少必需字段")
	require.ErrorContains(t, err, "method")

	_, _, err = Kind{}.Normalize(map[string]json.RawMessage{
		"recipe": json.RawMessage(`{"request":{"method":"GET","url":"http://t/","headers":{},"body":""}}`),
		"assert": json.RawMessage(`[1,2]`)})
	require.ErrorContains(t, err, "assert", "不是对象的断言原样透传给解析报错")
}

// 写得出的断言笔误在写入侧补全：单个子串包成数组；响应头谓词认对象、字符串与空数组，
// 认不出的原样透传。
func TestNormalize_CoercesAssertShapes(t *testing.T) {
	_, assertOut, err := Kind{}.Normalize(map[string]json.RawMessage{
		"recipe": json.RawMessage(`{"request":{"method":"GET","url":"http://t/","headers":{},"body":""}}`),
		"assert": json.RawMessage(`{"body_contains":"abcd","header_contains":["X-Frame-Options: DENY",{"X-A":"b"}],"header_not_contains":"Set-Cookie"}`)})
	require.NoError(t, err)
	var coerced struct {
		BodyContains   []string          `json:"body_contains"`
		HeaderContains map[string]string `json:"header_contains"`
		HeaderNotConts map[string]string `json:"header_not_contains"`
	}
	require.NoError(t, json.Unmarshal(assertOut, &coerced))
	assert.Equal(t, []string{"abcd"}, coerced.BodyContains, "单个子串包成单元素数组")
	assert.Equal(t, map[string]string{"x-frame-options": "DENY", "x-a": "b"}, coerced.HeaderContains)
	assert.Equal(t, map[string]string{"set-cookie": ""}, coerced.HeaderNotConts, "裸字符串认成只要求该头不存在")

	_, _, err = Kind{}.Normalize(map[string]json.RawMessage{
		"recipe": json.RawMessage(`{"request":{"method":"GET","url":"http://t/","headers":{},"body":""}}`),
		"assert": json.RawMessage(`{"header_contains":[42]}`)})
	require.Error(t, err, "认不出的头条件原样透传，由解析报错")
}

// 头名与整数的辨认：空串不是头名，空串不是整数。
func TestTokenAndIntGuards(t *testing.T) {
	assert.False(t, isHeaderName(""))
	assert.False(t, isJSONInt(""))
	assert.True(t, isJSONInt("200"))
}

// 请求投影的写法约定：方法缺省按 GET，URL 必须带协议头，解析不开的 URL 拒绝。
func TestSelfContainedRequest_ToSource(t *testing.T) {
	src, err := SelfContainedRequest{URL: "http://t/x"}.toSource()
	require.NoError(t, err)
	assert.Equal(t, "GET", src.Method, "方法缺省按 GET")

	_, err = SelfContainedRequest{Method: "get", URL: "t/x"}.toSource()
	require.ErrorContains(t, err, "http://", "不带协议头的 URL 拒绝")

	_, err = SelfContainedRequest{URL: "http://[::1"}.toSource()
	require.Error(t, err, "解析不开的 URL 拒绝")

	src, err = SelfContainedRequest{Method: "POST", URL: "http://T/x", Headers: map[string]string{"X-A": "1"}, Body: "hi"}.toSource()
	require.NoError(t, err)
	assert.Equal(t, "POST", src.Method)
	var headers map[string]string
	require.NoError(t, json.Unmarshal(src.Headers, &headers))
	assert.Equal(t, map[string]string{"x-a": "1"}, headers, "头名统一小写")
}

// 带对照请求的配方先放基线再发验证请求：证据带双对照的响应（差分复现的材料齐全）。
func TestReplay_BaselineRunsFirstAndLandsInEvidence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(strings.Repeat("<tr>row</tr>", 200))) // 超过证据截断阈值的大响应
	}))
	defer srv.Close()

	recipe := json.RawMessage(`{"kind":"http","recipe":{"request":{"method":"GET","url":"` + srv.URL + `/admin","headers":{},"body":""},` +
		`"baseline":{"method":"GET","url":"` + srv.URL + `/","headers":{},"body":""}},` +
		`"assert":{"body_not_contains":["no-such-marker"],"min_duration_ms":0}}`)
	res, err := NewReplayer(srv.Client()).Replay(t.Context(), recipe)
	require.NoError(t, err)
	var ev struct {
		HasBaseline     bool     `json:"has_baseline"`
		BaselineStatus  int      `json:"baseline_status_code"`
		BaselineBodyLen int      `json:"baseline_body_len"`
		AssertPassed    bool     `json:"assert_passed"`
		AssertHit       int      `json:"assert_hit"`
		AssertTotal     int      `json:"assert_total"`
		Reasons         []string `json:"assert_reasons"`
		RespBodySnip    string   `json:"response_body_snippet"`
	}
	require.NoError(t, json.Unmarshal(res.Evidence, &ev))
	assert.True(t, ev.HasBaseline)
	assert.Equal(t, http.StatusOK, ev.BaselineStatus)
	assert.Positive(t, ev.BaselineBodyLen)
	assert.True(t, ev.AssertPassed, "不在与耗时谓词全部命中: %s", res.Evidence)
	assert.Equal(t, 2, ev.AssertHit)
	assert.Len(t, ev.Reasons, 2)
	assert.LessOrEqual(t, len(ev.RespBodySnip), evidenceBodySnip, "证据里的响应体截到窗口内")
}

// 断言不成立时逐条给出理由：「不应含却含」与「耗时没到」都如实写进判定。
func TestReplay_AssertMissReasonsNameThePredicate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Trace", "abc")
		_, _ = w.Write([]byte("contains marker"))
	}))
	defer srv.Close()

	recipe := json.RawMessage(`{"kind":"http","recipe":{"request":{"method":"GET","url":"` + srv.URL + `/","headers":{},"body":""}},` +
		`"assert":{"body_not_contains":["marker"],"header_not_contains":{"X-Trace":"abc"},"min_duration_ms":100000}}`)
	res, err := NewReplayer(srv.Client()).Replay(t.Context(), recipe)
	require.NoError(t, err)
	var ev struct {
		AssertPassed bool     `json:"assert_passed"`
		AssertHit    int      `json:"assert_hit"`
		AssertTotal  int      `json:"assert_total"`
		Reasons      []string `json:"assert_reasons"`
	}
	require.NoError(t, json.Unmarshal(res.Evidence, &ev))
	assert.False(t, ev.AssertPassed)
	assert.Equal(t, 0, ev.AssertHit)
	assert.Equal(t, 3, ev.AssertTotal)
	joined := strings.Join(ev.Reasons, "\n")
	assert.Contains(t, joined, "marker", "不应含却含的子串写进理由")
	assert.Contains(t, joined, "X-Trace", "不应存在却存在的响应头写进理由")
	assert.Contains(t, joined, "未触发延迟", "耗时谓词不成立写进理由")
}

// 会话刷新的那一轮重放失败时，失败记进证据链，交出的仍是首轮证据（不能没有交代）。
func TestReplay_SessionRefreshFailureIsRecordedAndFirstRoundWins(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") == "PHPSESSID=fresh" {
			panic("复放通道把连接掐断：模拟刷新轮的网络失败")
		}
		w.Header().Set("X-Login-Form", "1")
		_, _ = w.Write([]byte(`<form><input type="password" name="pass"></form>`))
	}))
	defer srv.Close()

	r := NewReplayer(srv.Client()).WithCredentials(&stubCredProvider{identities: []credential.Identity{{
		Username:    "admin",
		Credentials: []credential.Credential{{Type: credential.TypeHeaders, Key: "Cookie", Value: "PHPSESSID=fresh"}},
	}}}, strings.TrimPrefix(srv.URL, "http://"))
	recipe := json.RawMessage(`{"kind":"http","recipe":{"request":{"method":"GET","url":"` + srv.URL + `/x","headers":{"Cookie":"PHPSESSID=stale"},"body":""}},` +
		`"assert":{"body_contains":["uid=33"]}}`)
	res, err := r.Replay(t.Context(), recipe)
	require.NoError(t, err)
	var ev struct {
		AssertPassed   bool `json:"assert_passed"`
		SessionRefresh []struct {
			Source string `json:"source"`
			Note   string `json:"note"`
		} `json:"session_refresh"`
	}
	require.NoError(t, json.Unmarshal(res.Evidence, &ev))
	assert.False(t, ev.AssertPassed)
	require.Len(t, ev.SessionRefresh, 1)
	assert.Equal(t, "admin", ev.SessionRefresh[0].Source)
	assert.NotEmpty(t, ev.SessionRefresh[0].Note, "刷新轮的失败原因记进证据链")
}
