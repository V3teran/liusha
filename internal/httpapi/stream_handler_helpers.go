package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/gin-gonic/gin"
)

// setupSSEHeaders 设置 SSE 必需的 HTTP 响应头
func setupSSEHeaders(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no") // 禁 nginx 缓冲，保证实时
}

// validateFlusher 验证 ResponseWriter 是否支持 Flush
func validateFlusher(c *gin.Context, conversationID string) (http.Flusher, bool) {
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		sseLog.Error().Str("conv", conversationID).Msg("SSE: ResponseWriter 不支持 Flusher")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "streaming unsupported"})
		return nil, false
	}
	// SSE 长连接：清除 http.Server.WriteTimeout，否则数十秒后连接被切断
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})
	return flusher, true
}

// replayPageSize 是补历史每批读取的条数（库层单次至多 500 条）。
const replayPageSize = 500

// replayHistory 补发 afterSeq（after_seq / Last-Event-ID）之后的全部历史，返回补到的最大序号。
// 按批读到不满一批为止：断线期间的积压可能超过一批，只补一批就切实时，中间的消息要刷新
// 页面才看得到。订阅先于补历史建立，补历史期间落库的消息由实时帧兜住。
func replayHistory(ctx context.Context, c *gin.Context, convs ConversationsAPI, conversationID string, afterSeq int64, flusher http.Flusher) (int64, error) {
	lastSeq, total := afterSeq, 0
	for {
		page, err := convs.ListMessages(ctx, conversationID, lastSeq, replayPageSize)
		if err != nil {
			if total == 0 {
				// 一条历史都没发出：按错误响应收尾，痕留在 respondErr 里（级别随最终状态——
				// 订阅不存在的会话是 404，不是故障）。
				respondErr(c, http.StatusInternalServerError, err)
				return lastSeq, err
			}
			sseLog.Error().Err(err).Str("conv", conversationID).Int64("after_seq", lastSeq).
				Msg("SSE: 补历史中途失败（已发出的历史收不回，连接就此截断）")
			return lastSeq, err
		}
		for _, m := range page {
			writeSSEMessage(c.Writer, m.Seq, m)
			lastSeq = m.Seq
		}
		total += len(page)
		flusher.Flush()
		if len(page) < replayPageSize {
			break
		}
	}

	sseLog.Info().Str("conv", conversationID).Int("history", total).Int64("last_seq", lastSeq).
		Msg("SSE: 补历史完成，进入实时转发")

	return lastSeq, nil
}

// forwardRealtimeEvents 实时转发事件流。只跳过与补历史重叠的帧（seq<=historySeq）：并发写入的
// 消息可能乱序广播（序号大的先到），按「到过的最大序号」去重会把晚到的小序号消息当成重复丢掉。
// 前端按序号插入、按序号去重，乱序与偶发的重复帧都无害。
func forwardRealtimeEvents(ctx context.Context, c *gin.Context, sub EventSubscription, conversationID string, historySeq int64, flusher http.Flusher) {
	var live, deltas, dups int

	for {
		select {
		case <-ctx.Done():
			sseLog.Info().Str("conv", conversationID).Int("live", live).Int("deltas", deltas).Int("dups", dups).
				Msg("SSE: 客户端断开（ctx done）")
			return

		case payload, ok := <-sub.Events():
			if !ok {
				sseLog.Warn().Str("conv", conversationID).Int("live", live).Int("deltas", deltas).
					Msg("SSE: redis 订阅 channel 关闭")
				return
			}

			// 处理流式增量帧（delta）
			if isDeltaFrame(payload) {
				writeSSEEvent(c.Writer, "delta", payload)
				flusher.Flush()
				deltas++
				continue
			}

			// 处理普通消息帧
			var m conversation.Message
			if err := json.Unmarshal(payload, &m); err != nil {
				sseLog.Warn().Err(err).Str("conv", conversationID).Msg("SSE: 实时帧 unmarshal 失败，跳过")
				continue
			}

			if m.Seq <= historySeq {
				dups++
				continue // 与补历史重叠，跳过
			}

			writeSSERaw(c.Writer, m.Seq, payload)
			live++
			sseLog.Debug().Str("conv", conversationID).Int64("seq", m.Seq).Str("kind", string(m.Kind)).
				Str("role", string(m.Role)).Msg("SSE: 实时转发一帧")
			flusher.Flush()
		}
	}
}

// isDeltaFrame 检查是否为流式推理增量帧
func isDeltaFrame(payload []byte) bool {
	var probe struct {
		Delta bool `json:"delta"`
	}
	_ = json.Unmarshal(payload, &probe)
	return probe.Delta
}
