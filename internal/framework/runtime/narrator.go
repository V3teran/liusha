package runtime

import (
	"context"

	"github.com/google/uuid"
)

// Narrator 是一次运行对外讲述过程的出口：模型输出的流式增量（正文与扩展思考分道，扩展思考先到），
// 以及每一步推理落定——模型写完这一步、执行它调起的工具之前——交出的这一步。三者并发安全。
//
// 一次运行是「想一步 → 调工具 → 看结果 → 再想一步」的循环，最后一步不调工具、写下终稿。中间
// 每一步的思考解释了它为什么调这些工具；只交出终稿时，工具调用读起来像没有来由，留下的思考又
// 只是最后一步的。最后一步不经 Step 交出：它是终稿，随 ReActResult 交给调用方。
type Narrator interface {
	TextDelta(ctx context.Context, chunk string)
	ThinkingDelta(ctx context.Context, chunk string)
	Step(ctx context.Context, step Step)
}

// Step 是一步推理：模型这一步写下的正文与扩展思考。ID 是这一步的标识——这一步调起的工具执行时
// 经 StepID(ctx) 取得同一个标识，观测方据它把工具调用归到这一步。标识只是关联键，不承载顺序：
// 一轮可以跨几次运行（接着一段对话追问），各次运行的步不该撞号。
type Step struct {
	ID       string
	Text     string
	Thinking string
}

// stepKey 是当前步标识的 context 键。
type stepKey struct{}

// StepID 返回 ctx 所在那一步的标识（工具执行期间才有）；不在任何一步里时为空。
func StepID(ctx context.Context) string {
	id, _ := ctx.Value(stepKey{}).(string)
	return id
}

// WithStepID 返回带步标识的 ctx：在它下面执行的工具属于这一步。运行时在循环里为每一步设置。
func WithStepID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, stepKey{}, id)
}

// beginStep 开始一步：生成标识、交给讲述者，返回带标识的 ctx（这一步的工具在它下面执行）。
// 讲述者为 nil 时照样带上标识——工具链上的观测方不必关心有没有人在听。
func beginStep(ctx context.Context, narrator Narrator, response *llmResponse) context.Context {
	step := Step{ID: uuid.NewString(), Text: response.Content, Thinking: thinkingText(response.Thinking)}
	if narrator != nil {
		narrator.Step(ctx, step)
	}
	return WithStepID(ctx, step.ID)
}
