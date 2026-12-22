package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

type fakeGraph struct {
	taskID string
	ids    []string
	items  []workgroup.Ref
	err    error
}

func (f *fakeGraph) WorkItems(_ context.Context, taskID string, ids []string) ([]workgroup.Ref, error) {
	f.taskID, f.ids = taskID, ids
	return f.items, f.err
}

// 消息引用的工作项在落消息之前对着探索图核对：会话没有任务、探索图没装配、编号不属于这个任务，
// 都整体拒绝——消息里不留未经核对的引用。不带引用的消息不碰探索图。
func TestResolveRefs(t *testing.T) {
	const (
		taskID = "0f3a41b6-3a3b-4a9f-9a51-6a7f1c0d2e11"
		a      = "11111111-1111-4111-8111-111111111111"
		b      = "22222222-2222-4222-8222-222222222222"
	)
	items := []workgroup.Ref{
		{ID: a, Kind: "action", Title: "导出订单"},
		{ID: b, Kind: "result", Title: "导出接口未校验权限"},
	}
	graph := &fakeGraph{items: items}
	s := &Service{Graph: graph}
	ctx := context.Background()

	got, err := s.resolveRefs(ctx, "", nil)
	if err != nil || got != nil {
		t.Fatalf("不带引用应原样放行，得 %v, %v", got, err)
	}
	if graph.ids != nil {
		t.Fatalf("不带引用不碰探索图，得 %v", graph.ids)
	}

	if _, err := s.resolveRefs(ctx, "", []string{a}); !errors.Is(err, workgroup.ErrNoWorkItems) {
		t.Errorf("会话没有任务应拒绝，得 %v", err)
	}
	if _, err := (&Service{}).resolveRefs(ctx, taskID, []string{a}); !errors.Is(err, workgroup.ErrNoWorkItems) {
		t.Errorf("没装配探索图应拒绝，得 %v", err)
	}
	graph.err = errors.New("库读不出来")
	if _, err := s.resolveRefs(ctx, taskID, []string{a}); err == nil || errors.Is(err, explorationgraph.ErrNotWorkItem) {
		t.Errorf("库的错误原样交还，不当成「不存在」，得 %v", err)
	}
	graph.err = explorationgraph.ErrNotWorkItem
	if _, err := s.resolveRefs(ctx, taskID, []string{a}); !errors.Is(err, explorationgraph.ErrNotWorkItem) {
		t.Errorf("编号不属于这个任务应拒绝，得 %v", err)
	}
	if graph.ids == nil || graph.ids[0] != a || graph.taskID != taskID {
		t.Errorf("应按会话绑定的任务核对，得 task=%s ids=%v", graph.taskID, graph.ids)
	}

	graph.err = nil
	got, err = s.resolveRefs(ctx, taskID, []string{a, b})
	if err != nil || len(got) != 2 || got[1].Title != "导出接口未校验权限" {
		t.Errorf("应交回取定的引用，得 %v, %v", got, err)
	}
	if len(graph.ids) != 2 {
		t.Errorf("编号原样交给探索图，得 %v", graph.ids)
	}
	if _, _, err := s.StartConversation(ctx, "开始", nil, nil, false, []string{a}, conversation.AssistantChoice{}); !errors.Is(err, workgroup.ErrNoWorkItems) {
		t.Errorf("新会话没有任务，带引用的发起应在建任何东西之前被拒，得 %v", err)
	}
}

// 引用随正文交给模型与任务目标：正文要自包含，引用的名称、类别与编号写成文字，读到这条消息的
// 不必先去图上查「引用的是什么」。类别按探索图上的说法写，词表里没有的原样写。
func TestWithRefs(t *testing.T) {
	const (
		a       = "11111111-1111-4111-8111-111111111111"
		b       = "22222222-2222-4222-8222-222222222222"
		content = "这一步的结论是怎么得到的"
	)
	if got := withRefs(content, nil); got != content {
		t.Fatalf("不带引用正文不变，得 %q", got)
	}
	got := withRefs(content, []workgroup.Ref{
		{ID: a, Kind: "action", Title: "导出订单"},
		{ID: b, Kind: "hypothesis", Title: "导出接口未校验权限"},
	})
	want := content + "\n\n引用的工作项：\n- 导出订单（动作）" + a + "\n- 导出接口未校验权限（假设）" + b
	if got != want {
		t.Fatalf("引用清单 = %q，want %q", got, want)
	}
	if got := withRefs(content, []workgroup.Ref{{ID: a, Kind: "direction", Title: "订单导出"}}); got != content+"\n\n引用的工作项：\n- 订单导出（direction）"+a {
		t.Fatalf("词表外的类别原样写，得 %q", got)
	}
}

// 引用随消息落库：存的是取定的那一份（编号、类别、标题），没有引用时整个键不出现。
func TestHumanMessageMetaRefs(t *testing.T) {
	ref := workgroup.Ref{ID: "11111111-1111-4111-8111-111111111111", Kind: "action", Title: "导出订单"}
	var meta struct {
		Refs []workgroup.Ref `json:"refs"`
	}
	if err := json.Unmarshal(humanMessageMeta(context.Background(), []workgroup.Ref{ref}, nil, false, nil), &meta); err != nil {
		t.Fatal(err)
	}
	if len(meta.Refs) != 1 || meta.Refs[0] != ref {
		t.Fatalf("refs = %+v", meta.Refs)
	}
	if raw := humanMessageMeta(context.Background(), nil, nil, false, nil); raw != nil {
		t.Fatalf("没有引用、没有附件时不写 metadata，得 %s", raw)
	}
}

// 问助手的消息在点名里带上助手；点了工作成员的，点名照记是谁（时间线上看得出问的是谁），
// 另记下这条是问、不是指令。
func TestHumanMessageMetaAskOnly(t *testing.T) {
	var meta struct {
		Mentions []string `json:"mentions"`
		AskOnly  bool     `json:"ask_only"`
	}
	read := func(mentions []string, askOnly bool) {
		t.Helper()
		meta.Mentions, meta.AskOnly = nil, false
		if err := json.Unmarshal(humanMessageMeta(context.Background(), nil, nil, askOnly, mentions), &meta); err != nil {
			t.Fatal(err)
		}
	}
	read(nil, true)
	if !meta.AskOnly || len(meta.Mentions) != 1 || meta.Mentions[0] != "assistant" {
		t.Fatalf("问助手且没点名：点名里带上助手，得 %+v", meta)
	}
	read([]string{"planner"}, true)
	if !meta.AskOnly || len(meta.Mentions) != 1 || meta.Mentions[0] != "planner" {
		t.Fatalf("问助手且点了规划者：点名是规划者，得 %+v", meta)
	}
	read([]string{"executor"}, false)
	if meta.AskOnly || len(meta.Mentions) != 1 || meta.Mentions[0] != "executor" {
		t.Fatalf("自动识别下的点名照记，不记用途，得 %+v", meta)
	}
}
