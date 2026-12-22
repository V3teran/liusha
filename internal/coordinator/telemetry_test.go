package coordinator

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/toolinvocation"
)

// recordingToolCalls 是工具调用记录的替身：记下每次写入，按先后给出编号。
type recordingToolCalls struct {
	rows []toolinvocation.Invocation
	err  error
}

func (r *recordingToolCalls) Append(_ context.Context, v toolinvocation.Invocation) (int64, error) {
	if r.err != nil {
		return 0, r.err
	}
	r.rows = append(r.rows, v)
	return int64(len(r.rows)), nil
}

func (r *recordingToolCalls) CountByAction(_ context.Context, taskID, actionID string) (int, error) {
	n := 0
	for _, row := range r.rows {
		if row.TaskID == taskID && row.ActionID == actionID {
			n++
		}
	}
	return n, r.err
}

// 执行者数动作名下的调用：装配了记录就交给它；没装配时交出 nil 接口，执行者照常执行、不查。
func TestPriorCallCounter(t *testing.T) {
	if (&Deps{}).priorCallCounter() != nil {
		t.Fatal("没装配工具调用记录时应交出 nil 接口")
	}
	calls := &recordingToolCalls{rows: []toolinvocation.Invocation{{TaskID: "t", ActionID: "a"}, {TaskID: "t", ActionID: "a"}, {TaskID: "t"}}}
	counter := (&Deps{ToolCalls: calls}).priorCallCounter()
	if n, err := counter.CountByAction(context.Background(), "t", "a"); err != nil || n != 2 {
		t.Fatalf("应数出动作 a 名下的 2 次调用，得 %d err=%v", n, err)
	}
}

// returnsTool 造一个交回给定结果的工具执行。
func returnsTool(res registry.ToolResult) registry.ExecuteFunc {
	return func(context.Context, registry.Tool, []byte) (registry.ToolResult, error) { return res, nil }
}

// 一次调用记下完整输出与归属：工具只把一段交给模型时（Full）记不分段时的那一份；执行者在做的动作
// 一并记下——从一条观察找到它背后的调用靠这一列，不靠模型在观察里写出处。交给模型的结果原样不动。
func TestToolRecordInterceptor_RecordsFullOutputAndAction(t *testing.T) {
	calls := &recordingToolCalls{}
	d := &Deps{Logger: zerolog.Nop(), ToolCalls: calls}
	ctx := registry.WithActionID(WithAgent(context.Background(), "executor"), "action-1")

	res, err := d.toolRecordInterceptor("run-1", "task-1", nil)(ctx, echoTool{}, []byte(`{"url":"https://a.test/x"}`),
		returnsTool(registry.ToolResult{Output: "模型看到的一段", Full: "取回的全篇"}))
	if err != nil || res.Output != "模型看到的一段" {
		t.Fatalf("交给模型的结果应原样交回：得 %q err=%v", res.Output, err)
	}
	if len(calls.rows) != 1 {
		t.Fatalf("应记下 1 次调用，得 %d", len(calls.rows))
	}
	row := calls.rows[0]
	if row.Output != "取回的全篇" || row.OutputSize != len("取回的全篇") {
		t.Errorf("记录里应存不分段时的那一份：Output=%q OutputSize=%d", row.Output, row.OutputSize)
	}
	if row.AgentRunID != "run-1" || row.TaskID != "task-1" || row.Role != "executor" || row.ActionID != "action-1" ||
		row.ToolName != "http_request" || string(row.Args) != `{"url":"https://a.test/x"}` {
		t.Errorf("记录的归属不符： %+v", row)
	}

	// 没有 Full：记的就是交给模型的那一份。不在动作里的调用（评估者、规划者）没有动作归属。
	ctx = WithAgent(context.Background(), "evaluator")
	res, err = d.toolRecordInterceptor("run-1", "task-1", nil)(ctx, echoTool{}, nil, returnsTool(registry.ToolResult{Output: "全部就这些"}))
	if err != nil || res.Output != "全部就这些" || len(calls.rows) != 2 {
		t.Fatalf("没有 Full 时结果应原样交回：res=%+v err=%v", res, err)
	}
	if row := calls.rows[1]; row.Output != "全部就这些" || row.ActionID != "" || row.Role != "evaluator" {
		t.Errorf("评估者的调用不属于动作： %+v", row)
	}

	// 没执行成的、挂起等人决定的：取回的照记。
	for name, r := range map[string]registry.ToolResult{
		"工具出错": {Output: "看到的一段", Error: "网页返回 HTTP 500", Full: "取回的全篇"},
		"挂起":   {Output: "说明", Suspend: json.RawMessage(`{"reason":"x"}`), Full: "取回的全篇"},
	} {
		before := len(calls.rows)
		res, err := d.toolRecordInterceptor("run-1", "task-1", nil)(ctx, echoTool{}, nil, returnsTool(r))
		if err != nil || res.Output != r.Output {
			t.Errorf("%s：结果应原样交回，得 %q err=%v", name, res.Output, err)
		}
		if len(calls.rows) != before+1 || calls.rows[before].Output != "取回的全篇" {
			t.Errorf("%s：取回的照记，得 %+v", name, calls.rows[before:])
		}
	}

	// 写库失败：调用照常交回，不因为审计失败而让工具调用失败。
	failing := &Deps{Logger: zerolog.Nop(), ToolCalls: &recordingToolCalls{err: context.DeadlineExceeded}}
	res, err = failing.toolRecordInterceptor("run-1", "task-1", nil)(ctx, echoTool{}, nil,
		returnsTool(registry.ToolResult{Output: "模型看到的一段", Full: "取回的全篇"}))
	if err != nil || res.Output != "模型看到的一段" {
		t.Errorf("写库失败时结果应原样交回：得 %q err=%v", res.Output, err)
	}
}

// recordingActivity 记下登记到存活心跳的在途操作（RunActivity 的替身）。
type recordingActivity struct {
	mu        sync.Mutex
	deadlines map[string][]time.Time // run → 已撤销的登记各自的截止时间
	live      map[string]int         // run → 仍未撤销的登记数
}

func newRecordingActivity() *recordingActivity {
	return &recordingActivity{deadlines: map[string][]time.Time{}, live: map[string]int{}}
}

func (a *recordingActivity) Busy(runID string, until time.Time) func() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.live[runID]++
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.live[runID]--
		a.deadlines[runID] = append(a.deadlines[runID], until)
	}
}

func (a *recordingActivity) inFlight(runID string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.live[runID]
}

// 工具在途期间，它的超时被登记为所属 run 的在途操作，结束即撤销：一个跑十分钟的命令在途时，
// 运行恢复器据此知道这轮 run 没有停摆。没有注入 RunActivity（或不属于任何 run）时不登记。
func TestToolRecordInterceptor_RegistersToolTimeoutWithRunHeartbeat(t *testing.T) {
	activity := newRecordingActivity()
	d := &Deps{Logger: zerolog.Nop(), RunActivity: activity}
	tool := echoTool{}
	next := func(ctx context.Context, _ registry.Tool, _ []byte) (registry.ToolResult, error) {
		if got := activity.inFlight("run-1"); got != 1 {
			t.Fatalf("工具执行期间应登记 1 个在途操作，实际 %d", got)
		}
		return registry.ToolResult{Output: "ok"}, nil
	}

	deadline := time.Now().Add(10 * time.Minute)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if _, err := d.toolRecordInterceptor("run-1", "task-1", nil)(ctx, tool, nil, next); err != nil {
		t.Fatal(err)
	}
	if got := activity.inFlight("run-1"); got != 0 {
		t.Fatalf("工具结束后应撤销登记，实际剩 %d", got)
	}
	if got := activity.deadlines["run-1"]; len(got) != 1 || !got[0].Equal(deadline) {
		t.Fatalf("登记的截止时间应是工具的超时（ctx 的截止时间），实际 %v", got)
	}

	// 没有注入登记处：照常执行，不出错。
	bare := &Deps{Logger: zerolog.Nop()}
	ran := false
	if _, err := bare.toolRecordInterceptor("run-1", "task-1", nil)(ctx, tool, nil, func(context.Context, registry.Tool, []byte) (registry.ToolResult, error) {
		ran = true
		return registry.ToolResult{Output: "ok"}, nil
	}); err != nil || !ran {
		t.Fatalf("未注入 RunActivity 时工具应照常执行，err=%v ran=%v", err, ran)
	}
}
