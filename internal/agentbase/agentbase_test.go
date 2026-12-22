package agentbase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/registry"
)

// 系统提示词按固定顺序组装：章程 → 契约 → 场景 → 约束 → 群公告 → 审批规则 → 被驳回的操作 → 资源目录。
func TestBuild_FixedOrder(t *testing.T) {
	sp := SystemPrompt{
		Charter:     "章程",
		Contract:    "契约",
		Scenario:    "<scenario name=\"s\">\n场景\n</scenario>",
		Constraints: func(context.Context) (string, error) { return "<constraints>\n约束\n</constraints>", nil },
		Announcement: func(context.Context) (string, error) {
			return "所有报告使用中文。", nil
		},
		Rules: []approval.Rule{{Code: "H1", Name: "规则", Description: "说明"}},
		Rejected: []approval.Request{{Status: approval.StatusRejected, RuleCode: "H1", RuleName: "规则", Note: "不要",
			Operations: []registry.Operation{{Tool: "command_run", Fields: map[string]string{"command": "x"}}}}},
		Resources: "资源目录",
	}
	got, err := sp.Build(context.Background())
	require.NoError(t, err)
	order := []string{"章程", "契约", "<scenario", "<constraints>", "<announcement>", "<approval_rules>", "<rejected_operations>", "资源目录"}
	last := -1
	for _, part := range order {
		i := strings.Index(got, part)
		require.GreaterOrEqual(t, i, 0, "缺 %q:\n%s", part, got)
		assert.Greater(t, i, last, "%q 的位置不对:\n%s", part, got)
		last = i
	}
	assert.True(t, strings.HasSuffix(got, "资源目录"), "资源目录在最后")
}

// 章程为空返回空串（运行时会拒绝空的系统提示词）；没有的部分不留空段。
func TestBuild_EmptyCharterAndMissingParts(t *testing.T) {
	got, err := SystemPrompt{Charter: "  ", Contract: "契约"}.Build(context.Background())
	require.NoError(t, err)
	assert.Empty(t, got)

	got, err = SystemPrompt{Charter: "章程"}.Build(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "章程", got)
}

// 群公告每次组装时现取（任务运行中随时可改），只陈述数据：边界标签包住正文，不附指导语；
// 没有公告（来源为空或给出空串）时不留空段。
func TestBuild_Announcement(t *testing.T) {
	calls := 0
	source := AnnouncementSource(func(context.Context) (string, error) {
		calls++
		return "  所有报告使用中文。\n先说结论。  ", nil
	})
	for i := 0; i < 2; i++ {
		got, err := SystemPrompt{Charter: "章程", Announcement: source}.Build(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "章程\n\n<announcement>\n所有报告使用中文。\n先说结论。\n</announcement>", got)
	}
	assert.Equal(t, 2, calls, "每次组装都现取")

	empty := AnnouncementSource(func(context.Context) (string, error) { return "", nil })
	got, err := SystemPrompt{Charter: "章程", Announcement: empty}.Build(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "章程", got)
	assert.Empty(t, RenderAnnouncement("  \n"))

	cause := errors.New("库读失败")
	_, err = SystemPrompt{Charter: "章程", Announcement: func(context.Context) (string, error) { return "", cause }}.Build(context.Background())
	require.ErrorIs(t, err, cause)
}

// 读不到约束时带着错误返回，不在不知道约束的情况下开始。
func TestBuild_ConstraintFailurePropagates(t *testing.T) {
	cause := errors.New("库读失败")
	_, err := SystemPrompt{Charter: "章程", Constraints: func(context.Context) (string, error) { return "", cause }}.Build(context.Background())
	require.ErrorIs(t, err, cause)
}

// 超出字节预算时先截短资源目录（在字符边界上，注明省略了多少）；目录之外的部分装不下即报错。
func TestBuild_ByteBudget(t *testing.T) {
	charter := strings.Repeat("章", (MaxSystemPromptBytes-1000)/3)
	resources := strings.Repeat("目", 2000)
	got, err := SystemPrompt{Charter: charter, Resources: resources}.Build(context.Background())
	require.NoError(t, err)
	assert.LessOrEqual(t, len(got), MaxSystemPromptBytes)
	assert.True(t, utf8.ValidString(got), "在字符边界上截断")
	assert.Contains(t, got, "未列出")

	_, err = SystemPrompt{Charter: strings.Repeat("a", MaxSystemPromptBytes+1)}.Build(context.Background())
	require.ErrorIs(t, err, ErrSystemPromptTooLong)
}

// 四个角色都登记了调优参数；未登记的角色是编程错误。
func TestTuningOf_CoversAllRoles(t *testing.T) {
	for _, role := range []string{constants.AgentCodePlanner, constants.AgentCodeExecutor, constants.AgentCodeEvaluator, constants.AgentCodeMonitor} {
		tn := TuningOf(role)
		assert.Positive(t, tn.RepeatedCalls, role)
		assert.Positive(t, tn.SimilarThoughts, role)
		assert.Positive(t, tn.MaxToolFailures, role)
		assert.NotNil(t, tn.LoopDetection(), role)
	}
	assert.Panics(t, func() { TuningOf("nobody") })
}

// 比例未配置或窗口未知时返回 0，交给压缩器的内置兜底。
func TestContextBudget_FallsBackToZero(t *testing.T) {
	assert.Zero(t, ContextBudget(nil, 0, zerolog.Nop()))
	assert.Zero(t, ContextBudget(nil, 0.5, zerolog.Nop()))
}
