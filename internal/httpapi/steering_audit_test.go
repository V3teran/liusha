package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/task"
)

// 引导是人对运行中任务的人工干预，与暂停 / 继续 / 停止同一口径落操作审计：谁在什么时候对哪个任务
// 把目标改成了什么、指派了什么、否决了哪个动作及理由。此前只有时间线回执，操作审计里查不到人改过方向。
func TestSteering_Audited(t *testing.T) {
	longGoal := strings.Repeat("目", audit.PreviewRunes+50)
	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantAction string
		wantMeta   map[string]any
	}{
		{
			name: "调整目标", method: http.MethodPatch, path: "/api/tasks/" + steerTask,
			body:       `{"goal":"  新目标  "}`,
			wantAction: "task.goal_change", wantMeta: map[string]any{"goal_preview": "新目标"},
		},
		{
			// 目标与创建任务同一口径：审计里只留预览，全文在任务行与时间线的回执里
			name: "调整目标·长目标只记预览", method: http.MethodPatch, path: "/api/tasks/" + steerTask,
			body:       `{"goal":"` + longGoal + `"}`,
			wantAction: "task.goal_change", wantMeta: map[string]any{"goal_preview": audit.Preview(longGoal)},
		},
		{
			name: "指派动作", method: http.MethodPost, path: "/api/tasks/" + steerTask + "/actions",
			body:       `{"instruction":" 复测登录 "}`,
			wantAction: "task.action_assign", wantMeta: map[string]any{"action_id": steerAction, "instruction": "复测登录"},
		},
		{
			name: "否决动作", method: http.MethodPost, path: "/api/tasks/" + steerTask + "/actions/" + steerAction + "/reject",
			body:       `{"reason":" 超出范围 "}`,
			wantAction: "task.action_reject", wantMeta: map[string]any{"action_id": steerAction, "reason": "超出范围"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeSteering{}
			aud := &fakeOpAudit{}
			srv := newTestServer(t, Deps{TaskSteering: fake, Tasks: &fakeTaskSummaries{}, OpAudit: aud})
			defer srv.Close()
			code, _ := doJSON(t, tc.method, srv.URL+tc.path, json.RawMessage(tc.body))
			if code != http.StatusOK && code != http.StatusCreated {
				t.Fatalf("status=%d", code)
			}
			if len(aud.events) != 1 {
				t.Fatalf("应落一条审计，得 %d 条", len(aud.events))
			}
			assertAuditEvent(t, aud.events[0], tc.wantAction, "task", steerTask, tc.wantMeta)
		})
	}
}

// 没有发生的引导不落审计：请求不合法、任务不存在或已结束、动作不存在或已结束，
// 以及目标与原来一样的调整（服务层什么都不做）。
func TestSteering_NotHappenedNotAudited(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		err                      error
		unchanged                bool
	}{
		{"缺目标", http.MethodPatch, "/api/tasks/" + steerTask, `{}`, nil, false},
		{"目标空白", http.MethodPatch, "/api/tasks/" + steerTask, `{"goal":" "}`, nil, false},
		{"目标没变", http.MethodPatch, "/api/tasks/" + steerTask, `{"goal":"原目标"}`, nil, true},
		{"任务不存在", http.MethodPatch, "/api/tasks/" + missingID, `{"goal":"g"}`, nil, false},
		{"任务已结束·调整目标", http.MethodPatch, "/api/tasks/" + steerTask, `{"goal":"g"}`, task.ErrNotActive, false},
		{"任务已结束·指派", http.MethodPost, "/api/tasks/" + steerTask + "/actions", `{"instruction":"x"}`, task.ErrNotActive, false},
		{"任务已结束·否决", http.MethodPost, "/api/tasks/" + steerTask + "/actions/" + steerAction + "/reject", `{"reason":"x"}`, task.ErrNotActive, false},
		{"动作不存在", http.MethodPost, "/api/tasks/" + steerTask + "/actions/" + missingID + "/reject", `{"reason":"x"}`, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeSteering{err: tc.err, unchanged: tc.unchanged}
			aud := &fakeOpAudit{}
			srv := newTestServer(t, Deps{TaskSteering: fake, Tasks: &fakeTaskSummaries{}, OpAudit: aud})
			defer srv.Close()
			code, _ := doJSON(t, tc.method, srv.URL+tc.path, json.RawMessage(tc.body))
			if tc.unchanged && code != http.StatusOK {
				t.Fatalf("目标没变的调整照常返回任务，得 %d", code)
			}
			if !tc.unchanged && code < 400 {
				t.Fatalf("应失败，得 %d", code)
			}
			if len(aud.events) != 0 {
				t.Fatalf("没发生的引导不应落审计: %+v", aud.events)
			}
		})
	}
}

// 没配审计出口时引导照常（单测装配可为 nil）。
func TestSteering_NoAuditStillWorks(t *testing.T) {
	fake := &fakeSteering{}
	srv := newTestServer(t, Deps{TaskSteering: fake, Tasks: &fakeTaskSummaries{}})
	defer srv.Close()
	code, _ := doJSON(t, http.MethodPost, srv.URL+"/api/tasks/"+steerTask+"/actions", map[string]any{"instruction": "x"})
	if code != http.StatusCreated || fake.assigned.instruction != "x" {
		t.Fatalf("status=%d 指令=%q", code, fake.assigned.instruction)
	}
}
