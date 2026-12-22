//go:build integration

package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/task"
)

// stubAttachments 是附件域替身：Materialize 按给定结果返回，Manifest 返回给定清单。
type stubAttachments struct {
	materializeErr error
	manifest       string
	dests          []attachment.Dest
}

func (a *stubAttachments) Materialize(_ context.Context, dest attachment.Dest, refs []attachment.Ref) ([]attachment.Ref, error) {
	a.dests = append(a.dests, dest)
	if a.materializeErr != nil {
		return nil, a.materializeErr
	}
	return refs, nil
}
func (a *stubAttachments) RemoveStaging(string) error { return nil }
func (a *stubAttachments) InlineTexts(context.Context, attachment.Dest, []attachment.Ref) (string, error) {
	return "", nil
}
func (a *stubAttachments) Manifest(context.Context, attachment.Dest, []attachment.Ref) (string, error) {
	return a.manifest, nil
}

// 下发失败不留下会自行开跑的任务：附件落位失败、或拼上附件清单的目标超出长度契约时，
// 请求报错，库里也不能有一个进行中的任务——否则运行恢复器把它当成搁浅任务重投，用户以为
// 下发失败，任务却带着缺了附件的目标跑起来了。成功时任务一建出来目标就是完整的
// （brief + 附件清单），没有「只有 brief」的中间态让运行恢复器抢跑。
func TestExpandItem_GoalIsCompleteFromCreation(t *testing.T) {
	r, pool := newTestScheduler(t)
	s := r.Dispatcher
	ctx := context.Background()
	refs := []attachment.Ref{{Name: "a.txt"}}

	activeTasks := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM task WHERE status = 'active'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	newAssignment := func() string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO assignment (source, title) VALUES ('direct', 't') RETURNING id::text`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	t.Run("附件落位失败", func(t *testing.T) {
		s.Attachments = &stubAttachments{materializeErr: errors.New("attachment: 暂存件已过期")}
		if _, _, err := s.expandItem(ctx, newAssignment(), "扫描 http://a.test", "", refs, 0, nil); err == nil {
			t.Fatal("落位失败应报错")
		}
		if n := activeTasks(); n != 0 {
			t.Fatalf("下发失败不应留下进行中的任务，得 %d 个", n)
		}
	})

	t.Run("拼上清单后超长", func(t *testing.T) {
		s.Attachments = &stubAttachments{manifest: strings.Repeat("长", task.MaxGoalRunes)}
		_, _, err := s.expandItem(ctx, newAssignment(), "扫描 http://a.test", "", refs, 0, nil)
		if !errors.Is(err, task.ErrGoalTooLong) {
			t.Fatalf("目标超长应报 ErrGoalTooLong，得 %v", err)
		}
		if n := activeTasks(); n != 0 {
			t.Fatalf("下发失败不应留下进行中的任务，得 %d 个", n)
		}
	})

	t.Run("成功", func(t *testing.T) {
		att := &stubAttachments{manifest: "\n\n附件：/inbox/a.txt"}
		s.Attachments = att
		taskID, _, err := s.expandItem(ctx, newAssignment(), "扫描 http://a.test", "", refs, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		tk, err := s.Tasks.GetByID(ctx, taskID)
		if err != nil {
			t.Fatal(err)
		}
		if tk.Goal != "扫描 http://a.test\n\n附件：/inbox/a.txt" {
			t.Fatalf("目标应带附件清单，得 %q", tk.Goal)
		}
		if len(att.dests) != 1 || att.dests[0].TaskID != taskID {
			t.Fatalf("附件应落位到这个任务名下，得 %+v", att.dests)
		}
	})
}

// 建任务的审计记下是谁发起的：上下文里有操作者（HTTP 下发、对话消息的异步分发）记 user:名，
// 没有（定时下发等系统路径）记 system；详情是目标预览与排下的那一轮运行。
func TestExpandItem_AuditActor(t *testing.T) {
	r, pool := newTestScheduler(t)
	s := r.Dispatcher
	s.Audit = audit.NewStore(pool)
	var assignmentID string
	if err := pool.QueryRow(context.Background(), `INSERT INTO assignment (source, title) VALUES ('direct', 't') RETURNING id::text`).Scan(&assignmentID); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"带操作者", audit.WithActor(context.Background(), "user:admin"), "user:admin"},
		{"系统路径", context.Background(), audit.ActorSystem},
	} {
		t.Run(tc.name, func(t *testing.T) {
			taskID, runID, err := s.expandItem(tc.ctx, assignmentID, "扫描 http://a.test", "", nil, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			page, err := s.Audit.List(context.Background(), audit.Filter{TargetKind: "task", TargetID: taskID})
			if err != nil {
				t.Fatal(err)
			}
			if page.Total != 1 || len(page.Items) != 1 {
				t.Fatalf("应落一条建任务的审计，得 %d 条", page.Total)
			}
			e := page.Items[0]
			var meta map[string]string
			if err := json.Unmarshal(e.Metadata, &meta); err != nil {
				t.Fatalf("详情不是合法 JSON: %v (%s)", err, e.Metadata)
			}
			if e.Action != audit.ActionTaskCreate || e.Actor != tc.want {
				t.Fatalf("审计内容不符: %+v", e)
			}
			if meta[audit.GoalPreviewKey] != "扫描 http://a.test" || meta["agent_run_id"] != runID {
				t.Fatalf("详情应记目标预览与排下的运行，得 %v", meta)
			}
		})
	}
}
