package monitor

import (
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/closingreview"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
)

// 复核走真实模型路径：脚本给一份「无异议」的复核结论，验收（parseReview）放行后，
// 异议按 handle 映射回节点编号返回。
func TestReviewClosings_ApprovesWithoutObjections(t *testing.T) {
	m := llmtest.New()
	m.Then(func(llmtest.Call) (llm.Response, error) {
		return llm.Response{Content: `{"reasoning":"线索已被坐实的结果覆盖，方向只有一个动作且已完成。","objections":[]}`,
			FinishReason: "stop"}, nil
	})
	a := &Agent{
		taskID: "t1", router: m.Router(t), role: llm.CallMonitor,
		charter: "你是监察者。复核规划者对线索与方向的关闭是否站得住。", maxIt: 5,
		logger: zerolog.Nop(),
	}

	review := closingreview.Review{
		WrapUp: true,
		Leads: []closingreview.Item{
			{ID: "lead-1", Statement: "登录入口可能有弱口令", Kind: "lead", Reason: "已被坐实的结果覆盖"},
		},
	}
	objections, err := a.ReviewClosings(t.Context(), review)
	require.NoError(t, err)
	assert.Empty(t, objections)
}

// 复核方提异议：异议按 handle（L1、D1…）解析成节点编号；引用输入里没有的编号会被验收打回——
// 运行时请模型重述一次，重述合格照样交付。
func TestReviewClosings_ObjectsByHandle(t *testing.T) {
	m := llmtest.New()
	m.Then(func(llmtest.Call) (llm.Response, error) {
		return llm.Response{Content: `{"reasoning":"方向还没有任何动作。","objections":[{"id":"D9","reason":"编号是编的"}]}`,
			FinishReason: "stop"}, nil
	})
	m.Then(func(llmtest.Call) (llm.Response, error) {
		return llm.Response{Content: `{"reasoning":"方向还没有任何动作。","objections":[{"id":"D1","reason":"目标要查全，这个方向一个动作都没有"}]}`,
			FinishReason: "stop"}, nil
	})
	a := &Agent{
		taskID: "t1", router: m.Router(t), role: llm.CallMonitor,
		charter: "你是监察者。复核规划者对线索与方向的关闭是否站得住。", maxIt: 5,
		logger: zerolog.Nop(),
	}

	review := closingreview.Review{
		Directions: []closingreview.Item{
			{ID: "dir-9", Statement: "从管理入口横向", Kind: "direction", Reason: "暂缓"},
		},
	}
	objections, err := a.ReviewClosings(t.Context(), review)
	require.NoError(t, err)
	require.Len(t, objections, 1)
	assert.Equal(t, "目标要查全，这个方向一个动作都没有", objections["dir-9"], "异议按 handle 解析回节点编号，值是理由")
}

// 章程为空：不发起模型调用，直接报错（组装不出系统提示词的复核不成立）。
func TestReviewClosings_EmptyCharterFailsFast(t *testing.T) {
	m := llmtest.New()
	a := &Agent{taskID: "t1", router: m.Router(t), role: llm.CallMonitor, logger: zerolog.Nop()}

	_, err := a.ReviewClosings(t.Context(), closingreview.Review{WrapUp: true})
	require.Error(t, err)
	assert.Zero(t, len(m.Calls()), "章程为空不应发起模型调用")
}
