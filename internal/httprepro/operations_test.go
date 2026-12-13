package httprepro

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/evaluator"
	"github.com/V3teran/liusha/internal/registry"
)

// 一次重放先发对照请求、再发配方请求，各是一件操作，按发请求工具的统一写法整理：会话头不计
// （重放会换上新鲜会话）。
func TestReplayerOperations(t *testing.T) {
	r := NewReplayer(http.DefaultClient)
	ops, err := r.Operations(json.RawMessage(`{"kind":"http","recipe":{
		"baseline":{"method":"get","url":"http://127.0.0.1/item?id=1","headers":{"Cookie":"s=1"}},
		"request":{"method":"post","url":"http://127.0.0.1/item","headers":{"Cookie":"s=1","X-A":"b"},"body":"id=1%27"}
	},"assert":{"status_code":500}}`))
	require.NoError(t, err)
	assert.Equal(t, []registry.Operation{
		{Tool: "http_request", Fields: map[string]string{"method": "GET", "url": "http://127.0.0.1/item?id=1"}},
		{Tool: "http_request", Fields: map[string]string{"method": "POST", "url": "http://127.0.0.1/item", "headers": "x-a: b", "body": "id=1'"}},
	}, ops)

	ops, err = r.Operations(json.RawMessage(`{"kind":"http","recipe":{"request":{"url":"http://127.0.0.1/"}},"assert":{}}`))
	require.NoError(t, err)
	assert.Len(t, ops, 1, "没有对照请求只有一件操作")

	for _, bad := range []string{`[1]`, `{"kind":"http","recipe":[1]}`} {
		_, err := r.Operations(json.RawMessage(bad))
		assert.True(t, errors.Is(err, evaluator.ErrInvalidRecipe), bad)
	}
}
