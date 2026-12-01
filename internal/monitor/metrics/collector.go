// Package metrics 计算监察者态势里的速率快照。
package metrics

import (
	"context"
	"fmt"
	"time"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// Window 是速率的统计窗口：最近一小时内创建的动作与结果。
const Window = time.Hour

// Collector 从探索图计算任务的速率快照。每次读取都按节点的创建时间现算：跨 run（暂停后
// 继续、恢复重投）也是同一个口径，旧节点不会因为首次读取而被算成刚发生，窗口在没有新节点
// 时也照样往前走。
type Collector struct {
	graph  *explorationgraph.Store
	taskID string
	now    func() time.Time
}

// NewCollector 创建速率快照的计算器。
func NewCollector(graph *explorationgraph.Store, taskID string) *Collector {
	return &Collector{graph: graph, taskID: taskID, now: time.Now}
}

// Snapshot 读取当前的速率快照。
func (c *Collector) Snapshot(ctx context.Context) (Snapshot, error) {
	since := c.now().Add(-Window)
	actions, err := c.recent(ctx, core.KindAction, since)
	if err != nil {
		return Snapshot{}, fmt.Errorf("统计动作速率: %w", err)
	}
	results, err := c.recent(ctx, core.KindResult, since)
	if err != nil {
		return Snapshot{}, fmt.Errorf("统计结果速率: %w", err)
	}
	s := Snapshot{
		ActionRatePerHour: float64(actions) / Window.Hours(),
		ResultRatePerHour: float64(results) / Window.Hours(),
	}
	if actions > 0 {
		s.AvgResultActionRatio = float64(results) / float64(actions)
	}
	return s, nil
}

// recent 数出 since 之后创建的某类节点。
func (c *Collector) recent(ctx context.Context, kind core.NodeKind, since time.Time) (int, error) {
	nodes, err := c.graph.ListNodesByKind(ctx, c.taskID, kind)
	if err != nil {
		return 0, err
	}
	n := 0
	for i := range nodes {
		if nodes[i].CreatedAt.After(since) {
			n++
		}
	}
	return n, nil
}

// Snapshot 是速率快照（窗口见 Window）。
type Snapshot struct {
	ActionRatePerHour    float64 `json:"action_rate_per_hour"`    // 每小时动作数
	ResultRatePerHour    float64 `json:"result_rate_per_hour"`    // 每小时结果数
	AvgResultActionRatio float64 `json:"avg_result_action_ratio"` // 窗口内结果与动作之比
}
