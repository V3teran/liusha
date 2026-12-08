package search

import (
	"strings"
	"time"
)

// FailureKind 是一次检索没能完成的性质：决定同一次检索要不要换下一个服务、这个服务冷却多久，
// 以及交给模型的说法。
type FailureKind int

const (
	// Unavailable 是暂时不可用：网络不通、超时、被限流、服务端故障、上游引擎都没有响应、结果页被
	// 识别为自动请求——过一会儿会好。换下一个服务，这个服务冷却一阵。
	Unavailable FailureKind = iota + 1
	// Misconfigured 是接入有误：密钥无效、额度用完、地址不对、响应不是协议约定的样子——重试无用，
	// 要部署方在「工具」页处理。换下一个服务，这个服务冷却得久一些。
	Misconfigured
	// QueryRefused 是这次的查询没被接受（太长、含不支持的写法……），服务本身没毛病：换下一个服务
	// 试试，但不冷却——下一次换个查询它照样能用。
	QueryRefused
)

// Failure 是一个搜索服务没能完成这次检索。Reason 不含服务地址与密钥：它会进模型调用、
// 时间线与运行日志，而地址里可能写着密钥。
type Failure struct {
	Kind       FailureKind
	Reason     string
	RetryAfter time.Duration // 服务告知的恢复时长（限流时）；0 = 没说
}

func (f *Failure) Error() string { return f.Reason }

func unavailable(reason string) *Failure   { return &Failure{Kind: Unavailable, Reason: reason} }
func misconfigured(reason string) *Failure { return &Failure{Kind: Misconfigured, Reason: reason} }
func queryRefused(reason string) *Failure  { return &Failure{Kind: QueryRefused, Reason: reason} }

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

// Advice 是交给模型的下一步：有服务没接受这次的查询就换个写法；有服务只是暂时不可用就稍后再试；
// 全是接入问题则重试无用。
func (e *Exhausted) Advice() string {
	var unavailable, refused bool
	for _, a := range e.Attempts {
		switch a.Failure.Kind {
		case Unavailable:
			unavailable = true
		case QueryRefused:
			refused = true
		}
	}
	switch {
	case refused && unavailable:
		return "查询写得更短、更简单些，或稍后再试。"
	case refused:
		return "查询没被接受：写得更短、更简单些再试。"
	case unavailable:
		return "这是暂时的，稍后再试。"
	}
	return "这是搜索服务的接入问题，重试无用。"
}
