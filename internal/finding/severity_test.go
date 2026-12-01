package finding

import "testing"

// 评级收进五档词表：词表内的大小写与空白从宽，空值与词表之外的归缺省档 medium。
func TestNormalizeSeverity(t *testing.T) {
	cases := map[string]string{
		"critical": "critical", "HIGH": "high", " Low ": "low", "info": "info",
		"": "medium", "P1": "medium", "severe": "medium",
	}
	for in, want := range cases {
		if got := NormalizeSeverity(in); got != want {
			t.Errorf("NormalizeSeverity(%q) = %q, want %q", in, got, want)
		}
	}
	if Severities[2] != SeverityMedium {
		t.Fatalf("缺省档应是词表里由重到轻的第三档: %v", Severities)
	}
}

// 判定只认词表里的档（大小写与空白从宽）；空值与词表之外为否——台账筛选据此报 400，而不是筛出空表。
func TestValidSeverity(t *testing.T) {
	for in, want := range map[string]bool{"critical": true, "HIGH": true, " Low ": true, "info": true, "": false, "P1": false, "severe": false} {
		if got := ValidSeverity(in); got != want {
			t.Errorf("ValidSeverity(%q) = %v，期望 %v", in, got, want)
		}
	}
}

// 处置状态是封闭的五态：词表内为真（大小写与空白从宽），空值与其他取值为否。
func TestValidStatus(t *testing.T) {
	if len(Statuses) != 5 {
		t.Fatalf("处置状态应为五态: %v", Statuses)
	}
	for _, s := range append([]string{"OPEN", " Fixed "}, Statuses...) {
		if !ValidStatus(s) {
			t.Errorf("ValidStatus(%q) 应为真", s)
		}
	}
	for _, s := range []string{"", "done", "closed", "reopen"} {
		if ValidStatus(s) {
			t.Errorf("ValidStatus(%q) 应为否", s)
		}
	}
}
