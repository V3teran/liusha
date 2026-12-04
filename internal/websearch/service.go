package websearch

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
	"time"
)

// maxResponseBytes 是一次响应至多读取的字节数：一页结果远小于此，超出的部分是服务异常
// （如返回了整页 HTML），读到上限即止，不把响应整个装进内存。
const maxResponseBytes = 1 << 20

// Service 是一个接入的搜索服务（密钥已解密）。
type Service struct {
	ID       string
	Protocol Protocol
	Endpoint string
	APIKey   string
	// Revision 是这份接入配置的版本（保存时间）：冷却按「服务 + 版本」记，部署方改过配置
	// （换了密钥、改了地址）就不再沿用改之前的冷却。
	Revision time.Time
}

// Name 是服务在报错里的名称。
func (s Service) Name() string { return s.Protocol.Label() }

// healthKey 是冷却登记的键。
func (s Service) healthKey() string { return s.ID + "@" + strconv.FormatInt(s.Revision.UnixNano(), 10) }

// httpClient 是全部搜索服务共用的客户端：只跟随同一处的重定向。密钥在请求头里，有的服务还把
// 它写在地址参数里——标准库只会摘掉发往别处的 Authorization，跟随跨源跳转时还把上一跳的完整
// 地址写进 Referer，密钥与查询词会随之到了落点。所以跨源跳转一律中止。
var httpClient = &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("重定向次数过多")
	}
	if !sameOrigin(via[0].URL, req.URL) && !isUpgrade(via[0].URL, req.URL) {
		return errors.New("服务把请求重定向到了别处，已中止：密钥与查询词不随重定向带出")
	}
	return nil
}}

// Search 用这一个服务检索一次，按服务给出的顺序至多返回 limit 条（limit <= 0 用 DefaultLimit，
// 超过 MaxLimit 按 MaxLimit）。服务没能完成时返回 *Failure；ctx 被取消时原样交回它的错误。
func (s Service) Search(ctx context.Context, query string, limit int) ([]Result, error) {
	limit = clampLimit(limit)
	var (
		raw []rawResult
		err error
	)
	switch s.Protocol {
	case ProtocolTavily:
		raw, err = s.searchTavily(ctx, query, limit)
	case ProtocolBocha:
		raw, err = s.searchBocha(ctx, query, limit)
	case ProtocolSearXNG:
		raw, err = s.searchSearXNG(ctx, query)
	default:
		return nil, misconfigured("不支持的协议 " + string(s.Protocol))
	}
	if err != nil {
		return nil, err
	}
	return collect(raw, limit), nil
}

// ─── 各协议 ──────────────────────────────────────────────────────────────

func (s Service) searchTavily(ctx context.Context, query string, limit int) ([]rawResult, error) {
	// 显式要 basic：不写时服务可能自动升到更贵的检索深度。发布时间要显式要，不要就不给。
	body, _ := json.Marshal(map[string]any{
		"query": query, "max_results": limit, "search_depth": "basic", "include_published_date": true,
	})
	data, err := s.exchange(ctx, http.MethodPost, s.Endpoint, body, nil)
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
		out = append(out, rawResult{r.Title, r.URL, r.Content, r.PublishedDate})
	}
	return out, nil
}

func (s Service) searchBocha(ctx context.Context, query string, limit int) ([]rawResult, error) {
	body, _ := json.Marshal(map[string]any{"query": query, "count": limit, "summary": false})
	data, err := s.exchange(ctx, http.MethodPost, s.Endpoint, body, nil)
	if err != nil {
		return nil, err
	}
	type pages struct {
		WebPages *struct {
			Value []struct {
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
		return nil, malformed(s)
	}
	if code, ok := statusCode(resp.Code); ok && code != http.StatusOK {
		return nil, statusFailure(s, code, 0, errorDetail(data))
	}
	p := resp.pages
	if len(resp.Data) > 0 && string(resp.Data) != "null" {
		if json.Unmarshal(resp.Data, &p) != nil {
			return nil, malformed(s)
		}
	}
	if p.WebPages == nil {
		return nil, nil // 没有网页结果
	}
	out := make([]rawResult, 0, len(p.WebPages.Value))
	for _, r := range p.WebPages.Value {
		snippet := r.Snippet
		if snippet == "" {
			snippet = r.Summary
		}
		out = append(out, rawResult{r.Name, r.URL, snippet, r.DatePublished})
	}
	return out, nil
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
	data, err := s.exchange(ctx, http.MethodGet, u.String(), nil, func(code int) *Failure {
		if code == http.StatusForbidden {
			return misconfigured("实例没有开放 JSON 输出（在实例的 settings.yml 里给 search.formats 加上 json）")
		}
		return nil
	})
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
		out = append(out, rawResult{r.Title, r.URL, r.Content, r.PublishedDate})
	}
	return out, nil
}

// ─── 一次 HTTP 交换 ──────────────────────────────────────────────────────

// exchange 发出一次请求并读回 2xx 的响应体。body 非 nil 时以 JSON 发送。onStatus 让协议先认领
// 自己有特别含义的非 2xx 状态（返回 nil 走通用归类）。
func (s Service) exchange(ctx context.Context, method, endpoint string, body []byte, onStatus func(int) *Failure) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rd)
	if err != nil {
		return nil, misconfigured("服务地址无效")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.APIKey)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, transportFailure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if onStatus != nil {
			if f := onStatus(resp.StatusCode); f != nil {
				return nil, f
			}
		}
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		return nil, statusFailure(s, resp.StatusCode, retryAfter(resp.Header.Get("Retry-After")), errorDetail(errBody))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, transportFailure(ctx, err)
	}
	return data, nil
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
