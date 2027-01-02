package main

import (
	"reflect"
	"strings"
	"testing"
)

// TestFlagExtractor_DefaultPattern 验证默认 flag{...} 模式能抓出 flag 并去重保序。
func TestFlagExtractor_DefaultPattern(t *testing.T) {
	ex, err := newFlagExtractor("")
	if err != nil {
		t.Fatalf("newFlagExtractor: %v", err)
	}
	got := ex.scan("拿到了 flag{abc_123} 和 flag{second}", "重复 flag{abc_123} 再来一次")
	want := []string{"flag{abc_123}", "flag{second}"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("scan = %v, want %v", got, want)
	}
}

// TestFlagExtractor_PreservesSourceOrder 验证来源顺序：按喂入顺序扫描多段文本时，
// 先出现的 flag 排在前面（solver 按台账的顺序号依次喂入）。
func TestFlagExtractor_PreservesSourceOrder(t *testing.T) {
	ex, _ := newFlagExtractor("")
	got := ex.scan("第一条坐实陈述：flag{first}", "第二条坐实陈述：flag{second}")
	want := []string{"flag{first}", "flag{second}"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("scan = %v, want %v", got, want)
	}
}

// TestFlagExtractor_CustomPattern 验证按题目自定义格式覆盖默认正则。
func TestFlagExtractor_CustomPattern(t *testing.T) {
	ex, err := newFlagExtractor(`TSEC\{[^}]+\}`)
	if err != nil {
		t.Fatalf("newFlagExtractor: %v", err)
	}
	got := ex.scan("答案是 TSEC{x9y8} 这个", "flag{not_this_format}")
	want := []string{"TSEC{x9y8}"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("scan = %v, want %v", got, want)
	}
}

// TestFlagExtractor_InvalidPattern 验证非法正则直接报错，不静默吞。
func TestFlagExtractor_InvalidPattern(t *testing.T) {
	if _, err := newFlagExtractor(`flag\{[`); err == nil {
		t.Fatal("非法正则应报错，实际 nil")
	}
}

// TestFlagExtractor_IgnoresProse 验证默认模式不把坐实陈述里的叙述当成 flag：
// 彩排中观察正文「flag{' 于 /home /srv /data /run 无命中}」被提交过；目标说明里的格式示例
// flag{...} 被 agent 复述时同理。真实 flag 不含空白与引号，占位符不是 flag。
func TestFlagExtractor_IgnoresProse(t *testing.T) {
	ex, _ := newFlagExtractor("")
	prose := []string{
		"grep 'flag{' 于 /home /srv /data /run 无命中，继续查 /opt",
		`搜索 "flag{" 关键字 }`,
		"利用 `grep flag{` 过滤 JSON 字段 `{\"ok\":1}`",
		"目标要求形如 flag{...} 的字符串",
		"占位 flag{xxx} 与 flag{***} 与 flag{XX} 与 flag{……}",
	}
	if got := ex.scan(prose...); len(got) != 0 {
		t.Fatalf("scan = %v, want 空", got)
	}
	// 陈述含漏洞利用过程描述、行内反引号与中文标点时，真 flag 仍被精准提取。
	rich := "通过 `/download?file=../../app/config.py` 路径穿越读出管理员口令，登录 `/admin` 后在 `/admin/flag` 取得 `flag{d0c_v1ew3r-0k}`。"
	if got := ex.scan(rich); !reflect.DeepEqual(got, []string{"flag{d0c_v1ew3r-0k}"}) {
		t.Fatalf("scan(rich) = %v, want [flag{d0c_v1ew3r-0k}]", got)
	}
	// 同一段文字里的真 flag 照常命中。
	got := ex.scan("grep 'flag{' 无命中；读 /flag 得到 flag{d0c_v1ew3r-0k}")
	if want := []string{"flag{d0c_v1ew3r-0k}"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("scan = %v, want %v", got, want)
	}
}

// TestFlagExtractor_AllowsInnerSpaces 题目真把 flag 设成 flag{hello world} 时要提得出来（提不出
// 就是白丢一道题）；首尾带空白的 flag{ ... }、flag{ x } 是格式示例的写法，不是 flag。
func TestFlagExtractor_AllowsInnerSpaces(t *testing.T) {
	ex, _ := newFlagExtractor("")
	got := ex.scan("在 /admin/flag 取得 flag{hello world}。")
	if want := []string{"flag{hello world}"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("scan = %v, want %v", got, want)
	}
	if got := ex.scan("形如 flag{ ... } 的字符串", "写成 flag{ x } 的样子", "flag{a b } 与 flag{ a}"); len(got) != 0 {
		t.Fatalf("首尾带空白的不应提取：%v", got)
	}
	// 花括号、引号与反引号照旧不允许：命令片段里的 flag{' … } 不是 flag。
	for _, prose := range []string{
		"grep 'flag{' 于 /home /srv 无命中，继续查 /opt",
		`搜索 "flag{" 关键字 }`,
		"利用 `grep flag{` 过滤 JSON 字段 `{\"ok\":1}`",
	} {
		if got := ex.scan(prose); len(got) != 0 {
			t.Fatalf("scan(%q) = %v, want 空", prose, got)
		}
	}
}

// TestFlagExtractor_KeepsSingleCharacterFlag 单个字符的 flag{x} 不当作占位：题目真把 flag 设成
// 这么短的串时，静默丢掉它等于白丢一道题；误提一次占位只是平台判错，不扣分。
func TestFlagExtractor_KeepsSingleCharacterFlag(t *testing.T) {
	ex, _ := newFlagExtractor("")
	for _, flag := range []string{"flag{x}", "flag{X}", "flag{.}", "flag{?}", "flag{y}"} {
		if got := ex.scan("取得 " + flag); !reflect.DeepEqual(got, []string{flag}) {
			t.Errorf("scan(%q) = %v, want [%q]", flag, got, flag)
		}
	}
	// 至少两个字符的全占位串照旧丢弃。
	for _, flag := range []string{"flag{xx}", "flag{..}", "flag{XX}", "flag{...}", "flag{***}"} {
		if got := ex.scan("形如 " + flag); len(got) != 0 {
			t.Errorf("scan(%q) = %v, want 空", flag, got)
		}
	}
}

// TestFlagExtractor_NoMatch 验证无匹配时返回空（非 nil 比较也应为空集）。
func TestFlagExtractor_NoMatch(t *testing.T) {
	ex, _ := newFlagExtractor("")
	if got := ex.scan("这里没有旗子", ""); len(got) != 0 {
		t.Fatalf("scan = %v, want 空", got)
	}
}

// TestFlagExtractor_AcceptsUpToPlatformLimit 平台接受的 flag 长度是 1~4096：到上限的照常提取，
// 超长的不提（提交必被拒）。默认正则与自定义正则都守住这条线。
func TestFlagExtractor_AcceptsUpToPlatformLimit(t *testing.T) {
	inner := strings.Repeat("a", maxFlagLength-len("flag{}"))
	atLimit := "flag{" + inner + "}"
	if len(atLimit) != maxFlagLength {
		t.Fatalf("构造的 flag 长度 %d，应为 %d", len(atLimit), maxFlagLength)
	}
	over := "flag{" + inner + "a}"

	ex, _ := newFlagExtractor("")
	if got := ex.scan("拿到 " + atLimit); !reflect.DeepEqual(got, []string{atLimit}) {
		t.Fatalf("到上限的 flag 应提取，实际 %d 个", len(got))
	}
	if got := ex.scan("拿到 " + over); len(got) != 0 {
		t.Fatalf("超长的 flag 不应提取，实际 %d 个", len(got))
	}

	wide, _ := newFlagExtractor(`flag\{[^}]+\}`)
	if got := wide.scan(over); len(got) != 0 {
		t.Fatalf("自定义正则下超长的 flag 也不应提取，实际 %d 个", len(got))
	}
}

// TestFlagExtractor_SkipsEmptyMatches 平台只收长度 1~4096 的 flag：自定义正则能匹配空串时，
// 空串不作为候选（提交必被拒）。
func TestFlagExtractor_SkipsEmptyMatches(t *testing.T) {
	ex, err := newFlagExtractor(`a*`)
	if err != nil {
		t.Fatal(err)
	}
	if got := ex.scan("取得 aaa", "这里没有"); !reflect.DeepEqual(got, []string{"aaa"}) {
		t.Fatalf("scan = %v, want [aaa]", got)
	}
}

// TestFlagExtractor_RealCtfStatement 钉住本地 CTF 端到端实测里评估者坐实的真实结果陈述
// （多步利用：路径穿越读配置 → 登录换会话 → 取 flag）。台账的 summary 就是这段陈述原文，适配器
// 要从中准确提取 flag，不被同句里的路径、Cookie、状态码干扰。
func TestFlagExtractor_RealCtfStatement(t *testing.T) {
	const statement = "通过 /download?file= 路径穿越读取 /app/config.py 拿到管理员口令 admin/Sup3rS3cretPa55，POST /login 建立会话（响应 302 Location: /admin，Set-Cookie: sid=sess-admin-bzx0tl0i）后 GET /admin/flag，响应体返回 flag{e2e_lfi_t0_adm1n_7q2k}。"
	ex, _ := newFlagExtractor("")
	if got, want := ex.scan(statement), []string{"flag{e2e_lfi_t0_adm1n_7q2k}"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("scan = %v, want %v", got, want)
	}
}
