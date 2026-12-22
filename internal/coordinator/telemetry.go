// telemetry.go 工具调用遥测：每次工具调用落 tool_invocation、活动打点（执行者看门狗判动作停摆的
// 依据），并把工具的超时登记到所属 run 的存活心跳（运行恢复器判 run 是否还在被推进的依据）。

package coordinator

import (
	"context"
	"encoding/json"
	"time"

	"github.com/V3teran/liusha/internal/executor"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/toolinvocation"
)

// ToolCallLog 是工具调用记录（*toolinvocation.Store 满足）：每次调用记一条；动作开始执行时数它名下
// 已记了几次（被打断后重做的动作，此前留下的输出读得到）。
type ToolCallLog interface {
	Append(ctx context.Context, v toolinvocation.Invocation) (int64, error)
	CountByAction(ctx context.Context, taskID, actionID string) (int, error)
}

// priorCallCounter 把工具调用记录交给执行者数动作名下的调用；没装配记录时交出 nil 接口（nil 接口
// 字段装进另一个接口也不是 nil）。
func (d *Deps) priorCallCounter() executor.PriorCallCounter {
	if d.ToolCalls == nil {
		return nil
	}
	return d.ToolCalls
}

// toolRecordInterceptor returns a registry.Interceptor that records every tool
// call to toolinvocation.Store and touches the action activity tracker.
func (d *Deps) toolRecordInterceptor(agentRunID, taskID string, activity *executor.ActivityTracker) registry.Interceptor {
	return func(ctx context.Context, t registry.Tool, args []byte, next registry.ExecuteFunc) (registry.ToolResult, error) {
		d.Logger.Debug().
			Str("tool_name", t.Name()).
			Msg("tool call intercepted")

		// 工具在途期间 run 的存活心跳照常续约：超时拦截器在链的外侧，这里的 ctx 带着工具的超时。
		if d.RunActivity != nil {
			until, _ := ctx.Deadline()
			defer d.RunActivity.Busy(agentRunID, until)()
		}

		start := time.Now()
		res, err := next(ctx, t, args)
		durMs := int(time.Since(start).Milliseconds())

		errMsg := ""
		if res.Error != "" {
			errMsg = res.Error
		} else if err != nil {
			errMsg = err.Error()
		}
		// 记下一次工具调用；role 取 ctx 的 agent 身份（lifecycle 启动时注入）——跨 agent 行为审计的
		// 归属列；动作取 ctx 里执行者正在做的动作——从一条观察找到它背后的调用，靠的就是这一列，不靠
		// 模型在观察里写出处。记录的是这次调用的完整输出：工具只把其中一段交给模型时（Full），记不分段
		// 时的那一份。
		if d.ToolCalls != nil {
			recorded := res.Output
			size := len(res.Output)
			if res.Full != "" {
				recorded, size = res.Full, len(res.Full)
			}
			invID, appendErr := d.ToolCalls.Append(ctx, toolinvocation.Invocation{
				AgentRunID:   agentRunID,
				TaskID:       taskID,
				Role:         AgentFromContext(ctx),
				ActionID:     registry.ActionIDFromContext(ctx),
				ToolName:     t.Name(),
				Args:         json.RawMessage(args),
				OutputSize:   size,
				Output:       recorded,
				DurationMs:   durMs,
				ErrorMessage: errMsg,
			})
			if appendErr != nil {
				logx.ErrorUnlessCanceled(d.Logger, appendErr).Err(appendErr).
					Str("tool_name", t.Name()).
					Msg("failed to record tool invocation")
			} else {
				d.Logger.Debug().
					Str("tool_name", t.Name()).
					Int64("invocation_id", invID).
					Msg("tool invocation recorded")
			}
		} else {
			d.Logger.Warn().
				Str("tool_name", t.Name()).
				Msg("d.ToolCalls is nil, cannot record invocation")
		}
		// 进展打点：执行者看门狗的停摆判据（图上无输出 ≠ 卡死）
		activity.Touch(registry.ActionIDFromContext(ctx))
		return res, err
	}
}
