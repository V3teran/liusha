package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeKey 生成测试用的假密钥（不是任何服务的真实凭据）。
func fakeKey(tag string) string { return "fake-" + tag }

// serve 起一个假的搜索服务：记下收到的请求，回 status 与 body。
func serve(t *testing.T, status int, body string, headers map[string]string) (*httptest.Server, *http.Request, *[]byte) {
	t.Helper()
	got := &http.Request{}
	var reqBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = *r.Clone(context.Background())
		reqBody, _ = io.ReadAll(r.Body)
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, got, &reqBody
}

func failureOf(t *testing.T, err error) *Failure {
	t.Helper()
	var f *Failure
	if !errors.As(err, &f) {
		t.Fatalf("应是 *Failure，得 %T %v", err, err)
	}
	return f
}

func TestTavily(t *testing.T) {
	key := fakeKey("tavily")
	t.Run("POST JSON、Bearer 密钥、显式 basic 深度、要一批；读 results", func(t *testing.T) {
		srv, got, body := serve(t, 200, `{"query":"q","results":[
			{"title":"标题","url":"https://a.test/1","content":"摘要\n一","score":0.9,"published_date":"2026-01-02"},
			{"title":"二","url":"https://a.test/2","content":"摘要二","published_date":null}
		],"answer":null,"images":[],"response_time":0.5}`, nil)
		s := Service{Protocol: ProtocolTavily, Endpoint: srv.URL + "/search", APIKey: key}
		b, err := s.Search(context.Background(), " log4j 影响版本 ")
		if err != nil {
			t.Fatal(err)
		}
		if got.Method != http.MethodPost || got.Header.Get("Authorization") != "Bearer "+key || got.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("请求 = %s %v", got.Method, got.Header)
		}
		var sent map[string]any
		_ = json.Unmarshal(*body, &sent)
		// 发布时间要显式要（include_published_date），不要就不给
		if sent["query"] != "log4j 影响版本" || sent["max_results"] != float64(BatchSize) || sent["search_depth"] != "basic" ||
			sent["include_published_date"] != true {
			t.Fatalf("请求体 = %v", sent)
		}
		want := []Result{
			{Title: "标题", URL: "https://a.test/1", Snippet: "摘要 一", Published: "2026-01-02"},
			{Title: "二", URL: "https://a.test/2", Snippet: "摘要二"},
		}
		if fmt.Sprint(b.Results) != fmt.Sprint(want) {
			t.Fatalf("结果 = %+v", b.Results)
		}
	})
	for code, want := range map[int]FailureKind{
		401: Misconfigured, 403: Misconfigured, 404: Misconfigured, 432: Misconfigured, 433: Misconfigured,
		434: Unavailable, 429: Unavailable, 500: Unavailable, 400: QueryRefused, 422: QueryRefused,
	} {
		t.Run(fmt.Sprintf("HTTP %d", code), func(t *testing.T) {
			// 401 的响应体是实测的原文
			srv, _, _ := serve(t, code, `{"detail":{"error":"Unauthorized: missing or invalid API key."}}`, map[string]string{"Retry-After": "7"})
			_, err := Service{Protocol: ProtocolTavily, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "q")
			f := failureOf(t, err)
			if f.Kind != want {
				t.Fatalf("类别 = %v，期望 %v（%s）", f.Kind, want, f.Reason)
			}
			if code == 429 && f.RetryAfter.Seconds() != 7 {
				t.Fatalf("限流应带上服务告知的恢复时长，得 %v", f.RetryAfter)
			}
		})
	}
	t.Run("查询没被接受：原因带上服务给的说明（两种写法）", func(t *testing.T) {
		for body, want := range map[string]string{
			`{"detail":{"error":"Invalid topic. Must be 'general' or 'news'."}}`:                                "Invalid topic",
			`{"detail":[{"type":"string_type","loc":["body","query"],"msg":"Input should be a valid string"}]}`: "Input should be a valid string",
		} {
			srv, _, _ := serve(t, 422, body, nil)
			_, err := Service{Protocol: ProtocolTavily, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "q")
			if f := failureOf(t, err); f.Kind != QueryRefused || !strings.Contains(f.Reason, want) {
				t.Errorf("得 %+v，期望原因含 %q", f, want)
			}
		}
	})
	t.Run("响应不是约定格式：接入有误", func(t *testing.T) {
		srv, _, _ := serve(t, 200, `<html>login</html>`, nil)
		_, err := Service{Protocol: ProtocolTavily, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "q")
		if f := failureOf(t, err); f.Kind != Misconfigured {
			t.Fatalf("得 %+v", f)
		}
	})
}

func TestBocha(t *testing.T) {
	key := fakeKey("bocha")
	const page = `{"_type":"SearchResponse","webPages":{"totalEstimatedMatches":120,"value":[
		{"name":"标题","url":"https://b.test/1","snippet":"片段","summary":"长摘要","datePublished":"2025-03-01T08:00:00+08:00"},
		{"name":"只有长摘要","url":"https://b.test/2","snippet":"","summary":"长摘要二"}
	]}}`
	want := []Result{
		{Title: "标题", URL: "https://b.test/1", Snippet: "片段", Published: "2025-03-01T08:00:00+08:00"},
		{Title: "只有长摘要", URL: "https://b.test/2", Snippet: "长摘要二"},
	}
	for name, body := range map[string]string{
		"直接返回":                     page,
		"包在 code/data 里（数字 code）":  `{"code":200,"log_id":"x","msg":null,"data":` + page + `}`,
		"包在 code/data 里（字符串 code）": `{"code":"200","log_id":"x","msg":null,"data":` + page + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv, got, sent := serve(t, 200, body, nil)
			b, err := Service{Protocol: ProtocolBocha, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "q")
			if err != nil {
				t.Fatal(err)
			}
			if got.Method != http.MethodPost || got.Header.Get("Authorization") != "Bearer "+key {
				t.Fatalf("请求 = %s %v", got.Method, got.Header)
			}
			var m map[string]any
			_ = json.Unmarshal(*sent, &m)
			if m["query"] != "q" || m["count"] != float64(BatchSize) {
				t.Fatalf("请求体 = %v", m)
			}
			if fmt.Sprint(b.Results) != fmt.Sprint(want) || b.Total != 120 {
				t.Fatalf("结果 = %+v", b)
			}
		})
	}
	t.Run("HTTP 200 但外层 code 报错：按 code 归类", func(t *testing.T) {
		srv, _, _ := serve(t, 200, `{"code":403,"msg":"余额不足","data":null}`, nil)
		_, err := Service{Protocol: ProtocolBocha, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "q")
		if f := failureOf(t, err); f.Kind != Misconfigured {
			t.Fatalf("得 %+v", f)
		}
	})
	t.Run("错误响应（实测原文：code 是字符串）", func(t *testing.T) {
		for code, want := range map[int]FailureKind{401: Misconfigured, 403: Misconfigured, 429: Unavailable, 400: QueryRefused} {
			srv, _, _ := serve(t, code, `{"message":"Invalid API KEY","log_id":"40e2c2e2891cfcef","code":"`+fmt.Sprint(code)+`"}`, nil)
			_, err := Service{Protocol: ProtocolBocha, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "q")
			if f := failureOf(t, err); f.Kind != want {
				t.Errorf("HTTP %d：得 %+v，期望 %v", code, f, want)
			}
		}
	})
	t.Run("没有网页结果是空列表，不是故障", func(t *testing.T) {
		srv, _, _ := serve(t, 200, `{"code":200,"data":{"_type":"SearchResponse"}}`, nil)
		b, err := Service{Protocol: ProtocolBocha, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "q")
		if err != nil || len(b.Results) != 0 {
			t.Fatalf("b=%v err=%v", b, err)
		}
	})
}

func TestSearXNG(t *testing.T) {
	t.Run("GET 带 q 与 format=json，地址里的固定参数保留；没配密钥不带鉴权头", func(t *testing.T) {
		srv, got, _ := serve(t, 200, `{"results":[{"title":"t","url":"https://c.test/1","content":"c","publishedDate":"2024-05-06T00:00:00"}],"unresponsive_engines":[]}`, nil)
		b, err := Service{Protocol: ProtocolSearXNG, Endpoint: srv.URL + "/search?language=zh-CN&format=html"}.Search(context.Background(), "apache 2.4.49")
		if err != nil {
			t.Fatal(err)
		}
		q := got.URL.Query()
		if got.Method != http.MethodGet || got.URL.Path != "/search" || q.Get("q") != "apache 2.4.49" || q.Get("format") != "json" || q.Get("language") != "zh-CN" {
			t.Fatalf("请求 = %s %s", got.Method, got.URL)
		}
		if got.Header.Get("Authorization") != "" {
			t.Fatalf("没配密钥不该带鉴权头")
		}
		if len(b.Results) != 1 || b.Results[0].Published != "2024-05-06T00:00:00" {
			t.Fatalf("结果 = %+v", b.Results)
		}
	})
	t.Run("没有结果而上游引擎都报了故障：暂时不可用，不是没有内容", func(t *testing.T) {
		srv, _, _ := serve(t, 200, `{"results":[],"unresponsive_engines":[["duckduckgo","CAPTCHA"],["google","timeout"]]}`, nil)
		_, err := Service{Protocol: ProtocolSearXNG, Endpoint: srv.URL}.Search(context.Background(), "q")
		f := failureOf(t, err)
		if f.Kind != Unavailable || !strings.Contains(f.Reason, "duckduckgo：CAPTCHA") {
			t.Fatalf("得 %+v", f)
		}
	})
	t.Run("有结果时部分引擎故障不影响", func(t *testing.T) {
		srv, _, _ := serve(t, 200, `{"results":[{"url":"https://c.test/1"}],"unresponsive_engines":[["google","timeout"]]}`, nil)
		b, err := Service{Protocol: ProtocolSearXNG, Endpoint: srv.URL}.Search(context.Background(), "q")
		if err != nil || len(b.Results) != 1 {
			t.Fatalf("b=%v err=%v", b, err)
		}
	})
	t.Run("403：实例没开 JSON 输出，说明怎么改", func(t *testing.T) {
		srv, _, _ := serve(t, 403, `Forbidden`, nil)
		_, err := Service{Protocol: ProtocolSearXNG, Endpoint: srv.URL}.Search(context.Background(), "q")
		if f := failureOf(t, err); f.Kind != Misconfigured || !strings.Contains(f.Reason, "search.formats") {
			t.Fatalf("得 %+v", f)
		}
	})
	t.Run("配了密钥就带上（实例前面加了鉴权）", func(t *testing.T) {
		key := fakeKey("proxy")
		srv, got, _ := serve(t, 200, `{"results":[]}`, nil)
		_, _ = Service{Protocol: ProtocolSearXNG, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "q")
		if got.Header.Get("Authorization") != "Bearer "+key {
			t.Fatalf("Authorization = %q", got.Header.Get("Authorization"))
		}
	})
}

func TestGitHubCode(t *testing.T) {
	key := fakeKey("github")
	const found = `{"total_count":1234,"incomplete_results":false,"items":[
		{"name":"Exploit.java","path":"src/main/java/Exploit.java","sha":"x",
		 "html_url":"https://github.com/owner/repo/blob/0a1b2c/src/main/java/Exploit.java",
		 "repository":{"full_name":"owner/repo"},
		 "text_matches":[{"fragment":"Runtime.getRuntime()\n  .exec(cmd);"},{"fragment":"second"},{"fragment":"third"}]},
		{"name":"a.go","path":"a.go","html_url":"https://github.com/o2/r2/blob/main/a.go","repository":{"full_name":"o2/r2"},"text_matches":[]}
	]}`
	t.Run("GET 带查询与一批的条数、要命中片段、Bearer 令牌；片段保留换行、至多两段，带原文地址", func(t *testing.T) {
		srv, got, _ := serve(t, 200, found, nil)
		b, err := Service{Protocol: ProtocolGitHubCode, Endpoint: srv.URL + "/search/code", APIKey: key}.
			Search(context.Background(), `getRuntime().exec language:java`)
		if err != nil {
			t.Fatal(err)
		}
		q := got.URL.Query()
		if got.Method != http.MethodGet || q.Get("q") != `getRuntime().exec language:java` || q.Get("per_page") != strconv.Itoa(BatchSize) {
			t.Fatalf("请求 = %s %s", got.Method, got.URL)
		}
		if got.Header.Get("Accept") != "application/vnd.github.text-match+json" || got.Header.Get("Authorization") != "Bearer "+key ||
			got.Header.Get("X-GitHub-Api-Version") == "" {
			t.Fatalf("请求头 = %v", got.Header)
		}
		if b.Total != 1234 || len(b.Results) != 2 {
			t.Fatalf("结果 = %+v", b)
		}
		r := b.Results[0]
		if r.Title != "owner/repo · src/main/java/Exploit.java" || r.Snippet != "Runtime.getRuntime()\n  .exec(cmd);\n…\nsecond" ||
			r.Raw != "https://raw.githubusercontent.com/owner/repo/0a1b2c/src/main/java/Exploit.java" {
			t.Fatalf("第一条 = %+v", r)
		}
	})
	t.Run("401 接入有误；422 查询没被接受（带平台给的说明）；限流按重置时刻冷却", func(t *testing.T) {
		srv, _, _ := serve(t, 401, `{"message":"Bad credentials","status":"401"}`, nil)
		_, err := Service{Protocol: ProtocolGitHubCode, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "x")
		if f := failureOf(t, err); f.Kind != Misconfigured {
			t.Fatalf("401 得 %+v", f)
		}
		srv, _, _ = serve(t, 422, `{"message":"Validation Failed","errors":[{"message":"..."}]}`, nil)
		_, err = Service{Protocol: ProtocolGitHubCode, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "language:go")
		if f := failureOf(t, err); f.Kind != QueryRefused || !strings.Contains(f.Reason, "Validation Failed") {
			t.Fatalf("422 得 %+v", f)
		}
		reset := strconv.FormatInt(time.Now().Add(40*time.Second).Unix(), 10)
		srv, _, _ = serve(t, 403, `{"message":"API rate limit exceeded"}`, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset})
		_, err = Service{Protocol: ProtocolGitHubCode, Endpoint: srv.URL, APIKey: key}.Search(context.Background(), "x")
		if f := failureOf(t, err); f.Kind != Unavailable || f.RetryAfter < 30*time.Second {
			t.Fatalf("限流得 %+v", f)
		}
	})
}

func TestGitHubRawURL(t *testing.T) {
	for page, want := range map[string]string{
		"https://github.com/o/r/blob/main/dir/a%20b.py":   "https://raw.githubusercontent.com/o/r/main/dir/a%20b.py",
		"https://github.com/o/r/blob/abc123/a.go#L10-L20": "https://raw.githubusercontent.com/o/r/abc123/a.go",
		"https://github.com/o/r/tree/main/dir":            "",
		"https://github.com/o/r":                          "",
		"https://gitlab.com/o/r/blob/main/a.go":           "",
	} {
		if got := GitHubRawURL(page); got != want {
			t.Errorf("GitHubRawURL(%q) = %q，期望 %q", page, got, want)
		}
	}
}

// 配了代理的服务经代理发请求（代理收到的是完整地址的请求）；没配的直连。
func TestServiceProxy(t *testing.T) {
	var proxied string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = r.URL.String()
		_, _ = w.Write([]byte(`{"results":[{"url":"https://via.proxy/1"}]}`))
	}))
	defer proxy.Close()
	b, err := Service{Protocol: ProtocolSearXNG, Endpoint: "http://search.invalid/search", Proxy: proxy.URL}.Search(context.Background(), "q")
	if err != nil || len(b.Results) != 1 || !strings.HasPrefix(proxied, "http://search.invalid/search?") {
		t.Fatalf("应经代理发出：b=%+v err=%v 代理收到 %q", b, err, proxied)
	}
}

// 整理：去掉不成条目的结果、按一批的条数截取、摘要截断；网页摘要折成一行，代码片段保留换行。
func TestCollect(t *testing.T) {
	raw := []rawResult{
		{url: "https://c.test/没有标题", snippet: "没有标题也保留"},
		{title: "没有地址"},
		{title: "相对地址", url: "/relative"},
		{title: "重复", url: "https://c.test/没有标题"},
		{title: "长", url: "https://c.test/2", snippet: strings.Repeat("长", MaxSnippetRunes*2)},
		{title: "多行", url: "https://c.test/3", snippet: "a\n  b", raw: "not-a-url"},
	}
	res := collect(raw, false)
	if len(res) != 3 || res[0].URL != "https://c.test/没有标题" || len([]rune(res[1].Snippet)) != MaxSnippetRunes+1 ||
		res[2].Snippet != "a b" || res[2].Raw != "" {
		t.Fatalf("结果 = %+v", res)
	}
	if code := collect(raw[5:], true); code[0].Snippet != "a\n  b" {
		t.Fatalf("代码片段应保留换行：%q", code[0].Snippet)
	}
	var lots []rawResult
	for i := range BatchSize + 5 {
		lots = append(lots, rawResult{url: fmt.Sprintf("https://c.test/%d", i)})
	}
	if got := collect(lots, false); len(got) != BatchSize {
		t.Fatalf("至多一批：%d", len(got))
	}
}

// 故障原因里不带服务地址：地址里可能写着密钥，而原因会进模型调用与日志。
func TestFailureReasonHasNoEndpoint(t *testing.T) {
	marker := fakeKey("in-endpoint")
	_, err := Service{Protocol: ProtocolSearXNG, Endpoint: "http://127.0.0.1:1/search?token=" + marker}.Search(context.Background(), "q")
	f := failureOf(t, err)
	if f.Kind != Unavailable || strings.Contains(f.Reason, marker) || strings.Contains(f.Reason, "127.0.0.1:1/search") {
		t.Fatalf("得 %+v", f)
	}
}

// 密钥不随跨源重定向带出：落点拿不到请求头里的密钥，也拿不到地址参数里的密钥（Referer）。
// 同一处的重定向照常跟随。标准库按主机名判定是否同一处、不看端口，所以落点用另一个主机名。
func TestRedirectKeepsSecretsHome(t *testing.T) {
	key := fakeKey("redirect")
	reached := false
	var landing http.Header
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached, landing = true, r.Header.Clone()
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer target.Close()
	foreign := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)
	var sameHost bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			http.Redirect(w, r, "/moved?"+r.URL.RawQuery, http.StatusFound)
		case "/moved":
			sameHost = r.Header.Get("Authorization") == "Bearer "+key
			http.Redirect(w, r, foreign+"/landing", http.StatusFound)
		}
	}))
	defer srv.Close()

	_, err := Service{Protocol: ProtocolSearXNG, Endpoint: srv.URL + "/search?token=" + key, APIKey: key}.Search(context.Background(), "q")
	if !sameHost {
		t.Fatal("同一处的重定向应照常跟随并带着密钥")
	}
	if reached && (strings.Contains(landing.Get("Authorization"), key) || strings.Contains(landing.Get("Referer"), key)) {
		t.Fatalf("跨源重定向带出了密钥：%v", landing)
	}
	if reached {
		t.Fatal("跨源重定向应中止")
	}
	if f := failureOf(t, err); strings.Contains(f.Reason, key) {
		t.Fatalf("原因里不该有密钥：%s", f.Reason)
	}
}

func TestValidate(t *testing.T) {
	if c, err := Validate(Config{Protocol: ProtocolTavily, HasKey: true}); err != nil || c.Endpoint != "https://api.tavily.com/search" {
		t.Fatalf("空地址应落缺省地址：%+v %v", c, err)
	}
	if _, err := Validate(Config{Protocol: ProtocolTavily}); err == nil {
		t.Fatal("需要密钥的协议没有密钥应报错")
	}
	if _, err := Validate(Config{Protocol: ProtocolGitHubCode}); err == nil {
		t.Fatal("GitHub 代码搜索没有令牌应报错")
	}
	if _, err := Validate(Config{Protocol: ProtocolSearXNG}); err == nil {
		t.Fatal("自建实例没有缺省地址，必须填")
	}
	for _, p := range []Protocol{ProtocolSogou, Protocol360, ProtocolDuckDuckGo} {
		if c, err := Validate(Config{Protocol: p}); err != nil || c.Endpoint == "" {
			t.Errorf("%s 不要密钥、有缺省地址：%+v %v", p, c, err)
		}
	}
	for _, bad := range []string{"ftp://x/search", "127.0.0.1:8888", "http:///search", "https://user:pw@host/search"} {
		if _, err := Validate(Config{Protocol: ProtocolSearXNG, Endpoint: bad}); err == nil {
			t.Errorf("地址 %q 应被拒", bad)
		}
	}
	for _, good := range []string{"http://127.0.0.1:7890", "socks5://127.0.0.1:1080", " https://proxy.local:8443/ "} {
		if c, err := Validate(Config{Protocol: ProtocolDuckDuckGo, Proxy: good}); err != nil || c.Proxy != strings.TrimSpace(good) {
			t.Errorf("代理 %q 应可用：%+v %v", good, c, err)
		}
	}
	for _, bad := range []string{"127.0.0.1:7890", "ftp://127.0.0.1:21", "http://127.0.0.1", "http://u:p@127.0.0.1:7890", "http://127.0.0.1:7890/x"} {
		if _, err := Validate(Config{Protocol: ProtocolDuckDuckGo, Proxy: bad}); err == nil {
			t.Errorf("代理 %q 应被拒", bad)
		}
	}
	if _, err := Validate(Config{Protocol: "bing", HasKey: true}); !errors.Is(err, ErrUnknownProtocol) {
		t.Fatalf("未知协议应报 ErrUnknownProtocol，得 %v", err)
	}
	for _, spec := range Protocols() {
		if spec.Target != TargetWeb && spec.Target != TargetCode {
			t.Errorf("%s 没有检索对象", spec.Protocol)
		}
	}
}
