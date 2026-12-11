package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
)

// exchange 是一次请求/响应交换在转发途中的状态，经请求的 ctx 在 Rewrite / ModifyResponse 间传递。
type exchange struct {
	fs *filterState // 本次交换全程用同一份过滤链与上限（热改在下一次交换生效）
	// dest 是过滤链看的请求：Host 取实际连接的目标——CONNECT 隧道里的 Host 头可以与隧道目标不同，
	// 按 Host 头判定会让伪造的 Host 绕开主机黑白名单。
	dest *http.Request
	// capturing：请求侧的规则已放行，本次交换要采集；为 false 时只转发、不采不发。
	capturing bool
	reqBody   *bodyCapture // nil = 没有请求体或不采集
	// sent 是实际发往上游的请求（Rewrite 之后），sentHeader 是那一刻请求头的副本——快照记录的是
	// 目标真正收到的内容。
	sent       *http.Request
	sentHeader http.Header
}

type exchangeKey struct{}

func exchangeOf(ctx context.Context) *exchange {
	ex, _ := ctx.Value(exchangeKey{}).(*exchange)
	return ex
}

// forward 把 r 转发到 target（scheme + host 是实际连接的目标，路径与查询取自 r）。
//
// 请求侧的过滤规则（方法、主机、后缀、协议升级）在转发前就判定：被过滤的
// 交换原样转发，不包采集、不改请求头。响应侧的规则在响应头到达时判定（modifyResponse）。
func (s *Server) forward(w http.ResponseWriter, r *http.Request, target *url.URL) {
	fs := s.filterState.Load()
	in := r.WithContext(r.Context())
	u := *target
	in.URL = &u
	dest := in.WithContext(in.Context())
	dest.Host = ""

	ex := &exchange{fs: fs, dest: dest}
	if ok, reason := fs.filter.ShouldProcess(dest, nil); ok {
		ex.capturing = true
		if in.Body != nil && in.Body != http.NoBody {
			ex.reqBody = newBodyCapture(in.Body, fs.maxRequestBodyBytes)
			in.Body = ex.reqBody
		}
	} else {
		s.logFiltered(dest, 0, reason)
	}
	s.proxy.ServeHTTP(w, in.WithContext(context.WithValue(in.Context(), exchangeKey{}, ex)))
}

// forwardedHeaders 是客户端自己发的、ReverseProxy 在 Rewrite 模式下会先删掉的头。
var forwardedHeaders = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"}

// rewrite 是 ReverseProxy 的 Rewrite：出站请求已是入站请求的副本（目标、Host 头、请求体都已就位，
// 逐跳头已去掉）。
func (s *Server) rewrite(pr *httputil.ProxyRequest) {
	// 这几个头是被测流量的一部分（伪造来源地址正是常见的测试手法），原样放回；代理自己不添加。
	for _, h := range forwardedHeaders {
		if v, ok := pr.In.Header[h]; ok {
			pr.Out.Header[h] = v
		}
	}
	ex := exchangeOf(pr.Out.Context())
	if ex == nil || !ex.capturing {
		return
	}
	if ae := pr.Out.Header.Get("Accept-Encoding"); ae != "" {
		pr.Out.Header.Set("Accept-Encoding", snapshotDecodableEncodings(ae))
	}
	ex.sent = pr.Out
	ex.sentHeader = pr.Out.Header.Clone()
}

// modifyResponse 在响应头到达、响应体开始写回之前调用：按完整的过滤链判定，通过的交换包上响应体
// 采集，采满上限、读到结尾或被关闭三者先到即发布快照。
func (s *Server) modifyResponse(res *http.Response) error {
	ex := exchangeOf(res.Request.Context())
	if ex == nil || !ex.capturing {
		return nil
	}
	if ok, reason := ex.fs.filter.ShouldProcess(ex.dest, res); !ok {
		ex.reqBody.discard()
		s.logFiltered(ex.dest, res.StatusCode, reason)
		return nil
	}
	status, header := res.StatusCode, res.Header.Clone()
	if res.StatusCode == http.StatusSwitchingProtocols {
		// 升级后的 Body 是双向连接本身，ReverseProxy 靠它转发升级后的字节，不能替换；快照没有响应体。
		s.publish(ex, status, header, nil, 0)
		return nil
	}
	tap := &responseTap{bodyCapture: newBodyCapture(res.Body, ex.fs.maxResponseBodyBytes)}
	tap.publish = func(body []byte, truncatedAt int) { s.publish(ex, status, header, body, truncatedAt) }
	res.Body = tap
	return nil
}

// responseTap 在响应体转发途中采集前缀，并在「采满上限 / 读到结尾或出错 / 被关闭」先到的那一刻
// 发布一次快照：SSE、长连接可能几个小时不结束，不能等交换结束才发布。
type responseTap struct {
	*bodyCapture
	once    sync.Once
	publish func(body []byte, truncatedAt int)
}

func (t *responseTap) Read(p []byte) (int, error) {
	n, err := t.bodyCapture.Read(p)
	if err != nil || t.full() {
		t.finish()
	}
	return n, err
}

func (t *responseTap) Close() error {
	err := t.bodyCapture.Close()
	t.finish()
	return err
}

func (t *responseTap) finish() { t.once.Do(func() { t.publish(t.Bytes(), t.truncatedAt()) }) }

// forwardError 处理连不上目标、上游中断之类的转发失败：客户端已离开（ctx 取消）就不再应答。
func (s *Server) forwardError(w http.ResponseWriter, r *http.Request, err error) {
	if ex := exchangeOf(r.Context()); ex != nil {
		ex.reqBody.discard()
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	s.logger.Debug().Err(err).Str("method", r.Method).Str("host", r.URL.Host).
		Str("path", LogPath(r.URL.RequestURI())).Msg("转发失败")
	w.WriteHeader(http.StatusBadGateway)
}

// publish 组装并发布一条快照；发布失败只告警，不影响转发。请求体取此刻已采到的部分。respCut 是
// 响应体被采集上限截断处（0 = 采全了）：截断的消息体在快照里如实标出，不冒充完整的报文。
func (s *Server) publish(ex *exchange, status int, respHeader http.Header, respBody []byte, respCut int) {
	// 快照侧按 Content-Encoding 解压——避免压缩字节（含 \x00）被原样塞进 user prompt 后写 jsonb
	// 时被 PG 拒收。改的只是快照的头部副本，转发的响应原样不动。
	if encoding := respHeader.Get("Content-Encoding"); encoding != "" {
		limit := decompressLimit(ex.fs.maxResponseBodyBytes)
		decoded, ok, err := decompressIfEncoded(respBody, encoding, limit)
		switch {
		case err != nil:
			s.logger.Warn().Err(err).Str("encoding", encoding).Msg("解压响应失败，快照保留原始字节与编码头")
		case ok:
			respBody = decoded
			respHeader.Del("Content-Encoding") // 快照正文已是明文
			respHeader.Del("Content-Length")   // 长度已变
			// 解压后的明文同样受上限约束：解到上限就是截断（压缩体本身没采全时同理）
			if int64(len(decoded)) >= limit {
				respCut = int(limit)
			}
		}
		// 不支持的编码：正文是原字节，编码头照实保留——剥掉它，压缩字节会被当成明文
	}
	req := ex.dest
	if ex.sent != nil {
		req = ex.sent.WithContext(context.Background())
		req.Header = ex.sentHeader
	}
	snap := buildSnapshot(req, status, respHeader, ex.reqBody.Bytes(), respBody)
	snap.Source = s.source
	snap.RequestBodyTruncatedAt = ex.reqBody.truncatedAt()
	snap.ResponseBodyTruncatedAt = respCut

	ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	if err := s.publisher.Publish(ctx, snap); err != nil {
		s.logger.Warn().Err(err).
			Str("method", snap.Method).Str("host", snap.Host).Str("path", LogPath(snap.URI)).
			Msg("Publisher.Publish 失败（流量已丢弃）")
		return
	}
	s.logger.Debug().
		Str("method", snap.Method).Str("host", snap.Host).Str("path", LogPath(snap.URI)).
		Int("status", snap.StatusCode).Msg("traffic 已投递到 stream")
}

func (s *Server) logFiltered(req *http.Request, status int, reason string) {
	s.logger.Debug().
		Str("method", req.Method).Str("host", req.URL.Host).Str("path", req.URL.Path).
		Int("status", status).Str("reason", reason).Msg("流量被过滤")
}

// snapshotDecodable 是快照能解开的内容编码（decompressIfEncoded 支持的），外加 identity。
var snapshotDecodable = map[string]bool{"gzip": true, "deflate": true, "br": true, "identity": true}

// snapshotDecodableEncodings 把 Accept-Encoding 收窄到快照能解开的编码（保留各项的 q 值）：目标若
// 按客户端提供的 zstd 之类编码响应，快照里只剩无法阅读的压缩字节。用白名单而不是排除名单——将来
// 浏览器再加新编码也自动挡在外面。只对要采集的交换改写；全都解不开时只要 identity。
func snapshotDecodableEncodings(ae string) string {
	var kept []string
	for _, item := range strings.Split(ae, ",") {
		item = strings.TrimSpace(item)
		coding, _, _ := strings.Cut(item, ";")
		if snapshotDecodable[strings.ToLower(strings.TrimSpace(coding))] {
			kept = append(kept, item)
		}
	}
	if len(kept) == 0 {
		return "identity"
	}
	return strings.Join(kept, ", ")
}
