package llmtest

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// 脚本的线上形态：假模型不在测试进程里时（cmd/fakemodel），测试经控制接口整份换上脚本、读回
// 调用。进程内的测试直接用 Model 的方法，不必经过这里。

// StepSpec 是脚本一步的线上形态。
type StepSpec struct {
	// Kind 是这一步给什么：
	//   reply      一段正文，模型自然停下
	//   tool_call  一个工具调用
	//   truncated  被输出上限截断的正文
	//   cut        中途断开的流式应答
	//   fail       一次上游故障
	Kind string `json:"kind"`
	// Content 是 reply / truncated / cut 的正文。
	Content string `json:"content,omitempty"`
	// Name 与 Arguments 是 tool_call 的工具名与参数（JSON 原文）。
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	// Fault 是 fail 的故障：rate_limited、overloaded、unauthorized、hang。
	Fault string `json:"fault,omitempty"`
	// RetryAfterSeconds 是 rate_limited 告知的恢复时间（秒）；0 表示上游没有告知。
	RetryAfterSeconds float64 `json:"retry_after_seconds,omitempty"`
}

// 脚本一步的取值（StepSpec.Kind）与故障的取值（StepSpec.Fault）。
const (
	StepReply     = "reply"
	StepToolCall  = "tool_call"
	StepTruncated = "truncated"
	StepCut       = "cut"
	StepFail      = "fail"

	FaultRateLimited  = "rate_limited"
	FaultOverloaded   = "overloaded"
	FaultUnauthorized = "unauthorized"
	FaultHang         = "hang"
)

// step 把线上形态换成脚本里的一步；认不出的给法报错，不悄悄跳过。
func (s StepSpec) step() (Step, error) {
	switch s.Kind {
	case StepReply:
		return fixed(llm.Response{Content: s.Content, FinishReason: "stop"}), nil
	case StepToolCall:
		return fixed(llm.Response{ToolCalls: []llm.ToolCall{{Name: s.Name, Arguments: json.RawMessage(s.Arguments)}}}), nil
	case StepTruncated:
		return fixed(llm.Response{Content: s.Content, FinishReason: "length"}), nil
	case StepCut:
		return func(Call) (llm.Response, error) { return llm.Response{Content: s.Content}, &Fault{Cut: true} }, nil
	case StepFail:
		return failStep(s.Fault, s.RetryAfterSeconds)
	}
	return nil, fmt.Errorf("llmtest: 不认识的脚本步骤 %q", s.Kind)
}

func failStep(fault string, retryAfterSeconds float64) (Step, error) {
	var err error
	switch fault {
	case FaultRateLimited:
		err = RateLimited(time.Duration(retryAfterSeconds * float64(time.Second)))
	case FaultOverloaded:
		err = Overloaded()
	case FaultUnauthorized:
		err = Unauthorized()
	case FaultHang:
		err = Hang()
	default:
		return nil, fmt.Errorf("llmtest: 不认识的上游故障 %q", fault)
	}
	return func(Call) (llm.Response, error) { return llm.Response{}, err }, nil
}

// LoadScript 整份换上脚本（按步的线上形态给），并清掉记下的调用。有一步不合法就一份都不换。
func (m *Model) LoadScript(specs []StepSpec) error {
	steps := make([]Step, len(specs))
	for i, spec := range specs {
		step, err := spec.step()
		if err != nil {
			return fmt.Errorf("第 %d 步: %w", i+1, err)
		}
		steps[i] = step
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// 全局脚本与角色脚本各自独立：换全局不清角色脚本（端到端先铺全局兜底、再按角色覆盖）。
	m.script, m.calls, m.exhausted = steps, nil, 0
	return nil
}

// LoadScriptForRole 给单个角色换上脚本：该角色的调用只从这里取步（不消耗全局脚本），
// 别的角色照旧走全局脚本。端到端这类多角色并发、调用顺序不定的场合用它按角色编排。
func (m *Model) LoadScriptForRole(role string, specs []StepSpec) error {
	steps := make([]Step, len(specs))
	for i, spec := range specs {
		step, err := spec.step()
		if err != nil {
			return fmt.Errorf("第 %d 步: %w", i+1, err)
		}
		steps[i] = step
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.roleScripts == nil {
		m.roleScripts = map[string][]Step{}
	}
	m.roleScripts[role] = steps
	return nil
}

// Reset 清空脚本（含角色脚本）与记下的调用。
func (m *Model) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.script, m.calls, m.exhausted = nil, nil, 0
	m.roleScripts = nil
}

// Status 是假模型当前的状态：记下的调用与脚本用完后又来的调用数。
type Status struct {
	Calls     []Call `json:"calls"`
	Exhausted int    `json:"exhausted"`
}

// Snapshot 交出当前状态。
func (m *Model) Snapshot() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Status{Calls: slices.Clone(m.calls), Exhausted: m.exhausted}
}
