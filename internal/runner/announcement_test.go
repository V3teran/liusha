package runner

import "testing"

// 任务没有工作群（纯后台扫描、会话已删除）时没有公告来源：不查库，系统提示词里也就没有这一块。
func TestAnnouncementSource_NoneWithoutWorkgroup(t *testing.T) {
	h := &Handler{}
	if got := h.announcementSource(""); got != nil {
		t.Fatalf("没有会话就不该有公告来源，得 %v", got)
	}
}
