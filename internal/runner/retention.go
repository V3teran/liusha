package runner

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/llminvocation"
	"github.com/V3teran/liusha/internal/toolinvocation"
	"github.com/V3teran/liusha/internal/traffic"
)

// RetentionInterval 是记录表留存清理的巡检周期（每日一次）。
const RetentionInterval = 24 * time.Hour

// StartRetentionSweep 启动记录表的统一留存清理：每日删除各表到期行（对应天数配置 0 = 永久
// 留存，不清理）。runner 单实例部署，天然承担单例清理职责。各表的删除是批删语义
// （DeleteOlderThan 每批至多 5000 行），这里循环调到删完——首次开启留存时存量可能几十万
// 行，一条大 DELETE 会长时间持锁。llm_invocation 的内存 buffer 先 Flush，避免 buffer 内的
// 新记录与删除窗口竞争。
// 范围只覆盖「运行过程记录」（诊断/流水）；任务证据与用户数据（消息、探索图、漏洞、知识）
// 与审计链 audit_log 不按时间清理。工具调用的输出按内容只存一份（tool_output），调用记录删掉后
// 没人引用的输出每轮都清：不论留存天数——任务被删除时它的调用记录随之级联删除，同样留下没人引用的。
func StartRetentionSweep(
	ctx context.Context,
	llm *llminvocation.Store,
	tools *toolinvocation.Store,
	proxy *traffic.ProxyStore,
	agent *traffic.AgentStore,
	llmDays, toolDays, trafficDays int,
	logger zerolog.Logger,
) {
	entries := []struct {
		name  string
		days  int
		first bool // llm_invocation 删除前先 Flush（它是唯一有内存写缓冲的表）
		fn    func(ctx context.Context, cutoff time.Time) (int64, error)
	}{
		{name: "llm_invocation", days: llmDays, first: true, fn: llm.DeleteOlderThan},
		{name: "tool_invocation", days: toolDays, fn: tools.DeleteOlderThan},
		{name: "proxy_traffic", days: trafficDays, fn: proxy.DeleteOlderThan},
		{name: "agent_traffic", days: trafficDays, fn: agent.DeleteOlderThan},
	}

	// drain 循环批删到删完，返回删除行数；出错时记日志、返回 -1（下轮重试）。
	drain := func(table string, fn func() (int64, error)) int64 {
		var total int64
		for {
			n, err := fn()
			if err != nil {
				logger.Warn().Err(err).Str("table", table).Msg("留存清理失败（下轮重试）")
				return -1
			}
			total += n
			if n == 0 {
				return total
			}
		}
	}

	go func() {
		logger.Info().Dur("interval", RetentionInterval).Msg("记录表留存清理已启动")
		sweep := func() {
			for _, e := range entries {
				if e.days <= 0 {
					continue
				}
				if e.first {
					if err := llm.Flush(ctx); err != nil {
						logger.Warn().Err(err).Msg("留存清理前 flush 失败（仍继续删除到期行）")
					}
				}
				cutoff := time.Now().AddDate(0, 0, -e.days)
				if n := drain(e.name, func() (int64, error) { return e.fn(ctx, cutoff) }); n > 0 {
					logger.Info().Int64("deleted", n).Str("table", e.name).Msg("到期记录已清理")
				}
			}
			if n := drain("tool_output", func() (int64, error) { return tools.DeleteOrphanOutputs(ctx) }); n > 0 {
				logger.Info().Int64("deleted", n).Str("table", "tool_output").Msg("没人引用的工具输出已清理")
			}
		}

		sweep()
		ticker := time.NewTicker(RetentionInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sweep()
			}
		}
	}()
}
