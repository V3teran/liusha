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
	"sort"
	"strconv"
	"strings"
	"time"
)

// liushaSessionCookie 是 liusha 会话 Cookie 名（与后端一致）。
const liushaSessionCookie = "liusha_session"

const (
	// liushaCallTimeout 是一次常规调用的时限。
	liushaCallTimeout = 30 * time.Second
	// liushaDiagnoseTimeout 是模型实测的时限：服务端一次测试连接的预算是 90 秒（要协商地址与
	// 鉴权方式，再发对话与工具调用两次请求），客户端的时限必须比它长，否则必然客户端先超时。
	liushaDiagnoseTimeout = 120 * time.Second
)

// liushaClient 经 liusha 公开 HTTP API 建任务、查产出、控制任务——与前端同一路径，
// 不依赖库表结构，也不需要数据库凭据。http.Client 不设整体超时：每次调用自带时限，
// 不同端点的耗时差一个量级（模型实测可达一分半）。
type liushaClient struct {
	base    string
	session *http.Cookie
	client  *http.Client
}

// loginLiusha 以账号密码登录取得会话 Cookie，构造 liushaClient。连不上与 5xx 隔一会儿再试
// （至多 loginAttempts 次）：一场评测跑几小时，开场一次抖动不该让整场作废。账号密码不符
// （401）与限流（429）不重试——重试只会撞限流。
func loginLiusha(ctx context.Context, base, user, pass string, client *http.Client) (*liushaClient, error) {
	if client == nil {
		client = &http.Client{}
	}
	var err error
	for attempt := 1; attempt <= loginAttempts; attempt++ {
		var c *liushaClient
		if c, err = loginOnce(ctx, base, user, pass, client); err == nil {
			return c, nil
		}
		var se *httpStatusError
		transient := errors.As(err, &se) && se.status >= 500
		var re *requestError
		transient = transient || errors.As(err, &re)
		if !transient || attempt == loginAttempts {
			return nil, err
		}
		if werr := wait(ctx, loginRetryWait); werr != nil {
			return nil, err
		}
	}
	return nil, err
}

const loginAttempts = 3

// loginRetryWait 是登录重试的间隔；测试把它压到毫秒级。
var loginRetryWait = 2 * time.Second

// loginOnce 登录一次。
func loginOnce(ctx context.Context, base, user, pass string, client *http.Client) (*liushaClient, error) {
	ctx, cancel := context.WithTimeout(ctx, liushaCallTimeout)
	defer cancel()
	base = strings.TrimRight(base, "/")
	body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/auth/login", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("构造登录请求: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, &requestError{fmt.Errorf("登录 liusha 失败: %w", err)}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		hint := ""
		if resp.StatusCode == http.StatusUnauthorized {
			hint = "账号密码不符？"
		}
		return nil, &httpStatusError{method: http.MethodPost, path: "/api/auth/login",
			status: resp.StatusCode, body: hint + truncate(string(raw), 256)}
	}
	for _, ck := range resp.Cookies() {
		if ck.Name == liushaSessionCookie {
			return &liushaClient{base: base, session: ck, client: client}, nil
		}
	}
	return nil, fmt.Errorf("登录 200 但未下发会话 Cookie")
}

// req 发起带会话的请求并把成功响应解进 out（out 为 nil 时不解码）。
func (c *liushaClient) req(ctx context.Context, method, path string, body, out any) error {
	return c.reqWithin(ctx, liushaCallTimeout, method, path, body, out)
}

// reqWithin 是 req 的带时限版本：时限与上下文一起决定这次调用最久等多久。
func (c *liushaClient) reqWithin(ctx context.Context, timeout time.Duration, method, path string, body, out any) error {
	raw, err := c.send(ctx, timeout, method, path, body)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &decodeError{fmt.Errorf("解析 %s %s 响应: %w", method, path, err)}
	}
	return nil
}

// send 发起一次带会话的请求，返回成功响应的原文。
func (c *liushaClient) send(ctx context.Context, timeout time.Duration, method, path string, body any) ([]byte, error) {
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
	req.AddCookie(c.session)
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
		return nil, &httpStatusError{method: method, path: path, status: resp.StatusCode, body: truncate(string(raw), 256)}
	}
	return raw, nil
}

// benchScenario 是跑分任务的场景：CTF（flag 的回报规约在场景里，见 internal/builtin/scenarios/ctf.md）。
const benchScenario = "ctf"

// taskTitlePrefix 是适配器建的 liusha 批次名称的前缀（后面跟题目编号与本轮标识）。
const taskTitlePrefix = "TSecBench "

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
		return "", fmt.Errorf("建任务未返回 task_id")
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

// status 返回任务状态（active/completed/aborted）、结束原因、是否暂停与待批准条数。
func (c *liushaClient) status(ctx context.Context, taskID string) (taskStatusResp, error) {
	var out taskStatusResp
	err := c.req(ctx, http.MethodGet, taskPath(taskID, ""), nil, &out)
	return out, err
}

// run 返回任务当前存活的一轮 run（没有则为 nil）。
func (c *liushaClient) run(ctx context.Context, taskID string) (*runInfo, error) {
	var out struct {
		Run *runInfo `json:"run"`
	}
	err := c.req(ctx, http.MethodGet, taskPath(taskID, "/run"), nil, &out)
	return out.Run, err
}

// 漏洞台账的分页：接口每页上限 200；页数封顶防一个不认 page 参数的网关让这里翻不完。
const (
	findingPageSize = 200
	maxFindingPages = 50
)

// findings 读任务名下坐实的全部发现（漏洞台账），按顺序号升序。台账是坐实结果的交付物：
// 一行一条主张，行数少、每行就是主张陈述原文——flag 从这里提取。接口按顺序号倒序分页（最新
// 写入的在前），翻页期间新写入的行会把后面的行挤到下一页，所以按顺序号去重、读完后按顺序号
// 排好。
func (c *liushaClient) findings(ctx context.Context, taskID string) ([]findingRow, error) {
	var all []findingRow
	seen := make(map[int64]bool)
	for page := 1; page <= maxFindingPages; page++ {
		var out struct {
			Total    int          `json:"total"`
			Findings []findingRow `json:"findings"`
		}
		path := "/api/findings?task=" + url.QueryEscape(taskID) +
			"&size=" + strconv.Itoa(findingPageSize) + "&page=" + strconv.Itoa(page)
		if err := c.req(ctx, http.MethodGet, path, nil, &out); err != nil {
			return nil, err
		}
		for _, r := range out.Findings {
			if !seen[r.Seq] {
				seen[r.Seq] = true
				all = append(all, r)
			}
		}
		if len(out.Findings) < findingPageSize || len(all) >= out.Total {
			break
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	return all, nil
}

// control 下发任务控制指令（pause/resume/stop）。
func (c *liushaClient) control(ctx context.Context, taskID, action string) error {
	body := map[string]string{"action": action}
	return c.req(ctx, http.MethodPost, taskPath(taskID, "/control"), body, nil)
}

// activeTaskPageSize 是一次列进行中任务的页大小：接口上限 200，而上一轮遗留的任务至多几道
// 并发题的量，一页取完。
const activeTaskPageSize = 200

// taskRow 是 GET /api/tasks 列表行里调度所需的部分。
type taskRow struct {
	ID              string `json:"id"`
	AssignmentTitle string `json:"assignment_title"`
}

// activeTasks 列出进行中的任务（暂停中的也在内，它们同样是 active）；search 非空时只列目标或
// 批次名称含它的那些。
func (c *liushaClient) activeTasks(ctx context.Context, search string) ([]taskRow, error) {
	path := "/api/tasks?status=active&size=" + strconv.Itoa(activeTaskPageSize)
	if search != "" {
		path += "&search=" + url.QueryEscape(search)
	}
	var out struct {
		Items []taskRow `json:"items"`
	}
	if err := c.req(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// listActiveTasks 列出进行中的任务编号。
func (c *liushaClient) listActiveTasks(ctx context.Context) ([]string, error) {
	rows, err := c.activeTasks(ctx, "")
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.ID != "" {
			ids = append(ids, r.ID)
		}
	}
	return ids, nil
}

// tasksTitled 列出进行中、批次名称正是 title 的任务编号：建任务的结果不明（超时、响应读不全）
// 时用它找回可能已经建出来的任务。
func (c *liushaClient) tasksTitled(ctx context.Context, title string) ([]string, error) {
	rows, err := c.activeTasks(ctx, title)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.ID != "" && r.AssignmentTitle == title {
			ids = append(ids, r.ID)
		}
	}
	return ids, nil
}

// ===== 模型接入（托管模式自举用；与控制台「模型」页同一组接口）=====

// diagnoseProvider 按给定配置实测模型服务（不落库），返回逐项结果与协商出的请求画像。
func (c *liushaClient) diagnoseProvider(ctx context.Context, body providerBody) (diagnosis, error) {
	var out diagnosis
	err := c.reqWithin(ctx, liushaDiagnoseTimeout, http.MethodPost, "/api/models/providers/diagnose", body, &out)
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
