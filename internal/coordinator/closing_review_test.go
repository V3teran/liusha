package coordinator

import (
	"context"
	"testing"

	"github.com/V3teran/liusha/internal/planner"
)

type identityReviewer struct{ seen string }

func (r *identityReviewer) ReviewClosings(ctx context.Context, _ planner.ClosingReview) (map[string]string, error) {
	r.seen = AgentFromContext(ctx)
	return nil, nil
}

// 复核在规划者的那一轮里同步发生：转交时换成监察者的身份，复核里的工具调用才不被记到规划者名下。
func TestClosingReview_RunsAsMonitor(t *testing.T) {
	reviewer := &identityReviewer{}
	review := &monitorReviewer{monitor: reviewer}
	if _, err := review.ReviewClosings(WithAgent(context.Background(), "planner"), planner.ClosingReview{}); err != nil {
		t.Fatal(err)
	}
	if reviewer.seen != "monitor" {
		t.Fatalf("复核时的身份 = %q，want monitor", reviewer.seen)
	}
}
