//go:build integration

package explorationgraph

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/core"
)

// TestRevisePlanPostgres 验证常规规划的一次修订在 PG 后端的真实落库：新方向、
// 滋生边、动作与它的所属边要过 DB CHECK 约束（ck_exploration_node_state /
// ck_exploration_edge_rel）；变更集的前置不成立时整体回滚——内存后端证明不了的约束与
// 事务语义在这里兜底。
func TestRevisePlanPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}

	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()

	store := NewStore(pool)
	const (
		taskID   = "bbbbbbb1-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		rootID   = "1b2f6a9e-1111-4111-8111-000000000001"
		resultID = "1b2f6a9e-1111-4111-8111-000000000004"
		newA     = "1b2f6a9e-1111-4111-8111-00000000000a"
		newB     = "1b2f6a9e-1111-4111-8111-00000000000b"
		newC     = "1b2f6a9e-1111-4111-8111-00000000000c"
		actionID = "1b2f6a9e-1111-4111-8111-0000000000a1"
	)
	dbtest.SeedTask(t, pool, taskID)
	open := StateOpen
	mk := func(id string, kind core.NodeKind, source SourceType, state *State) Node {
		return Node{ID: id, TaskID: taskID, Kind: kind, State: state, SourceType: source,
			Content: []byte(`{"description":"d","statement":"s"}`), CreatedAt: time.Now()}
	}
	for _, n := range []Node{
		mk(rootID, core.KindObjective, SourceUser, &open),
		mk(resultID, core.KindResult, SourceEvaluator, nil),
	} {
		_, err := store.CreateNode(ctx, n)
		require.NoError(t, err)
	}
	draftOf := func(id string) ObjectiveDraft {
		return ObjectiveDraft{Node: mk(id, core.KindObjective, SourcePlanner, &open), TriggeredBy: []string{resultID}}
	}

	// 1. 两个新方向（同一个结果催生）+ 一个挂在 newA 下的动作，一次修订原子落库
	report, err := store.RevisePlan(ctx, taskID, PlanRevision{Basis: pgBasis(t, store, taskID),
		AddedActions:    []ActionDraft{{Node: mk(actionID, core.KindAction, SourcePlanner, &open), ObjectiveID: newA, TriggeredBy: []string{resultID}}},
		AddedObjectives: []ObjectiveDraft{draftOf(newA), draftOf(newB)},
	})
	require.NoError(t, err)
	assert.Empty(t, report.Rejected)
	assert.Equal(t, []string{newA, newB}, report.AddedObjectives)
	assert.Equal(t, []string{actionID}, report.AddedActions)

	edges, err := store.ListEdgesByTask(ctx, taskID)
	require.NoError(t, err)
	have := map[[3]string]bool{}
	for _, e := range edges {
		have[[3]string{e.SrcID, string(e.Rel), e.DstID}] = true
	}
	for _, want := range [][3]string{
		{resultID, string(RelTriggers), newA},
		{resultID, string(RelTriggers), newB},
		{newA, string(RelGenerates), actionID}, // 动作挂在它声明的方向下
		{resultID, string(RelTriggers), actionID},
	} {
		assert.True(t, have[want], "落边 %s →(%s)→ %s", want[0], want[1], want[2])
	}
	assert.Len(t, have, 4)

	// 2. 冲突回滚：先把 newA 落成 completed，再提交一个前置不成立的变更集（newA 仍 open），
	//    新节点与边一个都不落
	err = store.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{
		Transitions: []core.GraphStateTransition{{TaskID: taskID, NodeID: newA, From: "open", To: "completed"}},
	})
	require.NoError(t, err)
	err = store.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{
		Nodes:       []*core.GraphNode{store.nodeToGraphNode(mk(newC, core.KindObjective, SourcePlanner, &open))},
		Transitions: []core.GraphStateTransition{{TaskID: taskID, NodeID: newA, From: "open", To: "completed"}},
		Edges:       []*core.GraphEdge{{TaskID: taskID, From: newC, To: newA, Relation: string(RelTriggers)}},
	})
	require.True(t, errors.Is(err, core.ErrGraphStateConflict), "got %v", err)
	_, err = store.GetNode(ctx, newC)
	assert.Error(t, err, "冲突时新节点随事务回滚")
}

// 动作挂在它声明的方向下在 PG 下真实落图，过得了库里的 CHECK 约束：generates 边的源头是
// 进行中的派生目标而不是根目标，一个动作只有一条所属边；方向引用失效的动作照旧落在根
// 目标下。
func TestActionHangsOnDirectionPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)

	const (
		taskID     = "bbbbbbb4-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		rootID     = "4b2f6a9e-1111-4111-8111-0000000000ff"
		liveID     = "4b2f6a9e-1111-4111-8111-000000000001"
		underID    = "4b2f6a9e-1111-4111-8111-0000000000a1"
		fallbackID = "4b2f6a9e-1111-4111-8111-0000000000a2"
	)
	dbtest.SeedTask(t, pool, taskID)
	open := StateOpen
	for _, n := range []Node{
		{ID: rootID, TaskID: taskID, Kind: core.KindObjective, State: &open, SourceType: SourceUser,
			Content: []byte(`{"description":"root"}`), CreatedAt: time.Now()},
		{ID: liveID, TaskID: taskID, Kind: core.KindObjective, State: &open, SourceType: SourcePlanner,
			Content: []byte(`{"description":"换一个入口"}`), CreatedAt: time.Now()},
	} {
		_, err := store.CreateNode(ctx, n)
		require.NoError(t, err)
	}
	newAction := func(id string) Node {
		return Node{ID: id, TaskID: taskID, Kind: core.KindAction, State: &open, SourceType: SourcePlanner,
			Content: []byte(`{"instruction":"深挖"}`)}
	}

	report, err := store.RevisePlan(ctx, taskID, PlanRevision{Basis: pgBasis(t, store, taskID),
		AddedActions: []ActionDraft{
			{Node: newAction(underID), ObjectiveID: liveID},
			{Node: newAction(fallbackID), ObjectiveID: "ghost-direction"},
		},
	})
	require.NoError(t, err)
	require.Len(t, report.Rejected, 1, "失效的方向引用剔除，动作照常落图")
	assert.Equal(t, FieldDirection, report.Rejected[0].Field)

	edges, err := store.ListEdgesByTask(ctx, taskID)
	require.NoError(t, err)
	ownership := map[string]string{} // 动作 → 它的所属目标
	for _, e := range edges {
		if e.Rel == RelGenerates {
			ownership[e.DstID] = e.SrcID
		}
	}
	assert.Equal(t, map[string]string{underID: liveID, fallbackID: rootID}, ownership)
}

// TestRejectKeepsIdentityPostgres 锁定 PG 端的元数据合并语义：带原因的否决只合并自己的键
// （state_reason / rejected_by / rejected_scope）：整体替换 metadata 会抹掉节点的来源、加急等
// 身份字段，而内存后端是合并语义，单测看不出来。
func TestRejectKeepsIdentityPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)

	const (
		taskID   = "bbbbbbb2-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		actionID = "2b2f6a9e-1111-4111-8111-000000000001"
	)
	dbtest.SeedTask(t, pool, taskID)
	open := StateOpen
	_, err := store.CreateNode(ctx, Node{ID: "2b2f6a9e-1111-4111-8111-0000000000ff", TaskID: taskID, Kind: core.KindObjective,
		State: &open, SourceType: SourceUser, Content: []byte(`{"description":"root"}`)})
	require.NoError(t, err)
	_, err = store.CreateNode(ctx, Node{ID: actionID, TaskID: taskID, Kind: core.KindAction, State: &open,
		SourceType: SourcePlanner, Urgent: true,
		Content: []byte(`{"instruction":"x"}`)})
	require.NoError(t, err)

	reason := "偏离目标"
	ok, err := store.RejectAction(ctx, taskID, actionID, SourceMonitor, RejectLead, reason)
	require.NoError(t, err)
	require.True(t, ok)
	action, err := store.GetNode(ctx, actionID)
	require.NoError(t, err)
	assert.Equal(t, StateRejected, *action.State)
	assert.Equal(t, SourceMonitor, action.RejectedBy())
	assert.Equal(t, RejectLead, action.RejectionScope(), "否决范围随否决落库并可读回")
	assert.Equal(t, reason, *action.StateReason)
	assert.Equal(t, SourcePlanner, action.SourceType)
	assert.True(t, action.Urgent, "否决只合并 state_reason / rejected_by，加急不丢")
	assert.Equal(t, taskID, action.TaskID)
}

// 线索的处置在 PG 下真实落图，过得了库里的 CHECK 约束：新动作认领一条线索（pursues
// 边）；另一条线索被规划层按类别关闭，批注在它身上（与线索同为类型化字段）。线索的三样
// 与节点来源都不受影响。
func TestLeadAccountingPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)

	const (
		taskID    = "bbbbbbb3-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		rootID    = "3b2f6a9e-1111-4111-8111-0000000000ff"
		claimedID = "3b2f6a9e-1111-4111-8111-000000000001"
		actionID  = "3b2f6a9e-1111-4111-8111-000000000002"
		closedID  = "3b2f6a9e-1111-4111-8111-000000000003"
	)
	dbtest.SeedTask(t, pool, taskID)
	open := StateOpen
	_, err := store.CreateNode(ctx, Node{ID: rootID, TaskID: taskID, Kind: core.KindObjective,
		State: &open, SourceType: SourceUser, Content: []byte(`{"description":"root"}`)})
	require.NoError(t, err)
	for _, id := range []string{claimedID, closedID} {
		_, err = store.CreateNode(ctx, Node{ID: id, TaskID: taskID, Kind: core.KindObservation,
			SourceType: SourceExecutor, Content: []byte(`{"category":"access","statement":"探通一条路"}`),
			Lead: &LeadSpec{Next: "n", Question: "q", Potential: "p"}})
		require.NoError(t, err)
	}

	pending, err := store.OpenLeads(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, pending, 2, "落库后两条都等着跟进")

	report, err := store.RevisePlan(ctx, taskID, PlanRevision{Basis: pgBasis(t, store, taskID),
		AddedActions: []ActionDraft{{
			Node:    Node{ID: actionID, TaskID: taskID, Kind: core.KindAction, State: &open, SourceType: SourcePlanner, Content: []byte(`{"instruction":"深挖"}`)},
			Pursues: []string{claimedID},
		}},
		ClosedLeads: []LeadClosing{{LeadID: closedID, Kind: ClosureOutOfScope, Reason: "超出任务目标"}},
	})
	require.NoError(t, err)
	assert.Empty(t, report.Rejected)
	assert.Equal(t, []string{closedID}, report.ClosedLeads)

	edges, err := store.ListEdgesByTask(ctx, taskID)
	require.NoError(t, err)
	var claimed bool
	for _, e := range edges {
		if e.SrcID == actionID && e.Rel == RelPursues && e.DstID == claimedID {
			claimed = true
		}
	}
	assert.True(t, claimed, "认领落 pursues 边")

	pursued, err := store.PursuedLeads(ctx, taskID, actionID)
	require.NoError(t, err)
	require.Len(t, pursued, 1, "按动作查得到它认领的线索")
	claimants, err := store.LeadClaimants(ctx, taskID)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{actionID: true}, claimants, "认领先索的动作：执行者据此定派发先后")
	assert.Equal(t, claimedID, pursued[0].ID)

	pending, err = store.OpenLeads(ctx, taskID)
	require.NoError(t, err)
	assert.Empty(t, pending, "一条被在办动作认领、一条已关闭，都不再等着")

	closedLeads, err := store.ClosedLeads(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, closedLeads, 1)
	assert.Equal(t, closedID, closedLeads[0].ID)
	assert.Equal(t, LeadClosure{Kind: ClosureOutOfScope, Reason: "超出任务目标"}, *closedLeads[0].Closure, "类别与理由经批注落库并可读回")

	leads, err := store.Leads(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, leads, 2)
	assert.True(t, leads[0].InFlight, "认领算有人在跟进")
	assert.True(t, leads[1].Closed())

	for _, id := range []string{claimedID, closedID} {
		lead, err := store.GetNode(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, lead.Lead, "处置不抹掉线索")
		assert.Equal(t, LeadSpec{Next: "n", Question: "q", Potential: "p"}, *lead.Lead, "线索的三样经存储读回不变")
		assert.Equal(t, SourceExecutor, lead.SourceType, "处置不触碰节点来源")
		assert.Empty(t, lead.Metadata, "线索与关闭批注是类型化字段，不进无类型的扩展字段")
	}
	closed, err := store.GetNode(ctx, closedID)
	require.NoError(t, err)
	require.NotNil(t, closed.LeadClosed, "规划层的关闭批注是类型化字段，读得回来")
	assert.Equal(t, LeadClosure{Kind: ClosureOutOfScope, Reason: "超出任务目标"}, *closed.LeadClosed)
	claimedNode, err := store.GetNode(ctx, claimedID)
	require.NoError(t, err)
	assert.Nil(t, claimedNode.LeadClosed, "被认领的线索没有规划层的关闭批注")
}

// 加急是动作上的类型化字段：经存储写回读回不丢；库约束只许规划者排出的动作带。
func TestUrgentFieldPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)

	const taskID = "bbbbbbb6-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	dbtest.SeedTask(t, pool, taskID)
	open := StateOpen
	planned := Node{ID: "6b2f6a9e-1111-4111-8111-0000000000a1", TaskID: taskID, Kind: core.KindAction, State: &open,
		SourceType: SourcePlanner, Urgent: true, Content: []byte(`{"instruction":"先续会话"}`)}
	if _, err := store.CreateNode(ctx, planned); err != nil {
		t.Fatalf("规划者排出的动作带加急应可写入: %v", err)
	}
	got, err := store.GetNode(ctx, planned.ID)
	require.NoError(t, err)
	assert.True(t, got.Urgent, "加急经存储读回不变")
	assert.Empty(t, got.Metadata, "加急是类型化字段，不进扩展字段")

	assigned := Node{ID: "6b2f6a9e-1111-4111-8111-0000000000a2", TaskID: taskID, Kind: core.KindAction, State: &open,
		SourceType: SourceUser, Urgent: true, Content: []byte(`{"instruction":"x"}`)}
	if _, err := store.CreateNode(ctx, assigned); err == nil {
		t.Error("用户指派的动作带加急应被库约束拒绝：它本来就排在最前")
	}
	plain := Node{ID: "6b2f6a9e-1111-4111-8111-0000000000a3", TaskID: taskID, Kind: core.KindAction, State: &open,
		SourceType: SourcePlanner, Priority: PriorityHigh, Content: []byte(`{"instruction":"x"}`)}
	if _, err := store.CreateNode(ctx, plain); err == nil {
		t.Error("动作带优先级应被库约束拒绝：优先级只属于主张")
	}
}

// 线索的形状由库约束兜底（ck_exploration_node_lead）：线索只属于事实观察，假设与动作带上它
// 被拒；关闭批注只落在线索上。
func TestLeadShapeEnforcedByPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)

	const taskID = "bbbbbbb5-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	dbtest.SeedTask(t, pool, taskID)
	open := StateOpen
	pending := VerificationPending
	spec := &LeadSpec{Next: "n", Question: "q", Potential: "p"}
	for name, n := range map[string]Node{
		"动作带线索": {ID: "5b2f6a9e-1111-4111-8111-0000000000a1", TaskID: taskID, Kind: core.KindAction, State: &open,
			SourceType: SourcePlanner, Lead: spec, Content: []byte(`{"instruction":"x"}`)},
		"假设带线索": {ID: "5b2f6a9e-1111-4111-8111-0000000000a2", TaskID: taskID, Kind: core.KindObservation,
			SourceType: SourceExecutor, VerificationStatus: &pending, Lead: spec, Content: []byte(`{"statement":"s"}`)},
		"没有线索的观察带关闭批注": {ID: "5b2f6a9e-1111-4111-8111-0000000000a3", TaskID: taskID, Kind: core.KindObservation,
			SourceType: SourceExecutor, LeadClosed: &LeadClosure{Kind: ClosureBlocked, Reason: "r"}, Content: []byte(`{"statement":"s"}`)},
	} {
		if _, err := store.CreateNode(ctx, n); err == nil {
			t.Errorf("%s：应被库约束拒绝", name)
		}
	}
	if _, err := store.CreateNode(ctx, Node{ID: "5b2f6a9e-1111-4111-8111-0000000000a4", TaskID: taskID, Kind: core.KindObservation,
		SourceType: SourceExecutor, Lead: spec, Content: []byte(`{"statement":"s"}`)}); err != nil {
		t.Fatalf("事实观察带线索应可写入: %v", err)
	}
}

// TestDirectionClosingPostgres 方向的关闭在 PG 下真实落图：条件状态迁移把目标节点迁到关闭
// 类别投影的终态（过得了 ck_exploration_node_state），类别与理由经批注合并在 direction_closed
// 上、不抹掉来源；之后它退出进行中的方向，处境读得回来，路线宽度也按关闭后的图算。
func TestDirectionClosingPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)

	taskID := "bbbbbbb3-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	dbtest.SeedTask(t, pool, taskID)
	open := StateOpen
	_, err := store.CreateNode(ctx, Node{ID: "3b2f6a9e-1111-4111-8111-000000000001", TaskID: taskID, Kind: core.KindObjective, State: &open,
		SourceType: SourceUser, Content: []byte(`{"description":"root"}`)})
	require.NoError(t, err)
	const (
		directionID = "3b2f6a9e-1111-4111-8111-000000000002"
		queuedID    = "3b2f6a9e-1111-4111-8111-00000000000a"
	)
	_, err = store.CreateNode(ctx, Node{ID: queuedID, TaskID: taskID, Kind: core.KindAction, State: &open,
		SourceType: SourcePlanner, Content: []byte(`{"instruction":"深挖"}`)})
	require.NoError(t, err)
	err = store.CreateNodeWithEdges(ctx, Node{ID: directionID, TaskID: taskID, Kind: core.KindObjective, State: &open,
		SourceType: SourcePlanner, Content: []byte(`{"description":"打访问控制"}`)},
		[]Edge{{TaskID: taskID, SrcID: directionID, Rel: RelGenerates, DstID: queuedID, CreatedAt: time.Now()}})
	require.NoError(t, err)

	report, err := store.RevisePlan(ctx, taskID, PlanRevision{Basis: pgBasis(t, store, taskID),
		ClosedDirections: []DirectionClosing{{DirectionID: directionID, Kind: DirectionAbandoned, Reason: " 超出任务目标 "}},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{directionID}, report.ClosedDirections)

	d, err := store.GetNode(ctx, directionID)
	require.NoError(t, err)
	assert.Equal(t, StateAborted, *d.State)
	assert.Equal(t, &DirectionClosure{Kind: DirectionAbandoned, Reason: "超出任务目标"}, d.DirectionClosed)
	assert.Equal(t, SourcePlanner, d.SourceType, "关闭只合并批注，来源不丢")

	openDirs, err := store.OpenDirections(ctx, taskID)
	require.NoError(t, err)
	assert.Empty(t, openDirs, "关闭后不再是进行中的方向")
	closed, err := store.ClosedDirections(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, closed, 1)
	assert.Equal(t, &DirectionClosure{Kind: DirectionAbandoned, Reason: "超出任务目标"}, closed[0].Closure)

	// 方向名下待执行的动作随关闭收回；再排一个挂在已关闭方向下的动作：引用剔除，动作挂在
	// 根目标下
	assert.Equal(t, []string{queuedID}, report.WithdrawnActions)
	assert.Equal(t, StateAborted, nodeStateByID(t, store, queuedID))
	fallback := "3b2f6a9e-1111-4111-8111-00000000000b"
	report, err = store.RevisePlan(ctx, taskID, PlanRevision{Basis: pgBasis(t, store, taskID),
		AddedActions: []ActionDraft{{Node: Node{ID: fallback, TaskID: taskID, Kind: core.KindAction, State: &open,
			SourceType: SourcePlanner, Content: []byte(`{"instruction":"深挖"}`)}, ObjectiveID: d.ID}},
	})
	require.NoError(t, err)
	require.Len(t, report.Rejected, 1)
	breadth, err := store.Breadth(ctx, taskID, time.Now())
	require.NoError(t, err)
	assert.Equal(t, 1, breadth.Lines, "收回的动作不在办，只剩挂在根目标下的那一个")
}

func nodeStateByID(t *testing.T, store *Store, id string) State {
	t.Helper()
	n, err := store.GetNode(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, n.State)
	return *n.State
}

// pgBasis 读取任务当前的目标依据。
func pgBasis(t *testing.T, store *Store, taskID string) GoalBasis {
	t.Helper()
	basis, err := store.GoalBasis(context.Background(), taskID)
	require.NoError(t, err)
	return basis
}

// 并发的修订（新旧 run 短暂重叠时各自规划）对同一条线索的处置互斥：同时认领只有一个动作
// 跟进它，一边认领、一边关闭也只有一方成立——落空的一方按失效引用剔除，修订的其余部分照常
// 落图。待深挖在修订开始时读取，两次修订都读到它待深挖时，提交前须在线索上互斥地重判。
func TestRevisePlanLeadDispositionIsExclusivePostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	open := StateOpen

	setup := func(t *testing.T) (taskID, leadID string) {
		taskID, leadID = uuid.NewString(), uuid.NewString()
		dbtest.SeedTask(t, pool, taskID)
		_, err := store.CreateNode(ctx, Node{ID: uuid.NewString(), TaskID: taskID, Kind: core.KindObjective,
			State: &open, SourceType: SourceUser, Content: []byte(`{"description":"root"}`)})
		require.NoError(t, err)
		_, err = store.CreateNode(ctx, Node{ID: leadID, TaskID: taskID, Kind: core.KindObservation,
			SourceType: SourceExecutor, Content: []byte(`{"category":"access","statement":"探通一条路"}`),
			Lead: &LeadSpec{Next: "n", Question: "q", Potential: "p"}})
		require.NoError(t, err)
		return taskID, leadID
	}
	action := func(taskID string) Node {
		return Node{ID: uuid.NewString(), TaskID: taskID, Kind: core.KindAction, State: &open,
			SourceType: SourcePlanner, Content: []byte(`{"instruction":"深挖"}`)}
	}
	// concurrently 让几次修订读完快照后一起提交（各自的快照里线索都待深挖）
	concurrently := func(t *testing.T, taskID string, revs []PlanRevision) []error {
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, len(revs))
		for i := range revs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				_, errs[i] = store.RevisePlan(ctx, taskID, revs[i])
			}(i)
		}
		close(start)
		wg.Wait()
		return errs
	}
	pursuers := func(t *testing.T, taskID, leadID string) int {
		edges, err := store.ListEdgesByTask(ctx, taskID)
		require.NoError(t, err)
		n := 0
		for _, e := range edges {
			if e.Rel == RelPursues && e.DstID == leadID {
				n++
			}
		}
		return n
	}

	t.Run("同时认领只有一个动作跟进", func(t *testing.T) {
		for round := 0; round < 5; round++ {
			taskID, leadID := setup(t)
			basis := pgBasis(t, store, taskID)
			revs := make([]PlanRevision, 6)
			for i := range revs {
				revs[i] = PlanRevision{Basis: basis, AddedActions: []ActionDraft{{Node: action(taskID), Pursues: []string{leadID}}}}
			}
			for _, err := range concurrently(t, taskID, revs) {
				require.NoError(t, err, "落空的认领只剔除引用，不拖垮修订")
			}
			require.Equal(t, 1, pursuers(t, taskID, leadID), "第 %d 轮", round)
			actions, err := store.ListNodesByKind(ctx, taskID, core.KindAction)
			require.NoError(t, err)
			assert.Len(t, actions, len(revs), "各次修订的动作照常落图")
		}
	})

	t.Run("认领与关闭只有一方成立", func(t *testing.T) {
		for round := 0; round < 5; round++ {
			taskID, leadID := setup(t)
			basis := pgBasis(t, store, taskID)
			revs := []PlanRevision{
				{Basis: basis, AddedActions: []ActionDraft{{Node: action(taskID), Pursues: []string{leadID}}}},
				{Basis: basis, ClosedLeads: []LeadClosing{{LeadID: leadID, Kind: ClosureNotWorth, Reason: "不值得"}}},
				{Basis: basis, AddedActions: []ActionDraft{{Node: action(taskID), Pursues: []string{leadID}}}},
				{Basis: basis, ClosedLeads: []LeadClosing{{LeadID: leadID, Kind: ClosureOutOfScope, Reason: "超出范围"}}},
			}
			for _, err := range concurrently(t, taskID, revs) {
				require.NoError(t, err)
			}
			lead, err := store.GetNode(ctx, leadID)
			require.NoError(t, err)
			n := pursuers(t, taskID, leadID)
			if lead.LeadClosed != nil {
				assert.Zero(t, n, "第 %d 轮：已关闭的线索不得有动作跟进", round)
			} else {
				assert.Equal(t, 1, n, "第 %d 轮：没关闭则恰有一个动作跟进", round)
			}
		}
	})

	t.Run("同一个方向只关闭一次", func(t *testing.T) {
		kinds := []DirectionClosureKind{DirectionReached, DirectionExhausted, DirectionAbandoned}
		for round := 0; round < 5; round++ {
			taskID, directionID := uuid.NewString(), uuid.NewString()
			dbtest.SeedTask(t, pool, taskID)
			_, err := store.CreateNode(ctx, Node{ID: uuid.NewString(), TaskID: taskID, Kind: core.KindObjective,
				State: &open, SourceType: SourceUser, Content: []byte(`{"description":"root"}`)})
			require.NoError(t, err)
			_, err = store.CreateNode(ctx, Node{ID: directionID, TaskID: taskID, Kind: core.KindObjective,
				State: &open, SourceType: SourcePlanner, Content: []byte(`{"description":"打访问控制"}`)})
			require.NoError(t, err)
			basis := pgBasis(t, store, taskID)
			revs := make([]PlanRevision, len(kinds))
			for i := range revs {
				revs[i] = PlanRevision{Basis: basis, AddedActions: []ActionDraft{{Node: action(taskID)}},
					ClosedDirections: []DirectionClosing{{DirectionID: directionID, Kind: kinds[i], Reason: fmt.Sprintf("理由 %d", i)}}}
			}
			for _, err := range concurrently(t, taskID, revs) {
				require.NoError(t, err, "落空的关闭只剔除引用，不拖垮修订")
			}

			d, err := store.GetNode(ctx, directionID)
			require.NoError(t, err)
			require.NotNil(t, d.State, "第 %d 轮：方向已关闭", round)
			winners := 0
			for i, kind := range kinds {
				if d.DirectionClosed != nil && d.DirectionClosed.Reason == fmt.Sprintf("理由 %d", i) {
					winners++
					assert.Equal(t, kind.State(), *d.State, "先提交的那次关闭为准，状态与理由是同一次的")
				}
			}
			assert.Equal(t, 1, winners, "第 %d 轮：恰有一次关闭生效", round)
			actions, err := store.ListNodesByKind(ctx, taskID, core.KindAction)
			require.NoError(t, err)
			assert.Len(t, actions, len(revs), "各次修订的动作照常落图")
		}
	})
}
