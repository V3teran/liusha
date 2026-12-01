package main

import (
	"encoding/json"
	"reflect"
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
// 先出现的 flag 排在前面（solver 按探索图节点顺序依次提交）。
func TestFlagExtractor_PreservesSourceOrder(t *testing.T) {
	ex, _ := newFlagExtractor("")
	firstText := `{"statement":"拿到 flag{first}"}`
	secondText := `{"content":"tool output flag{second}"}`
	got := ex.scan(firstText, secondText)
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

// TestFlagExtractor_IgnoresProse 验证默认模式不把 agent 推理文本里的 flag{ 字样当成 flag：
// 彩排中 observation 正文「flag{' 于 /home /srv /data /run 无命中}」被提交过；目标说明里的
// 格式示例 flag{...} 被 agent 复述时同理。真实 flag 不含空白与引号，占位符不是 flag。
func TestFlagExtractor_IgnoresProse(t *testing.T) {
	ex, _ := newFlagExtractor("")
	prose := []string{
		"grep 'flag{' 于 /home /srv /data /run 无命中，继续查 /opt",
		`搜索 "flag{" 关键字 }`,
		"利用 `grep flag{` 过滤 JSON 字段 `{\"ok\":1}`",
		"目标要求形如 flag{...} 的字符串",
		"占位 flag{xxx} 与 flag{***}",
	}
	if got := ex.scan(prose...); len(got) != 0 {
		t.Fatalf("scan = %v, want 空", got)
	}
	// 新方案下陈述含漏洞利用过程描述、行内反引号与中文标点时，真 flag 仍被精准提取。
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

// TestFlagExtractor_NoMatch 验证无匹配时返回空（非 nil 比较也应为空集）。
func TestFlagExtractor_NoMatch(t *testing.T) {
	ex, _ := newFlagExtractor("")
	if got := ex.scan("这里没有旗子", ""); len(got) != 0 {
		t.Fatalf("scan = %v, want 空", got)
	}
}

// TestFlagExtractor_RealCtfResultStatement 钉住本地 CTF 端到端实测里评估者坐实的真实结果陈述
// （多步利用：路径穿越读配置 → 登录换会话 → 取 flag）。适配器要能从这种「漏洞 + 利用过程 + flag」
// 的陈述里准确提取 flag，不被同句里的路径、Cookie、状态码干扰；结果节点的类别是 flag。
func TestFlagExtractor_RealCtfResultStatement(t *testing.T) {
	const content = `{"statement": "通过 /download?file= 路径穿越读取 /app/config.py 拿到管理员口令 admin/Sup3rS3cretPa55，POST /login 建立会话（响应 302 Location: /admin，Set-Cookie: sid=sess-admin-bzx0tl0i）后 GET /admin/flag，响应体返回 flag{e2e_lfi_t0_adm1n_7q2k}。"}`
	st, err := resultStatement(json.RawMessage(content))
	if err != nil {
		t.Fatal(err)
	}
	ex, _ := newFlagExtractor("")
	if got, want := ex.scan(st), []string{"flag{e2e_lfi_t0_adm1n_7q2k}"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("scan = %v, want %v", got, want)
	}
	if cls := resultClaimClass(json.RawMessage(`{"claim_class":"flag"}`)); cls != "flag" {
		t.Fatalf("resultClaimClass = %q, want flag", cls)
	}
}

// TestResultStatement_DecodesEscapes 验证 flag 从解码后的主张陈述里取：JSON 原文里的 &、\\
// 转义不会进入提交的 flag；正文不是对象时没有陈述。
func TestResultStatement_DecodesEscapes(t *testing.T) {
	got, err := resultStatement([]byte(`{"statement":"拿到 flag{a&b} 与 flag{c\\d}"}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := `拿到 flag{a&b} 与 flag{c\d}`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if _, err := resultStatement([]byte(`not json flag{x}`)); err == nil {
		t.Fatal("正文不是 JSON 对象时应报错")
	}
}
