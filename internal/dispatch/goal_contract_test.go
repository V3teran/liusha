package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/httpapi"
	"github.com/V3teran/liusha/internal/intent"
	"github.com/V3teran/liusha/internal/task"
)

// 所有下发入口都在创建任何东西之前校验目标长度：Service 不带任何存储依赖，
// 校验若晚于建会话 / 批次 / 模板，这里会因空依赖崩溃而不是返回 ErrGoalTooLong。
func TestDispatchEntriesRejectOverlongGoalBeforeCreatingAnything(t *testing.T) {
	s := &Service{}
	long := strings.Repeat("x", task.MaxGoalRunes+1)
	ctx := context.Background()

	if _, _, err := s.DispatchAssignment(ctx, httpapi.Batch{Title: "t", Briefs: []string{"正常目标", long}}); !errors.Is(err, task.ErrGoalTooLong) {
		t.Errorf("批量下发：应返回 ErrGoalTooLong，得 %v", err)
	}
	if _, err := s.CreateSchedule(ctx, httpapi.Batch{Title: "t", Briefs: []string{long}}, "0 3 * * *"); !errors.Is(err, task.ErrGoalTooLong) {
		t.Errorf("定时模板：应返回 ErrGoalTooLong，得 %v", err)
	}
	if _, _, err := s.StartConversation(ctx, long, nil, nil, false, nil, conversation.AssistantChoice{}); !errors.Is(err, task.ErrGoalTooLong) {
		t.Errorf("对话发起：应返回 ErrGoalTooLong，得 %v", err)
	}
}

// 没有任何分类器和任务依赖，明确问答仍只能是问答。
func TestExplicitAssistantNeverDispatches(t *testing.T) {
	ctx := audit.WithActor(context.Background(), "user:reader")
	kind, err := (&Service{}).messageIntent(ctx, "c", 1, "这是一个讨论示例", true)
	if err != nil || kind != intent.Ask {
		t.Fatalf("%s: %v", kind, err)
	}
	var meta struct {
		Actor    string   `json:"actor"`
		Mentions []string `json:"mentions"`
	}
	if err := json.Unmarshal(humanMessageMeta(ctx, nil, nil, true, nil), &meta); err != nil || meta.Actor != "reader" || len(meta.Mentions) != 1 || meta.Mentions[0] != "assistant" {
		t.Fatalf("%+v: %v", meta, err)
	}
	if humanMessageMeta(context.Background(), nil, nil, false, nil) != nil {
		t.Fatal("无账号不能推断作者")
	}
}
