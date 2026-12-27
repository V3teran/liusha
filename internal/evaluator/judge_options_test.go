package evaluator

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentbase"
	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/repro"
	"github.com/V3teran/liusha/internal/tools/manifest"
)

// 判定的装配选项逐项生效：链式配置后各槽位都装上了给定的东西（装配处漏配一项，评估就
// 少看一样背景）。
func TestRouterJudge_OptionsAllLand(t *testing.T) {
	reproRegistry := repro.NewRegistry()
	fnTools := []string{"command_run"}
	cliManifest := &manifest.ToolManifest{}
	constraintSrc := constraint.Source(func(context.Context) (string, error) { return "", nil })
	announce := agentbase.AnnouncementSource(func(context.Context) (string, error) { return "公告", nil })
	rules := approval.RuleSource(func(context.Context) ([]approval.Rule, error) { return nil, nil })
	wrap := func(t registry.Tool) registry.Tool { return t }
	timeouts := runtime.CompactionTimeouts{Distill: 30 * time.Second, Chain: time.Minute}

	j := NewRouterJudge(&llm.Router{}, zerolog.Nop()).
		WithRepro(reproRegistry).
		WithFunctionTools(fnTools).
		WithCLIManifest(cliManifest).
		WithCharter("判定章程").
		WithScenario("场景块").
		WithConstraints(constraintSrc).
		WithAnnouncement(announce).
		WithApprovalRules(rules).
		WithContextRatio(0.7).
		WithMaxIterations(42).
		WithCompactionTimeouts(timeouts).
		WithToolOutputWindowBytes(4096).
		WithToolWrapper(wrap).
		WithExtraTools(nil)

	require.NotNil(t, j)
	assert.Same(t, reproRegistry, j.repro, "配方形状注册表装上了")
	assert.Equal(t, fnTools, j.functionTools)
	assert.Same(t, cliManifest, j.cliManifest)
	assert.Equal(t, "判定章程", j.charter)
	assert.Equal(t, "场景块", j.scenario)
	block, err := j.constraints(t.Context())
	require.NoError(t, err)
	assert.Empty(t, block, "约束源装上了（返回空块）")
	notice, err := j.announcement(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "公告", notice)
	assert.NotNil(t, j.approvalRules)
	assert.InDelta(t, 0.7, j.contextRatio, 0)
	assert.Equal(t, 42, j.maxIt)
	assert.Equal(t, timeouts, j.compactionTimeouts)
	assert.Equal(t, 4096, j.toolWindowBytes)
	assert.NotNil(t, j.toolWrap)
	assert.NotNil(t, j.logger)
}
