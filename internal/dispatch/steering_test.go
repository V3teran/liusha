package dispatch

import "testing"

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
