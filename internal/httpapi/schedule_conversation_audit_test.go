package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
)

const (
	auditConvID = "44444444-4444-4444-8444-444444444444"
	auditTaskID = "55555555-5555-4555-8555-555555555555"
)

// assertAuditEvent 核对一条操作审计：动作、目标、由人发起（user: 前缀），详情逐键相符（嵌套的
// 数组与对象也算，如模型池的成员）。没有详情的事件 wantMeta 传空表。
func assertAuditEvent(t *testing.T, e audit.Event, wantAction, wantKind, wantID string, wantMeta map[string]any) {
	t.Helper()
	if e.Action != wantAction || e.TargetKind != wantKind || e.TargetID != wantID || !strings.HasPrefix(e.Actor, "user:") {
		t.Fatalf("审计内容不符: %+v", e)
	}
	meta := map[string]any{}
	if len(e.Metadata) > 0 {
		if err := json.Unmarshal(e.Metadata, &meta); err != nil {
			t.Fatalf("详情不是合法 JSON: %v (%s)", err, e.Metadata)
		}
	}
	if len(meta) != len(wantMeta) {
		t.Fatalf("详情不符: 得 %v，要 %v", meta, wantMeta)
	}
	for k, want := range wantMeta {
		if !reflect.DeepEqual(meta[k], want) {
			t.Fatalf("详情 %q 得 %v，要 %v", k, meta[k], want)
		}
	}
}

// 定时模板到点会自动对目标跑任务：新建、启停、删除都要在操作审计里查得到是谁、对哪个模板、
// 做了什么。详情记标题、节奏、启用状态与到点建几个任务——目标全文在模板行里，不在审计里再存一份。
func TestScheduleCreate_Audited(t *testing.T) {
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{TaskDispatch: okDispatch{}, OpAudit: aud})
	defer srv.Close()

	code, _ := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "夜间复扫", "briefs": []string{"扫描 http://a", "扫描 http://b"}, "cron": "0 3 * * *",
	})
	if code != http.StatusCreated {
		t.Fatalf("定时下发应 201，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("应落一条审计，得 %d 条", len(aud.events))
	}
	assertAuditEvent(t, aud.events[0], "schedule.set", "schedule", "sch-1", map[string]any{
		"title": "夜间复扫", "cron": "0 3 * * *", "enabled": true, "task_count": float64(2),
	})

	// 立即下发建的是任务，不落定时模板的审计（任务的审计在分发服务里）
	if code, _ = doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{"title": "t", "briefs": []string{"a"}}); code != http.StatusCreated {
		t.Fatalf("立即下发应 201，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("立即下发不应落定时模板的审计: %+v", aud.events)
	}
}

// 模板没建成（cron 写错 400、存储故障 500）不落审计。
func TestScheduleCreate_NotCreatedNotAudited(t *testing.T) {
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{TaskDispatch: scheduleStoreDown{}, OpAudit: aud})
	defer srv.Close()
	for _, body := range []string{
		`{"title":"t","briefs":["a"],"cron":"not a cron"}`,
		`{"title":"t","briefs":["a"],"cron":"0 3 * * *"}`,
	} {
		if code, _ := doJSON(t, "POST", srv.URL+"/api/tasks", json.RawMessage(body)); code < 400 {
			t.Fatalf("%s 应失败，得 %d", body, code)
		}
	}
	if len(aud.events) != 0 {
		t.Fatalf("没建成的模板不应落审计: %+v", aud.events)
	}
}

// 启停与新建同一个动作名（schedule.set），详情里的 enabled 分辨是开还是关。
func TestScheduleToggle_Audited(t *testing.T) {
	wantMeta := func(enabled bool) map[string]any {
		return map[string]any{"title": "夜间复扫", "cron": "0 4 * * *", "enabled": enabled, "task_count": float64(2)}
	}
	for _, enabled := range []bool{false, true} {
		aud := &fakeOpAudit{}
		srv := newTestServer(t, Deps{Schedules: newFakeSchedules(), OpAudit: aud})
		code, _ := doJSON(t, "PATCH", srv.URL+"/api/schedules/"+schedID, map[string]any{"enabled": enabled})
		srv.Close()
		if code != http.StatusOK {
			t.Fatalf("enabled=%v 应 200，得 %d", enabled, code)
		}
		if len(aud.events) != 1 {
			t.Fatalf("enabled=%v 应落一条审计，得 %d 条", enabled, len(aud.events))
		}
		assertAuditEvent(t, aud.events[0], "schedule.set", "schedule", schedID, wantMeta(enabled))
	}

	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{Schedules: newFakeSchedules(), OpAudit: aud})
	defer srv.Close()
	for name, body := range map[string]map[string]any{
		"缺 enabled": {},
		"不存在":       {"enabled": false},
	} {
		path := "/api/schedules/" + schedID
		if name == "不存在" {
			path = "/api/schedules/" + missingID
		}
		if code, _ := doJSON(t, "PATCH", srv.URL+path, body); code < 400 {
			t.Fatalf("%s 应失败，得 %d", name, code)
		}
	}
	if len(aud.events) != 0 {
		t.Fatalf("没发生的启停不应落审计: %+v", aud.events)
	}
}

// 删除记下删的是哪一个：行已经不在了，审计是它唯一的痕迹。不存在的 404 不落。
func TestScheduleDelete_Audited(t *testing.T) {
	aud := &fakeOpAudit{}
	srv := newTestServer(t, Deps{Schedules: newFakeSchedules(), OpAudit: aud})
	defer srv.Close()
	if code, _ := doJSON(t, "DELETE", srv.URL+"/api/schedules/"+schedID, nil); code != http.StatusOK {
		t.Fatalf("删除应 200，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("应落一条审计，得 %d 条", len(aud.events))
	}
	assertAuditEvent(t, aud.events[0], "schedule.delete", "schedule", schedID, map[string]any{
		"title": "夜间复扫", "cron": "0 4 * * *", "enabled": true, "task_count": float64(2),
	})
	if code, _ := doJSON(t, "DELETE", srv.URL+"/api/schedules/"+missingID, nil); code != http.StatusNotFound {
		t.Fatalf("不存在应 404，得 %d", code)
	}
	if len(aud.events) != 1 {
		t.Fatalf("不存在的模板没被删，不应落审计: %+v", aud.events)
	}
}

// 删除对话落操作审计：标题认得出删的是哪一个，关联了任务的再带上任务编号（任务本身保留）；
// 普通会话没有任务，详情里就没有这一项。
func TestDeleteConversation_Audited(t *testing.T) {
	cases := []struct {
		name     string
		deleted  conversation.Conversation
		wantMeta map[string]any
	}{
		{
			name:     "关联了任务",
			deleted:  conversation.Conversation{ID: auditConvID, Title: "夜间复扫的对话", TaskID: auditTaskID},
			wantMeta: map[string]any{"title": "夜间复扫的对话", "task_id": auditTaskID},
		},
		{
			name:     "普通会话",
			deleted:  conversation.Conversation{ID: auditConvID, Title: "问一个问题"},
			wantMeta: map[string]any{"title": "问一个问题"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			aud := &fakeOpAudit{}
			srv := newTestServer(t, Deps{Conversations: &fakeConversations{}, OpAudit: aud, Deleter: deleteFn(func(_ context.Context, id string) (conversation.Conversation, error) {
				return tc.deleted, nil
			})})
			defer srv.Close()
			code, _ := doJSON(t, "DELETE", srv.URL+"/api/conversations/"+auditConvID, nil)
			if code != http.StatusOK {
				t.Fatalf("删除应 200，得 %d", code)
			}
			if len(aud.events) != 1 {
				t.Fatalf("应落一条审计，得 %d 条", len(aud.events))
			}
			assertAuditEvent(t, aud.events[0], "conversation.delete", "conversation", auditConvID, tc.wantMeta)
		})
	}
}

// 没删成的（任务还在跑 409、对话不存在 404）不落审计。
func TestDeleteConversation_NotHappenedNotAudited(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"任务还在跑", ErrConversationTaskActive},
		{"对话不存在", fmt.Errorf("delete conversation %s: %w", auditConvID, pgx.ErrNoRows)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			aud := &fakeOpAudit{}
			srv := newTestServer(t, Deps{Conversations: &fakeConversations{}, OpAudit: aud, Deleter: deleteFn(func(context.Context, string) (conversation.Conversation, error) {
				return conversation.Conversation{}, tc.err
			})})
			defer srv.Close()
			code, _ := doJSON(t, "DELETE", srv.URL+"/api/conversations/"+auditConvID, nil)
			if code < 400 {
				t.Fatalf("应失败，得 %d", code)
			}
			if len(aud.events) != 0 {
				t.Fatalf("没删成的对话不应落审计: %+v", aud.events)
			}
		})
	}
}
