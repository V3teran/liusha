package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constraint"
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
	note    string
}

func (f *fakeGovernance) DecideApproval(_ context.Context, taskID, id string, approve bool, by, note string) (approval.Request, error) {
	if f.err != nil {
		return approval.Request{}, f.err
	}
	if !approve && note == "" {
		return approval.Request{}, approval.ErrNoteRequired
	}
	f.approve, f.note = approve, note
	return approval.Request{ID: id, TaskID: taskID, Status: approval.StatusApproved, DecidedBy: &by}, nil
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
		{"批准", approvalID, map[string]any{"decision": "approve", "note": "只改这一条"}, nil, http.StatusOK},
		{"驳回", approvalID, map[string]any{"decision": "reject", "note": "不允许"}, nil, http.StatusOK},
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

func (fakeConstraints) DeleteStandingConstraint(context.Context, string) error { return nil }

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

// fakeRules 是 ApprovalRulesAPI 的替身：记下最后一次写入的入参。
type fakeRules struct{ last approval.RuleDraft }

func (f *fakeRules) ApprovalRules(context.Context) ([]approval.Rule, error) { return nil, nil }

func (f *fakeRules) CreateApprovalRule(_ context.Context, d approval.RuleDraft) (approval.Rule, error) {
	f.last = d
	return approval.Rule{ID: approvalID, Code: "H1"}, nil
}

func (f *fakeRules) UpdateApprovalRule(_ context.Context, id string, d approval.RuleDraft) (approval.Rule, error) {
	if id == missingID {
		return approval.Rule{}, approval.ErrRuleNotFound
	}
	f.last = d
	return approval.Rule{ID: id, Code: "H1"}, nil
}

func (f *fakeRules) DeleteApprovalRule(context.Context, string) error { return nil }

// 修改是整体替换：约束与规则的修改都必须带上 enabled——漏了若按缺省（启用）算，一次只改正文的
// 修改会把一条停用的约束或规则悄悄重新启用，管控被无声地放宽。新建时不给才是缺省启用。
func TestUpdateRequiresEnabled(t *testing.T) {
	rules := &fakeRules{}
	srv := newTestServer(t, Deps{Constraints: fakeConstraints{}, ApprovalRules: rules})
	defer srv.Close()

	for _, path := range []string{"/api/constraints/" + approvalID, "/api/approval-rules/" + approvalID} {
		code, body := doJSON(t, "PUT", srv.URL+path, map[string]any{"body": "只改正文", "name": "写操作", "condition": "改数据之前"})
		if code != http.StatusBadRequest {
			t.Fatalf("修改不带 enabled 应 400：%s 得 %d %v", path, code, body)
		}
	}
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/approval-rules/"+approvalID, map[string]any{"name": "写操作", "condition": "改数据之前", "enabled": false}); code != http.StatusOK || rules.last.Enabled {
		t.Fatalf("修改带上的 enabled 照它算: %d %+v", code, rules.last)
	}
}
