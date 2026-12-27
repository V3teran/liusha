package corpus

import (
	"github.com/stretchr/testify/require"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEntryCode(t *testing.T) {
	assert.Equal(t, "K1", Entry{Seq: 1}.Code())
	assert.Equal(t, "K128", Entry{Seq: 128}.Code())
}

func TestParseCode(t *testing.T) {
	for _, ok := range []struct {
		in string
		n  int64
	}{{"K12", 12}, {"k12", 12}, {" K12 ", 12}, {"K1", 1}} {
		n, err := ParseCode(ok.in)
		require.NoError(t, err, ok.in)
		assert.Equal(t, ok.n, n, ok.in)
	}
	// 审批规则、通用约束的编号与随手写的文字都不是知识的编号
	for _, bad := range []string{"", "K", "K0", "K-1", "K1a", "H1", "C1", "12", "Ｋ1"} {
		_, err := ParseCode(bad)
		assert.ErrorIs(t, err, ErrInvalid, bad)
	}
}

func TestListQuery_Sort(t *testing.T) {
	assert.NoError(t, ListQuery{}.Validate(), "不写排序 = 最近更新")
	assert.NoError(t, ListQuery{Sort: SortUpdated}.Validate())
	assert.NoError(t, ListQuery{Sort: SortFailed}.Validate())
	require.ErrorIs(t, ListQuery{Sort: "popular"}.Validate(), ErrInvalid)

	assert.Equal(t, "c.updated_at DESC, c.id", ListQuery{}.order())
	assert.Equal(t, "c.updated_at DESC, c.id", ListQuery{Sort: SortUpdated}.order())
	assert.Contains(t, ListQuery{Sort: SortFailed}.order(), "a.outcome = 'failed') DESC",
		"按没做成的采用次数排：只数没做成，做成的不参与")
}
