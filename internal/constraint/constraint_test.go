package constraint

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 约束块只列生效的通用约束（带编号）与批次约束；都没有时为空，拼接方原样返回提示词。
func TestRender(t *testing.T) {
	standing := []Standing{
		{Code: "C1", Body: "不得删除目标数据", Enabled: true},
		{Code: "C2", Body: "停用的约束", Enabled: false},
	}
	assert.Equal(t, "", Render(nil, "  "))
	assert.Equal(t, "<constraints>\n通用约束：\n- C1：不得删除目标数据\n</constraints>", Render(standing, ""))
	assert.Equal(t, "<constraints>\n批次约束：\n只测 a.example\n</constraints>", Render(nil, " 只测 a.example "))
	both := Render(standing, "只测 a.example")
	assert.Equal(t, "<constraints>\n通用约束：\n- C1：不得删除目标数据\n\n批次约束：\n只测 a.example\n</constraints>", both)

	assert.True(t, CitedIn(both, "C1"))
	assert.False(t, CitedIn(both, "C2"), "停用的约束不在块里")
	assert.True(t, CitedIn(both, BatchCode))
	assert.False(t, CitedIn(Render(standing, ""), BatchCode), "没有批次约束时不能引用它")
	assert.False(t, CitedIn(both, ""))
}

func TestNormalize(t *testing.T) {
	body, err := NormalizeStanding("  不得删除数据 ")
	require.NoError(t, err)
	assert.Equal(t, "不得删除数据", body)
	_, err = NormalizeStanding(" ")
	assert.ErrorIs(t, err, ErrInvalid)
	_, err = NormalizeStanding(strings.Repeat("约", MaxStandingRunes+1))
	assert.ErrorIs(t, err, ErrInvalid)

	batch, err := NormalizeBatch("")
	require.NoError(t, err)
	assert.Equal(t, "", batch, "批次约束可空")
	_, err = NormalizeBatch(strings.Repeat("约", MaxBatchRunes+1))
	assert.ErrorIs(t, err, ErrInvalid)
}

// 约束块拼在提示词末尾；读不到约束时不组装提示词（宁可这一步不做）。
func TestAppend(t *testing.T) {
	ctx := context.Background()
	got, err := Append(ctx, "章程", nil)
	require.NoError(t, err)
	assert.Equal(t, "章程", got)
	got, err = Append(ctx, "章程", func(context.Context) (string, error) { return "", nil })
	require.NoError(t, err)
	assert.Equal(t, "章程", got)
	got, err = Append(ctx, "章程", func(context.Context) (string, error) { return "<constraints>\n</constraints>", nil })
	require.NoError(t, err)
	assert.Equal(t, "章程\n\n<constraints>\n</constraints>", got)
	_, err = Append(ctx, "章程", func(context.Context) (string, error) { return "", errors.New("库不可用") })
	assert.Error(t, err)
}

// 每条有长度上限，合计也有：启用的通用约束堆多了会把系统提示词顶过单条消息的硬上限。停用的不占
// 额度。
func TestCheckStandingTotal(t *testing.T) {
	half := strings.Repeat("约", MaxStandingTotalRunes/2)
	others := []Standing{
		{ID: "c1", Body: half, Enabled: true},
		{ID: "c2", Body: strings.Repeat("长", MaxStandingRunes), Enabled: false},
	}
	assert.NoError(t, CheckStandingTotal(others, half, true), "正好到上限")
	assert.ErrorIs(t, CheckStandingTotal(others, half+"多", true), ErrInvalid)
	assert.NoError(t, CheckStandingTotal(others, strings.Repeat("长", MaxStandingRunes), false), "停用的不占额度")
	assert.ErrorIs(t, CheckStandingTotal(nil, strings.Repeat("长", MaxStandingTotalRunes+1), true), ErrInvalid, "停用的那条不计入，只有这一条也超了")
}
