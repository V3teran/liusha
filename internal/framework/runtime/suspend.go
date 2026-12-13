package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// 挂起与接着跑。
//
// 一个工具可以要求挂起本次运行：它交出的内容说明在等什么，运行时把这一步的其余调用执行完就
// 停下——不请模型收尾，历史停在挂起的那个调用上、缺它的结果。等的东西到了（人做了决定、别的
// 系统给了答复），调用方以检查点与它作为输入接着跑：外部输入作为那个调用的结果交给模型，补出来
// 的历史与没挂起过一样。等的是什么、等到之后做什么，运行时不知道，归调用方。

// checkpointVersion 是检查点的格式版本。检查点可能存很久、跨程序版本，格式变了靠它认出来，
// 不猜着解析。
const checkpointVersion = 1

// checkpoint 是检查点的内容：挂起时的对话（不含系统提示）与等外部输入的那个调用。
type checkpoint struct {
	Version    int           `json:"v"`
	ToolCallID string        `json:"tool_call_id"`
	History    []llm.Message `json:"history"`

	// step 是 History 里挂起的那一步（带调用的助手消息）的下标，slot 是挂起的调用在那一步
	// 的调用里的序号：读检查点时算出。
	step int
	slot int
}

// ErrCheckpoint 标记检查点不是挂起时交出的那一个：残缺、被改过，或来自别的格式版本。
var ErrCheckpoint = errors.New("检查点不是挂起时交出的那一个")

// newCheckpoint 由挂起时的消息历史生成检查点。系统提示不进检查点——它每次运行现组装。生成的
// 检查点当场按接着跑的读法读一遍：交出去的检查点一定能接着跑。
func newCheckpoint(history []llm.Message, toolCallID string) (json.RawMessage, error) {
	msgs := make([]llm.Message, 0, len(history))
	for _, m := range history {
		if m.Role != llm.RoleSystem {
			msgs = append(msgs, m)
		}
	}
	raw, err := json.Marshal(checkpoint{Version: checkpointVersion, ToolCallID: toolCallID, History: msgs})
	if err != nil {
		return nil, fmt.Errorf("生成检查点: %w", err)
	}
	if _, err := decodeCheckpoint(raw); err != nil {
		return nil, fmt.Errorf("生成检查点: %w", err)
	}
	return raw, nil
}

// decodeCheckpoint 读出检查点，并核对它还是挂起时的样子：末尾是挂起的那一步——一条带调用的
// 助手消息，后面只跟着其中几个调用的结果，等外部输入的那个调用还没有结果。
func decodeCheckpoint(raw json.RawMessage) (*checkpoint, error) {
	var cp checkpoint
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w：没有内容", ErrCheckpoint)
	}
	if err := json.Unmarshal(raw, &cp); err != nil {
		return nil, fmt.Errorf("%w：%w", ErrCheckpoint, err)
	}
	if cp.Version != checkpointVersion {
		return nil, fmt.Errorf("%w：格式版本 %d，本程序认第 %d 版", ErrCheckpoint, cp.Version, checkpointVersion)
	}
	if cp.ToolCallID == "" || len(cp.History) == 0 {
		return nil, fmt.Errorf("%w：没有挂起的调用或对话", ErrCheckpoint)
	}
	for i, m := range cp.History {
		if m.Role == llm.RoleSystem {
			return nil, fmt.Errorf("%w：对话里带着系统提示（第 %d 条）", ErrCheckpoint, i+1)
		}
	}
	step := len(cp.History) - 1
	for step >= 0 && cp.History[step].Role == llm.RoleTool {
		if cp.History[step].ToolCallID == cp.ToolCallID {
			return nil, fmt.Errorf("%w：挂起的调用已经有结果", ErrCheckpoint)
		}
		step--
	}
	if step < 0 || cp.History[step].Role != llm.RoleAssistant {
		return nil, fmt.Errorf("%w：末尾不是挂起的那一步", ErrCheckpoint)
	}
	calls := cp.History[step].ToolCalls
	slot := -1
	for k, call := range calls {
		if call.ID == cp.ToolCallID {
			slot = k
		}
	}
	if slot < 0 {
		return nil, fmt.Errorf("%w：挂起的那一步里没有这个调用", ErrCheckpoint)
	}
	for _, m := range cp.History[step+1:] {
		if !slices.ContainsFunc(calls, func(c llm.ToolCall) bool { return c.ID == m.ToolCallID }) {
			return nil, fmt.Errorf("%w：挂起那一步之后的结果不属于这一步", ErrCheckpoint)
		}
	}
	cp.step, cp.slot = step, slot
	return &cp, nil
}

// resumeHistory 由检查点与外部输入接出接着跑的消息历史：系统提示换成这一次的（等待期间约束
// 与规则可能已改），外部输入补在挂起的那个调用上——结果排回它的调用在那一步里的位置，那一步
// 的结果合计照旧收在一处（见 fitStepOutputs）。补出来的历史与没挂起过一样。
//
// 历史里的模型绑定状态一律剥掉（clearModelBound）：扩展思考块的签名与推理项只对签发它的那一次
// 模型有效，换一个模型回传会被上游直接拒。等待期间人可能改过模型池，甚至只是把同一个 provider
// 的默认模型名改了——**provider 相同不等于模型相同**，所以不比对、不判断，接出来时就清掉。
// 丢掉的只是挂起那一步的推理过程，正文与工具结果都在。
func resumeHistory(cp *checkpoint, systemPrompt, result string, window int) []llm.Message {
	step := cp.History[cp.step]
	history := make([]llm.Message, 0, len(cp.History)+1)
	if systemPrompt != "" {
		history = append(history, llm.Message{Role: llm.RoleSystem, Content: systemPrompt})
	}
	history = append(history, clearModelBound(cp.History[:cp.step+1])...)

	outputs := make([]string, len(step.ToolCalls))
	for _, m := range cp.History[cp.step+1:] {
		outputs[slotOf(step.ToolCalls, m.ToolCallID)] = m.Content
	}
	outputs[cp.slot] = result
	outputs = fitStepOutputs(outputs, window)
	for k, call := range step.ToolCalls {
		history = append(history, llm.Message{Role: llm.RoleTool, ToolCallID: call.ID, Content: outputs[k]})
	}
	return history
}

// clearModelBound 清掉消息上的模型绑定状态（扩展思考块：Anthropic 的签名块、Responses 的推理项）。
// 返回新的切片，不改入参——检查点本身要原样留着，同一个检查点可能被反复读取。
func clearModelBound(msgs []llm.Message) []llm.Message {
	out := make([]llm.Message, len(msgs))
	copy(out, msgs)
	for i := range out {
		out[i].Thinking = nil
	}
	return out
}

// slotOf 返回 id 在 calls 里的序号。读检查点时已核对每个结果都属于这一步，找得到。
func slotOf(calls []llm.ToolCall, id string) int {
	for k, call := range calls {
		if call.ID == id {
			return k
		}
	}
	return -1
}

// ExecuteTool 在循环之外执行一次工具调用，口径与循环内相同（工具的超时、执行失败的写法）：挂起
// 之后某个调用做不做由外部决定（如经人批准的那一次），经它执行，结果作为外部输入经 Resume 交回。
//
// 返回错误只有三种情形，都是这次调用没有做成：工具没有注册、工具要求挂起（循环之外无从等起）、
// 运行已被叫停（ctx 结束）。工具自己没执行成不算——超时与执行出错照循环内的写法作为结果交回。
// 交回的是工具的完整输出，进上下文时的窗口由交回它的那次运行收。
func (r *reactRuntime) ExecuteTool(ctx context.Context, call llm.ToolCall) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !r.registered(call.Name) {
		return "", fmt.Errorf("工具 %s 未注册", call.Name)
	}
	observation, _, suspend, err := r.executeTool(ctx, call)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		observation = toolFailurePrefix + err.Error() // 与循环内同一个写法：工具没执行成是结果，不是错误
	} else if len(suspend) > 0 {
		return "", fmt.Errorf("工具 %s 要求挂起本次运行，循环之外无从等起", call.Name)
	}
	return observation, nil
}

// registered 报告工具是否已注册。
func (r *reactRuntime) registered(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.tools[name]
	return ok
}
