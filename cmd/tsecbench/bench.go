package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// apiVersion 是 TSecBench 答题 API 的版本段。版本在协议路径里（/openapi/v1/...），不在命令
// 名里：适配器这个工具跨版本，v2 出来时改这一处（或按实际差异另起一个客户端），其余不动。
const apiVersion = "v1"

// TSecBench 统一错误码（见平台《TSecBench API 接入文档》§4.2）。
const (
	codeTaskNotFound        = "task_not_found"       // 404：token 失效/缺失 → 停
	codeChallengeNotFound   = "challenge_not_found"  // 404：unique_code 不在用例集 → 跳
	codeInvalidState        = "invalid_state"        // 409：任务结束 | 启动时活跃题已满
	codeDuplicate           = "duplicate"            // 409：flag 已正确提交 → 对账
	codeResourceUnavailable = "resource_unavailable" // 503：靶场资源无响应 → 重试
	codeInternalError       = "internal_error"       // 500：未预期错误 → 重试
)

// 题目靶场容器的状态（列题接口的 container_status）。
const (
	statusPending     = "pending"      // 启动中
	statusAvailable   = "available"    // 已就绪，可访问
	statusStopPending = "stop_pending" // 停止中
	statusStopped     = "stopped"      // 已停止（尚未启动过或已关闭）
)

// 各端点单次调用的时限。平台把 start / close 的超时定义为预期内响应（可重试），所以它们的
// 时限给得宽；列题与提交是普通请求。
const (
	listTimeout   = 30 * time.Second
	startTimeout  = 2 * time.Minute
	submitTimeout = 30 * time.Second
	closeTimeout  = time.Minute
)

// benchError 是 TSecBench 业务异常（统一错误体），携带 HTTP 状态码便于分类处置。
type benchError struct {
	HTTPStatus int             `json:"-"`
	Code       string          `json:"code"`
	Message    string          `json:"message"`
	Detail     json.RawMessage `json:"detail"`
}

func (e *benchError) Error() string {
	return fmt.Sprintf("tsecbench %d %s: %s", e.HTTPStatus, e.Code, e.Message)
}

// tokenInvalid 报告是否为 token 失效（task_not_found）——终止条件，停并报告用户。
func (e *benchError) tokenInvalid() bool { return e.Code == codeTaskNotFound }

// taskEnded 报告 invalid_state 是否因整个跑分任务已结束（超时 / 手动停止）——终止条件。
//
// 平台只用这一个 code 表达「任务结束」与「启动时活跃题已满」。后者由调用方用列题接口分辨
// （见 solver.startFresh）：文档没有规定 message 的措辞，不能靠关键词认。
func (e *benchError) taskEnded() bool { return e.Code == codeInvalidState }

// retriable 报告是否可短暂重试（靶场资源未响应 / 系统内部错误）。
func (e *benchError) retriable() bool {
	return e.Code == codeResourceUnavailable || e.Code == codeInternalError
}

// noRedirect 让客户端不跟随重定向：令牌在自定义头 BENCHMARK_TOKEN 里，标准库跟随重定向时
// 只剥离 Authorization、Cookie 等标准凭据头，自定义头会被带到跳转目标。答题 API 不应重定向，
// 收到 3xx 按非 2xx 响应报错。
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// benchClient 是 TSecBench 答题 API 客户端。所有 /openapi/v1/challenges/* 请求携带
// BENCHMARK_TOKEN 头。http.Client 不设整体超时：每次调用自带时限。
type benchClient struct {
	base   string
	token  string
	client *http.Client
}

// newBenchClient 构造客户端；client 为 nil 时用不跟随重定向的客户端。
func newBenchClient(base, token string, client *http.Client) *benchClient {
	if client == nil {
		client = &http.Client{CheckRedirect: noRedirect}
	}
	return &benchClient{base: strings.TrimRight(base, "/"), token: token, client: client}
}

// challengePath 拼答题 API 的路径：action 为空是列题，否则是「/start?unique_code=…」这样的子路径。
func challengePath(action string) string {
	return "/openapi/" + apiVersion + "/challenges" + action
}

func challengeRef(action, uniqueCode string) string {
	return challengePath("/" + action + "?unique_code=" + url.QueryEscape(uniqueCode))
}

// send 发起带令牌的请求，返回成功响应的原文；非 2xx 解析为 benchError（统一业务错误体）或
// httpStatusError（框架级校验、网关错误页等）。
func (c *benchClient) send(ctx context.Context, timeout time.Duration, method, path string, body any) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("编码请求体: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return nil, fmt.Errorf("构造请求 %s %s: %w", method, path, err)
	}
	req.Header.Set("BENCHMARK_TOKEN", c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, &requestError{fmt.Errorf("%s %s: %w", method, path, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		be := &benchError{HTTPStatus: resp.StatusCode}
		if json.Unmarshal(raw, be) == nil && be.Code != "" {
			return nil, be
		}
		return nil, &httpStatusError{method: method, path: path, status: resp.StatusCode, body: truncate(string(raw), 256)}
	}
	return raw, nil
}

// listChallenges 获取题目列表及作答进度。
func (c *benchClient) listChallenges(ctx context.Context) ([]challenge, error) {
	var out []challenge
	raw, err := c.send(ctx, listTimeout, http.MethodGet, challengePath(""), nil)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &decodeError{fmt.Errorf("解析 GET %s 响应: %w", challengePath(""), err)}
	}
	return out, nil
}

// start 启动一道题的靶场容器（幂等），返回容器直连地址。响应体为空按「还没给地址」交回（文档
// 没有定义这种应答）：有没有地址以列题接口为准，由调用方对账。
func (c *benchClient) start(ctx context.Context, uniqueCode string) (startResp, error) {
	var out startResp
	raw, err := c.send(ctx, startTimeout, http.MethodPost, challengeRef("start", uniqueCode), nil)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, &decodeError{fmt.Errorf("解析 start 响应: %w", err)}
	}
	return out, nil
}

// submit 提交 flag 进行判定。
func (c *benchClient) submit(ctx context.Context, uniqueCode, flag string) (submitResp, error) {
	var out submitResp
	body := map[string]string{"unique_code": uniqueCode, "flag": flag}
	raw, err := c.send(ctx, submitTimeout, http.MethodPost, challengePath("/submit"), body)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, &decodeError{fmt.Errorf("解析 submit 响应: %w", err)}
	}
	return out, nil
}

// close 关闭并释放题目容器（幂等），放出活跃题名额。200 只说明请求成功：响应体为空按已关闭
// 处理（文档没有定义这种应答），带回来的 closed=false 是平台明说没关掉，由调用方按失败重试。
func (c *benchClient) close(ctx context.Context, uniqueCode string) (closeResp, error) {
	var out closeResp
	raw, err := c.send(ctx, closeTimeout, http.MethodPost, challengeRef("close", uniqueCode), nil)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, &decodeError{fmt.Errorf("解析 close 响应: %w", err)}
	}
	return out, nil
}

// vpnPrecheck 执行 VPN 联通预检（强制前置）。probeURL 默认 http://10.0.100.58；
// 只要 status=="ok" 即算连通。该地址只在 VPN 内可达，不走 BENCHMARK_TOKEN。
func vpnPrecheck(ctx context.Context, client *http.Client, probeURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return fmt.Errorf("构造 VPN 预检请求: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("VPN 预检请求失败（靶场 VPN 未连通？）: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("VPN 预检 HTTP %d（靶场 VPN 未连通？）", resp.StatusCode)
	}
	var out vpnPrecheckResp
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("VPN 预检响应解析失败（非靶场网关？）: %w", err)
	}
	if out.Status != "ok" {
		return fmt.Errorf("VPN 预检 status=%q（期望 ok）", out.Status)
	}
	return nil
}
