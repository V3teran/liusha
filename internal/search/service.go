package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 一次响应至多读取的字节数：读到上限即止，不把响应整个装进内存。接口的一页结果远小于前者；
// 给人看的结果页带着样式与脚本，一页几百 KB。
const (
	maxResponseBytes = 1 << 20
	maxPageBytes     = 4 << 20
)

// Service 是一个接入的搜索服务（密钥已解密）。
type Service struct {
	ID       string
	Protocol Protocol
	Endpoint string
	APIKey   string
	Proxy    string // 代理地址；空 = 直连（按进程的环境变量代理）
	// Revision 是这份接入配置的版本（保存时间）：冷却按「服务 + 版本」记，部署方改过配置
	// （换了密钥、改了地址）就不再沿用改之前的冷却。
	Revision time.Time
}

// Name 是服务在报错里的名称。
func (s Service) Name() string { return s.Protocol.Label() }

// healthKey 是冷却登记的键。
func (s Service) healthKey() string { return s.ID + "@" + strconv.FormatInt(s.Revision.UnixNano(), 10) }

// checkRedirect 只跟随同一处的重定向（含 http 到 https 的升级）。密钥在请求头里，有的服务还把它
// 写在地址参数里——标准库只会摘掉发往别处的 Authorization，跟随跨源跳转时还把上一跳的完整地址
// 写进 Referer，密钥与查询词会随之到了落点。所以跨源跳转一律中止。
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("重定向次数过多")
	}
	if !sameOrigin(via[0].URL, req.URL) && !isUpgrade(via[0].URL, req.URL) {
		return errors.New("服务把请求重定向到了别处，已中止：密钥与查询词不随重定向带出")
	}
	return nil
}

// directClient 是不经指定代理的客户端（按进程的环境变量代理）；clients 按代理地址缓存经代理的
// 客户端（连接得以复用）。
var (
	directClient = &http.Client{CheckRedirect: checkRedirect}
	clients      sync.Map // 代理地址 → *http.Client
)

// clientFor 取经 proxy 发请求的客户端；proxy 为空走 directClient。代理地址保存时已校验过。
func clientFor(proxy string) (*http.Client, error) {
	if proxy == "" {
		return directClient, nil
	}
	if c, ok := clients.Load(proxy); ok {
		return c.(*http.Client), nil
	}
	u, err := url.Parse(proxy)
	if err != nil {
		return nil, misconfigured("代理地址无效")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(u)
	c, _ := clients.LoadOrStore(proxy, &http.Client{Transport: tr, CheckRedirect: checkRedirect})
	return c.(*http.Client), nil
}

// Search 用这一个服务检索一次，按服务给出的顺序取回至多 BatchSize 条。服务没能完成时返回
// *Failure；ctx 被取消时原样交回它的错误。
func (s Service) Search(ctx context.Context, query string) (Batch, error) {
	query = normalizeQuery(query)
	var (
		raw   []rawResult
		total int
		err   error
	)
	switch s.Protocol {
	case ProtocolTavily:
		raw, err = s.searchTavily(ctx, query)
	case ProtocolBocha:
		raw, total, err = s.searchBocha(ctx, query)
	case ProtocolSearXNG:
		raw, err = s.searchSearXNG(ctx, query)
	case ProtocolSogou:
		raw, err = s.searchSogou(ctx, query)
	case Protocol360:
		raw, err = s.search360(ctx, query)
	case ProtocolDuckDuckGo:
		raw, err = s.searchDuckDuckGo(ctx, query)
	case ProtocolGitHubCode:
		raw, total, err = s.searchGitHubCode(ctx, query)
	default:
		return Batch{}, misconfigured("不支持的协议 " + string(s.Protocol))
	}
	if err != nil {
		return Batch{}, err
	}
	return Batch{Results: collect(raw, s.Protocol.Target() == TargetCode), Total: total}, nil
}

// ─── 接口类协议 ──────────────────────────────────────────────────────────

func (s Service) searchTavily(ctx context.Context, query string) ([]rawResult, error) {
	// 显式要 basic：不写时服务可能自动升到更贵的检索深度。发布时间要显式要，不要就不给。
	body, _ := json.Marshal(map[string]any{
		"query": query, "max_results": BatchSize, "search_depth": "basic", "include_published_date": true,
	})
	data, err := s.exchange(ctx, request{method: http.MethodPost, url: s.Endpoint, json: body, bearer: true})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Results *[]struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"published_date"`
		} `json:"results"`
	}
	if json.Unmarshal(data, &resp) != nil || resp.Results == nil {
		return nil, malformed(s)
	}
	out := make([]rawResult, 0, len(*resp.Results))
	for _, r := range *resp.Results {
		out = append(out, rawResult{title: r.Title, url: r.URL, snippet: r.Content, published: r.PublishedDate})
	}
	return out, nil
}

func (s Service) searchBocha(ctx context.Context, query string) ([]rawResult, int, error) {
	body, _ := json.Marshal(map[string]any{"query": query, "count": BatchSize, "summary": false})
	data, err := s.exchange(ctx, request{method: http.MethodPost, url: s.Endpoint, json: body, bearer: true})
	if err != nil {
		return nil, 0, err
	}
	type pages struct {
		WebPages *struct {
			TotalEstimatedMatches int `json:"totalEstimatedMatches"`
			Value                 []struct {
				Name          string `json:"name"`
				URL           string `json:"url"`
				Snippet       string `json:"snippet"`
				Summary       string `json:"summary"`
				DatePublished string `json:"datePublished"`
			} `json:"value"`
		} `json:"webPages"`
	}
	// 响应包一层 {code, log_id, msg, data}。code 有时是数字、有时是字符串（实测错误响应里是
	// "401"），两种都认；不是成功时 HTTP 状态虽是 200 也按它归类
	var resp struct {
		pages
		Code json.RawMessage `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(data, &resp) != nil {
		return nil, 0, malformed(s)
	}
	if code, ok := statusCode(resp.Code); ok && code != http.StatusOK {
		return nil, 0, statusFailure(s, code, 0, errorDetail(data))
	}
	p := resp.pages
	if len(resp.Data) > 0 && string(resp.Data) != "null" {
		if json.Unmarshal(resp.Data, &p) != nil {
			return nil, 0, malformed(s)
		}
	}
	if p.WebPages == nil {
		return nil, 0, nil // 没有网页结果
	}
	out := make([]rawResult, 0, len(p.WebPages.Value))
	for _, r := range p.WebPages.Value {
		snippet := r.Snippet
		if snippet == "" {
			snippet = r.Summary
		}
		out = append(out, rawResult{title: r.Name, url: r.URL, snippet: snippet, published: r.DatePublished})
	}
	return out, p.WebPages.TotalEstimatedMatches, nil
}

func (s Service) searchSearXNG(ctx context.Context, query string) ([]rawResult, error) {
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return nil, misconfigured("服务地址无效")
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("format", "json")
	u.RawQuery = q.Encode()
	data, err := s.exchange(ctx, request{method: http.MethodGet, url: u.String(), bearer: true, onStatus: func(resp *http.Response) *Failure {
		if resp.StatusCode == http.StatusForbidden {
			return misconfigured("实例没有开放 JSON 输出（在实例的 settings.yml 里给 search.formats 加上 json）")
		}
		return nil
	}})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Results *[]struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"publishedDate"`
		} `json:"results"`
		// 每项是 [引擎名, 原因]
		Unresponsive [][]string `json:"unresponsive_engines"`
	}
	if json.Unmarshal(data, &resp) != nil || resp.Results == nil {
		return nil, malformed(s)
	}
	// 元搜索把查询转给上游引擎：一条结果都没有而引擎都报了故障（被识别为自动请求、超时……），
	// 是检索没能完成，不是「没有相关内容」
	if len(*resp.Results) == 0 && len(resp.Unresponsive) > 0 {
		engines := make([]string, 0, len(resp.Unresponsive))
		for _, e := range resp.Unresponsive {
			if len(e) >= 2 {
				engines = append(engines, e[0]+"："+e[1])
			} else if len(e) == 1 {
				engines = append(engines, e[0])
			}
		}
		return nil, unavailable("上游引擎都没有响应（" + strings.Join(engines, "，") + "）")
	}
	out := make([]rawResult, 0, len(*resp.Results))
	for _, r := range *resp.Results {
		out = append(out, rawResult{title: r.Title, url: r.URL, snippet: r.Content, published: r.PublishedDate})
	}
	return out, nil
}

// maxFragmentsPerFile 是一个文件至多列出几段命中的代码：一段说明它在哪儿用、怎么写，几段就够
// 判断值不值得读全文。
const maxFragmentsPerFile = 2

// searchGitHubCode 在 GitHub 上检索代码：查询原样交给平台（它的写法：代码里的标识符或字符串，
// 加 language: / filename: / extension: / repo: / path: 限定），要回命中的片段（text-match）。
// 每条带文件的原文地址：取回即是文件内容本身，不用经平台给人看的页面。
func (s Service) searchGitHubCode(ctx context.Context, query string) ([]rawResult, int, error) {
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return nil, 0, misconfigured("服务地址无效")
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("per_page", strconv.Itoa(BatchSize))
	u.RawQuery = q.Encode()
	data, err := s.exchange(ctx, request{
		method: http.MethodGet, url: u.String(), bearer: true,
		accept: "application/vnd.github.text-match+json",
		header: map[string]string{"X-GitHub-Api-Version": "2022-11-28"},
		onStatus: func(resp *http.Response) *Failure {
			// 限流也回 403（或 429）：剩余次数为 0 时按限流处理，等到它说的重置时刻
			if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) &&
				resp.Header.Get("X-RateLimit-Remaining") == "0" {
				return &Failure{Kind: Unavailable, Reason: fmt.Sprintf("被限流（HTTP %d）", resp.StatusCode), RetryAfter: rateLimitReset(resp.Header)}
			}
			return nil
		},
	})
	if err != nil {
		return nil, 0, err
	}
	var resp struct {
		TotalCount *int `json:"total_count"`
		Items      []struct {
			Path       string `json:"path"`
			HTMLURL    string `json:"html_url"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
			TextMatches []struct {
				Fragment string `json:"fragment"`
			} `json:"text_matches"`
		} `json:"items"`
	}
	if json.Unmarshal(data, &resp) != nil || resp.TotalCount == nil {
		return nil, 0, malformed(s)
	}
	out := make([]rawResult, 0, len(resp.Items))
	for _, it := range resp.Items {
		var frags []string
		for _, m := range it.TextMatches {
			if f := strings.TrimSpace(m.Fragment); f != "" && len(frags) < maxFragmentsPerFile {
				frags = append(frags, f)
			}
		}
		out = append(out, rawResult{
			title:   it.Repository.FullName + " · " + it.Path,
			url:     it.HTMLURL,
			snippet: strings.Join(frags, "\n…\n"),
			raw:     GitHubRawURL(it.HTMLURL),
		})
	}
	return out, *resp.TotalCount, nil
}

// GitHubRawURL 把 GitHub 上文件的页面地址（github.com/<owner>/<repo>/blob/<ref>/<path>）换成文件
// 原文的地址（raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>）；不是这种地址返回空串。
// 文件页面是靠脚本渲染的大网页，转成文本读不出代码；原文地址取回的就是文件本身。
func GitHubRawURL(page string) string {
	u, err := url.Parse(page)
	if err != nil || !strings.EqualFold(u.Hostname(), "github.com") {
		return ""
	}
	parts := strings.SplitN(strings.TrimPrefix(u.EscapedPath(), "/"), "/", 5)
	if len(parts) < 5 || parts[2] != "blob" || parts[0] == "" || parts[1] == "" || parts[3] == "" || parts[4] == "" {
		return ""
	}
	return "https://raw.githubusercontent.com/" + parts[0] + "/" + parts[1] + "/" + parts[3] + "/" + parts[4]
}

// rateLimitReset 读 X-RateLimit-Reset（重置时刻的 Unix 秒）换成还要等多久；读不出返回 0。
func rateLimitReset(h http.Header) time.Duration {
	sec, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-RateLimit-Reset")), 10, 64)
	if err != nil {
		return retryAfter(h.Get("Retry-After"))
	}
	return max(time.Until(time.Unix(sec, 0)), 0)
}

// ─── 一次 HTTP 交换 ──────────────────────────────────────────────────────

// request 是一次交换的写法。
type request struct {
	method, url string
	json        []byte // 非 nil 时以 JSON 发送
	form        url.Values
	bearer      bool   // 带上密钥（Authorization: Bearer）；没有密钥时不带
	accept      string // 空 = application/json
	header      map[string]string
	limit       int64 // 至多读取的字节数；0 = maxResponseBytes
	// onStatus 让协议先认领自己有特别含义的响应状态（返回 nil 走通用归类）：有的服务用 2xx 的状态
	// 表达拦截（DuckDuckGo 的 202），所以在判断成功与否之前调用。
	onStatus func(*http.Response) *Failure
}

// exchange 发出一次请求并读回 2xx 的响应体。
func (s Service) exchange(ctx context.Context, r request) ([]byte, error) {
	body, _, err := s.exchangeResp(ctx, r)
	return body, err
}

// exchangeResp 同 exchange，另交回最终的地址（跟随同处的重定向之后）：读结果页的协议据它判断
// 是不是被转到了拦截页。
func (s Service) exchangeResp(ctx context.Context, r request) ([]byte, *url.URL, error) {
	var rd io.Reader
	contentType := ""
	switch {
	case r.json != nil:
		rd, contentType = bytes.NewReader(r.json), "application/json"
	case r.form != nil:
		rd, contentType = strings.NewReader(r.form.Encode()), "application/x-www-form-urlencoded"
	}
	req, err := http.NewRequestWithContext(ctx, r.method, r.url, rd)
	if err != nil {
		return nil, nil, misconfigured("服务地址无效")
	}
	accept := r.accept
	if accept == "" {
		accept = "application/json"
	}
	req.Header.Set("Accept", accept)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range r.header {
		req.Header.Set(k, v)
	}
	if r.bearer && s.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.APIKey)
	}
	client, err := clientFor(s.Proxy)
	if err != nil {
		return nil, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, transportFailure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if r.onStatus != nil {
		if f := r.onStatus(resp); f != nil {
			return nil, nil, f
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		return nil, nil, statusFailure(s, resp.StatusCode, retryAfter(resp.Header.Get("Retry-After")), errorDetail(errBody))
	}
	limit := r.limit
	if limit == 0 {
		limit = maxResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, nil, transportFailure(ctx, err)
	}
	return data, resp.Request.URL, nil
}

// transportFailure 归类请求没有拿到响应的原因。ctx 本身结束（调用方取消、超时）原样交回；
// 其余（连不上、读到一半断开、跨源重定向被中止……）是暂时不可用。*url.Error 的文本带着
// 完整地址，只留底层原因。
func transportFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var uerr *url.Error
	if errors.As(err, &uerr) {
		err = uerr.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return unavailable("请求超时")
	}
	return unavailable("请求没有完成：" + err.Error())
}

// statusCode 读响应体里的状态码字段：数字或数字字符串都认；没有或读不出 ok=false。
func statusCode(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n, true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n, true
		}
	}
	return 0, false
}

// maxErrorBodyBytes 是错误响应至多读取的字节数：只用来取出服务给的错误说明。
const maxErrorBodyBytes = 4 << 10

// maxDetailRunes 是服务给的错误说明至多保留的字符数。
const maxDetailRunes = 200

// statusFailure 归类非 2xx 状态。detail 是服务在响应里给的错误说明（可能为空）：查询没被接受时
// 带上它，模型才知道该怎么改查询。
func statusFailure(s Service, code int, after time.Duration, detail string) *Failure {
	switch {
	case code == http.StatusTooManyRequests:
		return &Failure{Kind: Unavailable, Reason: "被限流（HTTP 429）", RetryAfter: after}
	case code >= 500:
		return unavailable(fmt.Sprintf("服务端故障（HTTP %d）", code))
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return misconfigured(fmt.Sprintf("密钥无效、无权访问或余额不足（HTTP %d）", code))
	case code == http.StatusNotFound:
		return misconfigured("服务地址不对（HTTP 404）")
	case code == http.StatusBadRequest || code == http.StatusRequestEntityTooLarge ||
		code == http.StatusRequestURITooLong || code == http.StatusUnprocessableEntity:
		reason := fmt.Sprintf("查询没被接受（HTTP %d）", code)
		if detail != "" {
			reason = fmt.Sprintf("查询没被接受（HTTP %d：%s）", code, detail)
		}
		return queryRefused(reason)
	case s.Protocol == ProtocolTavily && (code == 432 || code == 433):
		return misconfigured(fmt.Sprintf("额度已用完（HTTP %d）", code))
	case s.Protocol == ProtocolTavily && code == 434:
		return unavailable("服务繁忙（HTTP 434）")
	}
	return misconfigured(fmt.Sprintf("请求被拒绝（HTTP %d）", code))
}

// errorDetail 从错误响应里取出服务给的说明：认 message / msg / error 字段，以及 detail 的三种写法
// （字符串、{error}、校验错误数组 [{msg}]）。取不出返回空串；结果折成一行并截短。
func errorDetail(body []byte) string {
	var resp struct {
		Message string          `json:"message"`
		Msg     string          `json:"msg"`
		Error   json.RawMessage `json:"error"`
		Detail  json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return ""
	}
	text := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		var obj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &obj) == nil && obj.Error != "" {
			return obj.Error
		}
		var list []struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
			return list[0].Msg
		}
		return ""
	}
	for _, v := range []string{resp.Message, resp.Msg, text(resp.Error), text(resp.Detail)} {
		if v = oneLine(v); v != "" {
			return clip(v, maxDetailRunes)
		}
	}
	return ""
}

func malformed(s Service) *Failure {
	return misconfigured("响应不是 " + s.Name() + " 协议约定的格式（服务地址可能填错了）")
}

// retryAfter 读 Retry-After：秒数或 HTTP 日期；读不出返回 0。
func retryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// isUpgrade 报告 b 是不是 a 的 https 升级：同一主机，http 缺省端口升到 https 缺省端口。
func isUpgrade(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, "http") && strings.EqualFold(b.Scheme, "https") &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		(a.Port() == "" || a.Port() == "80") && (b.Port() == "" || b.Port() == "443")
}

// sameOrigin 报告两个地址是不是同一处（协议、主机、端口都相同；缺省端口与显式写出的缺省端口相同）。
func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
			return "443"
		case "http":
			return "80"
		}
		return ""
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}
