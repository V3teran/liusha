// Package httpreplay 是纯 HTTP 重发机制：把一条完整的请求原样直连目标发出、抓回响应。
// 零框架依赖（无外部编排框架、无 verifier）——HTTP 复现配方（httprepro）用它重发验证请求、
// 对照请求与准备请求，复现门因此不必为发 HTTP 拖进 agent 框架。
//
// 不判是否坐实：断言由调用方（httprepro 的 Assertion）对响应求值。
package httpreplay

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	respLimit   = 256 * 1024 // 截断响应上限（256 KiB）
	dialTimeout = 30 * time.Second
)

// ErrTransport 标记「请求发出但没拿到目标响应」（连接被拒 / 对端断开 / 超时 / DNS 失败）：
// 与请求构造失败（确定性缺陷）区分。复现门据此把目标不可达计入单条假设的失败上限，
// 不与 LLM 侧瞬时故障混为一谈——后者不计上限，混同会让目标宕机时验证无限重试。
var ErrTransport = errors.New("replay 请求未拿到目标响应")

// Source 是要重发的请求（由复现配方的自包含请求投影而来）。
type Source struct {
	Method  string
	URL     string
	Headers json.RawMessage // request headers（JSON object）
	Body    []byte
}

// Result 是一次重放的结构化结果。
type Result struct {
	Method          string
	URL             string
	RequestHeaders  map[string]string
	RequestBody     []byte
	StatusCode      int
	ResponseHeaders map[string]string
	ResponseBody    []byte
}

// Replay 把 src 原样直连重发。TLS 跳过校验（pentest 目标常自签名）。
func Replay(ctx context.Context, src Source) (Result, error) {
	// headers 解析失败直接报错：headers 多含认证凭据，空头重放丢认证 → 误导性结果。key 统一小写。
	rawHeaders := map[string]string{}
	if len(src.Headers) > 0 {
		if err := json.Unmarshal(src.Headers, &rawHeaders); err != nil {
			return Result{}, fmt.Errorf("解析 request headers 失败（数据损坏，拒绝空头重放）: %w", err)
		}
	}
	headers := map[string]string{}
	for k, v := range rawHeaders {
		headers[strings.ToLower(k)] = v
	}

	req, err := http.NewRequestWithContext(ctx, src.Method, src.URL, bytes.NewReader(src.Body))
	if err != nil {
		return Result{}, fmt.Errorf("构造请求失败: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // pentest target may use self-signed cert
		},
		Timeout: dialTimeout,
	}
	resp, err := client.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrTransport, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, respLimit))
	respHeaders := map[string]string{}
	for k, v := range resp.Header {
		if len(v) > 0 {
			respHeaders[strings.ToLower(k)] = strings.Join(v, ",")
		}
	}

	return Result{
		Method: src.Method, URL: src.URL, RequestHeaders: headers, RequestBody: src.Body,
		StatusCode: resp.StatusCode, ResponseHeaders: respHeaders, ResponseBody: respBody,
	}, nil
}
