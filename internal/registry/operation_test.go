package registry

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParamOperation(t *testing.T) {
	op, err := ParamOperation("t", json.RawMessage(`{"s":"x","n":7.0,"b":true,"z":null,"o":{"b":1,"a":2},"a":[1,"y"],"skip":1}`), "skip")
	require.NoError(t, err)
	assert.Equal(t, Operation{Tool: "t", Fields: map[string]string{
		"s": "x", "n": "7", "b": "true", "o": `{"a":2,"b":1}`, "a": `[1,"y"]`,
	}}, op, "字符串取原文，数字与布尔取 JSON 写法，对象键序归一；null 视同没给；omit 的参数不计")

	_, err = ParamOperation("t", json.RawMessage(`[1]`))
	assert.Error(t, err)
}

func TestOperationEqual(t *testing.T) {
	a := Operation{Tool: "t", Fields: map[string]string{"x": "1"}}
	assert.True(t, a.Equal(Operation{Tool: "t", Fields: map[string]string{"x": "1"}}))
	assert.False(t, a.Equal(Operation{Tool: "u", Fields: map[string]string{"x": "1"}}))
	assert.False(t, a.Equal(Operation{Tool: "t", Fields: map[string]string{"x": "1", "y": ""}}))
	assert.Equal(t, "", a.Field("y"))
}

func TestParamSpec(t *testing.T) {
	spec, err := ParamSpec("t", json.RawMessage(`{"properties":{
		"b":{"type":"string","description":"乙"},
		"a":{"type":"string","enum":["X","Y"]},
		"n":{"type":"integer","enum":[1,2]},
		"timeout":{"type":"integer"}
	}}`), "timeout")
	require.NoError(t, err)
	assert.Equal(t, OperationSpec{Tool: "t", Fields: []OperationField{
		{Name: "a", Values: []string{"X", "Y"}},
		{Name: "b", Description: "乙"},
		{Name: "n", Values: []string{"1", "2"}},
	}}, spec, "按名字排序，enum 即取值，omit 的参数不列")
	f, ok := spec.Field("b")
	assert.True(t, ok)
	assert.Equal(t, "乙", f.Description)
	_, ok = spec.Field("timeout")
	assert.False(t, ok)

	_, err = ParamSpec("t", json.RawMessage(`{`))
	assert.Error(t, err)
}
