package registry

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// Operation 是一次调用要对外做的一件事：哪个工具做的，连同整理成统一写法的参数——补上缺省值、
// 统一大小写，去掉不改变「做了什么」的参数（超时、标签、分页）。审批规则按它匹配，「是不是同
// 一个操作」也按它比：两次调用整理后的参数一字不差，就是同一个操作。
type Operation struct {
	Tool   string            `json:"tool"`
	Fields map[string]string `json:"fields"`
}

// Equal 报告两个操作是不是同一个操作。
func (o Operation) Equal(other Operation) bool {
	return o.Tool == other.Tool && maps.Equal(o.Fields, other.Fields)
}

// Field 返回参数的值（没有这个参数为空串）。
func (o Operation) Field(name string) string { return o.Fields[name] }

// Acting 是会作用到外部的工具：调用它会对外面的对象或它的环境做出改动、发出请求，而不只是
// 读取本地的资料。这类工具按各自的统一写法说出操作（其余工具的操作是参数原样，见 ParamOperation）；
// 哪些角色能调用、调用之前要过什么门，由使用方决定。
type Acting interface {
	Tool
	// Operations 说出一次调用要对外做的操作。一次调用通常做一件事；也可能做几件（重放一份复现
	// 配方会先发对照请求，再发配方请求）。参数取不出来时返回错误。
	Operations(args json.RawMessage) ([]Operation, error)
}

// OperationSpec 说明一个工具的操作有哪些参数：审批规则只能写这些参数。
type OperationSpec struct {
	Tool   string           `json:"tool"`
	Fields []OperationField `json:"fields"`
}

// OperationField 是操作的一个参数。
type OperationField struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Values 是参数的全部取值（参数有固定取值时），规则里「是」的值只能从中选。
	Values []string `json:"values,omitempty"`
}

// Field 按名取参数的说明。
func (s OperationSpec) Field(name string) (OperationField, bool) {
	for _, f := range s.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return OperationField{}, false
}

// ParamSpec 从工具的参数 schema 推出操作的参数说明：schema 里的每个参数，去掉 omit 列出的。
// 参数按名字排序；带 enum 的参数，取值即 enum。
func ParamSpec(tool string, schema json.RawMessage, omit ...string) (OperationSpec, error) {
	var s struct {
		Properties map[string]struct {
			Description string            `json:"description"`
			Enum        []json.RawMessage `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema, &s); err != nil {
		return OperationSpec{}, fmt.Errorf("工具 %s 的参数 schema 无法解析: %w", tool, err)
	}
	spec := OperationSpec{Tool: tool}
	for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
		if slices.Contains(omit, name) {
			continue
		}
		p := s.Properties[name]
		f := OperationField{Name: name, Description: p.Description}
		for _, v := range p.Enum {
			f.Values = append(f.Values, scalarText(v))
		}
		spec.Fields = append(spec.Fields, f)
	}
	return spec, nil
}

// ParamOperation 按参数原样整理出一个操作：参数是对象，每个参数（omit 列出的除外）写成文字——
// 字符串取原文，数字与布尔取 JSON 写法，对象与数组取紧凑的 JSON 写法；没有给的参数不出现，给了
// null 的视同没给（与不写这个参数是同一个操作）。有专门写法的工具（缺省值、大小写）自己整理，不用它。
func ParamOperation(tool string, args json.RawMessage, omit ...string) (Operation, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(args, &m); err != nil {
		return Operation{}, fmt.Errorf("参数不是 JSON 对象: %w", err)
	}
	fields := make(map[string]string, len(m))
	for k, v := range m {
		if slices.Contains(omit, k) || strings.TrimSpace(string(v)) == "null" {
			continue
		}
		fields[k] = scalarText(v)
	}
	return Operation{Tool: tool, Fields: fields}, nil
}

// scalarText 把一个 JSON 值写成文字（见 ParamOperation）。
func scalarText(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var anyV any
	if json.Unmarshal(v, &anyV) == nil {
		switch x := anyV.(type) {
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64)
		case bool:
			return strconv.FormatBool(x)
		}
		if b, err := json.Marshal(anyV); err == nil {
			return string(b)
		}
	}
	return strings.TrimSpace(string(v))
}
