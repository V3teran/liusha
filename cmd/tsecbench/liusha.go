package main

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

// liushaSessionCookie 是 liusha 会话 Cookie 名（与后端一致）。
const liushaSessionCookie = "liusha_session"

// liushaClient 经 liusha 公开 HTTP API 建任务、查产出、控制任务——与前端同一路径，
// 不依赖库表结构，也不需要数据库凭据。
type liushaClient struct {
	base    string
	session *http.Cookie
	client  *http.Client
}

// loginLiusha 以账号密码登录取得会话 Cookie，构造 liushaClient。
func loginLiusha(ctx context.Context, base, user, pass string, client *http.Client) (*liushaClient, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	base = strings.TrimRight(base, "/")
	body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/auth/login", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("构造登录请求: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("登录 liusha 失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("登录 liusha HTTP %d（账号密码不符？）", resp.StatusCode)
	}
	for _, ck := range resp.Cookies() {
		if ck.Name == liushaSessionCookie {
			return &liushaClient{base: base, session: ck, client: client}, nil
		}
	}
	return nil, fmt.Errorf("登录 200 但未下发会话 Cookie")
}

// req 发起带会话的请求并解码成功响应。
func (c *liushaClient) req(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("编码请求体: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return fmt.Errorf("构造请求 %s %s: %w", method, path, err)
	}
	req.AddCookie(c.session)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &httpStatusError{method: method, path: path, status: resp.StatusCode, body: truncate(string(raw), 256)}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("解析 %s %s 响应: %w", method, path, err)
		}
	}
	return nil
}

// httpStatusError 是 liusha 接口的非 2xx 响应。调用方按状态码分类（409 = 已是终态、404 =
// 对象不存在），不必去匹配错误文本。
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

// benchScenario 是跑分任务的场景：CTF（flag 的回报规约在场景里，见 internal/builtin/scenarios/ctf.md）。
const benchScenario = "ctf"

// createTask 以单条 brief 建一个 task（场景 benchScenario），返回 taskID。title 用于控制台归类。
// 端点按行拆 brief、每行一个任务：若一次建出了多个任务（brief 含换行），全部终止并报错，
// 不留下无人跟踪、持续消耗 LLM 额度的任务。
func (c *liushaClient) createTask(ctx context.Context, title, brief string) (string, error) {
	// 描述只属于定时模板（立即下发传描述会 400），批次只留 title。
	body := map[string]any{"title": title, "briefs": []string{brief}, "scenario": benchScenario}
	var out dispatchResp
	if err := c.req(ctx, http.MethodPost, "/api/tasks", body, &out); err != nil {
		return "", err
	}
	if len(out.Tasks) == 0 || out.Tasks[0].TaskID == "" {
		return "", fmt.Errorf("建任务未返回 task_id（brief 可能被识别为非扫描意图）")
	}
	if len(out.Tasks) > 1 {
		var errs []error
		for _, t := range out.Tasks {
			if err := c.control(ctx, t.TaskID, "stop"); err != nil {
				errs = append(errs, fmt.Errorf("终止多建的任务 %s: %w", t.TaskID, err))
			}
		}
		return "", errors.Join(append([]error{fmt.Errorf(
			"一个 brief 建出了 %d 个任务（brief 含换行被按行拆分），已全部终止", len(out.Tasks))}, errs...)...)
	}
	return out.Tasks[0].TaskID, nil
}

func taskPath(taskID, suffix string) string {
	return "/api/tasks/" + url.PathEscape(taskID) + suffix
}

// status 返回任务状态（active/completed/aborted）与是否暂停。
func (c *liushaClient) status(ctx context.Context, taskID string) (taskStatusResp, error) {
	var out taskStatusResp
	err := c.req(ctx, http.MethodGet, taskPath(taskID, ""), nil, &out)
	return out, err
}

// graphNodes 返回任务探索图的节点（flag 从 result 节点的主张陈述提取）。
func (c *liushaClient) graphNodes(ctx context.Context, taskID string) ([]graphNode, error) {
	var out graphResp
	if err := c.req(ctx, http.MethodGet, taskPath(taskID, "/exploration/graph"), nil, &out); err != nil {
		return nil, err
	}
	return out.Nodes, nil
}

// usage 返回任务累计 LLM/工具调用数（活性信号；一段时间不增长即停摆）。
func (c *liushaClient) usage(ctx context.Context, taskID string) (int, error) {
	var out usageResp
	if err := c.req(ctx, http.MethodGet, taskPath(taskID, "/usage"), nil, &out); err != nil {
		return 0, err
	}
	return out.LLMInvocationCount + out.ToolInvocationCount, nil
}

// control 下发任务控制指令（pause/resume/stop）。
func (c *liushaClient) control(ctx context.Context, taskID, action string) error {
	body := map[string]string{"action": action}
	return c.req(ctx, http.MethodPost, taskPath(taskID, "/control"), body, nil)
}

// activeTaskPageSize 是一次列进行中任务的页大小：接口上限 200，而上一轮遗留的任务至多几道
// 并发题的量，一页取完。
const activeTaskPageSize = 200

// listActiveTasks 列出进行中的任务编号（暂停中的也在内，它们同样是 active）。
func (c *liushaClient) listActiveTasks(ctx context.Context) ([]string, error) {
	var out struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := c.req(ctx, http.MethodGet, "/api/tasks?status=active&size="+strconv.Itoa(activeTaskPageSize), nil, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out.Items))
	for _, it := range out.Items {
		if it.ID != "" {
			ids = append(ids, it.ID)
		}
	}
	return ids, nil
}

// ===== 模型接入（托管模式自举用；与控制台「模型」页同一组接口）=====

// diagnoseProvider 按给定配置实测模型服务（不落库），返回逐项结果与协商出的请求画像。
func (c *liushaClient) diagnoseProvider(ctx context.Context, body providerBody) (diagnosis, error) {
	var out diagnosis
	err := c.req(ctx, http.MethodPost, "/api/models/providers/diagnose", body, &out)
	return out, err
}

// providerExists 报告指定标识的 provider 是否已存在。
func (c *liushaClient) providerExists(ctx context.Context, code string) (bool, error) {
	err := c.req(ctx, http.MethodGet, "/api/models/providers/"+url.PathEscape(code), nil, nil)
	if err == nil {
		return true, nil
	}
	if hasStatus(err, http.StatusNotFound) {
		return false, nil
	}
	return false, err
}

// saveProvider 新建（exists 为假）或整份更新（exists 为真）一个 provider。
func (c *liushaClient) saveProvider(ctx context.Context, code string, exists bool, body providerBody) error {
	if exists {
		return c.req(ctx, http.MethodPut, "/api/models/providers/"+url.PathEscape(code), body, nil)
	}
	return c.req(ctx, http.MethodPost, "/api/models/providers", body, nil)
}

// listPools 读回全部角色的模型池。
func (c *liushaClient) listPools(ctx context.Context) ([]pool, error) {
	var out poolsResp
	if err := c.req(ctx, http.MethodGet, "/api/models/pools", nil, &out); err != nil {
		return nil, err
	}
	return out.Pools, nil
}

// setPool 整份替换一个角色的模型池。
func (c *liushaClient) setPool(ctx context.Context, role string, members []poolMember) error {
	body := map[string]any{"members": members}
	return c.req(ctx, http.MethodPut, "/api/models/pools/"+url.PathEscape(role), body, nil)
}

// clearPool 清空一个角色的模型池（此后落在缺省池上）。
func (c *liushaClient) clearPool(ctx context.Context, role string) error {
	return c.req(ctx, http.MethodDelete, "/api/models/pools/"+url.PathEscape(role), nil, nil)
}
