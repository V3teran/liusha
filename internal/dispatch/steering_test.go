package dispatch

import (
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/task"
)

// 「人在消息之后停止了任务」只认人停止，先后按任务结束时刻与消息落库时刻比；没有消息时刻不判。
func TestStoppedAfter(t *testing.T) {
	sent := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	before, after := sent.Add(-time.Second), sent.Add(time.Second)
	cases := []struct {
		name   string
		status task.Status
		ending task.Ending
		ended  *time.Time
		want   bool
	}{
		{"进行中的任务不算", task.StatusActive, "", nil, false},
		{"人停止，消息在停止之前", task.StatusAborted, task.EndingStopped, &after, true},
		{"人停止，消息在停止之后", task.StatusAborted, task.EndingStopped, &before, false},
		{"预算用尽不算", task.StatusCompleted, task.EndingBudget, &after, false},
		{"中断达上限不算", task.StatusAborted, task.EndingRetries, &after, false},
		{"没有结束时刻不算", task.StatusAborted, task.EndingStopped, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tk := task.Task{Status: tc.status, Ending: tc.ending, EndedAt: tc.ended}
			if got := stoppedAfter(tk, sent); got != tc.want {
				t.Errorf("stoppedAfter = %v，应为 %v", got, tc.want)
			}
			if stoppedAfter(tk, time.Time{}) {
				t.Error("没有消息时刻不该判为停止在消息之后")
			}
		})
	}
}

// 追加到目标里的要求由系统写「补充要求：」前缀；人自己的消息以同样的写法开头时不再叠一层。
// 实测里照着回执的写法在对话里发「补充要求：只读访问 …」，目标与回执都成了「补充要求：补充要求：…」。
func TestRequirementBody(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"普通消息原样", "只读访问 /info.php", "只读访问 /info.php"},
		{"人自己写了前缀", "补充要求：只读访问 /info.php", "只读访问 /info.php"},
		{"前缀前后的空白不算正文", "  补充要求： 只读访问 /info.php ", "只读访问 /info.php"},
		{"只去掉一层", "补充要求：补充要求：x", "补充要求：x"},
		{"前缀不在开头的不动", "请补充要求：x", "请补充要求：x"},
		{"英文冒号是另一种写法，不动", "补充要求:x", "补充要求:x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requirementBody(tc.in); got != tc.want {
				t.Errorf("requirementBody(%q) = %q，应为 %q", tc.in, got, tc.want)
			}
		})
	}
}
