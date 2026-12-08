package search

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 以下结果页片段按各引擎实测的结果页结构裁剪（2026-12 取回），只留读结果要用到的部分。

// sogouPage：第一条标题直接是真实地址；第二条标题是搜狗的跳转地址，真实地址在其后 r-sech 的
// data-url 上；第三条的 r-sech 在块里面（另一种版式）；第四块没有标题（相关推荐一类），不成条目。
const sogouPage = `<html><body><div class="results">
<div id="html_1"><div class="vrwrap" data-reactroot=""><h3 class="vr-title"><a href="https://blog.csdn.net/a/1"><div><em>Spring4Shell</em>漏洞实战</div></a></h3>
<div class="base-ellipsis clamp2">Docker 环境快速搭建 <em>POC</em> 分析</div></div></div>
<script>var x = "<h3>不是结果</h3>";</script>
<div class="r-sech ext_query" style="display:none" data-url="https://blog.csdn.net/a/1"></div>
<div class="vrwrap"><div class="struct201102"><h3 class="vr-title ellipsis"><a href="/link?url=hedJjaC291Ob">Spring4Shell-POC — 重现</a></h3>
<p class="star-wiki">通过 Python 利用脚本部署测试</p></div></div>
<div class="r-sech result_list" data-url="https://kitploit.com/zh/tools/spring4shell-poc"></div>
<div class="vrwrap"><h3 class="vr-title"><a href="/link?url=inner">块里写着地址</a></h3><p>正文</p>
<div class="r-sech result_list" data-url="https://juejin.cn/post/1"></div></div>
<div class="vrwrap"><div class="related">相关搜索</div></div>
</div></body></html>`

func TestSogou(t *testing.T) {
	srv, got, _ := serve(t, 200, sogouPage, map[string]string{"Content-Type": "text/html; charset=utf-8"})
	b, err := Service{Protocol: ProtocolSogou, Endpoint: srv.URL + "/web"}.Search(context.Background(), "spring4shell poc")
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/web" || got.URL.Query().Get("query") != "spring4shell poc" || !strings.Contains(got.Header.Get("User-Agent"), "Mozilla") {
		t.Fatalf("请求 = %s %v", got.URL, got.Header)
	}
	if len(b.Results) != 3 {
		t.Fatalf("应读出三条：%+v", b.Results)
	}
	if r := b.Results[2]; r.URL != "https://juejin.cn/post/1" || r.Title != "块里写着地址" {
		t.Fatalf("块里面的 r-sech 也认：%+v", r)
	}
	if r := b.Results[0]; r.Title != "Spring4Shell漏洞实战" || r.URL != "https://blog.csdn.net/a/1" || !strings.Contains(r.Snippet, "POC 分析") {
		t.Fatalf("第一条 = %+v", r)
	}
	if r := b.Results[1]; r.URL != "https://kitploit.com/zh/tools/spring4shell-poc" || !strings.Contains(r.Snippet, "Python 利用脚本") {
		t.Fatalf("跳转地址应换成 data-url 上的真实地址：%+v", r)
	}
}

// 被识别为自动请求：搜狗把请求转到 /antispider/ 的验证页——暂时不可用，不是没有结果。
func TestSogou_Antispider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/web" {
			http.Redirect(w, r, "/antispider/?from=%2Fweb", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`<html><body>请输入验证码</body></html>`))
	}))
	defer srv.Close()
	_, err := Service{Protocol: ProtocolSogou, Endpoint: srv.URL + "/web"}.Search(context.Background(), "q")
	if f := failureOf(t, err); f.Kind != Unavailable || !strings.Contains(f.Reason, "自动请求") {
		t.Fatalf("得 %+v", f)
	}
}

// 360：真实地址在标题链接的 data-mdurl 上；没有它时标题链接若不是 360 的跳转地址就用它。
const page360 = `<html><body><div id="main"><ul class="result">
<li class="res-list" data-result-type="normal"><h3 class="res-title"><a href="https://www.so.com/link?m=u72U" data-mdurl="https://blog.csdn.net/q/123"><em>Spring4Shell POC</em>-CSDN博客</a></h3>
<p class="res-desc"><span class="gray">2024年8月23日 - </span><span data-result-summary>https://github.com/ckkok/<em>spring4</em>shell-poc 文章</span></p>
<p class="g-linkinfo"><cite><a href="https://www.so.com/link?m=zeg">blog.csdn.net</a></cite></p></li>
<li class="res-list" data-result-type="richsum"><h3 class="res-title"><a href="https://www.bilibili.com/read/cv1/">哔哩哔哩专栏</a></h3><div class="res-rich">怎样测试</div></li>
<li class="res-list"><h3 class="res-title"><a href="https://www.so.com/link?m=only">只有跳转地址</a></h3></li>
</ul></div></body></html>`

func Test360(t *testing.T) {
	srv, got, _ := serve(t, 200, page360, nil)
	b, err := Service{Protocol: Protocol360, Endpoint: srv.URL + "/s"}.Search(context.Background(), "spring4shell poc")
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Query().Get("q") != "spring4shell poc" {
		t.Fatalf("请求 = %s", got.URL)
	}
	if len(b.Results) != 2 {
		t.Fatalf("没有真实地址的条目不成条目：%+v", b.Results)
	}
	if r := b.Results[0]; r.Title != "Spring4Shell POC-CSDN博客" || r.URL != "https://blog.csdn.net/q/123" ||
		!strings.Contains(r.Snippet, "2024年8月23日") || strings.Contains(r.Snippet, "blog.csdn.net 反馈") {
		t.Fatalf("第一条 = %+v", r)
	}
	if r := b.Results[1]; r.URL != "https://www.bilibili.com/read/cv1/" || r.Snippet != "怎样测试" {
		t.Fatalf("第二条 = %+v", r)
	}
}

// 360 没有结果的页面带着 no-result：是没有结果，不是故障；什么结构都读不出（验证页）是暂时不可用。
func Test360_NoResultVersusUnreadable(t *testing.T) {
	srv, _, _ := serve(t, 200, `<html><body><div id="no-result">没有找到</div></body></html>`, nil)
	b, err := Service{Protocol: Protocol360, Endpoint: srv.URL}.Search(context.Background(), "q")
	if err != nil || len(b.Results) != 0 {
		t.Fatalf("没有结果：%+v %v", b, err)
	}
	srv, _, _ = serve(t, 200, `<html><body><form action="/qcaptcha">验证</form></body></html>`, nil)
	_, err = Service{Protocol: Protocol360, Endpoint: srv.URL}.Search(context.Background(), "q")
	if f := failureOf(t, err); f.Kind != Unavailable {
		t.Fatalf("读不出结果应是暂时不可用：%+v", f)
	}
}

// DuckDuckGo：链接可能是它的跳转地址（uddg 参数里是真实地址）；广告块跳过。
const ddgPage = `<html><body><div class="serp__results">
<div class="result results_links results_links_deep result--ad"><h2 class="result__title"><a class="result__a" href="https://ad.example/">广告</a></h2></div>
<div class="result results_links results_links_deep web-result "><div class="links_main result__body">
<h2 class="result__title"><a rel="nofollow" class="result__a" href="https://github.com/o/Spring4Shell-POC">GitHub - o/Spring4Shell-POC</a></h2>
<a class="result__snippet" href="https://github.com/o/Spring4Shell-POC">Spring4Shell <b>Proof</b> Of Concept</a></div></div>
<div class="result results_links web-result"><h2 class="result__title"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fine.com%2Fblog%2Fspring4shell&amp;rut=abc">INE Lab</a></h2></div>
</div></body></html>`

func TestDuckDuckGo(t *testing.T) {
	srv, got, body := serve(t, 200, ddgPage, nil)
	b, err := Service{Protocol: ProtocolDuckDuckGo, Endpoint: srv.URL + "/html/"}.Search(context.Background(), "spring4shell poc")
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPost || got.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
		!strings.Contains(string(*body), "q=spring4shell+poc") {
		t.Fatalf("请求 = %s %v %s", got.Method, got.Header, *body)
	}
	if len(b.Results) != 2 {
		t.Fatalf("广告跳过，应读出两条：%+v", b.Results)
	}
	if r := b.Results[0]; r.URL != "https://github.com/o/Spring4Shell-POC" || r.Snippet != "Spring4Shell Proof Of Concept" {
		t.Fatalf("第一条 = %+v", r)
	}
	if r := b.Results[1]; r.URL != "https://ine.com/blog/spring4shell" {
		t.Fatalf("跳转地址应解出真实地址：%+v", r)
	}
}

// DuckDuckGo 识别为自动请求时回 202 与验证页：暂时不可用。没有结果的页面带着 no-results。
func TestDuckDuckGo_BlockedVersusNoResults(t *testing.T) {
	srv, _, _ := serve(t, http.StatusAccepted, `<html><body><form id="challenge-form">anomaly</form></body></html>`, nil)
	_, err := Service{Protocol: ProtocolDuckDuckGo, Endpoint: srv.URL}.Search(context.Background(), "q")
	if f := failureOf(t, err); f.Kind != Unavailable || !strings.Contains(f.Reason, "202") {
		t.Fatalf("得 %+v", f)
	}
	srv, _, _ = serve(t, 200, `<html><body><div class="no-results">No results.</div></body></html>`, nil)
	b, err := Service{Protocol: ProtocolDuckDuckGo, Endpoint: srv.URL}.Search(context.Background(), "q")
	if err != nil || len(b.Results) != 0 {
		t.Fatalf("没有结果：%+v %v", b, err)
	}
}
