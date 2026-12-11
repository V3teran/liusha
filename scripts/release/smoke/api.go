package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"time"
)

// apiClient 是带会话的控制台客户端：一个 cookie 罐就是一个登录会话。
type apiClient struct {
	base string
	http *http.Client
}

func newAPIClient(base string) *apiClient {
	jar, _ := cookiejar.New(nil)
	// 单次请求给到一分钟：工具清单要现问沙盒，慢机器上要一会儿
	return &apiClient{base: base, http: &http.Client{Jar: jar, Timeout: time.Minute}}
}

// call 发一次请求，返回状态码与正文。body 非 nil 时按 JSON 发送。
func (c *apiClient) call(method, url string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	return resp.StatusCode, b, err
}

// getJSON 取一个接口并解出 JSON；状态码不是 200 即出错（带上正文开头）。
func (c *apiClient) getJSON(path string, out any) error {
	status, b, err := c.call(http.MethodGet, c.base+path, nil)
	if err != nil {
		return fmt.Errorf("请求 %s：%w", path, err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("%s 回 %d：%s", path, status, head(b))
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s 的响应不是预期的 JSON：%w", path, err)
	}
	return nil
}

func head(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// within 在 d 内反复尝试 try，直到它返回 nil；返回最后一次的结果。
func within(d time.Duration, try func() (string, error)) (string, error) {
	deadline := time.Now().Add(d)
	for {
		seen, err := try()
		if err == nil || time.Now().After(deadline) {
			return seen, err
		}
		time.Sleep(time.Second)
	}
}

func (c *apiClient) checkConsole() (string, error) {
	status, b, err := c.call(http.MethodGet, c.base+"/", nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("控制台首页回 %d", status)
	}
	if !bytes.Contains(b, []byte(`<div id="root"`)) {
		return "", errors.New("首页里没有前端的挂载点")
	}
	return "首页 200，带着前端", nil
}

func (c *apiClient) checkHealthz() (string, error) {
	var v struct {
		OK bool `json:"ok"`
	}
	if err := c.getJSON("/healthz", &v); err != nil {
		return "", err
	}
	if !v.OK {
		return "", errors.New("健康检查没有报 ok")
	}
	return "健康检查 ok", nil
}

func (c *apiClient) checkUnauthorized() (string, error) {
	status, _, err := c.call(http.MethodGet, c.base+"/api/tasks", nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusUnauthorized {
		return "", fmt.Errorf("未登录取任务清单回 %d，应为 401", status)
	}
	return "未登录取任务清单被拒（401）", nil
}

func (c *apiClient) login(password string) (string, error) {
	status, b, err := c.call(http.MethodPost, c.base+"/api/auth/login", map[string]string{"username": "admin", "password": password})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("登录回 %d：%s", status, head(b))
	}
	return "admin 登录成功", nil
}

func (c *apiClient) checkSession() (string, error) {
	var me struct {
		Username string `json:"username"`
	}
	if err := c.getJSON("/api/auth/me", &me); err != nil {
		return "", err
	}
	if me.Username != "admin" {
		return "", fmt.Errorf("会话属于「%s」", me.Username)
	}
	return "升级前的会话仍然有效", nil
}

func (c *apiClient) checkVersion(want string) (string, error) {
	var v struct {
		Version string `json:"version"`
	}
	if err := c.getJSON("/api/version", &v); err != nil {
		return "", err
	}
	if v.Version != want {
		return "", fmt.Errorf("接口报的是「%s」，应为「%s」", v.Version, want)
	}
	return v.Version, nil
}

type scenario struct {
	Code string `json:"code"`
	Body string `json:"body"`
}

func (c *apiClient) scenarios() ([]scenario, error) {
	var v struct {
		Scenarios []scenario `json:"scenarios"`
	}
	err := c.getJSON("/api/scenarios", &v)
	return v.Scenarios, err
}

func (c *apiClient) checkScenarios(want ...string) (string, error) {
	list, err := c.scenarios()
	if err != nil {
		return "", err
	}
	codes := make([]string, len(list))
	have := map[string]bool{}
	for i, s := range list {
		codes[i] = s.Code
		have[s.Code] = true
	}
	for _, w := range want {
		if !have[w] {
			return "", fmt.Errorf("场景清单里没有 %s：%v", w, codes)
		}
	}
	return fmt.Sprintf("共 %d 个场景：%v", len(list), codes), nil
}

func (c *apiClient) checkApprovalRules() (string, error) {
	var v struct {
		Rules []json.RawMessage `json:"rules"`
	}
	if err := c.getJSON("/api/approval-rules", &v); err != nil {
		return "", err
	}
	if len(v.Rules) == 0 {
		return "", errors.New("审批规则一条都没有")
	}
	return fmt.Sprintf("出厂审批规则 %d 条", len(v.Rules)), nil
}

// checkTools：可用性每次请求都现问沙盒，沙盒连不上时全部为空。
func (c *apiClient) checkTools() (string, error) {
	var v struct {
		Tools []struct {
			Kind         string          `json:"kind"`
			Availability json.RawMessage `json:"availability"`
		} `json:"tools"`
	}
	if err := c.getJSON("/api/tools", &v); err != nil {
		return "", err
	}
	known := 0
	for _, t := range v.Tools {
		if t.Kind == "cli" && len(t.Availability) > 0 && string(t.Availability) != "null" {
			known++
		}
	}
	if known == 0 {
		return "", errors.New("工具清单里没有一条带可用性（沙盒没接上）")
	}
	return fmt.Sprintf("工具清单 %d 条，沙盒已给出可用性的命令行工具 %d 条", len(v.Tools), known), nil
}

// checkProxyStatus：代理把自己的心跳写进 Redis，接口再读出来——在线即 api 与 proxy 两个进程都通到 Redis。
func (c *apiClient) checkProxyStatus() (string, error) {
	return within(30*time.Second, func() (string, error) {
		var v struct {
			State string `json:"state"`
		}
		if err := c.getJSON("/api/proxy", &v); err != nil {
			return "", err
		}
		if v.State != "online" {
			return "", fmt.Errorf("代理状态是「%s」", v.State)
		}
		return "代理在线（状态经 Redis 一写一读）", nil
	})
}

func (c *apiClient) createScenario() (string, error) {
	status, b, err := c.call(http.MethodPost, c.base+"/api/scenarios", map[string]string{
		"code": scenarioCode, "name": "升级冒烟用的场景", "description": "上一版建的，升级后应当还在", "body": scenarioBody,
	})
	if err != nil {
		return "", err
	}
	if status != http.StatusCreated {
		return "", fmt.Errorf("建场景回 %d：%s", status, head(b))
	}
	return "已建场景 " + scenarioCode, nil
}

// ---- 启停与其余组件 --------------------------------------------------------------------------

// start 启动当前的包并等到控制台就绪；程序自己退出了当场报出，不等满。
func (r *run) start() (string, error) {
	ep, err := r.pkg.endpoints(r.opts.portOffset)
	if err != nil {
		return "", err
	}
	r.starts++
	srv, err := launch(r.pkg.exe(), r.pkg.envFile(), r.work, r.starts)
	if err != nil {
		return "", err
	}
	r.server, r.ep, r.api = srv, ep, newAPIClient(ep.api)
	begin := time.Now()
	for time.Since(begin) < readyTimeout {
		if status, _, err := r.api.call(http.MethodGet, ep.api+"/healthz", nil); err == nil && status == http.StatusOK {
			return fmt.Sprintf("%d 秒后就绪", seconds(time.Since(begin))), nil
		}
		if why, gone := srv.exited(); gone {
			srv.kill()
			r.server = nil
			return "", fmt.Errorf("%s，没有等到就绪", why)
		}
		time.Sleep(time.Second)
	}
	return "", fmt.Errorf("等了 %s 仍未就绪", readyTimeout)
}

// stop 照部署方的做法停止，要求收尾后以退出码 0 结束。
func (r *run) stop() (string, error) {
	if r.server == nil {
		return "", errors.New("没有在运行的实例")
	}
	srv := r.server
	r.server = nil
	return srv.shutdown(stopTimeout)
}

func (r *run) login() (string, error) { return r.api.login(r.password) }

func (r *run) seedScenario() (string, error) { return r.api.createScenario() }

func (r *run) checkScenarioBody() (string, error) {
	list, err := r.api.scenarios()
	if err != nil {
		return "", err
	}
	for _, s := range list {
		if s.Code == scenarioCode {
			if s.Body != scenarioBody {
				return "", fmt.Errorf("场景 %s 的正文变成了「%s」", scenarioCode, s.Body)
			}
			return "场景 " + scenarioCode + " 的正文一字未变", nil
		}
	}
	return "", fmt.Errorf("场景清单里没有 %s", scenarioCode)
}

func (r *run) checkComponents() (string, error) {
	return within(30*time.Second, func() (string, error) {
		for name, base := range map[string]string{"runner": r.ep.runner, "沙盒": r.ep.sandbox} {
			status, _, err := r.api.call(http.MethodGet, base+"/healthz", nil)
			if err != nil {
				return "", fmt.Errorf("%s 的健康检查连不上：%w", name, err)
			}
			if status != http.StatusOK {
				return "", fmt.Errorf("%s 的健康检查回 %d", name, status)
			}
		}
		return "runner 与沙盒的健康检查都是 200", nil
	})
}

// checkProxyPort：指向代理自己的请求（不是经代理转发的）代理回 400，说明它在监听。不经代理发流量：
// 那会在攒批窗口之后自动建出一个代理捕获的任务。
func (r *run) checkProxyPort() (string, error) {
	return within(30*time.Second, func() (string, error) {
		status, _, err := r.api.call(http.MethodGet, r.ep.proxy+"/", nil)
		if err != nil {
			return "", fmt.Errorf("连不上代理：%w", err)
		}
		if status != http.StatusBadRequest {
			return "", fmt.Errorf("连代理回 %d，应为 400", status)
		}
		return "代理在监听（指向代理自己的请求回 400）", nil
	})
}

// seconds 向上取整到秒。
func seconds(d time.Duration) int { return int(math.Ceil(d.Seconds())) }
