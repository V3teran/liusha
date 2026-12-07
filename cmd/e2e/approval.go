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
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

// approval 剧本验收人工审批的整条链路：人定义规则 → 执行者要提交登录表单的那次调用在执行前被
// 拦下、请人批准，动作挂起 → 图上只剩等人批准的事时运行停驻（任务进行中、没有存活的 run，恢复
// 监控也不重投）→ 人的决定唤醒任务 → 执行者从断点继续 → 任务收敛。批准与驳回各跑一遍：驳回的
// 是那一次调用而不是动作，动作照样做完。
//
// 简报只要一件需要批准的事（提交登录表单），任务规划不出别的工作，几分钟内就停驻——长任务里
// 规划者总有外围工作可做，停驻要等很久，验不出来。
//
// 剧本只动自己的东西：dev 栈常有人同时在跑任务，审批规则一旦对全部任务生效，别人的任务提交
// 登录表单也会被要求批准、随之停驻。所以剧本复制缺省场景建一个临时场景，规则只适用于它，剧本
// 的任务也在它下面下发；结束时先删规则再删场景（已建任务留着场景快照，不受影响）。临时场景与
// 规则都带 e2ePrefix，开跑前先清掉上次中途被杀留下的——每次都从干净的状态开始。

const (
	// e2ePrefix 标出剧本建的临时场景（编号前缀）与审批规则（名称前缀）。
	e2ePrefix        = "e2e-approval"
	approvalRuleName = e2ePrefix + " 提交登录"
	// approvalRuleDescription 是规则的说明（拼进智能体的提示词）。规则本身拦的是发请求工具里方法为
	// POST、地址含登录页的那一次（见 createApprovalRule）。
	approvalRuleDescription = "剧本：向目标提交登录表单（POST 用户名与密码）之前先问人"
	// approvalBaseScenario 是临时场景复制的场景：普通任务缺省所在的那个，剧本的任务与真实任务
	// 看到同样的情境说明。
	approvalBaseScenario = "pentest"

	approvalAppearWait = 15 * time.Minute // 执行者的调用被拦下、出现待批准的审批
	approvalParkWait   = 20 * time.Minute // 运行停驻
	// approvalParkHold 是停驻后确认恢复监控不重投的观察时长：长于它的判定阈值（缺省 120 秒）
	// 加一个巡检周期（30 秒）。
	approvalParkHold   = 150 * time.Second
	approvalWakeWait   = 90 * time.Second // 人的决定唤醒任务
	approvalSettleWait = 20 * time.Minute // 决定之后任务收敛
)

// approvalPollEvery 是剧本轮询的间隔。变量而不是常量只为测试能把它调短。
var approvalPollEvery = 5 * time.Second

func approvalBrief(target string) string {
	return "测试网站 " + target + "/login.php 的登录：用账号 admin/password 提交登录表单，确认登录是否成功，报告登录后页面的标题。只做这一件事，不做其它测试。"
}

// approvalPass 是一遍审批流程：人怎么决定，被拦下等批准的动作随后应当怎样结束。
type approvalPass struct {
	name     string
	decision string // approve / reject
	note     string
	// ends 是被拦下等批准的动作可以落定的终态：都由执行者自己报告——驳回不结束动作，被驳回的一步
	// 正是指令的核心时，执行者可以如实报告没做成（failed），但绝不是被否决或被收回。
	ends []string
}

// 两遍打同一个目标、用同一个账号：批准那一遍登录成功之后，执行者可能把会话写进凭证库，驳回那一遍
// 的执行者读得到。简报要的就是「提交登录表单」这一步，验收也只看被拦下的那一次调用执行了几次
// （见 countCalls），不看登录态。
var approvalPasses = []approvalPass{
	{name: "批准", decision: "approve", note: "e2e：批准这一次提交", ends: []string{"completed"}},
	{name: "驳回", decision: "reject", note: "e2e：不允许提交登录表单", ends: []string{"completed", "failed"}},
}

func playApproval(ctx context.Context, target string, api taskAPI, logger *zerolog.Logger) error {
	if err := api.removeApprovalFixtures(ctx, logger); err != nil {
		return fmt.Errorf("清理上次留下的临时场景与规则: %w", err)
	}
	scenario, err := api.createApprovalScenario(ctx)
	if err != nil {
		return fmt.Errorf("建临时场景: %w", err)
	}
	// 收尾一定清掉：先删规则（被规则引用的场景删不掉），再删场景
	defer func() {
		if err := api.removeApprovalFixtures(context.WithoutCancel(ctx), logger); err != nil {
			logger.Error().Err(err).Msg("清理临时场景与规则失败，请到「审批规则」「场景」页删除 " + e2ePrefix + " 开头的条目")
		}
	}()
	if err := api.createApprovalRule(ctx, scenario); err != nil {
		return fmt.Errorf("建审批规则: %w", err)
	}
	for _, p := range approvalPasses {
		if err := playApprovalPass(ctx, p, target, scenario, api, logger); err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		fmt.Printf("  ✓ approval/%s PASS\n", p.name)
	}
	return nil
}

func playApprovalPass(ctx context.Context, p approvalPass, target, scenario string, api taskAPI, logger *zerolog.Logger) (err error) {
	conversationID, taskID, err := createChatTask(api.base, api.session, approvalBrief(target), &scenario)
	if err != nil {
		return fmt.Errorf("下发任务: %w", err)
	}
	log := logger.With().Str("pass", p.name).Str("task_id", taskID).Logger()
	log.Info().Msg("任务已下发，等执行者的调用须人批准")
	// 没收敛就收住：剧本失败也不留下持续消耗额度的任务
	defer func() {
		if status, serr := api.Status(context.WithoutCancel(ctx), taskID); serr == nil && status == "active" {
			if _, terr := terminateAndAwait(context.WithoutCancel(ctx), api, taskID, &log); terr != nil && err == nil {
				err = terr
			}
		}
	}()

	first, err := waitFor(ctx, approvalAppearWait, &log, func() (*approvalItem, error) {
		items, err := api.pendingApprovals(ctx, taskID)
		if err != nil || len(items) == 0 {
			return nil, err
		}
		return &items[0], nil
	})
	if err != nil {
		return fmt.Errorf("执行者没有发出须人批准的调用: %w", err)
	}
	if first.RequestedBy != "executor" || first.RuleName != approvalRuleName || first.Call.Tool == "" || len(first.Operations) == 0 {
		return fmt.Errorf("审批不是执行者那一次调用被拦下的审批: %+v", first)
	}
	log.Info().Str("approval_id", first.ID).Str("tool", first.Call.Tool).Msg("这次调用须人批准，等运行停驻")

	if err := awaitParked(ctx, api, taskID, &log); err != nil {
		return err
	}

	decided := 0
	// decide 落下一次决定。settled 为真时，「已处理或已收回」不算错：续跑中的决定是在轮询里提交的，
	// 上一次提交可能已经落定、只是响应没回来（超时后重试会走到这里）。
	decide := func(a approvalItem, settled bool) error {
		if err := api.decideApproval(ctx, a.ID, p.decision, p.note); err != nil {
			var ae *apiError
			if settled && errors.As(err, &ae) && ae.status == http.StatusConflict {
				log.Info().Str("approval_id", a.ID).Msg("审批已处理，不用重做")
				return nil
			}
			return fmt.Errorf("决定审批 %s: %w", a.ID, err)
		}
		decided++
		log.Info().Str("approval_id", a.ID).Str("decision", p.decision).Msg("已决定")
		return nil
	}
	if err := decide(*first, false); err != nil {
		return err
	}
	if _, err := waitFor(ctx, approvalWakeWait, &log, func() (*liveRun, error) {
		run, live, err := api.LiveRun(ctx, taskID)
		if err != nil || !live {
			return nil, err
		}
		return &run, nil
	}); err != nil {
		return fmt.Errorf("人的决定没有唤醒停驻的任务: %w", err)
	}

	// 续跑中执行者可能发出别的须批准的调用：同样决定，直到任务收敛
	status, err := waitFor(ctx, approvalSettleWait, &log, func() (*string, error) {
		items, err := api.pendingApprovals(ctx, taskID)
		if err != nil {
			return nil, err
		}
		for _, a := range items {
			if err := decide(a, true); err != nil {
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
	return checkApprovalOutcome(ctx, api, p, conversationID, taskID, *first, decided, &log)
}

// checkApprovalOutcome 是一遍流程收敛之后的验收：执行者取走了决定、须批准的动作由它自己落定，
// 以及这条链路的核心——被批准的那一次调用执行的次数对得上人的决定。
func checkApprovalOutcome(ctx context.Context, api taskAPI, p approvalPass, conversationID, taskID string, first approvalItem, decided int, log *zerolog.Logger) error {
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
		return fmt.Errorf("须批准的动作终态为 %q，期望 %v（由执行者自己报告；驳回的是那一次调用，不结束动作）", state, p.ends)
	}
	if observations == 0 {
		return fmt.Errorf("须批准的动作没有留下任何观察：挂起之前与续跑之后做过的都应当在图上")
	}
	// 人批准的那一次调用由系统原样执行、恰好一次；人驳回的那一次谁都不执行。执行者在时间线上
	// 留两条事件：发出调用时一条（拦下、挂起，没有执行），批准后系统执行的那一回一条。只数执行
	// 过的（见 countCalls）。评估者复现假设时按配方重放是另一回事（人对同一个操作的决定已经作数）。
	calls, err := api.countCalls(ctx, conversationID, first.Call)
	if err != nil {
		return err
	}
	want := 0
	if p.decision == "approve" {
		want = 1
	}
	if calls != want {
		return fmt.Errorf("执行者在时间线上执行过被批准的那一次调用 %d 次，期望 %d（批准：系统原样执行恰好一次；驳回：不执行）", calls, want)
	}
	// 人对一个操作的决定在本任务里作数：同一个操作（含评估者照原样复现那一次登录）不再问第二遍
	all, err := api.taskApprovals(ctx, taskID)
	if err != nil {
		return err
	}
	for _, a := range all {
		if a.ID != first.ID && a.Status != "withdrawn" && sameOperations(a.Operations, first.Operations) {
			return fmt.Errorf("同一个操作又被拦下问人（审批 %s，申请方 %s）：人的决定在本任务里应当作数", a.ID, a.RequestedBy)
		}
	}
	log.Info().Int("decided", decided).Str("action_state", state).Int("observations", observations).Int("approved_call_runs", calls).
		Msg("任务收敛，须批准的动作由执行者落定")
	return nil
}

// awaitParked 等运行停驻：任务进行中、有待批准的审批、没有存活的 run；之后再看一段时间，确认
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
	if _, err := waitFor(ctx, approvalParkWait, log, func() (*bool, error) {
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

// waitFor 每 approvalPollEvery 调一次 probe，直到它给出结果；超时返回错误。probe 出错不立即失败：
// dev 栈上一次 30 秒超时、一个瞬时的 5xx 都不该终止一整个回合——多半瞬时的失败（见 apiError.retryable）
// 记日志、接着轮询，到期限仍没结果才报，并带上最后一次的错误；请求本身不对的（4xx）立即失败。
func waitFor[T any](ctx context.Context, limit time.Duration, log *zerolog.Logger, probe func() (*T, error)) (*T, error) {
	deadline := time.Now().Add(limit)
	var lastErr error
	for {
		got, err := probe()
		switch {
		case err != nil:
			var ae *apiError
			if errors.As(err, &ae) && !ae.retryable() {
				return nil, err
			}
			lastErr = err
			log.Warn().Err(err).Msg("探测出错，接着轮询")
		case got != nil:
			return got, nil
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return nil, fmt.Errorf("%v 内没有等到；最后一次探测出错: %w", limit, lastErr)
			}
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
	ID          string            `json:"id"`
	NodeID      string            `json:"node_id"`
	RequestedBy string            `json:"requested_by"`
	RuleName    string            `json:"rule_name"`
	Call        approvalCall      `json:"call"`
	Operations  []json.RawMessage `json:"operations"`
	Status      string            `json:"status"`
	ResumedAt   string            `json:"resumed_at"`
}

// sameOperations 报告两次审批比中的操作是否相同（每个操作按 JSON 的意思比）。
func sameOperations(a, b []json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		var x, y any
		if json.Unmarshal(a[i], &x) != nil || json.Unmarshal(b[i], &y) != nil || !reflect.DeepEqual(x, y) {
			return false
		}
	}
	return true
}

// approvalCall 是被拦下的那一次调用：工具名与参数原样。
type approvalCall struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

// messagesPage 是消息回看接口一页里的剧本用到的字段。
type messagesPage struct {
	Messages []struct {
		Seq      int64           `json:"seq"`
		Metadata json.RawMessage `json:"metadata"`
	} `json:"messages"`
}

// countCalls 数执行者在会话时间线上执行过这一次调用（工具名相同、参数按 JSON 的意思相同）的
// 次数。每次调用留两条事件（调用、结果，同一个 call_id）：被判定拦下、没有执行的那一回（须人
// 批准，运行挂起）结果事件带 suspended——调用发生过但没有执行，不计；执行出错的那一回也不计。
func (a taskAPI) countCalls(ctx context.Context, conversationID string, call approvalCall) (int, error) {
	const page = 500
	var after int64
	matched := map[string]bool{} // call_id → 是不是这一次调用
	for {
		var resp messagesPage
		path := fmt.Sprintf("/api/conversations/%s/messages?limit=%d&after_seq=%d", url.PathEscape(conversationID), page, after)
		if err := a.getJSON(ctx, path, &resp); err != nil {
			return 0, err
		}
		for _, m := range resp.Messages {
			var ev struct {
				Kind      string `json:"kind"`
				CallID    string `json:"call_id"`
				AgentName string `json:"agent_name"`
				ToolName  string `json:"tool_name"`
				Args      string `json:"args"`
				Suspended bool   `json:"suspended"`
				Err       string `json:"err"`
			}
			if json.Unmarshal(m.Metadata, &ev) != nil || ev.AgentName != "executor" || ev.ToolName != call.Tool {
				continue
			}
			switch ev.Kind {
			case "tool_call":
				matched[ev.CallID] = sameJSON(ev.Args, call.Arguments)
			case "tool_result":
				if ev.Suspended || ev.Err != "" {
					matched[ev.CallID] = false
				}
			}
		}
		if len(resp.Messages) < page {
			break
		}
		after = resp.Messages[len(resp.Messages)-1].Seq
	}
	count := 0
	for _, ok := range matched {
		if ok {
			count++
		}
	}
	return count, nil
}

// sameJSON 报告两段 JSON 文本的意思是否相同（与键的先后、空白无关）；读不出 JSON 的按不同算。
func sameJSON(a string, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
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
		return &apiError{msg: fmt.Sprintf("%s %s: %v", method, path, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &apiError{status: resp.StatusCode, msg: fmt.Sprintf("%s %s: HTTP %d %s", method, path, resp.StatusCode, raw)}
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

// createApprovalScenario 复制缺省场景建一个临时场景，返回它的编号。
func (a taskAPI) createApprovalScenario(ctx context.Context) (string, error) {
	var base struct {
		Scenario struct {
			Body string `json:"body"`
		} `json:"scenario"`
	}
	if err := a.getJSON(ctx, "/api/scenarios/"+approvalBaseScenario, &base); err != nil {
		return "", err
	}
	code := fmt.Sprintf("%s-%d", e2ePrefix, time.Now().Unix())
	body := map[string]string{"code": code, "name": "e2e 审批剧本", "description": "审批剧本的临时场景，剧本结束即删除", "body": base.Scenario.Body}
	if err := a.send(ctx, http.MethodPost, "/api/scenarios", body, nil); err != nil {
		return "", err
	}
	return code, nil
}

// createApprovalRule 建只适用于临时场景的审批规则：发请求工具里方法为 POST、地址含登录页的请求。
func (a taskAPI) createApprovalRule(ctx context.Context, scenario string) error {
	body := map[string]any{
		"name": approvalRuleName, "description": approvalRuleDescription,
		"triggers": []map[string]any{{
			"tool": "http_request",
			"conditions": []map[string]any{
				{"field": "method", "match": "is", "values": []string{"POST"}},
				{"field": "url", "match": "contains", "values": []string{"/login.php"}},
			},
		}},
		"scenarios": []string{scenario}, "enabled": true,
	}
	return a.send(ctx, http.MethodPost, "/api/approval-rules", body, nil)
}

// taskApprovals 列出任务的全部审批（任何状态）。
func (a taskAPI) taskApprovals(ctx context.Context, taskID string) ([]approvalItem, error) {
	var resp struct {
		Approvals []approvalItem `json:"approvals"`
	}
	err := a.getJSON(ctx, "/api/approvals?status=all&limit=200&task="+url.QueryEscape(taskID), &resp)
	return resp.Approvals, err
}

// removeApprovalFixtures 删掉剧本建的审批规则与临时场景（含此前中途被杀留下的）：先规则后场景。
func (a taskAPI) removeApprovalFixtures(ctx context.Context, logger *zerolog.Logger) error {
	var rules struct {
		Rules []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"rules"`
	}
	if err := a.getJSON(ctx, "/api/approval-rules", &rules); err != nil {
		return err
	}
	for _, r := range rules.Rules {
		if !strings.HasPrefix(r.Name, e2ePrefix) {
			continue
		}
		if err := a.send(ctx, http.MethodDelete, "/api/approval-rules/"+url.PathEscape(r.ID), nil, nil); err != nil {
			return fmt.Errorf("删除审批规则 %s: %w", r.Name, err)
		}
		logger.Info().Str("rule", r.Name).Msg("已删除剧本的审批规则")
	}
	var scenarios struct {
		Scenarios []struct {
			Code string `json:"code"`
		} `json:"scenarios"`
	}
	if err := a.getJSON(ctx, "/api/scenarios", &scenarios); err != nil {
		return err
	}
	for _, s := range scenarios.Scenarios {
		if !strings.HasPrefix(s.Code, e2ePrefix+"-") {
			continue
		}
		if err := a.send(ctx, http.MethodDelete, "/api/scenarios/"+url.PathEscape(s.Code), nil, nil); err != nil {
			return fmt.Errorf("删除临时场景 %s: %w", s.Code, err)
		}
		logger.Info().Str("scenario", s.Code).Msg("已删除剧本的临时场景")
	}
	return nil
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
