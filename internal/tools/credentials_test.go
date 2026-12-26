package tools

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/credential"
)

// fakeCreds 是凭据存储的内存替身：host → 身份列表。
type fakeCreds struct {
	mu         sync.Mutex
	byHost     map[string][]credential.Identity
	requested  []string
	saveCalled int
}

func (f *fakeCreds) SaveIdentities(_ context.Context, host string, ids []credential.Identity) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCalled++
	f.byHost[host] = append(f.byHost[host], ids...)
	return nil
}

func (f *fakeCreds) GetIdentitiesByHost(_ context.Context, host string) ([]credential.Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requested = append(f.requested, host)
	return append([]credential.Identity(nil), f.byHost[host]...), nil
}

func (f *fakeCreds) DeleteIdentity(_ context.Context, host, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := f.byHost[host]
	for i, id := range ids {
		if id.Username == name {
			f.byHost[host] = append(ids[:i], ids[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeCreds) ListHosts(_ context.Context) ([]credential.HostSummary, error) {
	return nil, nil
}

// 读取通道按任务隔离：本任务的会话身份与 host 级共享身份回显，别的任务的会话身份不回显。
func TestCredentialRead_FiltersOtherTaskSessions(t *testing.T) {
	mine := "my-task"
	f := &fakeCreds{byHost: map[string][]credential.Identity{
		"t.example": {
			{Username: "admin", Role: "admin"},                  // host 级共享身份
			{Username: credential.SessionIdentityName("other")}, // 别的任务的会话身份
			{Username: credential.SessionIdentityName(mine)},    // 本任务的会话身份
		},
	}}
	deps := Deps{TaskID: mine, Host: "t.example", Creds: f, Logger: zerolog.Nop()}
	tool := newCredentialReadTool(deps, 0)

	res, err := tool.Execute(t.Context(), []byte(`{}`))
	require.NoError(t, err)
	require.Empty(t, res.Error)

	var got []credential.Identity
	require.NoError(t, json.Unmarshal([]byte(res.Output), &got))
	require.Len(t, got, 2, "共享身份与本任务会话身份可见，别的任务不可见")
	names := []string{got[0].Username, got[1].Username}
	assert.Contains(t, names, "admin")
	assert.Contains(t, names, credential.SessionIdentityName(mine))
	assert.NotContains(t, names, credential.SessionIdentityName("other"))
	assert.Equal(t, []string{"t.example"}, f.requested, "不填 host 时用任务自己的 host")
}

// 没有任何身份时如实回空数组（不是错误）。
func TestCredentialRead_EmptyReturnsEmptyArray(t *testing.T) {
	f := &fakeCreds{byHost: map[string][]credential.Identity{}}
	tool := newCredentialReadTool(Deps{TaskID: "t", Host: "t.example", Creds: f, Logger: zerolog.Nop()}, 0)

	res, err := tool.Execute(t.Context(), []byte(`{"host":"t.example"}`))
	require.NoError(t, err)
	assert.Equal(t, "[]", res.Output)
}

// 参数不是合法 JSON：错误作为结果回给模型（让模型自我纠正），不向循环抛错。
func TestCredentialRead_BadArgsAreAResultError(t *testing.T) {
	tool := newCredentialReadTool(Deps{Creds: &fakeCreds{byHost: map[string][]credential.Identity{}}, Logger: zerolog.Nop()}, 0)
	res, err := tool.Execute(t.Context(), []byte(`{broken`))
	require.NoError(t, err)
	assert.NotEmpty(t, res.Error)
}

// 写入把活凭证存进本 host 的凭证池（host 省略时落到任务自己的 host）。
func TestCredentialWrite_PersistsIdentities(t *testing.T) {
	f := &fakeCreds{byHost: map[string][]credential.Identity{}}
	tool := newCredentialWriteTool(Deps{TaskID: "t", Host: "t.example", Creds: f, Logger: zerolog.Nop()}, 0)

	res, err := tool.Execute(t.Context(), []byte(`{
		"username": "admin", "role": "admin",
		"credentials": [{"type": "headers", "key": "Cookie", "value": "sid=1"}]
	}`))
	require.NoError(t, err)
	assert.Empty(t, res.Error)
	assert.Contains(t, res.Output, "t.example")
	assert.Contains(t, res.Output, "admin")
	require.Len(t, f.byHost["t.example"], 1)
	assert.Equal(t, "admin", f.byHost["t.example"][0].Username)
	require.Len(t, f.byHost["t.example"][0].Credentials, 1)
}

// 参数解析失败：错误作为结果回给模型。
func TestCredentialWrite_BadArgsAreAResultError(t *testing.T) {
	tool := newCredentialWriteTool(Deps{Creds: &fakeCreds{byHost: map[string][]credential.Identity{}}, Logger: zerolog.Nop()}, 0)
	res, err := tool.Execute(t.Context(), []byte(`not-json`))
	require.NoError(t, err)
	assert.NotEmpty(t, res.Error)
}
