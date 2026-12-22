package agentbase

import (
	"context"
	"fmt"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
)

// DecisionResult 是人的决定作为被拦下的那次调用的结果：批准则经运行时原样执行被批准的调用（口径与
// 循环内相同；它照样过审批的门，人批准过这个操作，门放行），交还它的输出；驳回则不执行、交还人的
// 理由（连动作一起否决的再写明动作的余下部分不再做）。执行者与评估者从断点继续时都用它——
// 「批准的那次调用怎么补上」是两个角色共用的机制，放在这里，两个角色包互不引用。
func DecisionResult(ctx context.Context, rt runtime.ReActRuntime, a approval.Request) string {
	if a.Status == approval.StatusRejected {
		return approval.DecisionResult(a, "")
	}
	output, err := rt.ExecuteTool(ctx, llm.ToolCall{Name: a.Call.Tool, Arguments: a.Call.Arguments})
	if err != nil {
		output = fmt.Sprintf("被批准的调用没有执行：%v。", err)
	}
	return approval.DecisionResult(a, output)
}
