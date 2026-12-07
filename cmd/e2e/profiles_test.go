package main

import (
	"strings"
	"testing"
)

func profileNames(ps []profile) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.name
	}
	return out
}

func TestSelectProfiles_ByName(t *testing.T) {
	got, err := selectProfiles([]string{"xss"})
	if err != nil {
		t.Fatalf("意外错误: %v", err)
	}
	if names := profileNames(got); len(names) != 1 || names[0] != "xss" {
		t.Fatalf("应只选中 xss，得 %v", names)
	}
}

func TestSelectProfiles_NoArgsSelectsAllSorted(t *testing.T) {
	got, err := selectProfiles(nil)
	if err != nil {
		t.Fatalf("意外错误: %v", err)
	}
	names := profileNames(got)
	if len(names) != len(profiles) {
		t.Fatalf("无参应选中全部 %d 个 profile，得 %v", len(profiles), names)
	}
	for i := 1; i < len(names); i++ {
		if names[i-1] > names[i] {
			t.Fatalf("应按字典序，得 %v", names)
		}
	}
}

func TestSelectProfiles_CaseInsensitiveAndDeduped(t *testing.T) {
	got, err := selectProfiles([]string{"XSS", " xss ", "full"})
	if err != nil {
		t.Fatalf("意外错误: %v", err)
	}
	if names := strings.Join(profileNames(got), ","); names != "xss,full" {
		t.Fatalf("应去重且保持参数顺序，得 %s", names)
	}
}

func TestSelectProfiles_UnknownListsKnown(t *testing.T) {
	_, err := selectProfiles([]string{"nope"})
	if err == nil || !strings.Contains(err.Error(), "full") || !strings.Contains(err.Error(), "xss") {
		t.Fatalf("未知 profile 应报错并列出可选项，得 %v", err)
	}
}

func TestSelectProfiles_RejectsRetiredModePrefix(t *testing.T) {
	if _, err := selectProfiles([]string{"active:xss"}); err == nil {
		t.Fatal("已退役的 active: 前缀不应再被接受")
	}
}

// 剧本的靶机地址由运行者给出、且只能是本地测试设施（回环或内网）：剧本里写死的地址
// 归属一变，验收就会对不属于自己的主机发起测试。
func TestParseTarget(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:34280", "http://192.168.1.5:34280/", "http://localhost:8080", "http://10.0.0.7", "http://[::1]:8080"} {
		if _, err := parseTarget(ok); err != nil {
			t.Errorf("%s 应接受: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "http://203.0.113.10:34280", "http://example.com", "ftp://127.0.0.1", "127.0.0.1:34280"} {
		if _, err := parseTarget(bad); err == nil {
			t.Errorf("%q 应拒绝", bad)
		}
	}
}

// 简报里写的是运行者给出的靶机地址，不带任何写死的地址。自有流程的剧本没有 profile.brief（简报由
// 它的流程在下发时生成），带着也不会被用到。
func TestBriefUsesTarget(t *testing.T) {
	briefs := map[string]func(string) string{"approval": approvalBrief}
	for name, p := range profiles {
		if p.play != nil {
			if p.brief != nil {
				t.Errorf("%s 有自己的流程，profile.brief 不会被用到", name)
			}
			continue
		}
		briefs[name] = p.brief
	}
	for name, brief := range briefs {
		b := brief("http://127.0.0.1:34280")
		if !strings.Contains(b, "http://127.0.0.1:34280/login.php") {
			t.Errorf("%s 的简报应指向给出的靶机: %s", name, b)
		}
	}
}
