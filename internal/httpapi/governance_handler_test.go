package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/task"
)

const approvalID = "44444444-4444-4444-8444-444444444444"

// fakeApprovals 是 ApprovalsAPI 的替身：只认 approvalID。
type fakeApprovals struct{ filter approval.Filter }

func (f *fakeApprovals) List(_ context.Context, flt approval.Filter) ([]approval.Item, int, error) {
	f.filter = flt
	return []approval.Item{}, 0, nil
}

func (f *fakeApprovals) Get(_ context.Context, id string) (approval.Item, error) {
	if id != approvalID {
		return approval.Item{}, approval.ErrNotFound
	}
	return approval.Item{Request: approval.Request{ID: id, TaskID: steerTask}}, nil
}

func (f *fakeApprovals) CountPending(context.Context) (int, error) { return 3, nil }

// fakeGovernance 是 GovernanceAPI 的替身：err 非空时决定返回它；记录最后一次决定。
type fakeGovernance struct {
	err     error
	approve bool
	veto    bool
	note    string
}

func (f *fakeGovernance) DecideApproval(_ context.Context, taskID, id string, d approval.Decision) (approval.Request, error) {
	if f.err != nil {
		return approval.Request{}, f.err
	}
	if err := d.Validate(approval.Request{RequestedBy: approval.RequestedByExecutor}); err != nil {
		return approval.Request{}, err
	}
	if !d.Approve && d.Note == "" {
		return approval.Request{}, approval.ErrNoteRequired
	}
	f.approve, f.veto, f.note = d.Approve, d.VetoAction, d.Note
	return approval.Request{ID: id, TaskID: taskID, Status: approval.StatusApproved, DecidedBy: &d.By}, nil
}

func (f *fakeGovernance) UpdateBatchConstraints(context.Context, string, string) error {
	if f.err != nil {
		return f.err
	}
	return nil
}

func TestDecideApprovalHandler(t *testing.T) {
	cases := []struct {
		name string
		id   string
		body any
		err  error
		want int
	}{
		{"决定写错", approvalID, map[string]any{"decision": "maybe"}, nil, http.StatusBadRequest},
		{"驳回没写理由", approvalID, map[string]any{"decision": "reject"}, nil, http.StatusBadRequest},
		{"审批不存在", missingID, map[string]any{"decision": "approve"}, nil, http.StatusNotFound},
		{"已处理或已收回", approvalID, map[string]any{"decision": "approve"}, approval.ErrSettled, http.StatusConflict},
		{"任务已结束", approvalID, map[string]any{"decision": "approve"}, task.ErrNotActive, http.StatusConflict},
		{"用在不适用的地方", approvalID, map[string]any{"decision": "reject", "note": "x"}, approval.ErrVetoNotAllowed, http.StatusBadRequest},
		{"批准", approvalID, map[string]any{"decision": "approve", "note": "只改这一条"}, nil, http.StatusOK},
		{"驳回", approvalID, map[string]any{"decision": "reject", "note": "不允许"}, nil, http.StatusOK},
		{"连动作一起否决", approvalID, map[string]any{"decision": "reject", "note": "这个动作不要做", "veto_action": true}, nil, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gov := &fakeGovernance{err: tc.err}
			srv := newTestServer(t, Deps{Approvals: &fakeApprovals{}, Governance: gov})
			defer srv.Close()
			code, body := doJSON(t, "POST", srv.URL+"/api/approvals/"+tc.id+"/decision", tc.body)
			if code != tc.want {
				t.Fatalf("want %d got %d (%v)", tc.want, code, body)
			}
		})
	}
}

// 请求体里的 veto_action 原样交给后端：批准时不许带（后端拒绝），驳回时带上。
func TestDecideApprovalHandler_VetoActionPassesThrough(t *testing.T) {
	gov := &fakeGovernance{}
	srv := newTestServer(t, Deps{Approvals: &fakeApprovals{}, Governance: gov})
	defer srv.Close()
	code, _ := doJSON(t, "POST", srv.URL+"/api/approvals/"+approvalID+"/decision",
		map[string]any{"decision": "approve", "veto_action": true})
	if code != http.StatusBadRequest || gov.approve {
		t.Fatalf("批准时连动作一起否决应 400 且不落决定: %d %+v", code, gov)
	}
	code, _ = doJSON(t, "POST", srv.URL+"/api/approvals/"+approvalID+"/decision",
		map[string]any{"decision": "reject", "note": "整个动作都不要做", "veto_action": true})
	if code != http.StatusOK || gov.veto != true || gov.approve || gov.note != "整个动作都不要做" {
		t.Fatalf("驳回时连动作一起否决应原样交到后端: %d %+v", code, gov)
	}
}

// 收件箱缺省只列要人批准的；status 只认 pending / all，task 须是合法的任务 ID。
func TestListApprovalsHandler(t *testing.T) {
	fake := &fakeApprovals{}
	srv := newTestServer(t, Deps{Approvals: fake})
	defer srv.Close()
	if code, _ := doJSON(t, "GET", srv.URL+"/api/approvals", nil); code != http.StatusOK || !fake.filter.Pending {
		t.Fatalf("缺省应只列要人批准的: %d %+v", code, fake.filter)
	}
	if code, _ := doJSON(t, "GET", srv.URL+"/api/approvals?status=all&task="+steerTask, nil); code != http.StatusOK || fake.filter.Pending || fake.filter.TaskID != steerTask {
		t.Fatalf("status=all 应列全部并按任务筛: %d %+v", code, fake.filter)
	}
	for _, q := range []string{"?status=done", "?task=x", "?limit=0"} {
		if code, _ := doJSON(t, "GET", srv.URL+"/api/approvals"+q, nil); code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，得 %d", q, code)
		}
	}
	if code, body := doJSON(t, "GET", srv.URL+"/api/approvals/count", nil); code != http.StatusOK || body["pending"] != float64(3) {
		t.Fatalf("计数: %d %v", code, body)
	}
}

// fakeConstraints 是 ConstraintsAPI 的替身：内容按真实实现校验。
type fakeConstraints struct{}

func (fakeConstraints) StandingConstraints(context.Context) ([]constraint.Standing, error) {
	return []constraint.Standing{}, nil
}

func (fakeConstraints) CreateStandingConstraint(_ context.Context, body string, enabled bool) (constraint.Standing, error) {
	body, err := constraint.NormalizeStanding(body)
	return constraint.Standing{ID: approvalID, Code: "C1", Body: body, Enabled: enabled}, err
}

func (fakeConstraints) UpdateStandingConstraint(_ context.Context, id, body string, enabled bool) (constraint.Standing, error) {
	if id == missingID {
		return constraint.Standing{}, constraint.ErrNotFound
	}
	return constraint.Standing{ID: id, Code: "C1", Body: body, Enabled: enabled}, nil
}

func (fakeConstraints) DeleteStandingConstraint(_ context.Context, id string) (constraint.Standing, error) {
	if id == missingID {
		return constraint.Standing{}, constraint.ErrNotFound
	}
	return constraint.Standing{ID: id, Code: "C1", Body: "不得删除数据", Enabled: true}, nil
}

func TestConstraintHandlers(t *testing.T) {
	srv := newTestServer(t, Deps{Constraints: fakeConstraints{}})
	defer srv.Close()
	if code, _ := doJSON(t, "POST", srv.URL+"/api/constraints", map[string]any{"body": " "}); code != http.StatusBadRequest {
		t.Fatalf("空约束应 400，得 %d", code)
	}
	code, body := doJSON(t, "POST", srv.URL+"/api/constraints", map[string]any{"body": "不得删除数据"})
	if code != http.StatusCreated {
		t.Fatalf("新建应 201，得 %d %v", code, body)
	}
	if c := body["constraint"].(map[string]any); c["enabled"] != true || c["code"] != "C1" {
		t.Fatalf("不给 enabled 时缺省启用: %v", c)
	}
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/constraints/"+missingID, map[string]any{"body": "x", "enabled": true}); code != http.StatusNotFound {
		t.Fatalf("修改不存在的约束应 404，得 %d", code)
	}
}

// rulesCatalog 是测试用的工具目录。
var rulesCatalog = []registry.OperationSpec{
	{Tool: "http_request", Fields: []registry.OperationField{{Name: "method", Values: []string{"GET", "POST", "DELETE"}}, {Name: "url"}}},
	{Tool: "command_run", Fields: []registry.OperationField{{Name: "command"}}},
}

// fakeRules 是 ApprovalRulesAPI 的替身：内容按真实实现对照工具目录校验，记下最后一次写入的入参
// （归一之后的），保存结果带着入参。deletedRuleID 是唯一一条被删除、可恢复的出厂规则；删除别的
// 规则当作删掉一条自建的「写操作」。
type fakeRules struct {
	last     approval.RuleDraft
	restored string
	batchIDs []string
	batchOp  string // enable / disable / delete
}

const deletedRuleID = "55555555-5555-4555-8555-555555555555"

func (f *fakeRules) ApprovalRules(context.Context) ([]approval.Rule, error) {
	return []approval.Rule{{ID: deletedRuleID, Code: "H1", Name: "删库删表", Builtin: true, Deleted: true,
		Triggers: []approval.Trigger{{Conditions: []approval.Condition{{Match: approval.MatchRegex, Values: []string{"(?i)drop"}}}}}}}, nil
}

func (f *fakeRules) OperationCatalog() []registry.OperationSpec { return rulesCatalog }

func (f *fakeRules) rule(id string, d approval.RuleDraft) (approval.Rule, error) {
	d, err := d.Normalize(rulesCatalog)
	if err != nil {
		return approval.Rule{}, err
	}
	f.last = d
	return approval.Rule{ID: id, Code: "H2", Name: d.Name, Description: d.Description, Triggers: d.Triggers,
		Scenarios: d.Scenarios, Enabled: d.Enabled}, nil
}

func (f *fakeRules) CreateApprovalRule(_ context.Context, d approval.RuleDraft) (approval.Rule, error) {
	return f.rule(approvalID, d)
}

func (f *fakeRules) UpdateApprovalRule(_ context.Context, id string, d approval.RuleDraft) (approval.Rule, error) {
	if id == missingID {
		return approval.Rule{}, approval.ErrRuleNotFound
	}
	return f.rule(id, d)
}

func (f *fakeRules) DeleteApprovalRule(_ context.Context, id string) (approval.Rule, error) {
	if id == missingID {
		return approval.Rule{}, approval.ErrRuleNotFound
	}
	return approval.Rule{ID: id, Code: "H2", Name: "写操作", Enabled: true}, nil
}

func (f *fakeRules) RestoreApprovalRule(_ context.Context, id string) (approval.Rule, error) {
	if id != deletedRuleID {
		return approval.Rule{}, approval.ErrRuleNotFound
	}
	f.restored = id
	return approval.Rule{ID: id, Code: "H1", Name: "删库删表", Builtin: true}, nil
}

// 批量启用时第一条点名 tooLongID 视为超出合计上限（真实实现按改完之后的样子核对）。
const tooLongID = "66666666-6666-4666-8666-666666666666"

func (f *fakeRules) SetApprovalRulesEnabled(_ context.Context, ids []string, enabled bool) ([]approval.Rule, error) {
	if enabled && ids[0] == tooLongID {
		return nil, approval.ErrInvalid
	}
	f.batchIDs, f.batchOp = ids, map[bool]string{true: "enable", false: "disable"}[enabled]
	out := make([]approval.Rule, 0, len(ids))
	for _, id := range ids {
		out = append(out, approval.Rule{ID: id, Code: "H2", Name: "写操作", Enabled: enabled})
	}
	return out, nil
}

func (f *fakeRules) DeleteApprovalRules(_ context.Context, ids []string) ([]approval.Rule, error) {
	f.batchIDs, f.batchOp = ids, "delete"
	out := make([]approval.Rule, 0, len(ids))
	for _, id := range ids {
		out = append(out, approval.Rule{ID: id, Code: "H2", Name: "写操作", Enabled: true})
	}
	return out, nil
}

// 批量操作：ids 与 action 都要合法；启用超出合计上限 400、一条不改；成功返回实际改动的条数。
func TestBatchApprovalRulesHandler(t *testing.T) {
	rules := &fakeRules{}
	srv := newTestServer(t, Deps{ApprovalRules: rules})
	defer srv.Close()
	url := srv.URL + "/api/approval-rules/batch"

	for _, op := range []string{"enable", "disable", "delete"} {
		code, resp := doJSON(t, "POST", url, map[string]any{"ids": []any{approvalID, deletedRuleID}, "action": op})
		if code != http.StatusOK || resp["affected"] != float64(2) || rules.batchOp != op || len(rules.batchIDs) != 2 {
			t.Fatalf("%s: %d %v %+v", op, code, resp, rules)
		}
	}
	for name, bad := range map[string]map[string]any{
		"没有 ids":    {"action": "enable"},
		"ids 不合法":   {"ids": []any{"x"}, "action": "enable"},
		"action 未知": {"ids": []any{approvalID}, "action": "toggle"},
	} {
		if code, resp := doJSON(t, "POST", url, bad); code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，得 %d %v", name, code, resp)
		}
	}
	if code, resp := doJSON(t, "POST", url, map[string]any{"ids": []any{tooLongID}, "action": "enable"}); code != http.StatusBadRequest {
		t.Fatalf("超出合计上限应 400，得 %d %v", code, resp)
	}
}

// 修改是整体替换：约束与规则的修改都必须带上 enabled——漏了若按缺省（启用）算，一次只改正文的
// 修改会把一条停用的约束或规则悄悄重新启用，管控被无声地放宽。新建时不给才是缺省启用。
func TestUpdateRequiresEnabled(t *testing.T) {
	rules := &fakeRules{}
	srv := newTestServer(t, Deps{Constraints: fakeConstraints{}, ApprovalRules: rules})
	defer srv.Close()

	body := map[string]any{"body": "只改正文", "name": "写操作", "description": "改数据之前",
		"triggers": []any{map[string]any{"tool": "command_run"}}}
	for _, path := range []string{"/api/constraints/" + approvalID, "/api/approval-rules/" + approvalID} {
		code, resp := doJSON(t, "PUT", srv.URL+path, body)
		if code != http.StatusBadRequest {
			t.Fatalf("修改不带 enabled 应 400：%s 得 %d %v", path, code, resp)
		}
	}
	body["enabled"] = false
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/approval-rules/"+approvalID, body); code != http.StatusOK || rules.last.Enabled {
		t.Fatalf("修改带上的 enabled 照它算: %d %+v", code, rules.last)
	}
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/approval-rules/"+missingID, body); code != http.StatusNotFound {
		t.Fatalf("修改不存在的规则应 404，得 %d", code)
	}
}

// 规则的请求体是名称、说明、触发条件、适用场景与启停：触发条件原样交给校验，校验不过 400；保存
// 结果按规则的写法返回。
func TestApprovalRuleHandlers(t *testing.T) {
	rules := &fakeRules{}
	srv := newTestServer(t, Deps{ApprovalRules: rules})
	defer srv.Close()

	code, resp := doJSON(t, "POST", srv.URL+"/api/approval-rules", map[string]any{
		"name": "删除请求", "description": "改数据之前",
		"triggers": []any{
			map[string]any{"tool": "http_request", "conditions": []any{map[string]any{"field": "method", "match": "is", "values": []any{"delete"}}}},
			map[string]any{"conditions": []any{map[string]any{"match": "regex", "values": []any{"(?i)drop\\s+table"}}}},
		},
		"scenarios": []any{"pentest"},
	})
	if code != http.StatusCreated {
		t.Fatalf("新建应 201，得 %d %v", code, resp)
	}
	if !rules.last.Enabled || len(rules.last.Triggers) != 2 || rules.last.Triggers[0].Conditions[0].Values[0] != "DELETE" ||
		rules.last.Triggers[1].Tool != "" || len(rules.last.Scenarios) != 1 {
		t.Fatalf("请求体原样交给校验（新建不给 enabled 缺省启用）: %+v", rules.last)
	}
	rule := resp["rule"].(map[string]any)
	triggers := rule["triggers"].([]any)
	first := triggers[0].(map[string]any)
	cond := first["conditions"].([]any)[0].(map[string]any)
	if rule["description"] != "改数据之前" || first["tool"] != "http_request" || cond["match"] != "is" || cond["field"] != "method" {
		t.Fatalf("保存结果按规则的写法返回: %v", rule)
	}
	if _, ok := triggers[1].(map[string]any)["tool"]; ok {
		t.Fatalf("任意工具不写 tool: %v", triggers[1])
	}

	for name, bad := range map[string]map[string]any{
		"未知工具":   {"name": "n", "description": "c", "triggers": []any{map[string]any{"tool": "file_read"}}},
		"没有触发条件": {"name": "n", "description": "c"},
		"正则写错":   {"name": "n", "description": "c", "triggers": []any{map[string]any{"conditions": []any{map[string]any{"match": "regex", "values": []any{"a("}}}}}},
		"是的值越界": {"name": "n", "description": "c", "triggers": []any{map[string]any{"tool": "http_request", "conditions": []any{
			map[string]any{"field": "method", "match": "is", "values": []any{"PATCH"}}}}}},
		"触发条件不是数组": {"name": "n", "description": "c", "triggers": "command_run"},
	} {
		if code, resp := doJSON(t, "POST", srv.URL+"/api/approval-rules", bad); code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，得 %d %v", name, code, resp)
		}
	}

	code, resp = doJSON(t, "GET", srv.URL+"/api/approval-rules", nil)
	if code != http.StatusOK {
		t.Fatalf("列表: %d %v", code, resp)
	}
	listed := resp["rules"].([]any)[0].(map[string]any)
	if listed["builtin"] != true || listed["deleted"] != true || listed["code"] != "H1" {
		t.Fatalf("列表带着出厂与删除标记: %v", listed)
	}
}

// 工具目录：规则页据它让人选工具、参数与固定取值。
func TestApprovalRuleCatalogHandler(t *testing.T) {
	srv := newTestServer(t, Deps{ApprovalRules: &fakeRules{}})
	defer srv.Close()
	code, resp := doJSON(t, "GET", srv.URL+"/api/approval-rules/catalog", nil)
	if code != http.StatusOK {
		t.Fatalf("目录: %d %v", code, resp)
	}
	tools := resp["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("目录原样列出能写规则的工具: %v", tools)
	}
	http0 := tools[0].(map[string]any)
	method := http0["fields"].([]any)[0].(map[string]any)
	if http0["tool"] != "http_request" || method["name"] != "method" || len(method["values"].([]any)) != 3 {
		t.Fatalf("参数带着固定取值: %v", http0)
	}
	url := http0["fields"].([]any)[1].(map[string]any)
	if _, ok := url["values"]; ok {
		t.Fatalf("没有固定取值的参数不带 values: %v", url)
	}
}

// 恢复只认被删除的出厂规则：别的规则 404；恢复成功记操作审计。
func TestRestoreApprovalRuleHandler(t *testing.T) {
	rules := &fakeRules{}
	srv := newTestServer(t, Deps{ApprovalRules: rules})
	defer srv.Close()
	if code, _ := doJSON(t, "POST", srv.URL+"/api/approval-rules/"+approvalID+"/restore", nil); code != http.StatusNotFound {
		t.Fatalf("不是被删除的出厂规则应 404，得 %d", code)
	}
	if code, _ := doJSON(t, "POST", srv.URL+"/api/approval-rules/not-a-uuid/restore", nil); code != http.StatusBadRequest {
		t.Fatalf("ID 不合法应 400，得 %d", code)
	}
	if code, resp := doJSON(t, "POST", srv.URL+"/api/approval-rules/"+deletedRuleID+"/restore", nil); code != http.StatusOK || rules.restored != deletedRuleID {
		t.Fatalf("恢复被删除的出厂规则: %d %v", code, resp)
	}
}

// 审批的响应：申请方、规则、理由、被拦下的调用与比中规则的操作都在，连同它所属的任务与当时在做的事。
func TestGetApprovalHandler_Shape(t *testing.T) {
	srv := newTestServer(t, Deps{Approvals: &shapedApprovals{}})
	defer srv.Close()
	code, resp := doJSON(t, "GET", srv.URL+"/api/approvals/"+approvalID, nil)
	if code != http.StatusOK {
		t.Fatalf("详情: %d %v", code, resp)
	}
	a := resp["approval"].(map[string]any)
	for k, want := range map[string]any{
		"id": approvalID, "task_id": steerTask, "requested_by": "evaluator", "rule_code": "H1", "rule_name": "删库删表",
		"reason": "比中 H1「删库删表」", "status": "pending", "statement": "删除接口未鉴权", "task_active": true,
	} {
		if a[k] != want {
			t.Fatalf("%s 应为 %v，得 %v（%v）", k, want, a[k], a)
		}
	}
	call := a["call"].(map[string]any)
	if call["tool"] != "repro_replay" {
		t.Fatalf("被拦下的调用: %v", call)
	}
	op := a["operations"].([]any)[0].(map[string]any)
	if op["tool"] != "http_request" || op["fields"].(map[string]any)["method"] != "DELETE" {
		t.Fatalf("比中规则的操作: %v", op)
	}
	if _, ok := a["instruction"]; ok {
		t.Fatalf("评估者的审批不带动作指令: %v", a)
	}
	for _, gone := range []string{"subject", "rule_condition", "checkpoint"} {
		if _, ok := a[gone]; ok {
			t.Fatalf("响应里不应有 %s: %v", gone, a)
		}
	}
}

// shapedApprovals 返回一条评估者的待批准审批。
type shapedApprovals struct{ fakeApprovals }

func (*shapedApprovals) Get(_ context.Context, id string) (approval.Item, error) {
	return approval.Item{
		Request: approval.Request{
			ID: id, TaskID: steerTask, NodeID: "n-1", RequestedBy: approval.RequestedByEvaluator, RuleCode: "H1", RuleName: "删库删表",
			Reason: "比中 H1「删库删表」", Call: approval.Call{Tool: "repro_replay", Arguments: []byte(`{}`)},
			Operations: []registry.Operation{{Tool: "http_request", Fields: map[string]string{"method": "DELETE", "url": "http://127.0.0.1/x"}}},
			Status:     approval.StatusPending,
		},
		TaskGoal: "目标", TaskActive: true, Statement: "删除接口未鉴权",
	}, nil
}
