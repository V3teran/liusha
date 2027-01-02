package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// maxResponseBytes 是一次接口响应体的读取上限。超限明确报错，不悄悄截断——截断的 JSON 解
// 不出来，报错只说「解析失败」，看不出真正的原因。
const maxResponseBytes = 16 << 20

// httpStatusError 是接口的非 2xx 响应里没有业务错误体时的错误（框架级校验、网关错误页、
// 反向代理自己回的 502……）。调用方按状态码分类，不必去匹配错误文本。
type httpStatusError struct {
	method string
	path   string
	status int
	body   string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.method, e.path, e.status, e.body)
}

// hasStatus 报告 err 是否是某个状态码的接口响应。
func hasStatus(err error, status int) bool {
	var se *httpStatusError
	return errors.As(err, &se) && se.status == status
}

// requestError 是请求没能拿到完整响应：连接失败、超时、中断、响应体读不全。服务端可能已经
// 处理了这次请求（结果未知），所以它与「服务端明确拒绝」不是一回事。
type requestError struct{ err error }

func (e *requestError) Error() string { return e.err.Error() }
func (e *requestError) Unwrap() error { return e.err }

// decodeError 是响应完整拿到了、却解不出约定的结构（网关插进来的页面、被改写的响应）。服务端
// 怎么处理过这次请求同样未知——与 requestError 一样按暂时性问题重试。
type decodeError struct{ err error }

func (e *decodeError) Error() string { return e.err.Error() }
func (e *decodeError) Unwrap() error { return e.err }

// readBody 读响应体：读不全算请求失败（结果未知），超过上限算响应本身不可用（重试也一样）。
func readBody(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if err != nil {
		return nil, &requestError{err}
	}
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("响应体超过 %d 字节的读取上限", maxResponseBytes)
	}
	return raw, nil
}

// isTransient 报告这次失败是否只是暂时性问题、值得稍后重试：
//   - 平台业务错误里的 503 / 500（靶场资源无响应或内部错误，文档说可稍后重试）；
//   - 网关与服务端的 5xx、限流（429）、请求超时（408）；
//   - 请求没拿到完整响应（网络超时、连接中断）、响应解不出来——结果未知。
//
// 父上下文已结束时一律不算：全局停止、时限到、收到信号，重试没有意义。
func isTransient(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	var be *benchError
	if errors.As(err, &be) {
		return be.retriable()
	}
	var se *httpStatusError
	if errors.As(err, &se) {
		return se.status == http.StatusRequestTimeout || se.status == http.StatusTooManyRequests || se.status >= 500
	}
	var re *requestError
	if errors.As(err, &re) {
		return true
	}
	var de *decodeError
	return errors.As(err, &de)
}

// fatalError 标出「整场评测无法继续」的失败：token 失效、跑分任务结束，以及平台对列题、
// 启动、关闭这些全局端点回了不带业务错误体的 4xx（地址或参数写错，每道题都会撞上，
// 重试只是白等）。调度器据此取消全局。
type fatalError struct{ err error }

func (e *fatalError) Error() string { return e.err.Error() }
func (e *fatalError) Unwrap() error { return e.err }

// isFatal 报告 err 是否致命。
func isFatal(err error) bool {
	var fe *fatalError
	return errors.As(err, &fe)
}

// platformFatal 给平台全局端点的失败定性：token 失效与任务结束是致命的；不带业务错误体的
// 4xx（408 / 429 除外，它们是暂时性的）也是致命的；其余原样交回，由调用方决定重试还是放弃。
func platformFatal(err error) error {
	if err == nil {
		return nil
	}
	var be *benchError
	if errors.As(err, &be) && (be.tokenInvalid() || be.taskEnded()) {
		return &fatalError{err}
	}
	var se *httpStatusError
	if errors.As(err, &se) && se.status >= 400 && se.status < 500 &&
		se.status != http.StatusRequestTimeout && se.status != http.StatusTooManyRequests {
		return &fatalError{err}
	}
	return err
}

// wait 等一个间隔；上下文结束时返回它的错误。
func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// truncate 截断字符串用于错误展示。
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
