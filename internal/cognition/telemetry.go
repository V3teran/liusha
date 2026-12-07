// telemetry.go 工具调用遥测：每次工具调用落 tool_invocation、活动打点（执行者看门狗判动作停摆的
// 依据），并把工具的超时登记到所属 run 的存活心跳（恢复监控判 run 是否还在被推进的依据）。

package cognition

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/V3teran/liusha/internal/executor"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/toolinvocation"
)

// ToolCallRecorder 记下一次工具调用（*toolinvocation.Store 满足）。
type ToolCallRecorder interface {
	Append(ctx context.Context, v toolinvocation.Invocation) (int64, error)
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
		// 归属列。记录的是这次调用的完整输出：工具只把其中一段交给模型时（Full），记不分段时的那一份。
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
				// 这次调用留了完整输出：把编号告诉模型，它要再读时按编号读，不必重新去取。写库失败的
				// 没有编号可给；没执行成的、挂起等人决定的没有可读的东西——都不写。
				if res.Full != "" && res.Error == "" && len(res.Suspend) == 0 {
					res.Output += invocationRefNote(invID)
				}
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

// invocationReadTool 是读工具调用记录的工具名（tools 包的 invocation_read）。这里不引用工具实现包，
// 名字由测试守住与它一致。
const invocationReadTool = "invocation_read"

// invocationRefNote 是工具结果末尾对模型说的话：这次调用的完整输出留着，编号是多少——要再读它时
// 按编号读，不必重新去取。编号只能由这里写：工具不知道自己这次是第几次调用。
func invocationRefNote(id int64) string {
	return fmt.Sprintf("\n\n（这次调用的完整输出已留存，是第 %d 次调用；之后要在它里面找内容或再读别的段，"+
		"用 %s、id=%d，不必重新取回）", id, invocationReadTool, id)
}
