package evaluator

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// 复现方报「断言无鉴别力」：质量拒绝落成正式证伪——verification 记 refuted、
// 评估证据带 quality_gate 标记与拒绝理由，不晋升节点、不交付。
func TestPromote_QualityGateRefutes(t *testing.T) {
	w := &fakeGraphStore{}
	fw := &fakeClaimSink{}
	v := gateWith(w, fakeReplayer{err: ErrAssertNotDiscriminative}, fw).
		WithJudge(stubJudge{verdict: VerdictConfirmed})

	node, err := v.Promote(t.Context(), baseClaim())
	require.NoError(t, err)
	assert.Nil(t, node, "质量拒绝不是晋升：没有 result 节点")
	assert.Empty(t, fw.claims, "不交付")

	require.Len(t, w.verifications, 1)
	ver := w.verifications[0]
	assert.Equal(t, explorationgraph.VerificationRefuted, ver.Outcome)
	var evaluation map[string]any
	require.NoError(t, json.Unmarshal(ver.Evidence, &evaluation))
	assert.Equal(t, true, evaluation["quality_gate"])
	assert.Contains(t, evaluation["reason"], "assert not discriminative", "理由带着包装也认得出根因")
	assert.Equal(t, "prerun", evaluation["phase"])
}
