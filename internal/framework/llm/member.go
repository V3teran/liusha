package llm

import (
	"context"
	"fmt"
)

// memberProvider 是 For 与 ForMember 交给调用方的那一份：它记着自己是哪个角色的哪名成员，并在
// 成员报「配置错误」时把它熔断、把错误改写成可以通过换成员解决的形状。
//
// 为什么必须在这一层：For 返回之后 Router 就不在调用链上了，调用方手里只有一个 Provider、
// 没有别的成员可换。熔断只能在这里做，换成员只能发生在下一次选择。
//
// 输出上限与上下文窗口也从它身上取：两者都是 provider 配置里的事实，随成员走——同一个角色
// 不同成员的窗口可能差很多，预算必须按这次真正调用的那个模型算。
type memberProvider struct {
	Provider
	code          string
	role          CallRole
	router        *Router
	outputLimit   int
	contextWindow int
	// pinned：这名成员是会话点名要的，不是从池里选的——没有「下一轮换人」一说。
	pinned bool
}

func (p *memberProvider) OutputLimit() int   { return p.outputLimit }
func (p *memberProvider) ContextWindow() int { return p.contextWindow }

func (p *memberProvider) Complete(ctx context.Context, req Request) (Response, error) {
	resp, err := p.Provider.Complete(ctx, req)
	return resp, p.screen(ctx, err)
}

// Stream 只在「流没建立起来」时能熔断与改写：流已经交出之后的中途失败，增量已经发出去了，
// 改写它没有意义（重试与交还由调用方按原错误决定）。
func (p *memberProvider) Stream(ctx context.Context, req Request) (<-chan StreamEvent, error) {
	ch, err := p.Provider.Stream(ctx, req)
	return ch, p.screen(ctx, err)
}

// memberBrokenError 是「这一轮交还、下一轮换成员」的错误。
//
// 它刻意**不**把原始错误挂在错误链上（Unwrap 只交出哨兵）：配置错误带着 *HTTPError，
// IsConfigError 会照旧认出来，评估者与规划者会把它当作法修复的错误终结整个任务——而事实是
// 换一名成员就能继续。上游原文留在消息里，人与审计都看得到。
type memberBrokenError struct {
	member string
	role   CallRole
	cause  error
}

func (e *memberBrokenError) Error() string {
	return fmt.Sprintf("模型成员 %s（%s）不可用：%v；模型池里还有别的成员，这一轮交还，下一轮换用",
		e.member, e.role, e.cause)
}

func (e *memberBrokenError) Unwrap() error { return ErrMemberBroken }

// screen 判定一次调用的失败是否需要熔断这名成员。只有配置错误（密钥、权限、模型名）才熔断：
// 那是成员自身的状态，换成员有意义；限流、网络、上游过载换成员只是把同一件事换个地方做。
func (p *memberProvider) screen(ctx context.Context, err error) error {
	if err == nil || !IsConfigError(err) {
		return err
	}
	p.router.breakMember(p.code)
	if p.pinned || !p.router.hasUsableOther(ctx, p.role, p.code) {
		// 点名要的就是它，或者池里只剩它：原样交出——调用方该按配置错误处置（选它的人要看到
		// 这个模型用不了），单 provider 的部署因此与没有模型池时完全一致。
		return err
	}
	return &memberBrokenError{member: p.code, role: p.role, cause: err}
}
