package tools

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/skill"
)

// fakeSkillReader 是技能视图替身。
type fakeSkillReader struct {
	cards map[string]*skill.Card // 按 name（含 Key）寻址
	metas []*skill.Card
	err   error
}

func (f *fakeSkillReader) Metas(context.Context) ([]*skill.Card, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.metas, nil
}

func (f *fakeSkillReader) Load(_ context.Context, name string) (*skill.Card, error) {
	if c, ok := f.cards[name]; ok {
		return c, nil
	}
	return nil, errors.New("skill 不在视图里")
}

// 读取命中：正文原样交回。
func TestSkillRead_ReturnsBody(t *testing.T) {
	r := &fakeSkillReader{cards: map[string]*skill.Card{
		"bac": {Key: "bac", Name: "越权手册", Body: "手册全文"},
	}}
	tool := newSkillReadTool(r, 0)
	res, err := tool.Execute(t.Context(), []byte(`{"name":"bac"}`))
	require.NoError(t, err)
	assert.Empty(t, res.Error)
	assert.Equal(t, "手册全文", res.Output)
}

// name 必填；读取失败时附上视图可见的候选名（Key 优先），帮模型一次纠偏。
func TestSkillRead_ErrorsCarryVisibleCandidates(t *testing.T) {
	metas := []*skill.Card{{Key: "alpha", Name: "甲技能"}, {Name: "乙技能"}}
	r := &fakeSkillReader{cards: map[string]*skill.Card{
		"alpha": metas[0],
		"乙技能":   metas[1], // 没配 Key 的按显示名寻址
	}, metas: metas}
	tool := newSkillReadTool(r, 0)

	res, err := tool.Execute(t.Context(), []byte(`{}`))
	require.NoError(t, err)
	assert.Contains(t, res.Error, "name 必填")

	res, err = tool.Execute(t.Context(), []byte(`{"name":"nope"}`))
	require.NoError(t, err)
	assert.Contains(t, res.Error, "可用: alpha, 乙技能", "Key 优先、缺 Key 退显示名")
}

// 视图清单读不到时，错误原样交回、不附加候选段。
func TestSkillRead_NoCandidatesWhenMetasFail(t *testing.T) {
	r := &fakeSkillReader{err: errors.New("视图不可用")}
	tool := newSkillReadTool(r, 0)
	res, err := tool.Execute(t.Context(), []byte(`{"name":"nope"}`))
	require.NoError(t, err)
	assert.Contains(t, res.Error, "skill 不在视图里")
	assert.NotContains(t, res.Error, "可用")
}
