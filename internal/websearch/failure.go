package websearch

import (
	"strings"
	"time"
)

// FailureKind 是一次检索没能完成的性质：决定同一次检索要不要换下一个服务、这个服务冷却多久，
// 以及交给模型的说法（稍后再试，还是重试无用）。
type FailureKind int

const (
	// Unavailable 是暂时不可用：网络不通、超时、被限流、服务端故障、上游引擎都没有响应——过一会儿会好。
	Unavailable FailureKind = iota + 1
	// Rejected 是接入有误：密钥无效、额度用完、地址不对、响应不是协议约定的样子——重试无用，
	// 要部署方在「工具」页处理。
	Rejected
)

// Failure 是一个搜索服务没能完成这次检索。Reason 不含服务地址与密钥：它会进模型调用、
// 时间线与运行日志，而地址里可能写着密钥。
type Failure struct {
	Kind       FailureKind
	Reason     string
	RetryAfter time.Duration // 服务告知的恢复时长（限流时）；0 = 没说
}

func (f *Failure) Error() string { return f.Reason }

func unavailable(reason string) *Failure { return &Failure{Kind: Unavailable, Reason: reason} }
func rejected(reason string) *Failure    { return &Failure{Kind: Rejected, Reason: reason} }

// Attempt 是一次检索里对一个服务的尝试结果。
type Attempt struct {
	Service string // 服务名称（协议的页面名称）
	Failure *Failure
}

// Exhausted 是所有搜索服务都没能完成这次检索。
type Exhausted struct {
	Attempts []Attempt
}

func (e *Exhausted) Error() string {
	parts := make([]string, 0, len(e.Attempts))
	for _, a := range e.Attempts {
		parts = append(parts, a.Service+"（"+a.Failure.Reason+"）")
	}
	return "搜索服务都没能完成这次检索：" + strings.Join(parts, "；")
}

// Retryable 报告稍后再试有没有意义：至少一个服务只是暂时不可用。全部是接入有误时重试无用。
func (e *Exhausted) Retryable() bool {
	for _, a := range e.Attempts {
		if a.Failure.Kind == Unavailable {
			return true
		}
	}
	return false
}
