package cognition

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/tools"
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

// returnsTool 造一个交回给定结果的工具执行。
func returnsTool(res registry.ToolResult) registry.ExecuteFunc {
	return func(context.Context, registry.Tool, []byte) (registry.ToolResult, error) { return res, nil }
}

// 工具取回的比交给模型的多时（Full），记录里存取回的全部，结果末尾写明这次调用的编号——取回的
// 全篇从此按编号读得到，别的智能体不必再取一遍。此前记录里只有交给模型那一段的预览。
func TestToolRecordInterceptor_RecordsFullOutputAndTellsModelTheID(t *testing.T) {
	calls := &recordingToolCalls{}
	d := &Deps{Logger: zerolog.Nop(), ToolCalls: calls}
	ctx := WithAgent(context.Background(), "executor")

	res, err := d.toolRecordInterceptor("run-1", "task-1", nil)(ctx, echoTool{}, []byte(`{"url":"https://a.test/x"}`),
		returnsTool(registry.ToolResult{Output: "模型看到的一段", Full: "取回的全篇"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls.rows) != 1 {
		t.Fatalf("应记下 1 次调用，得 %d", len(calls.rows))
	}
	row := calls.rows[0]
	if row.Output != "取回的全篇" || row.OutputSize != len("取回的全篇") {
		t.Errorf("记录里应存取回的全部：Output=%q OutputSize=%d", row.Output, row.OutputSize)
	}
	if row.AgentRunID != "run-1" || row.TaskID != "task-1" || row.Role != "executor" || row.ToolName != "http_request" ||
		string(row.Args) != `{"url":"https://a.test/x"}` {
		t.Errorf("记录的归属不符： %+v", row)
	}
	if want := "模型看到的一段" + invocationRefNote(1); res.Output != want {
		t.Errorf("结果应在原文后写明编号：得 %q，期望 %q", res.Output, want)
	}
	for _, want := range []string{"是第 1 次调用", tools.InvocationRead + "、id=1", "不必重新取回"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("结果末尾应写明 %q：\n%s", want, res.Output)
		}
	}

	// 没有多取回的：记的就是交给模型的那一份，结果原样交回。
	res, err = d.toolRecordInterceptor("run-1", "task-1", nil)(ctx, echoTool{}, nil, returnsTool(registry.ToolResult{Output: "全部就这些"}))
	if err != nil || res.Output != "全部就这些" || len(calls.rows) != 2 || calls.rows[1].Output != "全部就这些" {
		t.Fatalf("没有 Full 时结果应原样交回：res=%+v rows=%+v err=%v", res, calls.rows, err)
	}

	// 没执行成的、挂起等人决定的：取回的照记，但不给编号——这次没有交给模型的东西可接着读。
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

	// 写库失败：结果原样交回。编号指向一条读不到的记录，不如不给。
	failing := &Deps{Logger: zerolog.Nop(), ToolCalls: &recordingToolCalls{err: context.DeadlineExceeded}}
	res, err = failing.toolRecordInterceptor("run-1", "task-1", nil)(ctx, echoTool{}, nil,
		returnsTool(registry.ToolResult{Output: "模型看到的一段", Full: "取回的全篇"}))
	if err != nil || res.Output != "模型看到的一段" {
		t.Errorf("写库失败时结果应原样交回：得 %q err=%v", res.Output, err)
	}
}

// 结果末尾指给模型的工具必须就是装配的那个。名字两边各写一份（这里不引用工具实现包），由本测试守住。
func TestInvocationReadToolNameMatchesTool(t *testing.T) {
	if invocationReadTool != tools.InvocationRead {
		t.Fatalf("结果末尾写的工具名 %q 与装配的 %q 不一致", invocationReadTool, tools.InvocationRead)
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
// 恢复监控据此知道这轮 run 没有停摆。没有注入 RunActivity（或不属于任何 run）时不登记。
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
