package planner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/stretchr/testify/require"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
)

// fakePlanner 实现 Planner 接口用于测试
type fakePlanner struct {
	callCount int32
	errors    []error
	result    []explorationgraph.ActionDraft
}

func (f *fakePlanner) Plan(_ context.Context, _ *explorationgraph.Store, _ string, _ PlanRequest) (PlanOutcome, error) {
	idx := int(atomic.AddInt32(&f.callCount, 1)) - 1
	if idx < len(f.errors) {
		return PlanOutcome{}, f.errors[idx]
	}
	return PlanOutcome{Actions: f.result}, nil
}

// fakeEventBus 简单的内存事件总线
type fakeEventBus struct{}

func (f *fakeEventBus) Publish(_ bus.Event) {}

func (f *fakeEventBus) SubscribeTask(_ string) *bus.TaskSubscription {
	return nil
}

func (f *fakeEventBus) PublishActionProposed(_, _ string) {}

func (f *fakeEventBus) PublishVerificationPassed(_, _ string) {}

func (f *fakeEventBus) PublishVerificationRefuted(_, _ string) {}

func (f *fakeEventBus) PublishVerificationInconclusive(_, _ string) {}

// generateNewActions 只发一次调用（整轮重试层已删除）：瞬时故障由 llm.Router 的退避处理，
// 持续失败由规划者失败冷却节流。错误原样带 %w 包装交还，无需多次调用。
func TestGenerateNewActions_NonRetriableError(t *testing.T) {
	fake := &fakePlanner{
		errors: []error{
			errors.New("invalid JSON response"),
		},
	}

	agent := &Agent{
		taskID:        "test-task",
		agentRunID:    "test-run",
		graph:         nil,
		planner:       fake,
		eventBus:      &fakeEventBus{},
		logger:        zerolog.Nop(),
		functionTools: []string{},
	}

	ctx := t.Context()
	outcome, err := agent.generateNewActions(ctx)

	require.Error(t, err)
	assert.Nil(t, outcome.Actions)
	assert.Contains(t, err.Error(), "invalid JSON response")
	assert.Equal(t, int32(1), fake.callCount) // 只调用 1 次
}

func TestGenerateNewActions_RespectContextCancellation(t *testing.T) {
	fake := &fakePlanner{
		errors: []error{
			errors.New("429 Too Many Requests"),
		},
	}

	agent := &Agent{
		taskID:        "test-task",
		agentRunID:    "test-run",
		graph:         nil,
		planner:       fake,
		eventBus:      &fakeEventBus{},
		logger:        zerolog.Nop(),
		functionTools: []string{},
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	outcome, err := agent.generateNewActions(ctx)

	require.Error(t, err)
	assert.Nil(t, outcome.Actions)
	assert.Equal(t, int32(1), fake.callCount) // 只调用 1 次，不重试
}

// 模型配置错误（鉴权失败等）是致命错误：规划失败处置必须让 Run 退出，而不是交给
// 轮询无限重撞；其余规划失败（瞬时故障、输出解析失败）仍记录后等下一轮冷却。
func TestPlanFailure_ConfigErrorIsFatal(t *testing.T) {
	a := &Agent{taskID: "t1", logger: zerolog.Nop()}
	cfgErr := fmt.Errorf("plan: %w", &llm.HTTPError{Code: 401, Inner: errors.New("unauthorized")})
	if err := a.planFailure(cfgErr, "定期规划"); !errors.Is(err, cfgErr) {
		t.Fatalf("配置错误应作为致命错误返回，得 %v", err)
	}
	if err := a.planFailure(errors.New("plan: 429"), "定期规划"); err != nil {
		t.Fatalf("非配置错误不应终止循环，得 %v", err)
	}
	if err := a.planFailure(nil, "定期规划"); err != nil {
		t.Fatalf("nil 应返回 nil，得 %v", err)
	}
}

// 配置错误不进入内部重试（重试不会自愈）。
func TestGenerateNewActions_ConfigErrorNotRetried(t *testing.T) {
	fake := &fakePlanner{errors: []error{&llm.HTTPError{Code: 401}, &llm.HTTPError{Code: 401}}}
	a := &Agent{taskID: "t1", planner: fake, eventBus: &fakeEventBus{}, logger: zerolog.Nop(), functionTools: []string{}}
	if _, err := a.generateNewActions(t.Context()); err == nil {
		t.Fatal("应返回错误")
	}
	assert.Equal(t, int32(1), fake.callCount) // 只调用一次
}

// 这一轮被取消（目标被调整，或规划者被停掉）不是规划的失败：只调用一次，不引入退避等待，
// 不记错误日志。
func TestGenerateNewActions_CancelledRoundIsNeitherRetriedNorAnError(t *testing.T) {
	fake := &fakePlanner{result: []explorationgraph.ActionDraft{{Node: explorationgraph.Node{ID: "action-1"}}}}
	var logs bytes.Buffer
	agent := &Agent{
		planner:  fake,
		logger:   zerolog.New(&logs),
		graph:    nil,
		eventBus: &fakeEventBus{},
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fake.errors = []error{fmt.Errorf("ReAct 规划失败: %w", ctx.Err())}

	start := time.Now()
	_, err := agent.generateNewActions(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("被取消的那一轮应以取消交还，实际 %v", err)
	}
	if fake.callCount != 1 {
		t.Fatalf("被取消的那一轮不应重试，实际调用了 %d 次", fake.callCount)
	}
	if waited := time.Since(start); waited >= time.Second {
		t.Fatalf("被取消的那一轮不应进入重试退避，实际耗时 %v", waited)
	}
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `"level":"error"`) {
			t.Fatalf("被取消的那一轮不应记错误日志，实际 %s", line)
		}
	}
}
