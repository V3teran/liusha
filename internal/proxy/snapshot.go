// Package proxy hosts liusha 的 MITM 代理与 TrafficSnapshot 类型。
//
// 数据流（Stream-based 业界最佳实践）：
//
//	proxy 组件转发途中 → filter → publisher.Publish (XADD liusha:traffic_snapshots)
//	runner 组件 ingestor → XREADGROUP → proxy_traffic 落库(按 host) + 聚合器攒批建代理捕获 task + 入 agent 队列
//
// proxy 进程无状态、可水平扩展；proxy_traffic 落库 + 代理捕获 task 生成逻辑集中在 runner 端。
package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/andybalholm/brotli"
)

// TrafficSnapshot 一条 HTTP 流量在 Redis Stream / 消费者侧的可序列化快照。
//
// 身份关联：
//
//	AgentRunID             internal 入口填（sandbox 自产流量归属的 agent run；ingestor 反查 task_id）。
//	                     external（代理）入口为空。
//	Source               'external'（8588 代理入口）/ 'internal'（sandbox 自产）。
//
// URI 拆解：
//
//	URI    保留原始字符串（含 query，重放时需要原顺序，对签名服务端友好）
//	Path   path 部分（不含 query），用作 sniffer 路由判断
//	Query  parsed query 多值 map，sniffer 直接结构化操作（IDOR 改 user_id 等）
//
// 字段构成：
//
//	ID              全局唯一 id（uuid 等，由 proxy.Server 生成）
//	Host            host header（去端口）；proxy_traffic 按 host 切分
//	HostPort        host:port 原文（用于 fullURL 重放定位真实端口；空则由消费者退化到 Host）
//	Method          GET/POST/...
//	Scheme          http / https
//	HTTPVersion     协议版本 token（HTTP/1.1 等），忠实重建 request/status line
//	URI             原始 path+query（保留顺序，重放/审计用）
//	Path            URI 去掉 query 部分
//	Query           url.ParseQuery 后的多值 map（无 query 时为 nil）
//	StatusCode      响应状态码
//	RequestHeaders  请求头（key 小写化；多值用 "," join — HTTP/1.1 请求头无多 header 行场景）
//	ResponseHeaders 响应头（key 小写化；保留 []string 多值切片，与 http.Header 原 shape 对齐，
//	                正确处理 Set-Cookie 等 RFC 6265 强制独立多行的 header）
//	RequestBody     请求体（至多采集上限 MaxRequestBodyBytes）
//	ResponseBody    响应体（至多采集上限 MaxResponseBodyBytes，已解压）
//	RequestBodyTruncatedAt / ResponseBodyTruncatedAt
//	                消息体被采集上限截断处（只采了前这么多字节）；0 = 采全了
//	Duration        请求-响应耗时——external 路径不填（恒 0），仅 internal 路径由沙盒
//	                  浏览器服务填
//	Timestamp       捕获时间（host 本地时钟，UTC）
type TrafficSnapshot struct {
	ID              string              `json:"id"`
	AgentRunID      string              `json:"agent_run_id,omitempty"`
	Source          string              `json:"source"`
	Identity        string              `json:"identity,omitempty"`
	Tool            string              `json:"tool,omitempty"`
	Host            string              `json:"host"`
	HostPort        string              `json:"host_port,omitempty"`
	Method          string              `json:"method"`
	Scheme          string              `json:"scheme"`
	HTTPVersion     string              `json:"http_version,omitempty"`
	URI             string              `json:"uri"`
	Path            string              `json:"path"`
	Query           map[string][]string `json:"query,omitempty"`
	StatusCode      int                 `json:"status_code"`
	RequestHeaders  map[string]string   `json:"request_headers,omitempty"`
	ResponseHeaders map[string][]string `json:"response_headers,omitempty"`
	RequestBody     []byte              `json:"request_body,omitempty"`
	ResponseBody    []byte              `json:"response_body,omitempty"`
	// RequestBodyTruncatedAt / ResponseBodyTruncatedAt 是消息体被采集上限截断处：报文里的消息体只是
	// 前这么多字节。0 = 采全了。
	RequestBodyTruncatedAt  int           `json:"request_body_truncated_at,omitempty"`
	ResponseBodyTruncatedAt int           `json:"response_body_truncated_at,omitempty"`
	Duration                time.Duration `json:"duration_ns,omitempty"`
	Timestamp               time.Time     `json:"timestamp"`
}

// protoOrDefault 返回协议版本 token，空则兜底 HTTP/1.1（拆解自解析结构时协议不可得）。
func (s *TrafficSnapshot) protoOrDefault() string {
	if s.HTTPVersion != "" {
		return s.HTTPVersion
	}
	return "HTTP/1.1"
}

// RequestRaw 把快照拼成完整请求报文文本（request-line + 头 + 空行 + body）。
//
// 目标是「可再解析」：header 名按字典序稳定输出（便于 diff/展示），content-length 按实际 body
// 长度重算，剥除 content-encoding/transfer-encoding（body 已在捕获时解压/去分块），使
// http.ReadRequest 能忠实反解回 header map + body 供 replay 用——raw 即单一 canonical 源。
func (s *TrafficSnapshot) RequestRaw() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s %s\r\n", s.Method, s.uriForLine(), s.protoOrDefault())
	writeHeaderLines(&b, singleValueHeaders(s.RequestHeaders), len(s.RequestBody), s.Host)
	b.WriteString("\r\n")
	out := append([]byte(b.String()), s.RequestBody...)
	return out
}

// ResponseRaw 把快照拼成完整响应报文文本（status-line + 头 + 空行 + body）。规则同 RequestRaw。
func (s *TrafficSnapshot) ResponseRaw() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %d %s\r\n", s.protoOrDefault(), s.StatusCode, http.StatusText(s.StatusCode))
	writeHeaderLines(&b, s.ResponseHeaders, len(s.ResponseBody), "")
	b.WriteString("\r\n")
	out := append([]byte(b.String()), s.ResponseBody...)
	return out
}

// ContentType 抽响应 Content-Type 主类型（去 charset 等参数），供前端 Pretty 判定。空则空串。
func (s *TrafficSnapshot) ContentType() string {
	for k, vs := range s.ResponseHeaders {
		if strings.EqualFold(k, "content-type") && len(vs) > 0 {
			if i := strings.IndexByte(vs[0], ';'); i >= 0 {
				return strings.TrimSpace(vs[0][:i])
			}
			return strings.TrimSpace(vs[0])
		}
	}
	return ""
}

// uriForLine 返回 request-line 的 request-target（URI 优先，空则退化 Path，再空退 "/"）。
func (s *TrafficSnapshot) uriForLine() string {
	if s.URI != "" {
		return s.URI
	}
	if s.Path != "" {
		return s.Path
	}
	return "/"
}

// singleValueHeaders 把请求头（map[string]string）升成多值形态，与响应头统一走 writeHeaderLines。
func singleValueHeaders(h map[string]string) map[string][]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string][]string, len(h))
	for k, v := range h {
		out[k] = []string{v}
	}
	return out
}

// writeHeaderLines 稳定输出 header 行：跳过逐跳头与长度（按实际 body 重算），按需补 Host / Content-Length。
// Content-Encoding 照实输出：快照正文解压成功时采集侧已删掉它，留着的就是正文仍是编码字节。
// key 按字典序输出保证可复现；每个多值 header 独立成行（Set-Cookie 等 RFC 6265 语义）。
func writeHeaderLines(b *strings.Builder, headers map[string][]string, bodyLen int, host string) {
	keys := make([]string, 0, len(headers))
	hasHost, hasCL := false, false
	for k := range headers {
		lk := strings.ToLower(k)
		switch lk {
		case "transfer-encoding":
			continue // body 已去分块，保留会让再解析误判
		case "content-length":
			continue // 按实际 body 重算，避免与截断后长度不符
		case "host":
			hasHost = true
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		canonical := http.CanonicalHeaderKey(k)
		if strings.EqualFold(k, "content-length") {
			hasCL = true
		}
		for _, v := range headers[k] {
			fmt.Fprintf(b, "%s: %s\r\n", canonical, v)
		}
	}
	if host != "" && !hasHost {
		fmt.Fprintf(b, "Host: %s\r\n", host)
	}
	if !hasCL && bodyLen > 0 {
		fmt.Fprintf(b, "Content-Length: %d\r\n", bodyLen)
	}
}

// LogPath 把请求 URI 裁成仅含路径的日志安全形式：查询串常携带 access_token / api_key /
// 重置 token 等秘密，进入常规日志存储与日志查看面即构成泄露。完整报文已在流量表留存。
func LogPath(uri string) string {
	if i := strings.IndexAny(uri, "?#"); i >= 0 {
		return uri[:i]
	}
	return uri
}

// decompressIfEncoded 按 Content-Encoding 解压响应 body。
//
// 支持 gzip / deflate（标准库）与 br（andybalholm/brotli）——浏览器缺省协商的三种；
// zstd 等其余编码不解，返回原样字节并报告没解开。
//
// 设计动机：HTTP 服务端常按 Accept-Encoding 协商压缩响应（DVWA 等典型场景），
// 压缩字节流含  /  等 binary，被原样塞进 user prompt 后写入 PG jsonb
// 列会被拒收（PG 不允许 jsonb 字符串含  ）。在最早的 proxy 层解压一次，
// 下游 traffic / runner / LLM 都用解压后的明文。
//
// ok 报告正文是否已是明文：失败返回原 body + error，不支持的编码返回原 body 且 ok=false（调用方据此保留编码头）。
// limit 是解压输出的硬上限（字节）：压缩体的采集上限挡不住高膨胀率的解压炸弹，
// 解压侧必须独立钳制，超出部分截断丢弃。
func decompressIfEncoded(body []byte, encoding string, limit int64) (decoded []byte, ok bool, err error) {
	encoding = strings.ToLower(strings.TrimSpace(encoding))
	if encoding == "" || encoding == "identity" {
		return body, true, nil
	}
	var reader io.Reader
	switch encoding {
	case "gzip":
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return body, false, fmt.Errorf("gzip.NewReader: %w", err)
		}
		defer func() { _ = gz.Close() }()
		reader = gz
	case "deflate":
		fr := flate.NewReader(bytes.NewReader(body))
		defer func() { _ = fr.Close() }()
		reader = fr
	case "br":
		reader = brotli.NewReader(bytes.NewReader(body))
	default:
		// zstd 等暂不支持：交还原字节并如实报告没解开，调用方保留编码头。
		return body, false, nil
	}
	out, err := io.ReadAll(io.LimitReader(reader, limit))
	if err != nil {
		return body, false, fmt.Errorf("read decompressed (%s): %w", encoding, err)
	}
	return out, true, nil
}

// defaultDecompressLimit 是未配置响应采集上限时的解压输出兜底上限。
const defaultDecompressLimit = 32 << 20

// decompressLimit 让解压输出上限与响应采集上限同口径：快照正文无论压缩与否都不超过它。
func decompressLimit(maxResponseBodyBytes int) int64 {
	if maxResponseBodyBytes > 0 {
		return int64(maxResponseBodyBytes)
	}
	return defaultDecompressLimit
}

// buildSnapshot 把 net/http 请求 + 响应状态/头（快照侧副本）+ 已采集 body 拼成 TrafficSnapshot。
func buildSnapshot(req *http.Request, statusCode int, respHeader http.Header, reqBody, respBody []byte) *TrafficSnapshot {
	hostPort := req.URL.Host
	if hostPort == "" {
		hostPort = req.Host
	}
	if hostPort == "" {
		hostPort = req.Header.Get("Host")
	}
	// snapshot.Host 全链路含端口：凭证库键与漏洞主机据此区分同主机的不同端口。
	// 过滤链的主机匹配由 HostFilter.ShouldProcess 自行去端口。
	host := hostPort

	scheme := strings.ToLower(req.URL.Scheme)
	if scheme == "" {
		if req.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}

	uri := req.URL.RequestURI()
	if uri == "" {
		uri = req.URL.Path
	}

	// 拆解：path 用于 sniffer 路由判断；query 多值 map 用于 sniffer 结构化操作。
	// req.URL.Query() 返回 url.Values（即 map[string][]string）；空 query 时不写入字段（json omitempty）。
	var query map[string][]string
	if q := req.URL.Query(); len(q) > 0 {
		query = q
	}

	return &TrafficSnapshot{
		ID:              generateSnapshotID(req.Method, host, uri, reqBody),
		Host:            host,
		HostPort:        hostPort,
		Method:          req.Method,
		Scheme:          scheme,
		HTTPVersion:     req.Proto,
		URI:             uri,
		Path:            req.URL.Path,
		Query:           query,
		StatusCode:      statusCode,
		RequestHeaders:  flattenRequestHeaders(req.Header),
		ResponseHeaders: flattenResponseHeaders(respHeader),
		RequestBody:     reqBody,
		ResponseBody:    respBody,
		Timestamp:       time.Now().UTC(),
	}
}

// flattenRequestHeaders 把请求头拍平成 map[string]string，多值用 "," join。
// HTTP/1.1 请求头无多 header 行场景（Cookie/Accept 等内部已用 ; 或 , 分隔），
// 用 string 简化下游使用（sniffer 不需要类型断言）。key 全部小写化便于匹配。
func flattenRequestHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vs := range h {
		key := strings.ToLower(k)
		if len(vs) == 1 {
			out[key] = vs[0]
			continue
		}
		out[key] = strings.Join(vs, ",")
	}
	return out
}

// flattenResponseHeaders 保留响应头多值切片，与 http.Header 原 shape 对齐。
//
// 关键原因：Set-Cookie 按 RFC 6265 必须独立多行，且 cookie value 内允许逗号 —— ", " join
// 会让 "a=1; Path=/, b=2; Path=/" 形态的拼接破坏后续 cookie 解析。这里深拷贝切片，
// 避免下游意外修改影响 http.Header 内部状态。key 全部小写化便于匹配。
func flattenResponseHeaders(h http.Header) map[string][]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string][]string, len(h))
	for k, vs := range h {
		key := strings.ToLower(k)
		cp := make([]string, len(vs))
		copy(cp, vs)
		out[key] = cp
	}
	return out
}

// generateSnapshotID = sha256(method | host | uri | body) 的十六进制摘要，
// 便于跨进程识别同一条流量。
func generateSnapshotID(method, host, uri string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte("|"))
	h.Write([]byte(host))
	h.Write([]byte("|"))
	h.Write([]byte(uri))
	h.Write([]byte("|"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}
