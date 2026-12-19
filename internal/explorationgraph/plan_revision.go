package explorationgraph

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/framework/core"
)

// PlanRevision 是规划层对探索图的一次修订：提出新方向、排出新动作（可以认领先前待深挖的
// 线索）、关闭线索与方向，或者收尾。一次修订是同一个规划决策的不同侧面，整体原子落图——不会
// 出现决策只落了一半：方向立了而挂在它下面的动作没排、线索关闭了而认领它的动作照常开跑、收尾
// 时动作收回了而线索没交代，从而在重试或下一个 run 里被重复写入或丢下。
//
// 方向只有开与关两态（见 direction.go），由规划层提出、由规划层关闭；任务结束不改写方向，
// 结束时仍开着的就是没有交代的（见 SyncWithTask）。根目标代表任务本身，只随任务终态由控制面
// 收敛；动作挂在它所属的目标下（见 ActionDraft.ObjectiveID）。
//
// 修订以 Basis（规划所依据的目标）为前置：规划期间目标被改写，修订整体作废
// （ErrGoalChanged），不会把按旧目标得出的结论写进新目标的图。
type PlanRevision struct {
	Basis            GoalBasis             // 规划所依据的目标（必填，规划开始前读取）
	AddedObjectives  []ObjectiveDraft      // 新提出的方向
	ClosedDirections []DirectionClosing    // 规划层关闭的方向
	AddedActions     []ActionDraft         // 新增的动作
	ClosedLeads      []LeadClosing         // 规划层关闭的线索
	Corrections      []FactCorrectionDraft // 规划层更正的事实

	// WrapUp 为真表示这次修订是收尾（不再继续探索）：收回规划者排出、还没做完的全部动作（用户指派的
	// 与经人审过的照常做完，见 Node.WithdrawableByPlanner），WrapUpReason 记在被收回的动作上。
	// 收尾时不能再立方向、排动作；「已无必要」只在收尾时可判（见 WrapUpOnly）。
	WrapUp       bool
	WrapUpReason string
	// WrapUpNote 是规划者对本次收尾的说明（含监察者未消的异议），随修订在同一事务内写入根目标
	// 节点的元数据。续跑的 run 读根目标时据此还原说明，而非退回通用措辞。
	WrapUpNote string
	// SurfaceAt 是规划者作出本次收尾决定时所见的图面：DB 在同一事务提交前核对当前图面，
	// 若在复核期间图面已超出这份快照（新结果/新方向/新线索/新动作）则整体回滚返回 ErrGoalChanged，
	// 通知调用方下一轮按新图面重判。非收尾修订不填（nil）。
	SurfaceAt *Surface
}

// ObjectiveDraft 是一个待落图的新方向。
type ObjectiveDraft struct {
	Node        Node     // 目标节点：kind=objective、state=open、source=planner、属本任务
	TriggeredBy []string // 催生它的 result（落 triggers 边）
}

// DirectionClosing 是规划层关闭一个方向的决定：类别是规划者可判定的之一（见
// DirectionClosureKind），理由必填；达成须引用本任务已坐实的结果（Results）——「这个方向要
// 回答的问题已有答案」只能由坐实的结果作证。决定记在方向上（metaDirectionClosed），节点的
// 终态是它的投影。
type DirectionClosing struct {
	DirectionID string
	Kind        DirectionClosureKind
	Reason      string
	Results     []string
	Objection   string // 监察者看过规划者的回应仍不同意：异议随关闭记下
}

// ActionDraft 是一个待落图的动作：挂在它所属的目标下（落 generates 边）。认领的线索随
// 动作落 pursues 边——线索由这个动作的结局结算，执行者据它知道自己接手的是哪条线索。
type ActionDraft struct {
	Node        Node     // 动作节点：kind=action、state=open、source=planner、属本任务
	ObjectiveID string   // 所属的方向（进行中的派生目标，可以是本次修订新提出的）；空或引用失效 = 根目标
	Pursues     []string // 认领的线索：必须是修订开始时待深挖的线索
	TriggeredBy []string // 催生它的 result（落 triggers 边）
}

// FactCorrectionDraft 是一条待落图的事实更正：FactID 指的那条事实（按它的陈述）不再成立，
// ByObservationID 是表明这一点的观察或结果，Reason 是理由。更正落到本任务里陈述相同、且比
// ByObservationID 更早的每一条事实上（见 revisionBuilder.correctFacts）。
type FactCorrectionDraft struct {
	FactID          string
	ByObservationID string
	Reason          string
}

// LeadClosing 是规划层关闭一条线索的决定：类别须是规划者可判定的（LeadClosureKind.Declared）。
type LeadClosing struct {
	LeadID    string
	Kind      LeadClosureKind
	Reason    string
	Objection string // 同 DirectionClosing.Objection
}

// RevisionField 标识修订中的引用位置（与规划输出契约的字段同名）。
type RevisionField string

// 修订中的引用位置。
const (
	FieldTriggeredBy     RevisionField = "triggered_by"
	FieldDirection       RevisionField = "direction"
	FieldPursues         RevisionField = "pursues"
	FieldLeads           RevisionField = "leads"
	FieldNewDirections   RevisionField = "new_directions"
	FieldCloseDirections RevisionField = "directions"
	FieldCorrections     RevisionField = "corrections"
)

// RejectedReference 是修订中被剔除的无效引用。修订内容来自 LLM 提案：引用
// 失效（幻觉 ID）只剔除该引用并如实报告，不拖垮整次修订。
type RejectedReference struct {
	Field  RevisionField
	ID     string
	Reason string
}

// RevisionReport 是一次修订的落图结果。
type RevisionReport struct {
	AddedObjectives    []string            // 新建的方向
	ClosedDirections   []string            // 被规划层关闭的方向
	WithdrawnActions   []string            // 随所属方向关闭或收尾而收回的动作
	AddedActions       []string            // 新建的动作
	AdvancedDirections []string            // 有新动作挂到名下的方向（去重）
	ClaimedLeads       []string            // 被新动作认领的线索
	ClosedLeads        []string            // 被规划层关闭的线索
	CorrectedFacts     []string            // 被规划层更正的事实
	Rejected           []RejectedReference // 被剔除的无效引用
}

// IsEmpty 判断修订是否没有任何内容。
func (r PlanRevision) IsEmpty() bool {
	return !r.WrapUp && len(r.AddedObjectives) == 0 && len(r.ClosedDirections) == 0 &&
		len(r.AddedActions) == 0 && len(r.ClosedLeads) == 0 && len(r.Corrections) == 0
}

// revisionRetryAttempts 是修订撞上并发修订时按新快照重做的次数上限：每次重做都由别的修订
// 先处置了被引用的线索或方向，正常情况下第二次即落定（那些引用按失效剔除）。
const revisionRetryAttempts = 3

// RevisePlan 校验并原子应用一次规划修订。
//
// 校验在事务外基于当前图快照进行，剔除无效引用（见 RejectedReference）；随后
// 全部新节点、边、状态迁移与批注在一个事务内落定。规划所依据的目标已被改写时整体回滚
// 并返回 ErrGoalChanged——结论作废，调用方按新目标重新规划。校验之后被处置的线索或方向
// 已被另一次修订先行处置（新旧 run 短暂重叠）时整体回滚、按新快照重做，至多
// revisionRetryAttempts 次，仍撞上则带着错误返回，调用方下一轮按新图面重新规划。缺少依据、
// 草稿节点本身不合法（类型 / 来源 / 状态 / 归属 / 重复 ID）属于调用方编程错误，直接返回错误。
//
// 线索与方向的处置都以修订开始时它们仍开着为依据，提交时再核一次：线索的处境变化（被
// 关闭、被认领）由排他前置核对（core.GraphChangeSet.Touches），方向的关闭是条件状态迁移
// （仍开着才迁得动）。并发的另一次修订先处置了它，本次按新快照重做——那条引用按失效剔除，
// 修订的其余部分照常落图，不会出现两个动作同时跟进一条线索、已关闭的线索又有动作开跑，
// 或同一个方向被关闭两次。
func (s *Store) RevisePlan(ctx context.Context, taskID string, rev PlanRevision) (RevisionReport, error) {
	if rev.IsEmpty() {
		return RevisionReport{}, nil
	}
	if rev.Basis.ObjectiveID == "" {
		return RevisionReport{}, fmt.Errorf("规划修订缺少依据（任务 %s）", taskID)
	}
	if err := validateDrafts(taskID, rev); err != nil {
		return RevisionReport{}, err
	}
	if rev.WrapUp && (len(rev.AddedObjectives) > 0 || len(rev.AddedActions) > 0) {
		return RevisionReport{}, fmt.Errorf("收尾的修订不能再立方向、排动作（任务 %s）", taskID)
	}
	for attempt := 1; ; attempt++ {
		report, err := s.revisePlanOnce(ctx, taskID, rev)
		raced := errors.Is(err, core.ErrGraphNodeChanged) || errors.Is(err, core.ErrGraphStateConflict)
		if !raced || attempt >= revisionRetryAttempts {
			return report, err
		}
	}
}

// revisePlanOnce 按当前快照把修订译成变更集并应用一次（见 RevisePlan）。
func (s *Store) revisePlanOnce(ctx context.Context, taskID string, rev PlanRevision) (RevisionReport, error) {
	objectives, err := s.ListNodesByKind(ctx, taskID, core.KindObjective)
	if err != nil {
		return RevisionReport{}, fmt.Errorf("读取目标快照: %w", err)
	}
	results, err := s.nodesByID(ctx, taskID, core.KindResult)
	if err != nil {
		return RevisionReport{}, fmt.Errorf("读取结果快照: %w", err)
	}
	snapshot, err := s.readLeadSnapshot(ctx, taskID, rev)
	if err != nil {
		return RevisionReport{}, err
	}
	facts, err := s.readFactSnapshot(ctx, taskID, rev)
	if err != nil {
		return RevisionReport{}, err
	}

	root, ok := RootObjective(objectives)
	if !ok || root.ID != rev.Basis.ObjectiveID {
		return RevisionReport{}, fmt.Errorf("修订依据 %s 不是任务 %s 的根目标", rev.Basis.ObjectiveID, taskID)
	}

	// 收尾修订带「所见图面」前提——DB 核对当前图面是否超出复核期间规划者所见的快照。
	// 新增的结果/方向/线索/动作都是规划者应当重新评估的新依据或新工作：超出则整体作废，
	// 通知调用方按新图面重判（与 basis 版本变化同一出口：ErrGoalChanged）。
	if rev.SurfaceAt != nil && rev.WrapUp {
		now, sErr := s.Surface(ctx, taskID, rev.Basis)
		if sErr != nil {
			return RevisionReport{}, fmt.Errorf("核对收尾图面前提: %w", sErr)
		}
		if now.HasNewEvidence(*rev.SurfaceAt) || now.HasNewWork(*rev.SurfaceAt) {
			return RevisionReport{}, ErrGoalChanged
		}
	}

	b := newRevisionBuilder(s, taskID, objectives, results, snapshot, rev.WrapUp)
	b.changes.Preconditions = []core.GraphNodeVersion{{TaskID: taskID, NodeID: root.ID, Version: rev.Basis.Version}}
	b.addObjectives(rev.AddedObjectives)
	// 关闭先于排动作与认领：同一个方向既被关闭又有动作挂在它下、同一条线索既被关闭又被
	// 认领时，后者落空（见 owner 与 claim）。
	b.closeDirections(rev.ClosedDirections)
	if err := b.withdraw(ctx, rev); err != nil {
		return RevisionReport{Rejected: b.report.Rejected}, err
	}
	b.closeLeads(rev.ClosedLeads)
	b.correctFacts(rev.Corrections, facts)
	if err := b.addActions(rev.AddedActions); err != nil {
		return RevisionReport{Rejected: b.report.Rejected}, err
	}

	// 收尾说明随修订同事务写入根目标（防止重启后退回通用措辞）。
	if rev.WrapUp && rev.WrapUpNote != "" {
		b.changes.Annotations = append(b.changes.Annotations, core.GraphNodeAnnotation{
			TaskID:   taskID,
			NodeID:   root.ID,
			Metadata: map[string]interface{}{metaWrapUpNote: rev.WrapUpNote},
		})
	}

	if err := s.graphStore.ApplyChangeSet(ctx, b.changes); err != nil {
		if errors.Is(err, core.ErrVersionMismatch) {
			err = ErrGoalChanged
		}
		return RevisionReport{Rejected: b.report.Rejected}, fmt.Errorf("应用规划修订: %w", err)
	}
	return b.report, nil
}

// leadSnapshot 是修订开始时与线索有关的图快照：待深挖的线索（供 pursues 与 leads 校验）。
type leadSnapshot struct {
	leads map[string]Node
}

// readLeadSnapshot 读取线索快照。本次修订不碰线索时跳过加载——不碰线索的规划不为此多查。
func (s *Store) readLeadSnapshot(ctx context.Context, taskID string, rev PlanRevision) (leadSnapshot, error) {
	snap := leadSnapshot{}
	if len(rev.ClosedLeads) == 0 && !claimsLeads(rev.AddedActions) {
		return snap, nil
	}
	open, err := s.OpenLeads(ctx, taskID)
	if err != nil {
		return snap, err
	}
	snap.leads = make(map[string]Node, len(open))
	for _, lead := range open {
		snap.leads[lead.ID] = lead.Node
	}
	return snap, nil
}

// claimsLeads 判断本批新动作里有没有认领线索的。
func claimsLeads(drafts []ActionDraft) bool {
	return slices.ContainsFunc(drafts, func(d ActionDraft) bool { return len(d.Pursues) > 0 })
}

// factSnapshot 是修订开始时的事实快照：全部事实观察（按创建先后）。更正按陈述展开到每一条
// 更早的事实上，所以要读全。
type factSnapshot []Node

// readFactSnapshot 读取事实快照。本次修订不更正事实时跳过加载——不更正事实的规划不为此多查。
func (s *Store) readFactSnapshot(ctx context.Context, taskID string, rev PlanRevision) (factSnapshot, error) {
	if len(rev.Corrections) == 0 {
		return nil, nil
	}
	observations, err := s.ListNodesByKind(ctx, taskID, core.KindObservation)
	if err != nil {
		return nil, fmt.Errorf("读取事实快照: %w", err)
	}
	facts := make(factSnapshot, 0, len(observations))
	for _, n := range observations {
		if n.IsFact() {
			facts = append(facts, n)
		}
	}
	slices.SortStableFunc(facts, func(a, b Node) int { return compareCreation(&a, &b) })
	return facts, nil
}

// revisionBuilder 基于图快照把一次修订翻译为变更集，并记录落图结果与被剔除的引用。
type revisionBuilder struct {
	store      *Store
	taskID     string
	objectives []Node
	objective  map[string]Node // 目标索引：本次修订里被关闭的方向随即改成关闭后的样子，之后的动作挂不上它
	results    map[string]Node
	leads      map[string]Node // 修订开始时待深挖的线索
	wrapUp     bool            // 这次修订是收尾：只在收尾时可判的关闭类别才成立
	now        time.Time

	closedLeads     map[string]bool   // 本次关闭的线索
	pursued         map[string]bool   // 本次修订里已被认领的线索
	touched         map[string]bool   // 已加了排他前置的线索
	closedDirection map[string]bool   // 本次关闭的方向
	closureReason   map[string]string // 本次关闭的方向 → 关闭的理由
	corrected       map[string]bool   // 本次修订里已被更正的事实（线索的依据被更正后不能再认领它）

	changes core.GraphChangeSet
	report  RevisionReport
}

func newRevisionBuilder(s *Store, taskID string, objectives []Node, results map[string]Node, snap leadSnapshot, wrapUp bool) *revisionBuilder {
	byID := make(map[string]Node, len(objectives))
	for _, n := range objectives {
		byID[n.ID] = n
	}
	return &revisionBuilder{
		store: s, taskID: taskID, objectives: objectives, objective: byID, results: results,
		leads:           snap.leads,
		wrapUp:          wrapUp,
		now:             time.Now(),
		closedLeads:     map[string]bool{},
		pursued:         map[string]bool{},
		touched:         map[string]bool{},
		closedDirection: map[string]bool{},
		closureReason:   map[string]string{},
		corrected:       map[string]bool{},
	}
}

// addObjectives 新方向 + 溯源边。新方向随即登记进索引：修订是原子的，同一次修订里的动作
// 可以声明挂在它下面。
func (b *revisionBuilder) addObjectives(drafts []ObjectiveDraft) {
	for _, d := range drafts {
		b.changes.Nodes = append(b.changes.Nodes, b.store.nodeToGraphNode(d.Node))
		b.objective[d.Node.ID] = d.Node
		b.report.AddedObjectives = append(b.report.AddedObjectives, d.Node.ID)
		for _, resultID := range b.validResults(FieldTriggeredBy, d.TriggeredBy) {
			b.edge(resultID, RelTriggers, d.Node.ID)
		}
	}
}

// closeDirections 关闭方向：条件状态迁移（仍开着才迁得动）落成关闭类别投影的终态，类别、理由
// 与支撑的结果批注在方向上。引用的不是本任务进行中的方向、类别不可判（含不在收尾时的已无
// 必要）、没给理由、或达成却没有引用本任务坐实的结果的，剔除该条并如实报告，不拖垮修订；同一条
// 在本次修订里只关一次。已关闭的方向随即从索引里改成关闭后的样子：之后排在它下面的动作挂不上
// （见 owner）。
func (b *revisionBuilder) closeDirections(closings []DirectionClosing) {
	for _, c := range closings {
		if b.closedDirection[c.DirectionID] {
			continue
		}
		node, ok := b.objective[c.DirectionID]
		reason := strings.TrimSpace(c.Reason)
		var results []string
		switch {
		case !ok || !node.IsDerivedObjective() || node.State == nil || *node.State != StateOpen:
			b.reject(FieldCloseDirections, c.DirectionID, "不是本任务进行中的方向")
			continue
		case !c.Kind.Valid():
			b.reject(FieldCloseDirections, c.DirectionID, "不是方向的关闭类别")
			continue
		case c.Kind.WrapUpOnly() && !b.wrapUp:
			b.reject(FieldCloseDirections, c.DirectionID, "已无必要只在收尾时可判")
			continue
		case reason == "":
			b.reject(FieldCloseDirections, c.DirectionID, "缺少关闭的理由")
			continue
		case c.Kind == DirectionReached:
			if results = b.validResults(FieldCloseDirections, c.Results); len(results) == 0 {
				b.reject(FieldCloseDirections, c.DirectionID, "达成须引用本任务已坐实的结果")
				continue
			}
		}
		b.closedDirection[c.DirectionID] = true
		b.closureReason[c.DirectionID] = reason
		to := c.Kind.State()
		b.changes.Transitions = append(b.changes.Transitions, core.GraphStateTransition{
			TaskID: b.taskID, NodeID: c.DirectionID, From: string(StateOpen), To: string(to),
		})
		closure := DirectionClosure{Kind: c.Kind, Reason: reason, Results: results, Objection: strings.TrimSpace(c.Objection)}
		b.changes.Annotations = append(b.changes.Annotations, core.GraphNodeAnnotation{
			TaskID: b.taskID, NodeID: c.DirectionID, Once: true,
			Metadata: map[string]interface{}{metaDirectionClosed: typedToMetadata(closure)},
		})
		node.State = &to
		node.DirectionClosed = &closure
		b.objective[c.DirectionID] = node
		b.report.ClosedDirections = append(b.report.ClosedDirections, c.DirectionID)
	}
}

// withdraw 收回本次修订不再投入的规划动作（待执行、执行中与待批准 → 已中止，记下原因）：收尾
// 收回规划者排出、还没做完的全部动作；否则只收回本次关闭的方向名下的——规划者没有逐个收回动作
// 的手段，关闭方向就是那个手段。用户指派的与经人审过的动作照常做完（见 Node.WithdrawableByPlanner）。
// 收回按快照逐个 CAS：快照之后有动作被认领或结束时整次修订按新快照重来（见 RevisePlan），不会
// 把已结束的动作改回中止。
func (b *revisionBuilder) withdraw(ctx context.Context, rev PlanRevision) error {
	if !rev.WrapUp && len(b.closedDirection) == 0 {
		return nil
	}
	reasonOf := func(string) string { return rev.WrapUpReason }
	if !rev.WrapUp {
		edges, err := b.store.ListEdgesByTask(ctx, b.taskID)
		if err != nil {
			return fmt.Errorf("读取边快照: %w", err)
		}
		under := make(map[string]string) // 动作 → 它所属的被关闭的方向
		for _, e := range edges {
			if e.Rel == RelGenerates && b.closedDirection[e.SrcID] {
				under[e.DstID] = e.SrcID
			}
		}
		reasonOf = func(actionID string) string {
			if direction, ok := under[actionID]; ok {
				return "所属方向已关闭：" + b.closureReason[direction]
			}
			return ""
		}
	}
	for _, from := range unfinishedStates {
		actions, err := b.store.ListActionsByState(ctx, b.taskID, from)
		if err != nil {
			return fmt.Errorf("读取%s动作: %w", from, err)
		}
		for _, a := range actions {
			reason := reasonOf(a.ID)
			if reason == "" || !a.WithdrawableByPlanner() {
				continue
			}
			b.changes.Transitions = append(b.changes.Transitions, core.GraphStateTransition{
				TaskID: b.taskID, NodeID: a.ID, From: string(from), To: string(StateAborted),
			})
			b.changes.Annotations = append(b.changes.Annotations, core.GraphNodeAnnotation{
				TaskID: b.taskID, NodeID: a.ID, Metadata: map[string]interface{}{"state_reason": reason},
			})
			b.report.WithdrawnActions = append(b.report.WithdrawnActions, a.ID)
		}
	}
	return nil
}

// addActions 新动作：挂在所属的目标下 + 认领的线索 + 溯源边。
func (b *revisionBuilder) addActions(drafts []ActionDraft) error {
	if len(drafts) == 0 {
		return nil
	}
	root, ok := RootObjective(b.objectives)
	if !ok {
		return fmt.Errorf("任务 %s 没有根目标，动作无处归属", b.taskID)
	}
	for _, d := range drafts {
		b.changes.Nodes = append(b.changes.Nodes, b.store.nodeToGraphNode(d.Node))
		b.report.AddedActions = append(b.report.AddedActions, d.Node.ID)
		owner := b.owner(d.ObjectiveID, root.ID)
		if owner != root.ID && !slices.Contains(b.report.AdvancedDirections, owner) {
			b.report.AdvancedDirections = append(b.report.AdvancedDirections, owner)
		}
		b.edge(owner, RelGenerates, d.Node.ID)
		for _, leadID := range d.Pursues {
			b.claim(d.Node.ID, leadID)
		}
		for _, resultID := range b.validResults(FieldTriggeredBy, d.TriggeredBy) {
			b.edge(resultID, RelTriggers, d.Node.ID)
		}
	}
	return nil
}

// owner 判定动作挂在哪个目标下：声明的方向仍进行中时取它，否则取根目标。引用失效
// （不是本任务的方向、已关闭——包括同一次修订里刚关闭的）即剔除并报告，动作照常排出——
// 只是来路上记不到它所属的方向，不因此作废这一步。
func (b *revisionBuilder) owner(directionID, rootID string) string {
	node, ok := b.objective[directionID]
	switch {
	case directionID == "":
	case !ok:
		b.reject(FieldDirection, directionID, "不是本任务的目标")
	case !node.IsDerivedObjective():
		b.reject(FieldDirection, directionID, "不是派生目标")
	case node.State == nil || *node.State != StateOpen:
		b.reject(FieldDirection, directionID, fmt.Sprintf("方向已结束（%s）", stateLabel(node.State)))
	default:
		return directionID
	}
	return rootID
}

// claim 落下动作对一条线索的认领（pursues 边）。引用失效（不是修订开始时待深挖的线索、
// 同一修订里已被关闭或已有动作认领、它依据的事实在同一修订里被更正）即剔除并报告，不拖垮修订。
func (b *revisionBuilder) claim(actionID, leadID string) {
	switch {
	case b.closedLeads[leadID]:
		b.reject(FieldPursues, leadID, "同一修订已关闭这条线索")
		return
	case b.corrected[leadID]:
		b.reject(FieldPursues, leadID, "同一修订已更正这条线索依据的事实：线索随之关闭，不能再认领")
		return
	case b.pursued[leadID]:
		b.reject(FieldPursues, leadID, "同一修订里已有动作认领这条线索")
		return
	}
	if _, ok := b.leads[leadID]; !ok {
		b.reject(FieldPursues, leadID, "不是本任务待深挖的线索")
		return
	}
	b.edge(actionID, RelPursues, leadID)
	b.pursued[leadID] = true
	b.report.ClaimedLeads = append(b.report.ClaimedLeads, leadID)
	b.touchLead(leadID)
}

// touchLead 给被处置的线索加排他前置：提交时它须仍是修订开始时读到的版本（见 RevisePlan）。
// 线索的处境变化——被关闭（批注）、被认领（排他前置本身）——都会改写它，版本不变即仍待深挖。
func (b *revisionBuilder) touchLead(leadID string) {
	if b.touched[leadID] {
		return
	}
	b.touched[leadID] = true
	b.changes.Touches = append(b.changes.Touches, core.GraphNodeVersion{
		TaskID: b.taskID, NodeID: leadID, Version: b.leads[leadID].Version,
	})
}

// closeLeads 关闭线索：类别与理由批注在线索上，它从此退出待跟进清单。引用的不是修订
// 开始时待深挖的线索、类别不是规划者可判定的、或没给理由的，剔除该条并如实报告，
// 不拖垮修订。批注是一次性的：并发的两次修订关闭同一条线索时只有一次能提交。
func (b *revisionBuilder) closeLeads(closings []LeadClosing) {
	for _, c := range closings {
		if b.closedLeads[c.LeadID] {
			continue
		}
		if _, ok := b.leads[c.LeadID]; !ok {
			b.reject(FieldLeads, c.LeadID, "不是本任务待深挖的线索")
			continue
		}
		if !c.Kind.Declared() {
			b.reject(FieldLeads, c.LeadID, "不是规划者可判定的关闭类别")
			continue
		}
		if c.Kind.WrapUpOnly() && !b.wrapUp {
			b.reject(FieldLeads, c.LeadID, "已无必要只在收尾时可判")
			continue
		}
		if strings.TrimSpace(c.Reason) == "" {
			b.reject(FieldLeads, c.LeadID, "缺少关闭的理由")
			continue
		}
		b.closedLeads[c.LeadID] = true
		b.touchLead(c.LeadID)
		closure := LeadClosure{Kind: c.Kind, Reason: strings.TrimSpace(c.Reason), Objection: strings.TrimSpace(c.Objection)}
		b.changes.Annotations = append(b.changes.Annotations, core.GraphNodeAnnotation{
			TaskID: b.taskID, NodeID: c.LeadID, Once: true,
			Metadata: map[string]interface{}{metaLeadClosed: typedToMetadata(closure)},
		})
		b.report.ClosedLeads = append(b.report.ClosedLeads, c.LeadID)
	}
}

// validResults 过滤出本任务真实存在的 result（去重），其余记为被剔除的引用。
func (b *revisionBuilder) validResults(field RevisionField, ids []string) []string {
	kept := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if _, ok := b.results[id]; !ok {
			b.reject(field, id, "不是本任务的结果")
			continue
		}
		kept = append(kept, id)
	}
	return kept
}

func (b *revisionBuilder) reject(field RevisionField, id, reason string) {
	b.report.Rejected = append(b.report.Rejected, RejectedReference{Field: field, ID: id, Reason: reason})
}

func (b *revisionBuilder) edge(src string, rel Relation, dst string) {
	b.changes.Edges = append(b.changes.Edges, b.store.edgeToGraphEdge(&Edge{
		TaskID: b.taskID, SrcID: src, Rel: rel, DstID: dst, CreatedAt: b.now,
	}))
}

// validateDrafts 校验草稿节点的结构合法性（调用方构造，不合法即编程错误）。
func validateDrafts(taskID string, rev PlanRevision) error {
	ids := make(map[string]bool, len(rev.AddedObjectives)+len(rev.AddedActions))
	check := func(n Node, kind core.NodeKind) error {
		switch {
		case n.ID == "":
			return fmt.Errorf("新 %s 缺少 ID", kind)
		case ids[n.ID]:
			return fmt.Errorf("新节点 ID 重复: %s", n.ID)
		case n.TaskID != taskID:
			return fmt.Errorf("新 %s %s 不属于任务 %s", kind, n.ID, taskID)
		case n.Kind != kind || n.SourceType != SourcePlanner:
			return fmt.Errorf("新节点 %s 必须是 planner 创建的 %s", n.ID, kind)
		case n.State == nil || *n.State != StateOpen:
			return fmt.Errorf("新 %s %s 初始状态必须为 open", kind, n.ID)
		}
		ids[n.ID] = true
		return nil
	}
	for _, d := range rev.AddedObjectives {
		if err := check(d.Node, core.KindObjective); err != nil {
			return err
		}
	}
	for _, d := range rev.AddedActions {
		if err := check(d.Node, core.KindAction); err != nil {
			return err
		}
	}
	return nil
}

// nodesByID 读取任务内某类节点并按 ID 建索引。
func (s *Store) nodesByID(ctx context.Context, taskID string, kind core.NodeKind) (map[string]Node, error) {
	nodes, err := s.ListNodesByKind(ctx, taskID, kind)
	if err != nil {
		return nil, err
	}
	index := make(map[string]Node, len(nodes))
	for _, n := range nodes {
		index[n.ID] = n
	}
	return index, nil
}

func stateLabel(state *State) string {
	if state == nil {
		return "无状态"
	}
	return string(*state)
}
