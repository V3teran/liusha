package approval

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/registry"
)

// 一次审批决定的是它记下的操作：同一个操作（工具相同、整理后的参数一字不差）才算被它覆盖。
func TestRequestCovers(t *testing.T) {
	op := func(cmd string) registry.Operation {
		return registry.Operation{Tool: "command_run", Fields: map[string]string{"command": cmd}}
	}
	r := Request{Operations: []registry.Operation{op("a"), op("b")}}
	assert.True(t, r.Covers(op("b")))
	assert.False(t, r.Covers(op("c")))
	assert.False(t, r.Covers(registry.Operation{Tool: "web_fetch", Fields: map[string]string{"command": "a"}}), "工具不同不是同一个操作")
	assert.False(t, r.Covers(registry.Operation{Tool: "command_run", Fields: map[string]string{"command": "a", "x": ""}}),
		"多了一个参数不是同一个操作")
}

func TestRequestDecided(t *testing.T) {
	for s, want := range map[Status]bool{StatusPending: false, StatusApproved: true, StatusRejected: true, StatusWithdrawn: false} {
		assert.Equal(t, want, Request{Status: s}.Decided(), string(s))
	}
}

func TestNormalizeNote(t *testing.T) {
	n, err := NormalizeNote("  理由  ")
	require.NoError(t, err)
	assert.Equal(t, "理由", n)
	_, err = NormalizeNote(strings.Repeat("长", MaxNoteRunes+1))
	assert.ErrorIs(t, err, ErrInvalid)
}

// decided 构造一次已决定的审批（测试用）。
func decided(id string, s Status, at time.Time, ops ...registry.Operation) Request {
	return Request{ID: id, Status: s, DecidedAt: &at, RuleCode: "H1", RuleName: "删数据", Note: "不行。", Operations: ops}
}
