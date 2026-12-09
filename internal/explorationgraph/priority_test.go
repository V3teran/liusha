package explorationgraph

import "testing"

// 优先级五档：大小写与空白从宽；任务要的答案本身定 info；未知值归 medium。
func TestNormalizePriority(t *testing.T) {
	for in, want := range map[string]Priority{
		" Critical ": PriorityCritical,
		"high":       PriorityHigh,
		"medium":     PriorityMedium,
		"LOW":        PriorityLow,
		"info":       PriorityInfo,
		"":           PriorityMedium,
		"urgent":     PriorityMedium,
	} {
		if got := NormalizePriority(in); got != want {
			t.Errorf("NormalizePriority(%q) = %q，want %q", in, got, want)
		}
	}
}
