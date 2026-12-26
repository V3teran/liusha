// Package reasontest 给跑模型循环的测试一个记录型的讲述者。
//
// 智能体配上讲述者，运行时才走流式：增量逐片交给讲述者、聚合成完整应答（不带讲述者走的是
// 非流式那一条）。这里的 Tap 把交给它的东西都记下来——正文与思考的增量、落定的每一步、结束的
// 每一轮——测试据此断言模型交出了什么、时间线会看到什么。它只记录：不落库、不广播。
//
// 用法：tap := reasontest.New(); EngineConfig{Narrator: tap, …}；断言看 tap.Text()、tap.Rounds()。
package reasontest

import (
	"context"
	"strings"
	"sync"

	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/reasoning"
)

// Tap 是 reasoning.Tap 的记录型实现。并发安全：同一智能体并行跑多轮时，各轮的记录交错追加。
type Tap struct {
	mu       sync.Mutex
	text     []string
	thinking []string
	steps    []runtime.Step
	rounds   []reasoning.Round
}

// New 建一个空的记录型讲述者。
func New() *Tap { return &Tap{} }

// TextDelta 记一片正文增量。
func (t *Tap) TextDelta(_ context.Context, chunk string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.text = append(t.text, chunk)
}

// ThinkingDelta 记一片思考增量。
func (t *Tap) ThinkingDelta(_ context.Context, chunk string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.thinking = append(t.thinking, chunk)
}

// Step 记一步落定的推理。
func (t *Tap) Step(_ context.Context, step runtime.Step) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.steps = append(t.steps, step)
}

// Done 记一轮的终态。
func (t *Tap) Done(_ context.Context, round reasoning.Round) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rounds = append(t.rounds, round)
}

// Text 是正文增量按到达先后拼起来的全文。
func (t *Tap) Text() string { return strings.Join(t.TextDeltas(), "") }

// TextDeltas 是每一片正文增量：分片发出时这里能看到有几片。
func (t *Tap) TextDeltas() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.text...)
}

// Thinking 是思考增量拼起来的全文。
func (t *Tap) Thinking() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.thinking, "")
}

// Steps 是落定的每一步推理，按先后。
func (t *Tap) Steps() []runtime.Step {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]runtime.Step(nil), t.steps...)
}

// Rounds 是结束的每一轮，按先后。
func (t *Tap) Rounds() []reasoning.Round {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]reasoning.Round(nil), t.rounds...)
}

var _ reasoning.Tap = (*Tap)(nil)
