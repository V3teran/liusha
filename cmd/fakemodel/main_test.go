package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
)

// 端到端测试驾驭独立进程的那条路：换脚本 → liusha 的请求进来 → 读回调用 → 清空。
func TestControlInterfaceScriptsTheModel(t *testing.T) {
	server := httptest.NewServer(newMux(llmtest.New()))
	t.Cleanup(server.Close)

	// 还没有脚本：请求回 500，读回的状态里记着「脚本用完又来了」。
	status, body := call(t, server.URL, "planner", "在吗")
	require.Equal(t, http.StatusInternalServerError, status, body)
	var snap llmtest.Status
	_, body = do(t, server.URL, http.MethodGet, "/~llmtest/status", "")
	require.NoError(t, json.Unmarshal([]byte(body), &snap))
	require.Len(t, snap.Calls, 1)
	assert.Equal(t, llm.CallPlanner, snap.Calls[0].Role)
	assert.Equal(t, 1, snap.Exhausted)

	status, body = do(t, server.URL, http.MethodPost, "/~llmtest/script", `{"steps":[
		{"kind":"reply","content":"第一次"},
		{"kind":"tool_call","name":"lookup","arguments":"{\"key\":\"a\"}"},
		{"kind":"fail","fault":"overloaded"}
	]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, `{"steps":3}`, strings.TrimSpace(body))

	// 模型请求带着密钥按 /<角色名>/… 进来，照脚本应答。
	status, body = call(t, server.URL, "executor", "在吗")
	require.Equal(t, http.StatusOK, status, body)
	var reply struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &reply))
	require.Len(t, reply.Choices, 1)
	assert.Equal(t, "第一次", reply.Choices[0].Message.Content)
	assert.Equal(t, "stop", reply.Choices[0].FinishReason)

	// 密钥不对：401。liusha 里 provider 的密钥要与 -key 给的那一把一致。
	req, err := http.NewRequest(http.MethodPost, server.URL+"/executor/chat/completions", strings.NewReader(`{"model":"x"}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer 不是这一把")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// 换脚本从头记账：状态里读得到每次调用是替谁发的、交给了模型什么。
	_, body = do(t, server.URL, http.MethodGet, "/~llmtest/status", "")
	require.NoError(t, json.Unmarshal([]byte(body), &snap))
	require.Len(t, snap.Calls, 1, "凭据不对的请求不进记录")
	assert.Equal(t, llm.CallExecutor, snap.Calls[0].Role)
	assert.Zero(t, snap.Exhausted)
	assert.Equal(t, "在吗", snap.Calls[0].LastUser())

	// 有一步不合法：400，原来的脚本不动（过载那一步还在）。
	status, body = do(t, server.URL, http.MethodPost, "/~llmtest/script", `{"steps":[{"kind":"reply","content":"x"},{"kind":"magic"}]}`)
	assert.Equal(t, http.StatusBadRequest, status, body)
	assert.Equal(t, `第 2 步: llmtest: 不认识的脚本步骤 "magic"`, strings.TrimSpace(body))
	// 原来的脚本按步接着走：下一步是工具调用，再下一步是过载。
	status, body = call(t, server.URL, "monitor", "接着")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"name":"lookup"`)
	status, body = call(t, server.URL, "monitor", "再接着")
	assert.Equal(t, http.StatusServiceUnavailable, status, "换脚本失败没有把原来的脚本挤掉：%s", body)

	status, body = do(t, server.URL, http.MethodPost, "/~llmtest/script", `{`)
	assert.Equal(t, http.StatusBadRequest, status, body)

	// 清空之后从头开始。
	status, _ = do(t, server.URL, http.MethodPost, "/~llmtest/reset", "")
	assert.Equal(t, http.StatusNoContent, status)
	status, body = do(t, server.URL, http.MethodGet, "/~llmtest/status", "")
	require.Equal(t, http.StatusOK, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &snap))
	assert.Empty(t, snap.Calls)
	assert.Zero(t, snap.Exhausted)
}

// call 以 liusha 的口吻替 role 发一次模型请求，返回状态码与响应体。
func call(t *testing.T, base, role, content string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/"+role+"/chat/completions",
		strings.NewReader(`{"model":"x","messages":[{"role":"user","content":"`+content+`"}]}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer llmtest-key")
	return send(t, req)
}

// do 发一个控制请求，返回状态码与响应体。
func do(t *testing.T, base, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, strings.NewReader(body))
	require.NoError(t, err)
	return send(t, req)
}

// send 发出一个请求，返回状态码与响应体。
func send(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(out)
}

// 带角色的换脚本只换那一个角色：全局兜底与调用记录照旧。此前两个加载调用都无条件执行，换角色
// 脚本时把全局脚本整份顶掉、调用记录清零——之后执行者、评估者开始消费本属于规划者的步骤。
func TestControlInterface_RoleScriptLeavesTheGlobalScript(t *testing.T) {
	server := httptest.NewServer(newMux(llmtest.New()))
	t.Cleanup(server.Close)

	status, body := do(t, server.URL, http.MethodPost, "/~llmtest/script", `{"steps":[{"kind":"reply","content":"全局"},{"kind":"reply","content":"全局二"}]}`)
	require.Equal(t, http.StatusOK, status, body)
	status, body = do(t, server.URL, http.MethodPost, "/~llmtest/script", `{"role":"planner","steps":[{"kind":"reply","content":"规划"},{"kind":"reply","content":"规划二"}]}`)
	require.Equal(t, http.StatusOK, status, body)

	status, body = call(t, server.URL, "planner", "在吗")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "规划")
	status, body = call(t, server.URL, "executor", "在吗")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "全局", "全局兜底不该被换角色脚本顶掉")
	status, body = call(t, server.URL, "evaluator", "在吗")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "全局二", "别的角色照常消费全局脚本")

	// 换角色之前的调用记录还在，之后的也记上了。
	_, body = do(t, server.URL, http.MethodGet, "/~llmtest/status", "")
	var snap llmtest.Status
	require.NoError(t, json.Unmarshal([]byte(body), &snap))
	require.Len(t, snap.Calls, 3)

	// 角色脚本里有一步不合法：400，那个角色原来的脚本不动。
	status, body = do(t, server.URL, http.MethodPost, "/~llmtest/script", `{"role":"planner","steps":[{"kind":"magic"}]}`)
	assert.Equal(t, http.StatusBadRequest, status, body)
	status, body = call(t, server.URL, "planner", "再问")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "规划二")
}
