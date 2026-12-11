package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/task"
)

// overlongDispatch 模拟服务层的目标长度校验失败。
type overlongDispatch struct{}

func (overlongDispatch) DispatchAssignment(context.Context, Batch) (string, []DispatchedTask, error) {
	return "", nil, fmt.Errorf("第 2 行: %w", task.ErrGoalTooLong)
}

func (overlongDispatch) CreateSchedule(context.Context, Batch, string) (string, time.Time, error) {
	return "", time.Time{}, fmt.Errorf("第 1 行: %w", task.ErrGoalTooLong)
}

// 目标超长是调用方可修复的输入错误：批量下发与定时模板都回 400，而不是 500。
func TestCreateTasks_OverlongGoalIs400(t *testing.T) {
	srv := newTestServer(t, Deps{TaskDispatch: overlongDispatch{}})
	defer srv.Close()
	for _, body := range []string{
		`{"title":"t","description":"","briefs":["a","b"],"cron":""}`,
		`{"title":"t","description":"","briefs":["a"],"cron":"0 3 * * *"}`,
	} {
		resp := doReq(t, "POST", srv.URL+"/api/tasks", body)
		_ = resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("%s 应 400，得 %d", body, resp.StatusCode)
		}
	}
}

// scheduleStoreDown 模拟建定时模板时存储故障。
type scheduleStoreDown struct{ overlongDispatch }

func (scheduleStoreDown) CreateSchedule(context.Context, Batch, string) (string, time.Time, error) {
	return "", time.Time{}, errors.New("insert cron_schedule: connection refused")
}

// 建定时模板：cron 写错是调用方可修复的输入错误（400，且不触达服务层）；存储故障是服务端
// 故障（5xx）——一律报 400 会让调用方去改一份本来没错的参数。
func TestCreateTasks_ScheduledErrorStatus(t *testing.T) {
	srv := newTestServer(t, Deps{TaskDispatch: scheduleStoreDown{}})
	defer srv.Close()
	for body, want := range map[string]int{
		`{"title":"t","briefs":["a"],"cron":"not a cron"}`: 400,
		`{"title":"t","briefs":["a"],"cron":"0 3 * * *"}`:  500,
	} {
		resp := doReq(t, "POST", srv.URL+"/api/tasks", body)
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s 应 %d，得 %d", body, want, resp.StatusCode)
		}
	}
}

// okDispatch 是建得出东西的服务层：定时下发返回模板，立即下发返回两个任务。
type okDispatch struct{}

func (okDispatch) DispatchAssignment(context.Context, Batch) (string, []DispatchedTask, error) {
	return "asg-1", []DispatchedTask{{TaskID: "t-1", ConversationID: "c-1"}, {TaskID: "t-2", ConversationID: "c-2"}}, nil
}

func (okDispatch) CreateSchedule(context.Context, Batch, string) (string, time.Time, error) {
	return "sch-1", time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC), nil
}

// task_count 只在立即下发的响应里有，数的是建了几个任务。定时下发此刻只建了模板，此前也带着
// task_count（模板里几条目标）：读到「task_count: 1」的人以为任务已经建出来了。
func TestCreateTasks_TaskCountOnlyWhenTasksWereCreated(t *testing.T) {
	srv := newTestServer(t, Deps{TaskDispatch: okDispatch{}})
	defer srv.Close()
	briefs := []string{"a", "b"}

	code, scheduled := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{"title": "t", "briefs": briefs, "cron": "0 3 * * *"})
	if code != http.StatusCreated || scheduled["scheduled"] != true || scheduled["schedule_id"] != "sch-1" || scheduled["next_run_at"] == nil {
		t.Fatalf("定时下发应 201 并带模板与首次触发时间，得 %d %v", code, scheduled)
	}
	if _, ok := scheduled["task_count"]; ok {
		t.Errorf("定时下发没有建任务，响应里不该有 task_count: %v", scheduled)
	}

	code, immediate := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{"title": "t", "briefs": briefs})
	tasks, _ := immediate["tasks"].([]any)
	if code != http.StatusCreated || immediate["scheduled"] != false || immediate["task_count"] != float64(2) || len(tasks) != 2 {
		t.Fatalf("立即下发应 201，task_count 数的是建了的任务，得 %d %v", code, immediate)
	}
}
