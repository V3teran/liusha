package audit

import (
	"encoding/json"
	"reflect"
)

// Change 是一个字段在一次写入前后的值（已收进审计详情能承受的大小，见 Compact）。
type Change struct {
	From any `json:"from"`
	To   any `json:"to"`
}

// Diff 比出一次写入真正改了什么：before、after 是同一个资源写入前、写入后的生效值——带 json 标签
// 的结构体，或已经是映射的值——按顶层字段逐个比，只列值变了的。长文本只留预览。什么都没变返回
// nil：内容没变的写入不算发生过的操作，调用方据此不落审计。
func Diff(before, after any) map[string]Change {
	b, a := jsonObject(before), jsonObject(after)
	if a == nil {
		return nil // 读不到新对象不代表所有字段都被删除
	}
	var out map[string]Change
	for name, av := range a {
		if bv, ok := b[name]; ok && reflect.DeepEqual(bv, av) {
			continue
		}
		if out == nil {
			out = make(map[string]Change, len(a))
		}
		out[name] = Change{From: compactValue(b[name]), To: compactValue(av)}
	}
	// 清空后被 omitempty 省略的字段只在旧对象里出现。
	for name, bv := range b {
		if _, ok := a[name]; ok {
			continue
		}
		if out == nil {
			out = make(map[string]Change)
		}
		out[name] = Change{From: compactValue(bv)}
	}
	return out
}

// Compact 把一个值收进审计详情里：按 JSON 解开（结构体变成映射），过长的字符串截成预览。解不开的
// 值原样返回。
func Compact(v any) any {
	decoded, ok := decode(v)
	if !ok {
		return v
	}
	return compactValue(decoded)
}

// jsonObject 把一个值解成「顶层字段 → 值」；不是 JSON 对象的值得到 nil。
func jsonObject(v any) map[string]any {
	decoded, ok := decode(v)
	if !ok {
		return nil
	}
	m, _ := decoded.(map[string]any)
	return m
}

func decode(v any) (any, bool) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var decoded any
	if err := json.Unmarshal(b, &decoded); err != nil {
		return nil, false
	}
	return decoded, true
}

// compactValue 递归地截短过长的字符串，其余原样。
func compactValue(v any) any {
	switch x := v.(type) {
	case string:
		return Preview(x)
	case map[string]any:
		for k, e := range x {
			x[k] = compactValue(e)
		}
	case []any:
		for i, e := range x {
			x[i] = compactValue(e)
		}
	}
	return v
}
