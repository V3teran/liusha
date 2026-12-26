package reasontest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/reasoning"
)

func TestTapRecordsEverythingHandedToIt(t *testing.T) {
	tap := New()
	ctx := context.Background()
	tap.TextDelta(ctx, "先")
	tap.ThinkingDelta(ctx, "想")
	tap.TextDelta(ctx, "生")
	tap.Step(ctx, runtime.Step{ID: "s1", Text: "先", Thinking: "想"})
	tap.Done(ctx, reasoning.Round{Summary: "终稿"})

	assert.Equal(t, "先生", tap.Text())
	assert.Equal(t, []string{"先", "生"}, tap.TextDeltas())
	assert.Equal(t, "想", tap.Thinking())
	assert.Equal(t, []runtime.Step{{ID: "s1", Text: "先", Thinking: "想"}}, tap.Steps())
	assert.Equal(t, []reasoning.Round{{Summary: "终稿"}}, tap.Rounds())

	// 交出去的是副本：改它不影响记录
	deltas := tap.TextDeltas()
	deltas[0] = "改了"
	assert.Equal(t, "先生", tap.Text())
}
