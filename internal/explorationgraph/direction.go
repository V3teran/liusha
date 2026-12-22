package explorationgraph

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/V3teran/liusha/internal/framework/core"
)

// 方向（派生目标）是规划者立的一条探索路线：动作挂在它下面排出，图上「哪一步属于哪条路」
// 有据可查。方向只有开与关两态，处境由图结构实时推导（见 Directions），不在节点上另存：
// 名下有多少动作、几个在办、几条待深挖的线索、最近一次进展距今多久。
//
// 方向是广度这一侧的账：每轮规划，每个进行中的方向都要被推进（有动作挂在它下排出）、关闭
// （带类别与理由）或留待，与线索的逐条交代同一机制（见 planner）。线索是深度的账——执行者
// 发现、规划者跟进；方向由规划者立、规划者收。在办的动作分属几条路线、只有一条路线走了
// 多久也由此算出（见 Breadth）：路线的宽度按实际执行的动作计，不按声明的方向计。

// DirectionClosureKind 是方向因何关闭。
type DirectionClosureKind string

// 关闭类别，全部由规划者判定（见 PlanRevision）。类别记在方向上（metaDirectionClosed），
// 节点的终态只是它的投影（见 State）：已无必要与放弃都落 aborted，靠类别区分。
const (
	DirectionReached   DirectionClosureKind = "reached"   // 达成：这个方向要回答的问题已有坐实的结果（关闭时引用它们）
	DirectionExhausted DirectionClosureKind = "exhausted" // 走到头：名下能做的都做了，没有新的待办
	DirectionAbandoned DirectionClosureKind = "abandoned" // 放弃：价值够不上继续投入，或超出任务目标
	DirectionMoot      DirectionClosureKind = "moot"      // 已无必要：任务目标已有答案，这个方向不再影响结论（只在收尾时可判）
)

// Valid 判断这一类是否是规划者可判定的关闭类别——规划修订只接受这些类别。
func (k DirectionClosureKind) Valid() bool { return k.State() != "" }

// State 是这一类关闭在图上落的目标状态；不是关闭类别时为空。
func (k DirectionClosureKind) State() State {
	switch k {
	case DirectionReached:
		return StateCompleted
	case DirectionExhausted:
		return StateExhausted
	case DirectionAbandoned, DirectionMoot:
		return StateAborted
	}
	return ""
}

// WrapUpOnly 判断这一类关闭是否只在收尾时可判：「目标已有答案」是对整个任务的结论，只有
// 收尾的那一次修订说得出它；继续探索时说「已无必要」自相矛盾。
func (k DirectionClosureKind) WrapUpOnly() bool { return k == DirectionMoot }

// DirectionClosure 是一个方向的关闭：类别、理由与（达成时）支撑它的结果。Objection 是监察者
// 的异议——它看过规划者的回应仍不同意这条关闭，异议随关闭记下，交给人看（见 PlanRevision）。
type DirectionClosure struct {
	Kind      DirectionClosureKind `json:"kind"`
	Reason    string               `json:"reason"`
	Results   []string             `json:"results,omitempty"`
	Objection string               `json:"objection,omitempty"`
}

// metaDirectionClosed 是方向上关闭决定的存储键：{"kind", "reason", "results"}，随关闭它的那次
// 规划修订同事务写入。节点的终态由类别投影而来（见 DirectionClosureKind.State）。
const metaDirectionClosed = "direction_closed"

// Direction 是一个方向连同它由图推导出的处境。
type Direction struct {
	Node

	Actions           int        // 名下动作（挂在这个方向下排出的）
	InFlight          int        // 其中在办（待执行、执行中或待批准）
	OpenLeads         int        // 名下待深挖的线索（产出它的动作挂在这个方向下）
	PendingHypotheses int        // 名下待验证的假设
	Results           int        // 名下动作报出的假设里坐实的
	LastProgress      *time.Time // 名下最近一个已了结的动作的结束时刻（还没有动作了结时为 nil）

	// Closure 是关闭的类别与理由；nil 表示方向仍开着。
	Closure *DirectionClosure
}

// Open 判断方向是否仍开着。
func (d Direction) Open() bool { return d.Closure == nil }

// Directions 返回任务里的全部方向与各自由图结构推导出的处境，按创建先后排列。
//
// 「名下」指挂在这个方向下排出的动作，以及这些动作产出的观察：线索与假设归产出它的动作
// 所属的方向，结果归坐实它的假设。
func (s *Store) Directions(ctx context.Context, taskID string) ([]Direction, error) {
	objectives, err := s.ListNodesByKind(ctx, taskID, core.KindObjective)
	if err != nil {
		return nil, fmt.Errorf("读取目标: %w", err)
	}
	directions := directionsOf(objectives)
	if len(directions) == 0 {
		return nil, nil
	}
	actions, err := s.ListNodesByKind(ctx, taskID, core.KindAction)
	if err != nil {
		return nil, fmt.Errorf("读取动作: %w", err)
	}
	observations, err := s.ListNodesByKind(ctx, taskID, core.KindObservation)
	if err != nil {
		return nil, fmt.Errorf("读取观察: %w", err)
	}
	edges, err := s.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("读取边: %w", err)
	}
	index := newDirectionIndex(directions, actions, observations, edges)
	leads := deriveLeads(observations, actions, edges)
	for i := range directions {
		directions[i].situate(i, actions, observations, leads, index)
	}
	return directions, nil
}

// directionsOf 从任务的目标里取出方向（派生目标），按创建先后排列；已关闭的带上规划者给的
// 类别与理由。方向只由规划者关闭，开与关只看这一条批注——任务结束不改写方向（见
// SyncWithTask），结束时仍开着的就是没有交代的。
func directionsOf(objectives []Node) []Direction {
	var directions []Direction
	for _, obj := range objectives {
		if !obj.IsDerivedObjective() {
			continue
		}
		directions = append(directions, Direction{Node: obj, Closure: obj.DirectionClosed})
	}
	// 创建先后是推导的契约之一，不依赖存储的返回顺序；同一时刻创建的按 ID 定序，结果确定。
	slices.SortStableFunc(directions, func(a, b Direction) int { return compareCreation(&a.Node, &b.Node) })
	return directions
}

// directionIndex 是推导处境所需的图索引：哪个动作挂在哪个方向下、哪个观察由哪个动作产出。
type directionIndex struct {
	position map[string]int    // 方向 ID → 在 directions 里的下标
	owner    map[string]string // 动作 → 所属的方向（只记挂在方向下的）
	producer map[string]string // 观察 → 产出它的动作
}

func newDirectionIndex(directions []Direction, actions, observations []Node, edges []Edge) directionIndex {
	index := directionIndex{
		position: make(map[string]int, len(directions)),
		owner:    make(map[string]string),
		producer: make(map[string]string),
	}
	for i, d := range directions {
		index.position[d.ID] = i
	}
	actionByID := make(map[string]bool, len(actions))
	for _, a := range actions {
		actionByID[a.ID] = true
	}
	observationByID := make(map[string]bool, len(observations))
	for _, o := range observations {
		observationByID[o.ID] = true
	}
	for _, e := range edges {
		if e.Rel != RelGenerates {
			continue
		}
		if _, isDirection := index.position[e.SrcID]; isDirection && actionByID[e.DstID] {
			index.owner[e.DstID] = e.SrcID
		}
		if actionByID[e.SrcID] && observationByID[e.DstID] {
			index.producer[e.DstID] = e.SrcID
		}
	}
	return index
}

// of 是动作所属的方向在 directions 里的下标；不挂在任何方向下时 ok 为假。
func (x directionIndex) of(actionID string) (int, bool) {
	j, ok := x.position[x.owner[actionID]]
	return j, ok
}

// situate 按图填上排在第 position 个的方向的处境：名下动作与在办数、最近一次进展、名下待深挖
// 的线索与待验证的假设、坐实的结果。
func (d *Direction) situate(position int, actions, observations []Node, leads []Lead, index directionIndex) {
	for i := range actions {
		a := &actions[i]
		j, ok := index.of(a.ID)
		if !ok || j != position {
			continue
		}
		d.Actions++
		if a.State == nil {
			continue
		}
		switch {
		case !a.State.IsTerminal():
			d.InFlight++
		case slices.Contains(endedStates, *a.State):
			if d.LastProgress == nil || a.UpdatedAt.After(*d.LastProgress) {
				ended := a.UpdatedAt
				d.LastProgress = &ended
			}
		}
	}
	for i := range observations {
		o := &observations[i]
		if j, ok := index.of(index.producer[o.ID]); !ok || j != position {
			continue
		}
		switch {
		case o.HasVerificationStatus(VerificationConfirmed):
			d.Results++
		case o.IsHypothesis() && !o.VerificationStatus.Settled():
			d.PendingHypotheses++
		}
	}
	for _, lead := range leads {
		if j, ok := index.of(lead.ProducerID); ok && j == position && lead.Pending() {
			d.OpenLeads++
		}
	}
}

// OpenDirections 返回本任务进行中的方向，按创建先后排列。这是「进行中的方向」的唯一判定
// 口径：规划摘要逐条列出、每轮逐条交代，监察态势与修订校验都用它。
func (s *Store) OpenDirections(ctx context.Context, taskID string) ([]Direction, error) {
	return filterDirections(ctx, s, taskID, func(d Direction) bool { return d.Open() })
}

// ClosedDirections 返回本任务已关闭的方向（带着类别与理由），按创建先后排列。
func (s *Store) ClosedDirections(ctx context.Context, taskID string) ([]Direction, error) {
	return filterDirections(ctx, s, taskID, func(d Direction) bool { return !d.Open() })
}

func filterDirections(ctx context.Context, s *Store, taskID string, keep func(Direction) bool) ([]Direction, error) {
	all, err := s.Directions(ctx, taskID)
	if err != nil {
		return nil, err
	}
	out := make([]Direction, 0, len(all))
	for _, d := range all {
		if keep(d) {
			out = append(out, d)
		}
	}
	return out, nil
}

// recentActions 是 Breadth.RecentLines 回看的已了结动作数。
const recentActions = 10

// Breadth 是此刻路线的宽度，全部由图算出。一条路线是一个目标（根目标或某个方向）下挂着的
// 动作：动作挂在哪个目标下是排它时的记录，所以宽度按实际执行的动作计——立了方向却不在
// 它下面排动作，换不来任何一条路线。
type Breadth struct {
	Lines         int           // 在办（待执行或执行中）的动作分属几条路线
	RecentLines   int           // 最近 recentActions 个已了结的动作分属几条路线
	SingleLineFor time.Duration // 已了结的动作都落在最新一条路线上，这样的局面持续了多久
}

// Breadth 读取任务此刻的路线宽度。SingleLineFor 从最近一次有别的工作收尾算起（那之前还有
// 别的路线在做）；从来只有这一条路线时，从它名下最早的那个动作排出算起。
func (s *Store) Breadth(ctx context.Context, taskID string, now time.Time) (Breadth, error) {
	objectives, err := s.ListNodesByKind(ctx, taskID, core.KindObjective)
	if err != nil {
		return Breadth{}, fmt.Errorf("读取目标: %w", err)
	}
	root, ok := RootObjective(objectives)
	if !ok {
		return Breadth{}, fmt.Errorf("任务 %s 没有根目标", taskID)
	}
	actions, err := s.ListNodesByKind(ctx, taskID, core.KindAction)
	if err != nil {
		return Breadth{}, fmt.Errorf("读取动作: %w", err)
	}
	edges, err := s.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return Breadth{}, fmt.Errorf("读取边: %w", err)
	}
	line := lineResolver(objectives, actions, edges, root.ID)

	inFlight := make(map[string]bool)
	var ended []Node
	for _, a := range actions {
		if a.State == nil {
			continue
		}
		switch {
		case !a.State.IsTerminal():
			inFlight[line(a.ID)] = true
		case slices.Contains(endedStates, *a.State):
			ended = append(ended, a)
		}
	}
	b := Breadth{Lines: len(inFlight)}
	if len(ended) == 0 {
		return b, nil
	}
	slices.SortStableFunc(ended, func(x, y Node) int { return y.UpdatedAt.Compare(x.UpdatedAt) })

	// 1. 最近 recentActions 个已了结动作分属几条路线（必须完整遍历窗口，不能遇第一条不同路线就停）
	recent := make(map[string]bool)
	for i := 0; i < len(ended) && i < recentActions; i++ {
		recent[line(ended[i].ID)] = true
	}
	b.RecentLines = len(recent)

	// 2. 单线持续时长：自最近一次别的路线收尾算起；从来只有一条路线时从最早动作排出算起
	latest := line(ended[0].ID)
	since := ended[0].CreatedAt
	for _, a := range ended {
		if line(a.ID) != latest {
			since = a.UpdatedAt
			break
		}
		since = a.CreatedAt
	}
	if d := now.Sub(since); d > 0 {
		b.SingleLineFor = d
	}
	return b, nil
}

// lineResolver 返回「动作 → 所属的目标」的判定：按 generates 边（目标 → 动作）取它挂出的
// 目标，没挂任何目标的动作属于根目标。
func lineResolver(objectives, actions []Node, edges []Edge, rootID string) func(actionID string) string {
	objectiveByID := make(map[string]bool, len(objectives))
	for _, o := range objectives {
		objectiveByID[o.ID] = true
	}
	actionByID := make(map[string]bool, len(actions))
	for _, a := range actions {
		actionByID[a.ID] = true
	}
	owner := make(map[string]string, len(actions))
	for _, e := range edges {
		if e.Rel == RelGenerates && objectiveByID[e.SrcID] && actionByID[e.DstID] {
			owner[e.DstID] = e.SrcID
		}
	}
	return func(actionID string) string {
		if id, ok := owner[actionID]; ok {
			return id
		}
		return rootID
	}
}
