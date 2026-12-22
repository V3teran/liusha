package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

const (
	discussionID = "1c117ac0-bf77-4e5b-9882-76d96ef30891"
	plainID      = "2d228bd0-c088-4f6c-8993-87ea7f0419a2"
)

type discussionStub struct {
	fakeConversations
	accountID int64
	draft     workgroup.Discussion
	posted    conversation.Message
	notice    *conversation.Message
}

func (s *discussionStub) PostDiscussion(_ context.Context, id string, accountID int64, d workgroup.Discussion) (conversation.Message, error) {
	s.accountID, s.draft = accountID, d
	if _, err := d.Normalize([]string{"assistant"}); err != nil {
		return conversation.Message{}, err
	}
	s.posted = conversation.Message{Seq: 8, ConversationID: id, Role: conversation.RoleUser, Kind: conversation.KindEvent,
		Content: d.Content, Metadata: json.RawMessage(`{"kind":"discussion","actor":"tester","mentions":["assistant"],"reply_to":7}`)}
	return s.posted, nil
}

func (s *discussionStub) WithdrawDiscussion(_ context.Context, id string, accountID, seq int64) (conversation.Message, *conversation.Message, error) {
	s.accountID = accountID
	switch seq {
	case 8:
		m := s.posted
		m.Content = ""
		m.Metadata = json.RawMessage(`{"kind":"discussion","actor":"tester","mentions":["assistant"],"reply_to":7,"withdrawn":true}`)
		if s.notice != nil {
			return m, nil, nil
		}
		s.notice = &conversation.Message{Seq: 9, ConversationID: id, Kind: conversation.KindEvent, Role: conversation.RoleUser, Metadata: json.RawMessage(`{"kind":"withdrawal","target_seq":8}`)}
		return m, s.notice, nil
	case 10:
		return conversation.Message{}, nil, conversation.ErrNotDiscussionAuthor
	default:
		return conversation.Message{}, nil, pgx.ErrNoRows
	}
}

type discussionStream struct {
	scriptedStream
	ids []string
}

func (s *discussionStream) PublishMessage(_ context.Context, id string, msg any) error {
	data, err := json.Marshal(msg)
	s.frames = append(s.frames, data)
	s.ids = append(s.ids, id)
	return err
}

func TestDiscussionRoutes(t *testing.T) {
	store, stream := &discussionStub{}, &discussionStream{}
	// 不装配会话发起或任务入口，讨论仍能发送、撤回、通过原 SSE 订阅收到。
	h := NewServer(Deps{Auth: newFakeAuthStore(), Conversations: store, ConversationPublisher: stream, EventStream: stream})
	const base = "/api/conversations/" + discussionID
	request := func(method, path, body string, signedIn bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, base+path, strings.NewReader(body))
		if signedIn {
			req.AddCookie(testSessionCookie())
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	const body = `{"content":"收到","mentions":["assistant"],"reply_to":7}`
	for _, tc := range []struct {
		name, method, path, body string
		auth                     bool
		status                   int
	}{
		{"匿名发送", "POST", "/discussions", body, false, 401},
		{"匿名撤回", "DELETE", "/discussions/8", "", false, 401},
		{"伪造身份", "POST", "/discussions", `{"content":"收到","mentions":[],"actor":"other"}`, true, 400},
		{"缺提及列表", "POST", "/discussions", `{"content":"收到"}`, true, 400},
		{"非法提及", "POST", "/discussions", `{"content":"收到","mentions":["all"]}`, true, 400},
		{"非法回复", "POST", "/discussions", `{"content":"收到","mentions":[],"reply_to":0}`, true, 400},
		{"非法序号", "DELETE", "/discussions/-1", "", true, 400},
		{"非作者", "DELETE", "/discussions/10", "", true, 403},
		{"不存在", "DELETE", "/discussions/11", "", true, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := request(tc.method, tc.path, tc.body, tc.auth)
			require.Equal(t, tc.status, w.Code)
			require.Empty(t, stream.frames)
		})
	}
	store.accountID = 0
	w := request(http.MethodPost, "/discussions", body, true)
	require.Equal(t, 200, w.Code)
	require.Equal(t, int64(1), store.accountID)
	require.Equal(t, workgroup.Discussion{Content: "收到", Mentions: []string{"assistant"}, ReplyTo: new(int64(7))}, store.draft)
	require.Len(t, stream.frames, 1)
	require.JSONEq(t, string(stream.frames[0]), w.Body.String())
	for range 2 {
		store.accountID = 0
		w = request(http.MethodDelete, "/discussions/8", "", true)
		require.Equal(t, 200, w.Code)
		require.Equal(t, int64(1), store.accountID)
		var got conversation.Message
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		require.Equal(t, int64(8), got.Seq)
		require.Empty(t, got.Content)
		require.Contains(t, string(got.Metadata), `"withdrawn":true`)
	}
	require.Equal(t, []string{discussionID, discussionID}, stream.ids)
	w = request(http.MethodGet, "/stream?after_seq=8", "", true)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "id: 9\n")
	require.Contains(t, w.Body.String(), `"target_seq":8`)
	require.NotContains(t, w.Body.String(), "收到")
}

// fakeWorkItems 是探索图存储的替身：记下按哪个任务核对、核对了哪些编号。
type fakeWorkItems struct {
	taskID string
	ids    []string
	items  []workgroup.Ref
	err    error
}

func (f *fakeWorkItems) WorkItems(_ context.Context, taskID string, ids []string) ([]workgroup.Ref, error) {
	f.taskID, f.ids = taskID, ids
	return f.items, f.err
}

// 讨论消息引用工作记录或正式结果：请求只交编号，接口层对着会话绑定的任务核对，取定的引用
// （带标题）随草稿交给存储层。没有任务、没装配探索图、编号不存在或不属于这个任务，整条消息被拒。
func TestDiscussionRefs(t *testing.T) {
	const (
		taskID = "0f3a41b6-3a3b-4a9f-9a51-6a7f1c0d2e11"
		nodeA  = "11111111-1111-4111-8111-111111111111"
		nodeB  = "22222222-2222-4222-8222-222222222222"
	)
	resolved := []workgroup.Ref{
		{ID: nodeA, Kind: "action", Title: "导出订单"},
		{ID: nodeB, Kind: "result", Title: "导出接口未校验权限"},
	}
	// 存储替身里是两个会话：一个绑了任务，一个是普通会话。
	setup := func(items WorkItemResolver) (*discussionStub, *discussionStream, http.Handler) {
		store := &discussionStub{fakeConversations: fakeConversations{convs: []conversation.Conversation{
			{ID: discussionID, TaskID: taskID},
			{ID: plainID},
		}}}
		stream := &discussionStream{}
		return store, stream, NewServer(Deps{Auth: newFakeAuthStore(), Conversations: store,
			ConversationPublisher: stream, EventStream: stream, WorkItems: items})
	}
	post := func(h http.Handler, conversationID, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/conversations/"+conversationID+"/discussions", strings.NewReader(payload))
		req.AddCookie(testSessionCookie())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	const body = `{"content":"这一步的结论是怎么得到的","mentions":[],"refs":["%s"," %s ",""]}`
	for _, tc := range []struct {
		name         string
		wired        bool
		items        []workgroup.Ref
		err          error
		conversation string
		payload      string
		lookedUp     bool // 格式合法、会话有任务的引用才去探索图核对
	}{
		{"没装配探索图", false, nil, nil, discussionID, fmt.Sprintf(body, nodeA, nodeB), false},
		{"普通会话没有可引用的", true, resolved, nil, plainID, fmt.Sprintf(body, nodeA, nodeB), false},
		{"编号不存在或不属于本任务", true, nil, explorationgraph.ErrNotWorkItem, discussionID, fmt.Sprintf(body, nodeA, nodeB), true},
		{"编号格式不对", true, resolved, nil, discussionID, `{"content":"x","mentions":[],"refs":["not-a-node"]}`, false},
		{"不接受客户端给标题", true, resolved, nil, discussionID, `{"content":"x","mentions":[],"refs":[{"node_id":"` + nodeA + `","title":"随它写"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := &fakeWorkItems{items: tc.items, err: tc.err}
			var wired WorkItemResolver
			if tc.wired {
				wired = items
			}
			store, stream, h := setup(wired)
			w := post(h, tc.conversation, tc.payload)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Empty(t, store.draft, "被拒的讨论不落库")
			require.Empty(t, stream.frames)
			require.Equal(t, tc.lookedUp, len(items.ids) > 0, "只有格式合法、会话有任务的引用才去探索图核对")
		})
	}

	items := &fakeWorkItems{items: resolved}
	store, stream, h := setup(items)
	w := post(h, discussionID, fmt.Sprintf(body, nodeA, nodeB))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, taskID, items.taskID, "按会话绑定的任务核对")
	require.Equal(t, []string{nodeA, nodeB}, items.ids, "去空白后按原顺序核对")
	require.Equal(t, resolved, store.draft.Refs, "取定的引用随草稿交给存储层")

	// 不带引用的讨论不碰探索图：普通会话照常能发。
	items.ids = nil
	w = post(h, plainID, `{"content":"收到","mentions":[]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Nil(t, items.ids)
	require.Len(t, stream.frames, 2)
}

// postingFollowUp 是处理讨论发布之后那些事的下发入口：记下交过来的那条消息。
type postingFollowUp struct {
	fakeFollowUp
	posted []conversation.Message
}

func (f *postingFollowUp) DiscussionPosted(_ context.Context, _ string, msg conversation.Message) {
	f.posted = append(f.posted, msg)
}

// 讨论发布之后交给下发入口：被点到的工作成员由它分派回应，助手也由它回答。消息先落库并广播，
// 再交出去——请求这边只管发布，回应是异步的。撤回不触发分派。
func TestDiscussionPostedHandsOffToFollowUp(t *testing.T) {
	store, stream := &discussionStub{}, &discussionStream{}
	fu := &postingFollowUp{}
	h := NewServer(Deps{Auth: newFakeAuthStore(), Conversations: store, ConversationPublisher: stream, EventStream: stream, FollowUp: fu})
	const base = "/api/conversations/" + discussionID
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, base+path, strings.NewReader(body))
		req.AddCookie(testSessionCookie())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	w := request(http.MethodPost, "/discussions", `{"content":"@助手 那个动作开始了吗","mentions":["assistant"]}`)
	require.Equal(t, 200, w.Code)
	require.Equal(t, []conversation.Message{store.posted}, fu.posted)
	require.Equal(t, discussionID, fu.posted[0].ConversationID)

	w = request(http.MethodDelete, "/discussions/8", "")
	require.Equal(t, 200, w.Code)
	require.Len(t, fu.posted, 1, "撤回不触发分派")
}
