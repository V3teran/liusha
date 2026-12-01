package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/task"
)

// fakeTaskAudit 收集控制面写下的审计事件。
type fakeTaskAudit struct{ events []audit.Event }

func (f *fakeTaskAudit) Append(_ context.Context, e audit.Event) (int64, error) {
	f.events = append(f.events, e)
	return int64(len(f.events)), nil
}

func doControl(t *testing.T, url, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url+"/api/tasks/00000000-0000-0000-0000-000000000000/control", strings.NewReader(body))
	req.AddCookie(testSessionCookie())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// 控制面的人工操作要落审计：谁在什么时候对哪个任务做了暂停/继续/停止。停止是破坏性操作，
// 此前词表里有 task.abort 却没有任何写入点——操作审计里最有价值的一类事件恰恰缺席。
func TestTaskControl_Audited(t *testing.T) {
	for _, tc := range []struct {
		action, wantAction string
	}{
		{"pause", "task.pause"},
		{"resume", "task.resume"},
		{"terminate", "task.abort"},
	} {
		fake := &fakeTaskControl{}
		aud := &fakeTaskAudit{}
		srv := newTestServer(t, Deps{TaskControl: fake, TaskAudit: aud})
		resp := doControl(t, srv.URL, `{"action":"`+tc.action+`"}`)
		srv.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s status=%d", tc.action, resp.StatusCode)
		}
		if len(aud.events) != 1 {
			t.Fatalf("%s 应落一条审计，得 %d 条", tc.action, len(aud.events))
		}
		e := aud.events[0]
		if e.Action != tc.wantAction || e.TargetKind != "task" || e.TargetID == "" || !strings.HasPrefix(e.Actor, "user:") {
			t.Fatalf("%s 审计内容不符: %+v", tc.action, e)
		}
	}
}

// 冲突（对终态任务暂停/继续）没有发生状态迁移，不落审计。
func TestTaskControl_ConflictNotAudited(t *testing.T) {
	aud := &fakeTaskAudit{}
	srv := newTestServer(t, Deps{TaskControl: &fakeTaskControl{err: task.ErrNotActive}, TaskAudit: aud})
	defer srv.Close()
	resp := doControl(t, srv.URL, `{"action":"pause"}`)
	if resp.StatusCode != 409 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if len(aud.events) != 0 {
		t.Fatalf("冲突不应落审计: %+v", aud.events)
	}
}

// 没配审计出口时不影响控制（单测装配可为 nil）。
func TestTaskControl_NoAuditStillWorks(t *testing.T) {
	fake := &fakeTaskControl{}
	srv := newTestServer(t, Deps{TaskControl: fake})
	defer srv.Close()
	if resp := doControl(t, srv.URL, `{"action":"pause"}`); resp.StatusCode != 200 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if len(fake.called) != 1 || fake.called[0] != "pause" {
		t.Fatalf("控制未执行: %v", fake.called)
	}
}
