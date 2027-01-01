package audit

import (
	"reflect"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/override"
)

type diffNested struct {
	Host string `json:"host"`
}

type diffDoc struct {
	Name    string     `json:"name"`
	Body    string     `json:"body"`
	Limit   int        `json:"limit"`
	Tags    []string   `json:"tags"`
	Nested  diffNested `json:"nested"`
	Enabled bool       `json:"enabled"`
}

func before() diffDoc {
	return diffDoc{Name: "扫描", Body: "正文", Limit: 50, Tags: []string{"nmap"}, Nested: diffNested{Host: "a.local"}, Enabled: true}
}

// Diff 只列值变了的字段，各带写入前后的值；嵌套的对象、名单整体比；什么都没变返回 nil。
func TestDiff(t *testing.T) {
	if got := Diff(before(), before()); got != nil {
		t.Fatalf("没变应返回 nil，得 %v", got)
	}

	after := before()
	after.Limit, after.Tags, after.Nested.Host, after.Enabled = 200, []string{"nmap", "sqlmap"}, "b.local", false
	got := Diff(before(), after)
	want := map[string]Change{
		"limit":   {From: float64(50), To: float64(200)},
		"tags":    {From: []any{"nmap"}, To: []any{"nmap", "sqlmap"}},
		"nested":  {From: map[string]any{"host": "a.local"}, To: map[string]any{"host": "b.local"}},
		"enabled": {From: true, To: false},
	}
	if len(got) != len(want) {
		t.Fatalf("应只列变了的四个字段，得 %v", got)
	}
	for name, w := range want {
		if !reflect.DeepEqual(got[name], w) {
			t.Errorf("%s: 得 %+v，要 %+v", name, got[name], w)
		}
	}

	// 写入前没有这个资源：全部字段都是从无到有
	created := Diff(nil, diffDoc{Name: "新"})
	if len(created) != 6 || !reflect.DeepEqual(created["name"], Change{From: nil, To: "新"}) || !reflect.DeepEqual(created["enabled"], Change{From: nil, To: false}) {
		t.Fatalf("从无到有应列出全部字段，得 %v", created)
	}
}

// 长文本只留预览：章程、场景正文这类几千字的字段，审计里记认得出的开头就够。
func TestDiff_PreviewsLongText(t *testing.T) {
	long := strings.Repeat("章", 300)
	got := Diff(diffDoc{Body: ""}, diffDoc{Body: long})
	if !reflect.DeepEqual(got["body"], Change{From: "", To: Preview(long)}) {
		t.Fatalf("长文本应截成预览，得 %+v", got["body"])
	}
	if body := got["body"].To.(string); len([]rune(body)) > PreviewRunes+1 {
		t.Fatalf("预览不该超过 %d 字加省略号，得 %d 字", PreviewRunes, len([]rune(body)))
	}
}

// 已经是映射的值（如系统设置的生效值 override.Document）同样按顶层字段比。
func TestDiff_AcceptsMaps(t *testing.T) {
	a := override.Document{"limit": []byte(`50`), "name": []byte(`"x"`)}
	b := override.Document{"limit": []byte(`200`), "name": []byte(`"x"`)}
	got := Diff(a, b)
	if len(got) != 1 || !reflect.DeepEqual(got["limit"], Change{From: float64(50), To: float64(200)}) {
		t.Fatalf("映射应按顶层字段比，得 %v", got)
	}
}

func TestDiff_RemovedFields(t *testing.T) {
	type optional struct {
		Name string `json:"name,omitempty"`
	}
	long := strings.Repeat("字", PreviewRunes+1)
	got := Diff(optional{Name: long}, optional{})
	if !reflect.DeepEqual(got, map[string]Change{"name": {From: Preview(long), To: nil}}) {
		t.Fatalf("清空后省略的字段也要留下原值预览，得 %v", got)
	}
	if got := Diff(make(chan int), map[string]string{"name": "x"}); got != nil {
		t.Fatalf("无法读取写入前的值不能当成新建：%v", got)
	}
	if got := Diff(map[string]string{"name": "x"}, make(chan int)); got != nil {
		t.Fatalf("无法读取写入后的值不能当成所有字段已删除：%v", got)
	}
}

// Compact 按 JSON 解开一个值并截短长文本；解不开的原样返回。
func TestCompact(t *testing.T) {
	long := strings.Repeat("长", 250)
	got := Compact(map[string]any{"name": "x", "body": long, "nested": map[string]any{"note": long}, "list": []any{long, 1}})
	want := map[string]any{"name": "x", "body": Preview(long), "nested": map[string]any{"note": Preview(long)}, "list": []any{Preview(long), float64(1)}}
	if len(got.(map[string]any)) != len(want) {
		t.Fatalf("Compact: 得 %v", got)
	}
	for k, w := range want {
		if !reflect.DeepEqual(got.(map[string]any)[k], w) {
			t.Errorf("%s: 得 %v，要 %v", k, got.(map[string]any)[k], w)
		}
	}

	if got := Compact(diffDoc{Name: "n"}); !reflect.DeepEqual(got, map[string]any{
		"name": "n", "body": "", "limit": float64(0), "tags": nil, "nested": map[string]any{"host": ""}, "enabled": false,
	}) {
		t.Fatalf("结构体应解成映射: %v", got)
	}
	if Compact(nil) != nil {
		t.Fatalf("nil 应还是 nil，得 %v", Compact(nil))
	}
	// 解不开的值原样返回，不丢
	unmarshalable := make(chan int)
	if Compact(unmarshalable) != any(unmarshalable) {
		t.Fatalf("解不开的值应原样返回，得 %v", Compact(unmarshalable))
	}
}
