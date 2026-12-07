package httpreplay

import (
	"net/url"
	"slices"
	"strings"
)

// RequestTool 是发 HTTP 请求的工具名。复现配方里的请求与这个工具发出的请求是同一类操作：审批
// 规则对两者一视同仁，人对其中一个的决定也对另一个作数。
const RequestTool = "http_request"

// sessionHeaders 是携带登录会话的请求头：同一个请求换了会话还是同一个操作（重放会换上新鲜会话），
// 不计入操作。谁在做由身份（identity）表达。
var sessionHeaders = []string{"authorization", "cookie"}

// OperationFields 把一个 HTTP 请求整理成审批用的操作参数（registry.Operation 的 Fields）：方法
// 大写、缺省 GET；网址与正文解开百分号编码（最多三遍，防止编码过的写法躲过规则）；请求头按名字
// 排序写成「名字: 值」一行一个，会话头不计；空的参数不出现。
func OperationFields(method, rawURL string, headers map[string]string, body string) map[string]string {
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = "GET"
	}
	fields := map[string]string{"method": method, "url": unescape(strings.TrimSpace(rawURL))}
	var lines []string
	for k, v := range headers {
		name := strings.ToLower(strings.TrimSpace(k))
		if name == "" || slices.Contains(sessionHeaders, name) {
			continue
		}
		lines = append(lines, name+": "+strings.TrimSpace(v))
	}
	if len(lines) > 0 {
		slices.Sort(lines)
		fields["headers"] = strings.Join(lines, "\n")
	}
	if body != "" {
		fields["body"] = unescape(body)
	}
	return fields
}

// unescape 解开百分号编码，直到不再变化（至多三遍）；解不开的保留上一遍的结果。
func unescape(s string) string {
	for range 3 {
		next, err := url.QueryUnescape(s)
		if err != nil || next == s {
			break
		}
		s = next
	}
	return s
}
