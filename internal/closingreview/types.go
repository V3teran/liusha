// Package closingreview 承载规划者收尾与关闭的复核契约：接口与数据结构。
// 规划者（planner）发起复核，监察者（monitor）实现复核；两者通过本包共享类型，
// 互不引用对方的包。
package closingreview

import (
	"context"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// Reviewer 审看规划者的收尾与关闭，返回它不同意的那些（节点 ID → 异议文本；为空即都通过）。
// 接口在本包定义；监察者实现它，装配层（coordinator）把它注入规划者。
type Reviewer interface {
	ReviewClosings(ctx context.Context, review Review) (map[string]string, error)
}

// Review 是交给复核方的一次审看。WrapUp 表示这是一次收尾（否则是常规规划里对异议的回应）；
// Task 是待审的收尾本身（收尾本身已审定或不是收尾时为 nil）。Leads 与 Directions 是待审的关闭。
type Review struct {
	WrapUp     bool
	Task       *Item
	Leads      []Item
	Directions []Item
}

// Item 是一项待审的结论：节点 ID、陈述（任务目标 / 线索事实 / 方向描述）、关闭类别与理由。
// Objection 是复核方此前对它的异议——非空即这是规划者的回应。
type Item struct {
	ID        string
	Statement string
	Kind      string
	Reason    string
	Objection string
}

// Objection 是复核方对任务目标、一条开着的线索或一个方向的异议。
// Answered 表示规划者回应过、复核方看过回应仍不同意——再提出时带着它落定，不再审。
type Objection struct {
	Reason   string
	Answered bool
}

// Items 返回审看里的全部待审项（含收尾本身）。
func (r Review) Items() []Item {
	var items []Item
	items = append(items, r.Leads...)
	items = append(items, r.Directions...)
	if r.Task != nil {
		items = append(items, *r.Task)
	}
	return items
}

// GoalBasis 是规划者记在账本里的目标版本，账本按它判断是否需要清空。
// 重用 explorationgraph.GoalBasis，不另行定义。
type GoalBasis = explorationgraph.GoalBasis
