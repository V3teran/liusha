// Package webfetch 取回公开网页的正文：取回一个网址，把网页转成 Markdown（链接改写成完整地址），
// 纯文本原样交回。
//
// 只取公开网络：连接前按实际解析出的地址判定（回环、内网、链路本地、保留网段一律拒绝），
// 每次重定向的落点同样判定，判定发生在拨号那一刻——域名先解析到公网、再在连接时改解析到
// 内网的绕法因此无效。不走环境变量里的代理，不带 Cookie 与凭证。
package webfetch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const (
	// MaxBodyBytes 是一次至多读取的响应字节数：超出部分不读，正文标为不完整。
	MaxBodyBytes = 8 << 20
	// MaxTextRunes 是转换后的正文至多保留的字符数。
	MaxTextRunes = 1 << 20
	// FetchTimeout 是一次取回（连接、重定向、读完响应）的时限。
	FetchTimeout = 25 * time.Second

	maxRedirects = 5
	userAgent    = "Mozilla/5.0 (compatible; liusha-web-fetch/1.0)"
)

// Page 是取回的一页。
type Page struct {
	URL         string // 最终地址（跟随重定向之后）
	Title       string
	ContentType string // 媒体类型（不含参数）
	Text        string // 网页转成的 Markdown；文本类内容原样
	Incomplete  bool   // 网页超出读取或保留上限，Text 只是前面一部分
}

// BlockedAddressError 是网址指向非公开地址（或解析到了非公开地址）。
type BlockedAddressError struct {
	Host string
	Addr netip.Addr
}

func (e *BlockedAddressError) Error() string {
	if e.Host != "" && e.Host != e.Addr.String() {
		return fmt.Sprintf("%s 解析到非公开地址 %s：只取公开网页", e.Host, e.Addr)
	}
	return fmt.Sprintf("%s 不是公开地址：只取公开网页", e.Addr)
}

// UnsupportedTypeError 是内容既不是网页也不是文本（PDF、图片、压缩包……）。
type UnsupportedTypeError struct {
	MediaType string
	Size      int64 // 服务声明的长度；未知为 -1
}

func (e *UnsupportedTypeError) Error() string {
	size := ""
	if e.Size > 0 {
		size = fmt.Sprintf("，约 %s", humanBytes(e.Size))
	}
	return fmt.Sprintf("内容类型是 %s%s：只取网页与文本", e.MediaType, size)
}

// StatusError 是网页返回了非 2xx 状态。
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("网页返回 HTTP %d", e.Code) }

// ErrInvalidURL 是网址不是带主机的 http(s) 地址，或带着账号密码。
var ErrInvalidURL = errors.New("网址须为 http:// 或 https:// 开头的完整地址，且不带账号密码")

// Fetcher 取回公开网页；同一网址 15 分钟内的重复取回取自缓存（分段续读时前后一致）。并发安全。
type Fetcher struct {
	client *http.Client
	cache  *cache
	public func(netip.Addr) bool
}

// New 构造只取公开网络的 Fetcher。
func New() *Fetcher { return newFetcher(Public) }

// newFetcher 按给定的地址判定构造（测试用它放行本机的测试服务）。
func newFetcher(public func(netip.Addr) bool) *Fetcher {
	f := &Fetcher{cache: newCache(), public: public}
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		// 判定在拨号那一刻、按实际要连的地址做：重定向的每一跳、域名的每一次解析都过这一道
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			if !f.public(ip) {
				return &BlockedAddressError{Addr: ip.Unmap()}
			}
			return nil
		},
	}
	f.client = &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil, // 不走环境代理：判定的是目标地址，代理会让它失效
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
			MaxIdleConns:          16,
			IdleConnTimeout:       60 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return fmt.Errorf("重定向超过 %d 次", maxRedirects)
			}
			if err := checkURL(req.URL); err != nil {
				return err
			}
			return f.checkLiteral(req.URL)
		},
	}
	return f
}

// Fetch 取回一个网址。ctx 被取消或到期时原样交回它的错误。
func (f *Fetcher) Fetch(ctx context.Context, rawURL string) (Page, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return Page{}, ErrInvalidURL
	}
	if err := checkURL(u); err != nil {
		return Page{}, err
	}
	if err := f.checkLiteral(u); err != nil {
		return Page{}, err
	}
	u.Fragment = ""
	key := u.String()
	if p, ok := f.cache.get(key); ok {
		return p, nil
	}
	p, err := f.get(ctx, u)
	if err != nil {
		return Page{}, err
	}
	f.cache.put(key, p)
	return p, nil
}

func checkURL(u *url.URL) error {
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return ErrInvalidURL
	}
	return nil
}

// checkLiteral 在发出请求之前判定写成 IP 的主机，报错比拨号时更直接。域名的判定在拨号时做。
func (f *Fetcher) checkLiteral(u *url.URL) error {
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !f.public(ip) {
		return &BlockedAddressError{Addr: ip.Unmap()}
	}
	if strings.EqualFold(u.Hostname(), "localhost") || strings.HasSuffix(strings.ToLower(u.Hostname()), ".localhost") {
		return &BlockedAddressError{Host: u.Hostname(), Addr: netip.MustParseAddr("127.0.0.1")}
	}
	return nil
}

func (f *Fetcher) get(parent context.Context, u *url.URL) (Page, error) {
	ctx, cancel := context.WithTimeout(parent, FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Page{}, ErrInvalidURL
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,application/json;q=0.8,*/*;q=0.5")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	resp, err := f.client.Do(req)
	if err != nil {
		return Page{}, requestError(parent, ctx, u, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Page{}, &StatusError{Code: resp.StatusCode}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBodyBytes+1))
	if err != nil {
		return Page{}, requestError(parent, ctx, u, err)
	}
	incomplete := len(body) > MaxBodyBytes
	if incomplete {
		body = body[:MaxBodyBytes]
	}
	contentType := resp.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if mediaType == "" || mediaType == "application/octet-stream" {
		contentType = http.DetectContentType(body)
		mediaType, _, _ = mime.ParseMediaType(contentType)
	}

	page := Page{URL: resp.Request.URL.String(), ContentType: mediaType, Incomplete: incomplete}
	switch {
	case isHTML(mediaType):
		dec, err := charset.NewReader(bytes.NewReader(body), contentType)
		if err != nil {
			dec = bytes.NewReader(body)
		}
		doc, err := html.Parse(dec)
		if err != nil {
			return Page{}, fmt.Errorf("网页解析失败: %w", err)
		}
		page.Title, page.Text = render(doc, resp.Request.URL)
	case isText(mediaType):
		dec, err := charset.NewReader(bytes.NewReader(body), contentType)
		if err != nil {
			dec = bytes.NewReader(body)
		}
		b, _ := io.ReadAll(dec)
		page.Text = strings.TrimSpace(strings.ToValidUTF8(string(b), "\uFFFD"))
	default:
		return Page{}, &UnsupportedTypeError{MediaType: mediaType, Size: resp.ContentLength}
	}
	if runes := []rune(page.Text); len(runes) > MaxTextRunes {
		page.Text, page.Incomplete = string(runes[:MaxTextRunes]), true
	}
	return page, nil
}

// requestError 归类请求没有完成的原因：调用方的 ctx 结束原样交回；取回自己的时限到期说明超时；
// 拨号时被拒的非公开地址带上主机名；其余只留底层原因（*url.Error 的文本带着完整地址）。
func requestError(parent, ctx context.Context, u *url.URL, err error) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	if ctx.Err() != nil {
		return fmt.Errorf("取回超时（%s 内没有读完）", FetchTimeout)
	}
	var blocked *BlockedAddressError
	if errors.As(err, &blocked) {
		if blocked.Host == "" {
			blocked.Host = u.Hostname()
		}
		return blocked
	}
	var uerr *url.Error
	if errors.As(err, &uerr) {
		err = uerr.Err
	}
	return fmt.Errorf("请求没有完成: %w", err)
}

func isHTML(mediaType string) bool {
	return mediaType == "text/html" || mediaType == "application/xhtml+xml"
}

func isText(mediaType string) bool {
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json", "application/xml", "application/javascript", "application/x-javascript",
		"application/ecmascript", "application/x-yaml", "application/yaml", "application/toml", "application/x-sh":
		return true
	}
	return strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d 字节", n)
}
