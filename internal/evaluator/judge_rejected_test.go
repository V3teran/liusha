package evaluator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/framework/llm/llmtest"
	"github.com/V3teran/liusha/internal/registry"
)

// 人驳回、仍然作数的操作拼在评估者的系统提示里，与执行者、规划者看到的是同一种写法：评估者换一种
// 写法取证之前知道人对哪些操作说了不。没有驳回时不拼；读不到人的决定时这次判定不开始。
func TestRouterJudge_SystemPromptListsRejectedOperations(t *testing.T) {
	srv := llmtest.New(t)
	decidedAt := time.Now()
	decision := approval.Request{
		ID: "r1", Status: approval.StatusRejected, RuleCode: "H1", RuleName: "改数据", Note: "不许改这一条。", DecidedAt: &decidedAt,
		Operations: []registry.Operation{{Tool: "http_request", Fields: map[string]string{"method": "POST", "url": "http://127.0.0.1/x"}}},
	}
	with := func(src approval.HistorySource) string {
		prompt, err := NewRouterJudge(srv.Router(), zerolog.Nop()).WithCharter("章程").WithApprovals(src).systemPrompt(context.Background())
		require.NoError(t, err)
		return prompt
	}
	block := "<rejected_operations>\n" + approval.RejectedNote +
		"\n- http_request（method：POST，url：http://127.0.0.1/x）（H1「改数据」），理由：不许改这一条\n</rejected_operations>"
	prompt := with(func(context.Context) ([]approval.Request, error) { return []approval.Request{decision}, nil })
	assert.Contains(t, prompt, block)
	assert.NotContains(t, prompt, "<approval_rules>", "没有规则就没有规则块")

	assert.NotContains(t, with(func(context.Context) ([]approval.Request, error) { return nil, nil }), "<rejected_operations>", "没有驳回时不拼")

	_, err := NewRouterJudge(srv.Router(), zerolog.Nop()).WithCharter("章程").
		WithApprovals(func(context.Context) ([]approval.Request, error) { return nil, errors.New("库不可用") }).
		systemPrompt(context.Background())
	assert.ErrorIs(t, err, ErrContextUnavailable, "读不到人的决定：不在不知道人说了什么的情况下取证")
}
