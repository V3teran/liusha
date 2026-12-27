package llmtest

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// hangLimit 是「不应答」最多挂多久：调用方正常会在自己的超时里放弃；它放弃得比这还晚时由这里
// 收尾，不让一次悬挂的请求拖住测试服务的关闭。
const hangLimit = time.Minute

// Fault 是脚本给出的一次上游故障：按状态码回给适配器，重试分类与额度窗口登记因此走真实的
// 路径。各情形用 RateLimited 这些构造器给，不自己拼字段。
type Fault struct {
	// Status 是回给适配器的状态码。
	Status int
	// RetryAfter 是限流响应告知的恢复时间，写进 Retry-After 头（秒，向上取整；0 = 不给）。
	RetryAfter time.Duration
	// Hang：收到请求后不应答，直到调用方放弃。
	Hang bool
	// Cut：流式应答写到一半断开，不给结束原因（见 Model.Cut）。
	Cut bool
}

func (f *Fault) Error() string {
	switch {
	case f.Hang:
		return "llmtest: 上游不应答"
	case f.Cut:
		return "llmtest: 流在收尾之前断开"
	case f.RetryAfter > 0:
		return fmt.Sprintf("llmtest: 上游 %d，%s 后恢复", f.Status, f.RetryAfter)
	}
	return fmt.Sprintf("llmtest: 上游 %d", f.Status)
}

// RateLimited 是一次限流（429）。retryAfter 大于 0 时在 Retry-After 里告知多久后恢复：适配器
// 以它为准等待，超出瞬时限流范围的会登记成额度窗口；0 表示上游没有告知。
func RateLimited(retryAfter time.Duration) error {
	return &Fault{Status: http.StatusTooManyRequests, RetryAfter: retryAfter}
}

// Overloaded 是一次过载（503）：服务端瞬时故障，按退避表重试。
func Overloaded() error { return &Fault{Status: http.StatusServiceUnavailable} }

// ServerError 是一次指定状态码的服务端故障（5xx）。
func ServerError(status int) error { return &Fault{Status: status} }

// Unauthorized 是一次鉴权被拒（401）：配置错误，重试无济于事。
func Unauthorized() error { return &Fault{Status: http.StatusUnauthorized} }

// Hang 是一次不应答：调用方只能在自己的超时里放弃。
func Hang() error { return &Fault{Hang: true} }

// write 按协议把故障回给适配器。
func (f *Fault) write(w http.ResponseWriter, r *http.Request, protocol, model string, resp llm.Response) {
	switch {
	case f.Hang:
		select {
		case <-r.Context().Done():
		case <-time.After(hangLimit):
		}
		return
	case f.Cut:
		writeStream(w, protocol, model, resp, true)
		return
	}
	if f.RetryAfter > 0 {
		seconds := max(1, int((f.RetryAfter+time.Second-1)/time.Second))
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
	}
	writeJSON(w, f.Status, errorBody(protocol, f.Status, fmt.Sprintf("llmtest: 上游 %d", f.Status)))
}

// errorBody 按协议写错误体：适配器从 JSON 错误体里取上游的说明文字。Anthropic 把原因分类
// 写在 error.type 里，这里按状态码给对应的那一类；说明文字里不带任何字段名——适配器看到
// 400 里点名了输出上限或温度字段会当成参数级拒绝去改写重发，这里给的是普通故障。
func errorBody(protocol string, status int, message string) map[string]any {
	if protocol == llm.ProviderTypeAnthropicMessages {
		kind := "api_error"
		switch status {
		case http.StatusTooManyRequests:
			kind = "rate_limit_error"
		case http.StatusUnauthorized, http.StatusForbidden:
			kind = "authentication_error"
		case http.StatusServiceUnavailable, 529:
			kind = "overloaded_error"
		}
		return map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}}
	}
	return map[string]any{"error": map[string]any{"type": "server_error", "code": "llmtest", "message": message}}
}
