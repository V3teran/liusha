package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/assistant"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
)

type fakeWorkgroup struct {
	err       error
	unchanged bool
	published int
}

func (f *fakeWorkgroup) Workgroup(_ context.Context, _ string, accountID int64) (conversation.Workgroup, error) {
	return conversation.Workgroup{CanManage: accountID == 1}, f.err
}

func (f *fakeWorkgroup) AnnouncementHistory(context.Context, string) ([]conversation.Announcement, error) {
	return nil, f.err
}

func (f *fakeWorkgroup) ChangeAnnouncement(_ context.Context, id string, accountID, version int64, content *string) (int64, *conversation.Message, error) {
	if f.err != nil || f.unchanged {
		return version, nil, f.err
	}
	if accountID != 1 || id != auditTaskID || (content != nil && *content != "新公告") {
		return 0, nil, errors.New("身份或公告内容不符")
	}
	return version + 1, &conversation.Message{ConversationID: id, Kind: conversation.KindEvent}, nil
}

func (f *fakeWorkgroup) PublishMessage(_ context.Context, id string, msg any) error {
	if m, ok := msg.(*conversation.Message); ok && m.ConversationID == id && m.Kind == conversation.KindEvent {
		f.published++
	}
	return nil
}

func TestWorkgroupRoutes(t *testing.T) {
	const base = "/conversations/" + auditTaskID
	api := &fakeWorkgroup{}
	aud := &fakeOpAudit{}
	cfg := &fakeConfig{agents: []agent.Agent{
		{Code: "planner", Name: "规划者", Config: agent.Config{Description: "公开说明", Charter: "私有章程", Skills: []string{"私有技能"}}},
		{Code: "extra", Name: "不公开的角色"},
	}}
	_, request := auditServer(t, Deps{Conversations: &fakeConversations{}, Workgroups: api, ConversationPublisher: api, ConfigStore: cfg}, aud)
	status, group := request(http.MethodGet, base+"/workgroup", nil)
	if status != 200 || len(group) != 6 || group["owner"] != nil || group["can_manage"] != true || group["version"] != float64(0) ||
		group["announcement"] != nil || group["owner_duty"] != assistant.OwnerDuty {
		t.Fatalf("群信息: %d, %v", status, group)
	}
	members, ok := group["members"].([]any)
	if !ok || len(members) != 4 {
		t.Fatalf("成员: %v", group)
	}
	for i, code := range []string{"planner", "executor", "evaluator", "monitor"} {
		m, ok := members[i].(map[string]any)
		if !ok || len(m) != 3 || m["code"] != code || m["name"] == nil || m["description"] == nil || (i == 0 && m["description"] != "公开说明") {
			t.Fatalf("成员字段不符: %v", m)
		}
	}
	status, history := request(http.MethodGet, base+"/announcement/history", nil)
	if items, ok := history["items"].([]any); status != 200 || !ok || len(items) != 0 {
		t.Fatalf("空历史: %d, %v", status, history)
	}
	const path = base + "/announcement"
	put := map[string]any{"content": " 新公告 ", "version": 0, "actor": "冒名", "account_id": 99}
	status, result := request(http.MethodPut, path, put)
	if status != 200 || result["version"] != float64(1) || api.published != 1 {
		t.Fatalf("发布: %d, %v, 推送 %d", status, result, api.published)
	}
	assertOneAudit(t, aud, audit.ActionAnnouncementSet, "conversation", auditTaskID, map[string]any{"version": float64(1)})
	status, result = request(http.MethodDelete, path+"?version=1", nil)
	if status != 200 || result["version"] != float64(2) || api.published != 2 {
		t.Fatalf("删除: %d, %v, 推送 %d", status, result, api.published)
	}
	assertOneAudit(t, aud, audit.ActionAnnouncementDelete, "conversation", auditTaskID, map[string]any{"version": float64(2)})
	for _, tc := range []struct {
		name, method, suffix string
		body                 any
		err                  error
		status               int
	}{
		{"缺版本", "PUT", "", map[string]any{"content": "新公告"}, nil, 400},
		{"空白", "PUT", "", map[string]any{"content": "  ", "version": 0}, nil, 400},
		{"超长", "PUT", "", map[string]any{"content": strings.Repeat("字", 4001), "version": 0}, nil, 400},
		{"删除缺版本", "DELETE", "", nil, nil, 400},
		{"删除负版本", "DELETE", "?version=-1", nil, nil, 400},
		{"非群主", "PUT", "", put, conversation.ErrNotOwner, 403},
		{"普通会话", "GET", "/history", nil, conversation.ErrNotWorkgroup, 409},
		{"无会话", "GET", "/history", nil, pgx.ErrNoRows, 404},
		{"旧版本", "DELETE", "?version=0", nil, conversation.ErrAnnouncementConflict, 409},
		{"无变化", "DELETE", "?version=2", nil, nil, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api.err, api.unchanged = tc.err, tc.status == 200
			status, body := request(tc.method, path+tc.suffix, tc.body)
			if status != tc.status || api.published != 2 {
				t.Fatalf("%d, %v, 推送 %d", status, body, api.published)
			}
			assertNoAudit(t, aud, tc.name)
		})
	}
}
