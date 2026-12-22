package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/runtime"
)

// 观察归属在写入时精确建立：Engine.createObservationNode 建节点即落 generates 边
// （action → observation），不存在收割期的二次归属查询——并行执行 action 时各自
// 的观察天然只归各自的 action，不会串。repro 信封整体存进节点（复现门按 kind
// 分发）。
func TestObservationOwnership_ByGeneratesEdgeAtWriteTime(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	const taskID = "t-harvest"

	engine := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})

	mkAction := func(id string) {
		st := explorationgraph.StateOpen
		_, _ = graph.CreateNode(ctx, explorationgraph.Node{
			ID: id, TaskID: taskID, Kind: core.KindAction, State: &st,
			Content: json.RawMessage(`{"instruction":"x"}`),
		})
		holdAction(t, graph, taskID, id)
	}
	mkAction("act-A")
	mkAction("act-B")

	envelope := json.RawMessage(`{"kind":"steps","recipe":{"steps":"do"},"assert":{"description":"see x"}}`)

	// 各 action 走 Engine 写入路径：建观察节点 + 落「动作 → 观察」的推导边
	nodeA, err := engine.createObservationNode(ctx, taskID, "act-A",
		Observation{Statement: "A 的假设", Category: explorationgraph.CategoryHypothesis, Repro: envelope})
	if err != nil {
		t.Fatalf("创建 act-A 观察节点失败: %v", err)
	}

	nodeB, err := engine.createObservationNode(ctx, taskID, "act-B",
		Observation{Statement: "B 的假设", Category: explorationgraph.CategoryHypothesis, Repro: envelope})
	if err != nil {
		t.Fatalf("创建 act-B 观察节点失败: %v", err)
	}

	// 归属精确性：act-A 的 generates 边只指向自己的观察，act-B 同理
	edges, err := graph.ListEdgesByTask(ctx, taskID)
	if err != nil {
		t.Fatalf("查询边失败: %v", err)
	}
	owns := map[string][]string{} // action → 其 generates 指向的观察
	for _, e := range edges {
		if e.Rel == explorationgraph.RelGenerates {
			owns[e.SrcID] = append(owns[e.SrcID], e.DstID)
		}
	}
	if len(owns["act-A"]) != 1 || owns["act-A"][0] != nodeA.ID {
		t.Fatalf("act-A 应只归属自己的观察 %s, got %v", nodeA.ID, owns["act-A"])
	}
	if len(owns["act-B"]) != 1 || owns["act-B"][0] != nodeB.ID {
		t.Fatalf("act-B 应只归属自己的观察 %s, got %v", nodeB.ID, owns["act-B"])
	}

	// 信封整体存进节点，kind 可供复现门分发
	var c struct {
		Repro struct {
			Kind string `json:"kind"`
		} `json:"repro"`
	}
	if json.Unmarshal(nodeA.Content, &c) != nil || c.Repro.Kind != "steps" {
		t.Fatalf("节点应携带信封（kind=steps）, got %s", nodeA.Content)
	}
}

// 配方在落图时归一化一次，节点存的就是矫正后的信封——评估者只从节点读配方，
// 不再有第二条携带原始破碎形状（数组信封/标量断言）的消费路径。
func TestProcessOutput_ReproNormalizedOnNode(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	out := &bytes.Buffer{}
	e := NewEngine(EngineConfig{
		Graph:      graph,
		AgentRunID: testRunID,
		Logger:     zerolog.New(out),
	})

	action := explorationgraph.Node{
		ID:      "act-norm",
		TaskID:  "t-norm",
		Kind:    core.KindAction,
		Content: json.RawMessage(`{"instruction":"i"}`),
	}
	// 内存图要求边两侧节点先存在（生产里 action 由 planner 落图）
	if _, err := graph.CreateNode(context.Background(), action); err != nil {
		t.Fatalf("建 action 节点失败: %v", err)
	}
	holdAction(t, graph, action.TaskID, action.ID)

	// 数组形状 repro + 标量断言——两种曾漏杀真假设的原始形状
	rawRepro := json.RawMessage(`["登录获取会话","GET http://t.local/x?name=<script>alert(1)</script> 观察回显"]`)
	result := &runtime.ReActResult{
		FinalAnswer: "```json\n{\"status\":\"completed\",\"summary\":\"s\",\"observations\":[{" +
			"\"statement\":\"xss_r name 参数存在反射型 XSS\"," +
			"\"reasoning\":\"r\",\"severity\":\"high\"," +
			"\"repro\":" + string(rawRepro) + "}]}\n```",
	}

	if _, err := e.processOutput(context.Background(), action, result); err != nil {
		t.Fatalf("processOutput: %v", err)
	}
	hyps, err := graph.ListHypotheses(context.Background(), "t-norm", explorationgraph.VerificationPending, 0)
	if err != nil || len(hyps) != 1 {
		t.Fatalf("应落图 1 条待验证假设: %d %v\nlogs:\n%s", len(hyps), err, out.String())
	}

	// 节点上存的是归一化后的配方信封对象，而非原始数组
	var content struct {
		Repro struct {
			Kind string `json:"kind"`
		} `json:"repro"`
	}
	if err := json.Unmarshal(hyps[0].Content, &content); err != nil {
		t.Fatalf("节点 repro 应为归一化信封对象: %v (%s)", err, hyps[0].Content)
	}
	if content.Repro.Kind != "steps" && content.Repro.Kind != "http" {
		t.Fatalf("归一化后应有合法 kind: %q", content.Repro.Kind)
	}
}

// 生命周期分流不变式：hypothesis 写入即待验证（pending，评估者从图上取），
// 事实写入即终态（无验证状态）——result 只承载经判定坐实的主张，事实永远不伪装成 result。
func TestHarvestObservation_CategoryLifecycleSplit(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := explorationgraph.Node{
		ID: "act-split", TaskID: "t-split", Kind: core.KindAction,
		Content: json.RawMessage(`{"instruction":"i"}`),
	}
	if _, err := graph.CreateNode(context.Background(), action); err != nil {
		t.Fatalf("建 action 失败: %v", err)
	}
	holdAction(t, graph, action.TaskID, action.ID)

	// 事实：落图为终态
	fact := harvested(e, context.Background(), action, Observation{
		Category:  explorationgraph.CategoryNote,
		Statement: "会话已建立且过滤机制由 X 控制",
	})
	if fact == nil || !fact.IsFact() {
		t.Fatalf("事实应落图且不带验证状态: %+v", fact)
	}

	// hypothesis：写入即待验证
	hyp := harvested(e, context.Background(), action, Observation{
		Category:  explorationgraph.CategoryHypothesis,
		Statement: "X 参数存在可复现的注入现象",
		Repro:     json.RawMessage(`{"kind":"steps","recipe":{"steps":"1. 发请求 2. 观察回显"},"assert":{"description":"看到回显"}}`),
	})
	if hyp == nil || !hyp.HasVerificationStatus(explorationgraph.VerificationPending) {
		t.Fatalf("hypothesis 写入时应为待验证: %+v", hyp)
	}

	// 无配方的 hypothesis：落图前降级为事实（无配方的主张无从验证）
	spec := harvested(e, context.Background(), action, Observation{
		Category:  explorationgraph.CategoryHypothesis,
		Statement: "未实测的推测",
	})
	if spec == nil || !spec.IsFact() {
		t.Fatalf("无配方 hypothesis 应降级为事实落图: %+v", spec)
	}
}

// 事实类观察不带配方，不该走配方归一化：此前对空配方也归一化，每条事实观察都报一次
// 「repro 归一化失败」（本地 e2e 一轮 37 条，全是事实观察），淹没真正缺判据的假设。
func TestHarvestObservation_FactWithoutReproIsNotNormalized(t *testing.T) {
	var logs bytes.Buffer
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.New(&logs)})
	action := explorationgraph.Node{
		ID: "act-fact", TaskID: "t-fact", Kind: core.KindAction,
		Content: json.RawMessage(`{"instruction":"i"}`),
	}
	if _, err := graph.CreateNode(context.Background(), action); err != nil {
		t.Fatalf("建 action 失败: %v", err)
	}
	holdAction(t, graph, action.TaskID, action.ID)

	fact := Observation{Category: explorationgraph.CategoryBehavior, Statement: "登录接口对错误密码返回 200 与提示文案"}
	if harvested(e, context.Background(), action, fact) == nil {
		t.Fatal("事实观察应落图")
	}
	if bytes.Contains(logs.Bytes(), []byte("repro 归一化失败")) {
		t.Fatalf("无配方的事实观察不应报归一化失败:\n%s", logs.String())
	}
}

// 执行者报告「与前提不符」的事实：前提的文字随观察落进内容，规划者据它更正图上的旧事实；
// 没有报告的不带这个字段。假设上误带的丢弃——前提不成立是眼前的事实，图上读这个字段的只有事实。
func TestHarvestObservation_CarriesTheOverturnedPremise(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := explorationgraph.Node{
		ID: "act-premise", TaskID: "t-premise", Kind: core.KindAction,
		Content: json.RawMessage(`{"instruction":"i"}`),
	}
	if _, err := graph.CreateNode(context.Background(), action); err != nil {
		t.Fatalf("建 action 失败: %v", err)
	}
	holdAction(t, graph, action.TaskID, action.ID)

	node := harvested(e, context.Background(), action, Observation{
		Category:          explorationgraph.CategoryAccess,
		Statement:         "带此前的管理员会话请求管理接口返回 401",
		PremiseOverturned: " 管理员会话可以一直用 ",
	})
	if node == nil {
		t.Fatal("事实观察应落图")
	}
	if got := node.PremiseOverturned(); got != "管理员会话可以一直用" {
		t.Fatalf("与前提不符的前提文字应随观察落图（去首尾空白），得 %q", got)
	}
	if node.IsCorrected() {
		t.Fatal("执行者只报告，更正由规划者裁定")
	}

	plain := harvested(e, context.Background(), action, Observation{
		Category: explorationgraph.CategoryAccess, Statement: "登录接口在 /login",
	})
	if plain == nil || plain.PremiseOverturned() != "" {
		t.Fatalf("没有报告前提的事实不带这个字段: %+v", plain)
	}

	hyp := harvested(e, context.Background(), action, Observation{
		Category:          explorationgraph.CategoryHypothesis,
		Statement:         "管理接口未鉴权",
		Repro:             json.RawMessage(`{"kind":"steps","recipe":{"steps":"1. 访问"},"assert":{"description":"返回管理数据"}}`),
		PremiseOverturned: "管理员会话可以一直用",
	})
	if hyp == nil || bytes.Contains(hyp.Content, []byte("premise_overturned")) {
		t.Fatalf("假设不带这个字段: %s", hyp.Content)
	}
}

// 优先级只在节点层存一份：观察给出的优先级归一后写进节点（图与界面据此展示），
// 内容里不再另存。
func TestHarvestObservation_PriorityLivesOnNode(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := explorationgraph.Node{
		ID: "act-pri", TaskID: "t-pri", Kind: core.KindAction,
		Content: json.RawMessage(`{"instruction":"i"}`),
	}
	if _, err := graph.CreateNode(context.Background(), action); err != nil {
		t.Fatalf("建 action 失败: %v", err)
	}
	holdAction(t, graph, action.TaskID, action.ID)

	node := harvested(e, context.Background(), action, Observation{
		Category:  explorationgraph.CategoryHypothesis,
		Statement: "管理接口未鉴权",
		Priority:  " Critical ",
		Repro:     json.RawMessage(`{"kind":"steps","recipe":{"steps":"1. 访问"},"assert":{"description":"返回管理数据"}}`),
	})
	if node == nil {
		t.Fatal("假设应落图")
	}
	if node.Priority != explorationgraph.PriorityCritical {
		t.Fatalf("节点优先级应为 critical，得 %q", node.Priority)
	}
	var content map[string]any
	if err := json.Unmarshal(node.Content, &content); err != nil {
		t.Fatal(err)
	}
	if _, ok := content["priority"]; ok {
		t.Fatalf("内容里不应再存优先级: %v", content)
	}
}

// 假设专属字段（priority / impact / suggestion / repro）只属于 hypothesis：事实是写入即
// 终态、不排程、无需验证的节点。契约只靠这里结构化约束，不依赖模型自觉——模型若给事实误填
// 这些字段一律丢弃。此前对所有类别无差别塞字段，priority 还因空值兜底成 medium 必然泄漏
// （每条事实都挂 priority=medium），impact/suggestion/repro 则随模型误填而混入。
func TestHarvestObservation_FactDropsHypothesisOnlyFields(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := explorationgraph.Node{
		ID: "act-factpri", TaskID: "t-factpri", Kind: core.KindAction,
		Content: json.RawMessage(`{"instruction":"i"}`),
	}
	if _, err := graph.CreateNode(context.Background(), action); err != nil {
		t.Fatalf("建 action 失败: %v", err)
	}
	holdAction(t, graph, action.TaskID, action.ID)

	for _, tc := range []struct {
		name string
		obs  Observation
	}{
		{"事实未填专属字段", Observation{Category: explorationgraph.CategoryEntity, Statement: "目标为 nginx 1.18"}},
		{"事实误填专属字段一律丢弃", Observation{
			Category:   explorationgraph.CategoryBehavior,
			Statement:  "参数原样回显",
			Priority:   "high",
			Impact:     "影响面",
			Suggestion: "处理建议",
			Repro:      json.RawMessage(`{"kind":"steps","recipe":{"steps":"1. 发请求"},"assert":{"description":"看到回显"}}`),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := harvested(e, context.Background(), action, tc.obs)
			if node == nil || !node.IsFact() {
				t.Fatalf("事实应落图为终态: %+v", node)
			}
			if node.Priority != "" {
				t.Fatalf("事实不应带优先级，得 %q", node.Priority)
			}
			var content map[string]any
			if err := json.Unmarshal(node.Content, &content); err != nil {
				t.Fatal(err)
			}
			for _, k := range []string{"priority", "impact", "suggestion", "repro"} {
				if _, ok := content[k]; ok {
					t.Fatalf("事实内容不应带假设专属字段 %q: %v", k, content)
				}
			}
		})
	}
}

// 观察只承载陈述与配方：不再内嵌整个任务的流量轨迹（无任何读者，每条观察一份
// 全量拷贝；流量本就在流量表里，按任务可查）。
func TestHarvestObservation_NoExecutionTrace(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := explorationgraph.Node{ID: "act-nt", TaskID: "t-nt", Kind: core.KindAction,
		Content: json.RawMessage(`{"instruction":"i"}`)}
	if _, err := graph.CreateNode(context.Background(), action); err != nil {
		t.Fatal(err)
	}
	holdAction(t, graph, action.TaskID, action.ID)
	if harvested(e, context.Background(), action, Observation{
		Category: explorationgraph.CategoryEntity, Statement: "登录页存在",
	}) == nil {
		t.Fatal("观察应落图")
	}
	nodes, _ := graph.ListNodesByKind(context.Background(), "t-nt", core.KindObservation)
	var content map[string]any
	if err := json.Unmarshal(nodes[0].Content, &content); err != nil {
		t.Fatal(err)
	}
	if _, ok := content["execution_trace"]; ok {
		t.Fatalf("观察不应内嵌执行轨迹: %v", content)
	}
}

// 动作的执行输入只陈述事实：指令、来源（仅用户指派时）、复杂度、任务目标原文（逐字，
// 取自图上的根目标，调整目标后下一个动作即生效）、认领的线索（仅认领了线索的动作）。
func TestActionObjective(t *testing.T) {
	moderate := explorationgraph.ComplexityModerate
	user := explorationgraph.Node{SourceType: explorationgraph.SourceUser, Complexity: &moderate}
	planned := explorationgraph.Node{SourceType: explorationgraph.SourcePlanner}
	goal := "检查 http://t.local/login.php，账号 admin/password"

	got := actionObjective(user, &ActionContent{Instruction: "复测登录"}, goal, nil)
	for _, want := range []string{"## 动作指令\n复测登录", "来源：用户指派", "复杂度：moderate", "## 任务目标（用户原文）\n" + goal} {
		if !strings.Contains(got, want) {
			t.Errorf("执行输入缺少 %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "认领的线索") {
		t.Errorf("没有认领线索的动作不该出现这一节:\n%s", got)
	}
	got = actionObjective(planned, &ActionContent{Instruction: "列出目录"}, "", nil)
	if got != "## 动作指令\n列出目录\n" {
		t.Fatalf("规划者的动作不带来源，无复杂度与目标时只有指令，得 %q", got)
	}
	got = actionObjective(planned, &ActionContent{Instruction: "深挖参数甲"}, goal, []string{"参数甲回显了输入", "入口乙未鉴权可达"})
	for _, want := range []string{"## 认领的线索\n- 参数甲回显了输入\n- 入口乙未鉴权可达\n", "## 任务目标（用户原文）\n" + goal} {
		if !strings.Contains(got, want) {
			t.Errorf("执行输入缺少 %q:\n%s", want, got)
		}
	}
}

// countingCalls 是动作名下已记调用的替身：按动作编号给出预设的数，或交回错误。
type countingCalls struct {
	n   map[string]int
	err error
}

func (c countingCalls) CountByAction(_ context.Context, _ string, actionID string) (int, error) {
	return c.n[actionID], c.err
}

// 被打断后交还重做的动作，输入里写明此前留下了几次调用、记在哪个动作名下——它们的输出读得到，
// 不必从头重做（实测重启后两个动作把此前的请求与取页又做了一遍）。第一次执行、数不出来、没装配
// 计数时都没有这一节。
func TestPriorCallsNote(t *testing.T) {
	ctx := context.Background()
	action := explorationgraph.Node{ID: "act-9", TaskID: "t-1"}
	note := NewEngine(EngineConfig{PriorCalls: countingCalls{n: map[string]int{"act-9": 7}}, Logger: zerolog.Nop()}).priorCallsNote(ctx, action)
	if note != "\n## 这个动作此前执行过\n此前的执行被打断，留下了 7 次工具调用，记在本动作名下（动作编号 act-9），它们的完整输出按这个编号读得到。\n" {
		t.Fatalf("重做的动作应写明此前留下的调用，得 %q", note)
	}
	for name, e := range map[string]*Engine{
		"第一次执行": NewEngine(EngineConfig{PriorCalls: countingCalls{}, Logger: zerolog.Nop()}),
		"数不出来":  NewEngine(EngineConfig{PriorCalls: countingCalls{err: errors.New("库不可用")}, Logger: zerolog.Nop()}),
		"没装配计数": NewEngine(EngineConfig{Logger: zerolog.Nop()}),
	} {
		if got := e.priorCallsNote(ctx, action); got != "" {
			t.Errorf("%s：不该有这一节，得 %q", name, got)
		}
	}
}

// 执行者从图上读到动作认领的线索：只取 pursues 边指向的线索，每条带着节点编号（找得到发现它的
// 那个动作当时做过的调用）与执行者写下的三样；线索成为结构化字段之前落图的没有三样，只列事实；
// 没有认领先索的动作得到空列表。
func TestPursuedLeadLines(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	lead := explorationgraph.Node{ID: "lead-1", TaskID: "t-leads", Kind: core.KindObservation,
		SourceType: explorationgraph.SourceExecutor,
		Lead:       &explorationgraph.LeadSpec{Next: "换一个输入再试", Question: "是否任意输入都回显", Potential: "一条可坐实的反射型主张"},
		Content:    json.RawMessage(`{"category":"access","statement":"参数甲回显了输入"}`)}
	if _, err := graph.CreateNode(ctx, lead); err != nil {
		t.Fatalf("建线索失败: %v", err)
	}
	legacy := explorationgraph.Node{ID: "lead-0", TaskID: "t-leads", Kind: core.KindObservation,
		SourceType: explorationgraph.SourceExecutor, Lead: &explorationgraph.LeadSpec{},
		Content: json.RawMessage(`{"category":"access","statement":"早先的一条线索"}`)}
	if _, err := graph.CreateNode(ctx, legacy); err != nil {
		t.Fatalf("建线索失败: %v", err)
	}
	action := explorationgraph.Node{ID: "act-1", TaskID: "t-leads", Kind: core.KindAction,
		Content: json.RawMessage(`{"instruction":"深挖"}`)}
	if err := graph.CreateNodeWithEdges(ctx, action, []explorationgraph.Edge{
		{TaskID: "t-leads", SrcID: "act-1", Rel: explorationgraph.RelPursues, DstID: "lead-1"},
		{TaskID: "t-leads", SrcID: "act-1", Rel: explorationgraph.RelPursues, DstID: "lead-0"},
	}); err != nil {
		t.Fatalf("建动作失败: %v", err)
	}
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})

	got, err := e.pursuedLeadLines(ctx, action)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"[lead-1] 参数甲回显了输入（下一步：换一个输入再试；要弄清：是否任意输入都回显；能换来：一条可坐实的反射型主张）",
		"[lead-0] 早先的一条线索",
	}
	if len(got) != len(want) {
		t.Fatalf("应读到认领的两条线索，得 %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 条线索应为 %q，得 %q", i, want[i], got[i])
		}
	}

	plain := explorationgraph.Node{ID: "act-2", TaskID: "t-leads", Kind: core.KindAction, Content: action.Content}
	if _, err := graph.CreateNode(ctx, plain); err != nil {
		t.Fatalf("建动作失败: %v", err)
	}
	got, err = e.pursuedLeadLines(ctx, plain)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("没有认领先索的动作应得到空列表，得 %q", got)
	}
}

// 系统提示词按底座的统一顺序：章程 → 契约 → …… → 资源目录（工具清单在最后），同一配置下所有
// 动作共用一份。
func TestBuildSystemPrompt_ConfigOnly(t *testing.T) {
	e := NewEngine(EngineConfig{Charter: "你是执行者。", Logger: zerolog.Nop()})
	prompt, err := e.buildSystemPrompt(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(prompt, "你是执行者。") || !strings.Contains(prompt, "输出契约") || !strings.HasSuffix(strings.TrimSpace(prompt), "（无可用工具）") {
		t.Fatalf("系统提示词应为章程 + 契约 + 末尾的工具清单:\n%s", prompt)
	}
}

// 场景块排在契约之后、资源目录之前；无场景时不加。
func TestBuildSystemPrompt_AppendsScenario(t *testing.T) {
	ctx := context.Background()
	block := "<scenario name=\"CTF\">\n规约\n</scenario>"
	got, err := NewEngine(EngineConfig{Charter: "你是执行者。", Scenario: block, Logger: zerolog.Nop()}).buildSystemPrompt(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	scen, tools := strings.Index(got, block), strings.Index(got, "**可用工具**")
	if scen < 0 || tools < 0 || scen > tools {
		t.Fatalf("场景块应在资源目录之前:\n%s", got)
	}
	plain, err := NewEngine(EngineConfig{Charter: "你是执行者。", Logger: zerolog.Nop()}).buildSystemPrompt(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "<scenario") {
		t.Fatalf("无场景时不加场景块:\n%s", plain)
	}

	// 群公告与场景各成一块，排在场景之后、资源目录之前。
	notice := "<announcement>\n所有报告使用中文。\n</announcement>"
	got, err = NewEngine(EngineConfig{Charter: "你是执行者。", Scenario: block, Logger: zerolog.Nop(),
		Announcement: func(context.Context) (string, error) { return "所有报告使用中文。", nil }}).buildSystemPrompt(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	scen, at, tools := strings.Index(got, block), strings.Index(got, notice), strings.Index(got, "**可用工具**")
	if scen < 0 || at < scen || (tools >= 0 && at > tools) {
		t.Fatalf("群公告应在场景块之后、资源目录之前:\n%s", got)
	}
}

// 线索只属于事实观察，且三样（下一步、要弄清的结论、推进价值）齐备才成线索：缺任何一样的
// 按普通事实写入；假设带了线索也不采纳（它本身在复现门里推进）。写入时去掉首尾空白。
func TestHarvestObservation_LeadOnlyOnACompleteFact(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := explorationgraph.Node{
		ID: "act-lead", TaskID: "t-lead", Kind: core.KindAction,
		Content: json.RawMessage(`{"instruction":"i"}`),
	}
	if _, err := graph.CreateNode(context.Background(), action); err != nil {
		t.Fatalf("建 action 失败: %v", err)
	}
	holdAction(t, graph, action.TaskID, action.ID)
	spec := explorationgraph.LeadSpec{Next: " 用这个会话测其余模块 ", Question: " low 下是否同样可利用", Potential: "每多一个模块多一条主张 "}

	// 三样齐备的事实：落图即线索，三样原样带上（去首尾空白）
	lead := harvested(e, context.Background(), action, Observation{
		Category: explorationgraph.CategoryAccess, Statement: "admin/password 能登进后台", Lead: &spec,
	})
	if lead == nil || !lead.IsFact() {
		t.Fatalf("事实应落图: %+v", lead)
	}
	if !lead.IsLead() || lead.Lead == nil {
		t.Fatalf("三样齐备的事实应是线索: %+v", lead)
	}
	if want := (explorationgraph.LeadSpec{Next: "用这个会话测其余模块", Question: "low 下是否同样可利用", Potential: "每多一个模块多一条主张"}); *lead.Lead != want {
		t.Fatalf("线索三样应原样带上、去首尾空白，得 %+v", *lead.Lead)
	}

	// 缺任何一样：不成线索，仍是事实
	for name, missing := range map[string]*explorationgraph.LeadSpec{
		"缺下一步":  {Question: "q", Potential: "p"},
		"缺要弄清":  {Next: "n", Potential: "p"},
		"缺推进价值": {Next: "n", Question: "q"},
		"只有空白":  {Next: " ", Question: "", Potential: "\t"},
	} {
		obs := harvested(e, context.Background(), action, Observation{
			Category: explorationgraph.CategoryBehavior, Statement: "环境对某个输入怎么反应", Lead: missing,
		})
		if obs == nil || !obs.IsFact() {
			t.Fatalf("%s：事实应落图: %+v", name, obs)
		}
		if obs.IsLead() {
			t.Fatalf("%s：不应成为线索: %+v", name, obs.Lead)
		}
	}

	// 没写线索的事实
	plain := harvested(e, context.Background(), action, Observation{
		Category: explorationgraph.CategoryEntity, Statement: "目标为 nginx",
	})
	if plain.IsLead() {
		t.Fatalf("没写线索的事实不应是线索: %+v", plain.Lead)
	}

	// 假设即便带了线索也不采纳（它走复现门，不走深挖线索通道）
	hyp := harvested(e, context.Background(), action, Observation{
		Category:  explorationgraph.CategoryHypothesis,
		Statement: "参数存在可复现注入",
		Lead:      &spec,
		Repro:     json.RawMessage(`{"kind":"steps","recipe":{"steps":"1. 发请求"},"assert":{"description":"看到回显"}}`),
	})
	if hyp == nil || !hyp.HasVerificationStatus(explorationgraph.VerificationPending) {
		t.Fatalf("假设应待验证落图: %+v", hyp)
	}
	if hyp.IsLead() {
		t.Fatalf("假设不应携带线索: %+v", hyp.Lead)
	}
}

// 终稿的产出档：自报失败即失败；迭代预算耗尽即耗尽；其余完成。
func TestOutcomeOf(t *testing.T) {
	assert.Equal(t, OutcomeFailed, outcomeOf(&runtime.ReActResult{Status: runtime.ReActStatusSuccess}, &Output{Status: "failed"}))
	assert.Equal(t, OutcomeFailed, outcomeOf(&runtime.ReActResult{Status: runtime.ReActStatusMaxIterations}, &Output{Status: " FAILED "}))
	assert.Equal(t, OutcomeExhausted, outcomeOf(&runtime.ReActResult{Status: runtime.ReActStatusMaxIterations}, &Output{Status: "completed"}))
	assert.Equal(t, OutcomeDone, outcomeOf(&runtime.ReActResult{Status: runtime.ReActStatusSuccess}, &Output{Status: "completed"}))
}

// 观察没能落图：报错，不按完成结束——动作的结论只写在观察里，丢了它们还记完成，
// 规划者看到的是一个什么都没留下的「完成」。
func TestProcessOutput_WriteFailureIsAnError(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	// 动作节点不在图上：建观察的边必然失败（模拟存储故障）
	action := explorationgraph.Node{ID: "act-missing", TaskID: "t-x", Kind: core.KindAction}
	result := &runtime.ReActResult{FinalAnswer: `{"status":"completed","summary":"s","observations":[{"category":"note","statement":"事实"}]}`}
	if _, err := e.processOutput(context.Background(), action, result); err == nil {
		t.Fatal("观察写入失败应报错")
	}
}

// harvested 收割一条观察并只取落图的节点（写入失败为 nil）。
func harvested(e *Engine, ctx context.Context, action explorationgraph.Node, obs Observation) *explorationgraph.Node {
	node, _ := e.harvestObservation(ctx, action, obs)
	return node
}

// testRunID 是测试引擎的 run：观察只在动作仍由它持有时落图。
const testRunID = "run-test"

// holdAction 让 testRunID 认领动作（open → running）：生产里观察写在执行中的动作下。
func holdAction(t *testing.T, graph *explorationgraph.Store, taskID, actionID string) {
	t.Helper()
	ok, err := graph.ClaimAction(context.Background(), taskID, actionID, testRunID)
	if err != nil || !ok {
		t.Fatalf("认领动作 %s 失败: ok=%v err=%v", actionID, ok, err)
	}
}

// 动作在落图前被收回（否决、被新 run 重新认领）：旧 run 的观察一条都不落图，结果报成收回。
func TestProcessOutput_RevokedActionWritesNothing(t *testing.T) {
	graph := explorationgraph.NewMemoryStore()
	e := NewEngine(EngineConfig{Graph: graph, AgentRunID: testRunID, Logger: zerolog.Nop()})
	action := explorationgraph.Node{ID: "act-rv", TaskID: "t-rv", Kind: core.KindAction, Content: json.RawMessage(`{"instruction":"i"}`)}
	if _, err := graph.CreateNode(context.Background(), action); err != nil {
		t.Fatal(err)
	}
	holdAction(t, graph, "t-rv", "act-rv")
	// 被新 run 回收并重新认领
	if ok, err := graph.ReleaseAction(context.Background(), "t-rv", "act-rv", testRunID); err != nil || !ok {
		t.Fatalf("交还失败: %v", err)
	}
	if ok, err := graph.ClaimAction(context.Background(), "t-rv", "act-rv", "run-new"); err != nil || !ok {
		t.Fatalf("新 run 认领失败: %v", err)
	}
	result := &runtime.ReActResult{FinalAnswer: `{"status":"completed","summary":"s","observations":[{"category":"hypothesis","statement":"注入","repro":{"kind":"steps","recipe":{"steps":"x"},"assert":{"description":"y"}}}]}`}
	_, err := e.processOutput(context.Background(), action, result)
	if !errors.Is(err, ErrActionRevoked) {
		t.Fatalf("应报成收回，得 %v", err)
	}
	nodes, err := graph.ListNodesByKind(context.Background(), "t-rv", core.KindObservation)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 0 {
		t.Fatalf("被收回的动作下不得落观察: %+v", nodes)
	}
}
