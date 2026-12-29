package workgroup

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 引用清单与回应轮的输入都经它取类别的说法：只有这一份对照，没登记的类别照原代码写。
func TestRef_KindName(t *testing.T) {
	t.Parallel()
	require.Equal(t, "目标", Ref{Kind: "objective"}.KindName())
	require.Equal(t, "假设", Ref{Kind: "hypothesis"}.KindName())
	require.Equal(t, "结果", Ref{Kind: "result"}.KindName())
	require.Equal(t, "custom-kind", Ref{Kind: "custom-kind"}.KindName(), "没登记的类别照原代码写")
}
