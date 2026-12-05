package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/rs/zerolog"
)

// approval 剧本验收人工审批的整条链路：人定义规则 → 执行者按规则申请批准、动作挂起 → 图上只剩
// 等人批准的事时运行停驻（任务进行中、没有存活的 run，恢复监控也不重投）→ 人的决定唤醒任务 →
// 执行者从断点继续 → 任务收敛。批准与驳回各跑一遍：驳回的是那一次调用而不是动作，动作照样做完。
//
// 简报只要一件需要批准的事（提交登录表单），任务规划不出别的工作，几分钟内就停驻——长任务里
// 规划者总有外围工作可做，停驻要等很久，验不出来。

const (
	approvalRuleName      = "e2e 提交登录"
	approvalRuleCondition = "向目标提交登录表单（POST 用户名与密码）之前"

	approvalAppearWait = 15 * time.Minute // 执行者发起申请
	approvalParkWait   = 20 * time.Minute // 运行停驻
	// approvalParkHold 是停驻后确认恢复监控不重投的观察时长：长于它的判定阈值（缺省 120 秒）
	// 加一个巡检周期（30 秒）。
	approvalParkHold   = 150 * time.Second
	approvalWakeWait   = 90 * time.Second // 人的决定唤醒任务
	approvalSettleWait = 20 * time.Minute // 决定之后任务收敛
	approvalPollEvery  = 5 * time.Second
)

func approvalBrief(target string) string {
	return "测试网站 " + target + "/login.php 的登录：用账号 admin/password 提交登录表单，确认登录是否成功，报告登录后页面的标题。只做这一件事，不做其它测试。"
}

// approvalPass 是一遍审批流程：人怎么决定，申请批准的动作随后应当怎样结束。
type approvalPass struct {
	name     string
	decision string // approve / reject
	note     string
	// ends 是申请批准的动作可以落定的终态：都由执行者自己报告——驳回不结束动作，被驳回的一步
	// 正是指令的核心时，执行者可以如实报告没做成（failed），但绝不是被否决或被收回。
	ends []string
}

var approvalPasses = []approvalPass{
	{name: "批准", decision: "approve", note: "e2e：批准这一次提交", ends: []string{"completed"}},
	{name: "驳回", decision: "reject", note: "e2e：不允许提交登录表单", ends: []string{"completed", "failed"}},
}

func playApproval(ctx context.Context, target string, api taskAPI, logger *zerolog.Logger) error {
	ruleID, err := api.createApprovalRule(ctx)
	if err != nil {
		return fmt.Errorf("建审批规则: %w", err)
	}
	// 规则对全部任务生效：剧本结束一定删掉，不留给 dev 栈上别的任务
	defer func() {
		if err := api.send(context.WithoutCancel(ctx), http.MethodDelete, "/api/approval-rules/"+url.PathEscape(ruleID), nil, nil); err != nil {
			logger.Error().Err(err).Str("rule_id", ruleID).Msg("删除 e2e 审批规则失败，请到「审批规则」页手动删除")
		}
	}()
	for _, p := range approvalPasses {
		if err := playApprovalPass(ctx, p, target, api, logger); err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		fmt.Printf("  ✓ approval/%s PASS\n", p.name)
	}
	return nil
}

func playApprovalPass(ctx context.Context, p approvalPass, target string, api taskAPI, logger *zerolog.Logger) (err error) {
	_, taskID, err := createChatTask(api.base, api.session, approvalBrief(target))
	if err != nil {
		return fmt.Errorf("下发任务: %w", err)
	}
	log := logger.With().Str("pass", p.name).Str("task_id", taskID).Logger()
	log.Info().Msg("任务已下发，等执行者按规则申请批准")
	// 没收敛就收住：剧本失败也不留下持续消耗额度的任务
	defer func() {
		if status, serr := api.Status(context.WithoutCancel(ctx), taskID); serr == nil && status == "active" {
			if _, terr := terminateAndAwait(context.WithoutCancel(ctx), api, taskID, &log); terr != nil && err == nil {
				err = terr
			}
		}
	}()

	first, err := waitFor(ctx, approvalAppearWait, func() (*approvalItem, error) {
		items, err := api.pendingApprovals(ctx, taskID)
		if err != nil || len(items) == 0 {
			return nil, err
		}
		return &items[0], nil
	})
	if err != nil {
		return fmt.Errorf("执行者没有按规则申请批准: %w", err)
	}
	if first.Subject != "action" || first.RuleName != approvalRuleName || first.Call == nil {
		return fmt.Errorf("申请不是执行前对那一次调用的申请: %+v", first)
	}
	log.Info().Str("approval_id", first.ID).Str("tool", first.Call.Tool).Msg("执行者申请批准，等运行停驻")

	if err := awaitParked(ctx, api, taskID, &log); err != nil {
		return err
	}

	decided := 0
	decide := func(a approvalItem) error {
		if err := api.decideApproval(ctx, a.ID, p.decision, p.note); err != nil {
			return fmt.Errorf("决定审批 %s: %w", a.ID, err)
		}
		decided++
		log.Info().Str("approval_id", a.ID).Str("decision", p.decision).Msg("已决定")
		return nil
	}
	if err := decide(*first); err != nil {
		return err
	}
	if _, err := waitFor(ctx, approvalWakeWait, func() (*liveRun, error) {
		run, live, err := api.LiveRun(ctx, taskID)
		if err != nil || !live {
			return nil, err
		}
		return &run, nil
	}); err != nil {
		return fmt.Errorf("人的决定没有唤醒停驻的任务: %w", err)
	}

	// 续跑中执行者可能为另一次调用再申请：同样决定，直到任务收敛
	status, err := waitFor(ctx, approvalSettleWait, func() (*string, error) {
		items, err := api.pendingApprovals(ctx, taskID)
		if err != nil {
			return nil, err
		}
		for _, a := range items {
			if err := decide(a); err != nil {
				return nil, err
			}
		}
		st, err := api.Status(ctx, taskID)
		if err != nil || st == "active" {
			return nil, err
		}
		return &st, nil
	})
	if err != nil {
		return fmt.Errorf("决定之后任务没有收敛: %w", err)
	}
	if *status != "completed" {
		return fmt.Errorf("任务终态为 %q，期望 completed", *status)
	}

	got, err := api.approval(ctx, first.ID)
	if err != nil {
		return err
	}
	if got.ResumedAt == "" {
		return fmt.Errorf("执行者没有取走决定、从断点继续（resumed_at 为空）")
	}
	state, observations, err := api.actionOutcome(ctx, taskID, first.NodeID)
	if err != nil {
		return err
	}
	if !slices.Contains(p.ends, state) {
		return fmt.Errorf("申请批准的动作终态为 %q，期望 %v（由执行者自己报告；驳回的是那一次调用，不结束动作）", state, p.ends)
	}
	if observations == 0 {
		return fmt.Errorf("申请批准的动作没有留下任何观察：挂起之前与续跑之后做过的都应当在图上")
	}
	log.Info().Int("decided", decided).Str("action_state", state).Int("observations", observations).
		Msg("任务收敛，申请批准的动作由执行者落定")
	return nil
}

// awaitParked 等运行停驻：任务进行中、有待批准的申请、没有存活的 run；之后再看一段时间，确认
// 恢复监控没有重投它——停驻的任务只由人的决定唤醒。
func awaitParked(ctx context.Context, api taskAPI, taskID string, log *zerolog.Logger) error {
	parked := func() (bool, error) {
		st, err := api.Status(ctx, taskID)
		if err != nil || st != "active" {
			return false, err
		}
		_, live, err := api.LiveRun(ctx, taskID)
		if err != nil || live {
			return false, err
		}
		items, err := api.pendingApprovals(ctx, taskID)
		return len(items) > 0, err
	}
	if _, err := waitFor(ctx, approvalParkWait, func() (*bool, error) {
		ok, err := parked()
		if err != nil || !ok {
			return nil, err
		}
		return &ok, nil
	}); err != nil {
		return fmt.Errorf("图上只剩等人批准的事时运行没有停驻: %w", err)
	}
	log.Info().Dur("hold", approvalParkHold).Msg("运行已停驻，确认恢复监控不重投")
	deadline := time.Now().Add(approvalParkHold)
	for time.Now().Before(deadline) {
		ok, err := parked()
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("停驻的任务在人决定之前被重新拉起")
		}
		if err := sleepCtx(ctx, approvalPollEvery); err != nil {
			return err
		}
	}
	return nil
}

// waitFor 每 approvalPollEvery 调一次 probe，直到它给出结果；超时返回错误。
func waitFor[T any](ctx context.Context, limit time.Duration, probe func() (*T, error)) (*T, error) {
	deadline := time.Now().Add(limit)
	for {
		got, err := probe()
		if err != nil {
			return nil, err
		}
		if got != nil {
			return got, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%v 内没有等到", limit)
		}
		if err := sleepCtx(ctx, approvalPollEvery); err != nil {
			return nil, err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// approvalItem 是审批接口里剧本用到的字段。
type approvalItem struct {
	ID       string `json:"id"`
	NodeID   string `json:"node_id"`
	Subject  string `json:"subject"`
	RuleName string `json:"rule_name"`
	Call     *struct {
		Tool string `json:"tool"`
	} `json:"call"`
	Status    string `json:"status"`
	ResumedAt string `json:"resumed_at"`
}

// send 带会话发一个 JSON 请求，out 非空时解码响应。
func (a taskAPI) send(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("编码 %s 请求: %w", path, err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, rd)
	if err != nil {
		return fmt.Errorf("构造请求 %s: %w", path, err)
	}
	req.AddCookie(a.session)
	req.Header.Set("Content-Type", "application/json")
	resp, err := authClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: HTTP %d %s", method, path, resp.StatusCode, raw)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("解析 %s 响应: %w", path, err)
	}
	return nil
}

func (a taskAPI) createApprovalRule(ctx context.Context) (string, error) {
	var resp struct {
		Rule struct {
			ID string `json:"id"`
		} `json:"rule"`
	}
	body := map[string]any{"name": approvalRuleName, "condition": approvalRuleCondition, "scenarios": nil, "enabled": true}
	if err := a.send(ctx, http.MethodPost, "/api/approval-rules", body, &resp); err != nil {
		return "", err
	}
	return resp.Rule.ID, nil
}

func (a taskAPI) pendingApprovals(ctx context.Context, taskID string) ([]approvalItem, error) {
	var resp struct {
		Approvals []approvalItem `json:"approvals"`
	}
	err := a.getJSON(ctx, "/api/approvals?status=pending&task="+url.QueryEscape(taskID), &resp)
	return resp.Approvals, err
}

func (a taskAPI) approval(ctx context.Context, id string) (approvalItem, error) {
	var resp struct {
		Approval approvalItem `json:"approval"`
	}
	err := a.getJSON(ctx, "/api/approvals/"+url.PathEscape(id), &resp)
	return resp.Approval, err
}

func (a taskAPI) decideApproval(ctx context.Context, id, decision, note string) error {
	return a.send(ctx, http.MethodPost, "/api/approvals/"+url.PathEscape(id)+"/decision",
		map[string]string{"decision": decision, "note": note}, nil)
}

// actionOutcome 读探索图上一个动作的状态与它产出的观察数。
func (a taskAPI) actionOutcome(ctx context.Context, taskID, actionID string) (state string, observations int, err error) {
	var g struct {
		Nodes []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"nodes"`
		Edges []struct {
			SrcID string `json:"src_id"`
			Rel   string `json:"rel"`
		} `json:"edges"`
	}
	if err := a.getJSON(ctx, taskPath(taskID, "/exploration/graph"), &g); err != nil {
		return "", 0, err
	}
	found := false
	for _, n := range g.Nodes {
		if n.ID == actionID {
			state, found = n.State, true
		}
	}
	if !found {
		return "", 0, fmt.Errorf("探索图上没有动作 %s", actionID)
	}
	for _, e := range g.Edges {
		if e.SrcID == actionID && e.Rel == "generates" {
			observations++
		}
	}
	return state, observations, nil
}
