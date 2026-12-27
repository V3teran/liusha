package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/override"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/skillstore"
	"github.com/V3teran/liusha/internal/task"
)

// API 边界契约：客户端输入错误必须是 4xx，资源不存在必须是 404——
// 不得以 500 冒充服务端故障，也不得以 200 空结果假装成功。

func serve(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestRequireUUIDParam(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/things/:id", requireUUIDParam("id"), func(c *gin.Context) { c.Status(http.StatusNoContent) })

	if w := serve(r, http.MethodGet, "/things/not-a-uuid", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("非法 UUID 应 400，得 %d", w.Code)
	}
	if w := serve(r, http.MethodGet, "/things/7d4f3c2a-1b6e-4f0a-9c8d-2e5b1a0f9e33", ""); w.Code != http.StatusNoContent {
		t.Fatalf("合法 UUID 应放行，得 %d", w.Code)
	}
}

func TestRespondErr_NotFoundIs404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/x", func(c *gin.Context) {
		respondErr(c, http.StatusInternalServerError, fmt.Errorf("get task t1: %w", pgx.ErrNoRows))
	})
	w := serve(r, http.MethodGet, "/x", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("store 的「不存在」应映射 404，得 %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "no rows") {
		t.Fatalf("404 消息不应透出驱动原文：%s", w.Body.String())
	}
}

func TestRespondErr_GenuineFailureStays500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/x", func(c *gin.Context) { respondErr(c, http.StatusInternalServerError, errors.New("连接池耗尽")) })
	if w := serve(r, http.MethodGet, "/x", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("真实故障应保持 500，得 %d", w.Code)
	}
}

type fakeTasksList struct {
	called    bool
	got       task.ListFilter
	endings   []task.EndingRecord
	endingErr error
}

func (f *fakeTasksList) ListFiltered(_ context.Context, lf task.ListFilter) ([]task.Summary, error) {
	f.called, f.got = true, lf
	return nil, nil
}
func (f *fakeTasksList) CountFiltered(context.Context, task.ListFilter) (int, error) { return 0, nil }
func (f *fakeTasksList) ListEndings(_ context.Context, id string) ([]task.EndingRecord, error) {
	f.got.TaskID = id
	return f.endings, f.endingErr
}
func (f *fakeTasksList) GetSummary(context.Context, string) (task.Summary, error) {
	return task.Summary{}, nil
}

func TestListTasks_UnknownSourceRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	api := &fakeTasksList{}
	r := gin.New()
	r.GET("/tasks", listTasksHandler(api))

	w := serve(r, http.MethodGet, "/tasks?source=self", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("未知来源应 400（否则旧取值静默返回空列表），得 %d", w.Code)
	}
	if api.called {
		t.Fatal("非法来源不应触达 store")
	}
	for _, ok := range []string{"", "direct", "proxy"} {
		if w := serve(r, http.MethodGet, "/tasks?source="+ok, ""); w.Code != http.StatusOK {
			t.Fatalf("source=%q 应 200，得 %d", ok, w.Code)
		}
	}
}

// 范围筛选（从其它页面跳来）：task / conversation 透传给 store；非法 UUID 400 且不触达 store。
func TestListTasks_Scope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const taskID, convID = "66666666-6666-4666-8666-666666666666", "77777777-7777-4777-8777-777777777777"
	api := &fakeTasksList{}
	r := gin.New()
	r.GET("/tasks", listTasksHandler(api))

	if w := serve(r, http.MethodGet, "/tasks?task="+taskID+"&conversation="+convID, ""); w.Code != http.StatusOK {
		t.Fatalf("合法范围应 200，得 %d", w.Code)
	}
	if api.got.TaskID != taskID || api.got.ConversationID != convID {
		t.Fatalf("范围未透传: %+v", api.got)
	}
	for _, q := range []string{"task=x", "conversation=x"} {
		api.called = false
		if w := serve(r, http.MethodGet, "/tasks?"+q, ""); w.Code != http.StatusBadRequest || api.called {
			t.Fatalf("%s 应 400 且不触达 store，得 %d（called=%v）", q, w.Code, api.called)
		}
	}
}

func TestListConversations_UnknownSourceRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/conversations", listConversationsHandler(&fakeConversations{}))
	if w := serve(r, http.MethodGet, "/conversations?source=self", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("未知来源应 400，得 %d", w.Code)
	}
	if w := serve(r, http.MethodGet, "/conversations?source=proxy", ""); w.Code != http.StatusOK {
		t.Fatalf("合法来源应 200，得 %d", w.Code)
	}
}

func TestListConversations_EmptyIsArrayNotNull(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/conversations", listConversationsHandler(&fakeConversations{}))
	w := serve(r, http.MethodGet, "/conversations?source=direct", "")
	if !strings.Contains(w.Body.String(), `"conversations":[]`) {
		t.Fatalf("空列表应序列化为 []，得 %s", w.Body.String())
	}
}

type dupSkillAPI struct{ SkillAPI }

func (dupSkillAPI) CreateSkill(context.Context, skillstore.Skill) (skillstore.Skill, error) {
	return skillstore.Skill{}, fmt.Errorf("%w：sqli", skillstore.ErrConflict)
}

func TestCreateSkill_DuplicateCodeIs409(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/skills", createSkillHandler(dupSkillAPI{}, nil))
	w := serve(r, http.MethodPost, "/skills",
		`{"code":"sqli","name":"n","description":"d","category":"vuln","body":"b"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("重复 code 应 409，得 %d (%s)", w.Code, w.Body.String())
	}
}

// 配置类与消息引用的客户端错误收敛：提交不合法（含消息引用的工作项写得不对、不存在或不属于
// 这个任务）→ 400；对象类型不适用的操作 → 409。
func TestRespondErr_ConfigClientErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		err  error
		want int
	}{
		{fmt.Errorf("%w：章程不能为空", override.ErrInvalid), http.StatusBadRequest},
		{configstore.ErrCustomSkill, http.StatusConflict},
		{fmt.Errorf("%w：定时模板「每日」在使用它", scenariostore.ErrInUse), http.StatusConflict},
		{scenariostore.NotFound("nope"), http.StatusBadRequest},
		{fmt.Errorf("agent %q %w", "x", configstore.ErrNotFound), http.StatusNotFound},
		{workgroup.ErrNoWorkItems, http.StatusBadRequest},
		{fmt.Errorf("%w：%s", explorationgraph.ErrNotWorkItem, "11111111-1111-4111-8111-111111111111"), http.StatusBadRequest},
	}
	for _, tc := range cases {
		r := gin.New()
		r.GET("/x", func(c *gin.Context) { respondErr(c, http.StatusInternalServerError, tc.err) })
		if w := serve(r, http.MethodGet, "/x", ""); w.Code != tc.want {
			t.Errorf("%v → %d，应为 %d", tc.err, w.Code, tc.want)
		}
	}
}

func TestGetTaskEndings(t *testing.T) {
	api := &fakeTasksList{}
	h := NewServer(Deps{Auth: newFakeAuthStore(), Tasks: api})
	path := "/api/tasks/" + runTaskID + "/endings"
	require.Equal(t, http.StatusBadRequest, getAuthed(t, h, "/api/tasks/bad/endings").Code)
	w := getAuthed(t, h, path)
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"items":[]}`, w.Body.String())
	require.Equal(t, runTaskID, api.got.TaskID)
	ok := ""
	st := explorationgraph.Settlement{}.WithEmptyLists()
	api.endings = []task.EndingRecord{{ID: "one", TaskID: runTaskID, Status: task.StatusCompleted, Ending: task.EndingConverged,
		Outstanding: &st.Outstanding, Disputed: st.Disputed, WrapUpObjection: &ok},
		{ID: "old", TaskID: runTaskID, Status: task.StatusAborted, Ending: task.EndingStopped}}
	w = getAuthed(t, h, path)
	require.JSONEq(t, `{"items":[{"ending_id":"one","task_id":"`+runTaskID+`","status":"completed","ending":"converged","ending_note":"","ended_at":"0001-01-01T00:00:00Z","outstanding":{"leads":[],"actions":[],"directions":[],"hypotheses":[]},"disputed":[],"wrap_up_objection":""},
		{"ending_id":"old","task_id":"`+runTaskID+`","status":"aborted","ending":"stopped","ending_note":"","ended_at":"0001-01-01T00:00:00Z","outstanding":null,"disputed":null,"wrap_up_objection":null}]}`, w.Body.String())
	api.endingErr = pgx.ErrNoRows
	require.Equal(t, http.StatusNotFound, getAuthed(t, h, path).Code)
}

func TestStopTaskReturnsEndingID(t *testing.T) {
	r := gin.New()
	r.POST("/tasks/:id/control", taskControlHandler(&fakeTaskControl{}, nil))
	w := serve(r, http.MethodPost, "/tasks/"+runTaskID+"/control", `{"action":"stop"}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"ok":true,"action":"stop","ending_id":"ending-id"}`, w.Body.String())
}
