package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/V3teran/liusha/internal/llminvocation"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// fakeModelCalls 是 ModelCallsAPI 的内存实现，用于路由级单测。
type fakeModelCalls struct {
	rows      []llminvocation.Invocation
	byID      map[int64]llminvocation.Invocation
	agg       llminvocation.Aggregate
	err       error
	gotFilter llminvocation.ListFilter // 列表收到的筛选（断言 query 解析）
	gotAggF   llminvocation.ListFilter // 统计收到的筛选（断言与列表同源）
	gotFacetF llminvocation.ListFilter // 选项收到的筛选
	facets    llminvocation.Facets
}

func (f *fakeModelCalls) Facets(_ context.Context, ftr llminvocation.ListFilter) (llminvocation.Facets, error) {
	f.gotFacetF = ftr
	return f.facets, f.err
}

func (f *fakeModelCalls) Flush(_ context.Context) error { return nil }

func (f *fakeModelCalls) ListAll(_ context.Context, ftr llminvocation.ListFilter) ([]llminvocation.Invocation, error) {
	f.gotFilter = ftr
	return f.rows, f.err
}

func (f *fakeModelCalls) CountAll(_ context.Context, _ llminvocation.ListFilter) (int, error) {
	return len(f.rows), f.err
}

func (f *fakeModelCalls) AggregateAll(_ context.Context, ftr llminvocation.ListFilter) (llminvocation.Aggregate, error) {
	f.gotAggF = ftr
	return f.agg, f.err
}

func (f *fakeModelCalls) GetDetailByID(_ context.Context, id int64) (llminvocation.Invocation, error) {
	v, ok := f.byID[id]
	if !ok {
		return llminvocation.Invocation{}, pgx.ErrNoRows
	}
	return v, nil
}

func TestLLMInvocationsHandler_Detail(t *testing.T) {
	t.Run("200 返回完整行含 messages/result", func(t *testing.T) {
		taskID := "t1"
		fake := &fakeModelCalls{byID: map[int64]llminvocation.Invocation{
			5: {ID: 5, TaskID: &taskID, Messages: []byte(`[{"role":"user"}]`), Result: []byte(`{"x":1}`)},
		}}
		srv := newTestServer(t, Deps{ModelCalls: fake})
		defer srv.Close()

		req, _ := http.NewRequest("GET", srv.URL+"/api/model-calls/5", nil)
		req.AddCookie(testSessionCookie())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != 200 {
			t.Fatalf("状态码=%d，期望 200", resp.StatusCode)
		}
		var raw map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		if raw["messages"] == nil || raw["result"] == nil {
			t.Errorf("详情响应应含 messages/result: %+v", raw)
		}
	})

	// 编号段不是正整数、或查无此条：一律 404「模型调用记录不存在」
	t.Run("编号段不是正整数或查无此条：404", func(t *testing.T) {
		srv := newTestServer(t, Deps{ModelCalls: &fakeModelCalls{byID: map[int64]llminvocation.Invocation{}}})
		defer srv.Close()
		for _, seg := range []string{"abc", "0", "999"} {
			req, _ := http.NewRequest("GET", srv.URL+"/api/model-calls/"+seg, nil)
			req.AddCookie(testSessionCookie())
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Error string `json:"error"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			_ = resp.Body.Close()
			if resp.StatusCode != 404 || body.Error != "模型调用记录不存在" {
				t.Errorf("%s：应 404「模型调用记录不存在」，得 %d %q", seg, resp.StatusCode, body.Error)
			}
		}
	})
}

func TestLLMInvocationsHandler_SearchStat(t *testing.T) {
	t.Run("200 返回筛选结果集的合计（与翻页无关）", func(t *testing.T) {
		fake := &fakeModelCalls{agg: llminvocation.Aggregate{Calls: 197, InTokens: 509245, OutTokens: 40121, CachedTokens: 148800, LatencyMs: 12345678}}
		srv := newTestServer(t, Deps{ModelCalls: fake})
		defer srv.Close()

		req, _ := http.NewRequest("GET", srv.URL+"/api/model-calls/stat?only_err=1", nil)
		req.AddCookie(testSessionCookie())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != 200 {
			t.Fatalf("状态码=%d，期望 200", resp.StatusCode)
		}
		var raw map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"calls", "in_tokens", "out_tokens", "cached_tokens", "latency_ms"} {
			if raw[key] == nil {
				t.Errorf("统计响应缺字段 %s: %+v", key, raw)
			}
		}
		if raw["calls"].(float64) != 197 {
			t.Errorf("calls=%v，期望 197", raw["calls"])
		}
	})
}

// 角色 / 模型选项走服务端：与列表同一套筛选参数透传。
func TestLLMInvocationsHandler_Facets(t *testing.T) {
	fake := &fakeModelCalls{facets: llminvocation.Facets{Roles: []string{"executor", "planner"}, Models: []string{"glm"}}}
	srv := newTestServer(t, Deps{ModelCalls: fake})
	defer srv.Close()

	code, body := doJSON(t, "GET", srv.URL+"/api/model-calls/facets?model=glm&only_err=1", nil)
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	roles, _ := body["roles"].([]any)
	if len(roles) != 2 || roles[0] != "executor" {
		t.Fatalf("roles=%v", body["roles"])
	}
	if fake.gotFacetF.Model != "glm" || !fake.gotFacetF.OnlyErr {
		t.Fatalf("筛选未透传: %+v", fake.gotFacetF)
	}
}

// 时间范围写错时 400，而不是悄悄不筛；列表、统计、分面同一口径。
func TestLLMInvocationsHandler_InvalidTimeRejected(t *testing.T) {
	srv := newTestServer(t, Deps{ModelCalls: &fakeModelCalls{}})
	defer srv.Close()
	for _, path := range []string{"/api/model-calls", "/api/model-calls/stat", "/api/model-calls/facets"} {
		for _, q := range []string{"start=bad", "end=2026-02-30T00:00:00Z"} {
			resp := doReq(t, "GET", srv.URL+path+"?"+q, "")
			_ = resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Errorf("%s?%s 应 400，得 %d", path, q, resp.StatusCode)
			}
		}
	}
}

// 范围（task / conversation）：从任务或对话跳到模型调用时只看它名下的调用——列表、统计、分面
// 收到同一份范围；不是合法的 ID 时 400，而不是把它带进 SQL。
func TestLLMInvocationsHandler_Scope(t *testing.T) {
	taskID, conversationID := uuid.NewString(), uuid.NewString()
	fake := &fakeModelCalls{}
	srv := newTestServer(t, Deps{ModelCalls: fake})
	defer srv.Close()

	want := llminvocation.ListFilter{TaskID: taskID, ConversationID: conversationID, Limit: defaultModelCallPageSize}
	for _, path := range []string{
		"/api/model-calls",
		"/api/model-calls/stat",
		"/api/model-calls/facets",
	} {
		code, _ := doJSON(t, "GET", srv.URL+path+"?task="+taskID+"&conversation="+conversationID, nil)
		if code != 200 {
			t.Fatalf("%s 状态码=%d，期望 200", path, code)
		}
	}
	// 统计与分面不分页：范围照收，Limit 不设
	wantNoPage := llminvocation.ListFilter{TaskID: taskID, ConversationID: conversationID}
	if fake.gotFilter != want {
		t.Errorf("列表收到的筛选 = %+v，期望 %+v", fake.gotFilter, want)
	}
	if fake.gotAggF != wantNoPage {
		t.Errorf("统计收到的筛选 = %+v，期望 %+v", fake.gotAggF, wantNoPage)
	}
	if fake.gotFacetF != wantNoPage {
		t.Errorf("分面收到的筛选 = %+v，期望 %+v", fake.gotFacetF, wantNoPage)
	}

	for _, param := range []string{"task", "conversation"} {
		resp := doReq(t, "GET", srv.URL+"/api/model-calls?"+param+"=not-a-uuid", "")
		_ = resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("%s 不是合法的 ID 应 400，得 %d", param, resp.StatusCode)
		}
	}
}

// 文本筛选参数叫 search，与其它列表接口（任务、发现、流量……）同名；列表、统计、分面都认。
func TestLLMInvocationsHandler_TextFilter(t *testing.T) {
	fake := &fakeModelCalls{}
	srv := newTestServer(t, Deps{ModelCalls: fake})
	defer srv.Close()

	code, _ := doJSON(t, "GET", srv.URL+"/api/model-calls?search=conv-1", nil)
	if code != 200 {
		t.Fatalf("状态码=%d，期望 200", code)
	}
	want := llminvocation.ListFilter{Search: "conv-1", Limit: defaultModelCallPageSize}
	if fake.gotFilter != want {
		t.Errorf("列表收到的筛选 = %+v，期望 %+v", fake.gotFilter, want)
	}
	code, _ = doJSON(t, "GET", srv.URL+"/api/model-calls/stat?search=conv-1", nil)
	if code != 200 {
		t.Fatalf("统计状态码=%d，期望 200", code)
	}
	if fake.gotAggF.Search != "conv-1" {
		t.Errorf("统计收到的文本筛选 = %q，期望 conv-1", fake.gotAggF.Search)
	}
}
