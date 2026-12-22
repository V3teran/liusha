package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// taskAPI 经公开 API 观察任务（状态、探索图、当前 run 的存活心跳）：与前端同一路径，e2e 不依赖库表结构，
// 也不需要数据库凭据。
type taskAPI struct {
	base    string
	session *http.Cookie
}

// apiError 是一次接口调用的失败：status 是响应码，0 表示没拿到响应（超时、连接断开）。
// waitFor 据此区分值不值得再试（见 retryable）。
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

// retryable 报告这次失败是不是多半瞬时的：没拿到响应与 5xx 是；4xx 是请求本身不对（任务不存在、
// 参数非法、该做的已被别人做掉），等下去也不会变好。
func (e *apiError) retryable() bool { return e.status == 0 || e.status >= 500 }

// getJSON 带会话 GET base+path 并解码 JSON 响应。
func (a taskAPI) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+path, nil)
	if err != nil {
		return fmt.Errorf("构造请求 %s: %w", path, err)
	}
	req.AddCookie(a.session)
	resp, err := authClient.Do(req)
	if err != nil {
		return &apiError{msg: fmt.Sprintf("GET %s: %v", path, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &apiError{status: resp.StatusCode, msg: fmt.Sprintf("GET %s: HTTP %d %s", path, resp.StatusCode, body)}
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("解析 %s 响应: %w", path, err)
	}
	return nil
}

func taskPath(taskID, suffix string) string {
	return "/api/tasks/" + url.PathEscape(taskID) + suffix
}

// Status 返回任务状态（active / completed / aborted）。
func (a taskAPI) Status(ctx context.Context, taskID string) (string, error) {
	var t struct {
		Status string `json:"status"`
	}
	if err := a.getJSON(ctx, taskPath(taskID, ""), &t); err != nil {
		return "", err
	}
	return t.Status, nil
}

// GraphStats 按节点类型统计任务的探索图。
func (a taskAPI) GraphStats(ctx context.Context, taskID string) (GraphStats, error) {
	var g struct {
		Nodes []struct {
			Kind string `json:"kind"`
		} `json:"nodes"`
	}
	if err := a.getJSON(ctx, taskPath(taskID, "/exploration/graph"), &g); err != nil {
		return GraphStats{}, err
	}
	var s GraphStats
	for _, n := range g.Nodes {
		switch n.Kind {
		case "objective":
			s.Objectives++
		case "action":
			s.Actions++
		case "observation":
			s.Observations++
		case "result":
			s.Results++
		}
	}
	return s, nil
}

// liveRun 是任务当前存活的一轮 run。
type liveRun struct {
	Status      string    `json:"status"`
	HeartbeatAt time.Time `json:"heartbeat_at"` // 存活心跳：runner 运行恢复器判定它是否还在被推进的依据
}

// LiveRun 返回任务当前存活的一轮 run；没有存活的 run（已结束、暂停、两次重投之间）时 ok 为 false。
func (a taskAPI) LiveRun(ctx context.Context, taskID string) (run liveRun, ok bool, err error) {
	var resp struct {
		Run *liveRun `json:"run"`
	}
	if err := a.getJSON(ctx, taskPath(taskID, "/run"), &resp); err != nil {
		return liveRun{}, false, err
	}
	if resp.Run == nil {
		return liveRun{}, false, nil
	}
	return *resp.Run, true, nil
}
