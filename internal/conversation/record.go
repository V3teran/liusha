package conversation

import (
	"context"
	"fmt"
)

// publicRecordKinds 是公开记录收的消息类别：公开讨论、各智能体一轮的结论、任务状态节点、系统提示。
// 内部思考与工具过程不在其中——工作过程不是成员说过的话；被撤回的讨论由查询排除。
var publicRecordKinds = []string{"discussion", "reasoning", "task_status", KindNotice}

// LatestPublicRecord 取会话里序号小于 beforeSeq 的最近 limit 条公开记录，按时间正序；more 表示
// 还有更早的记录没有取回。它是助手回答时的背景资料（见 internal/assistant）：助手据此总结
// 公开讨论、解释已有的工作记录，也说得出群里的提示交代过什么。
func (s *Store) LatestPublicRecord(ctx context.Context, conversationID string, beforeSeq int64, limit int) (out []Message, more bool, err error) {
	if limit <= 0 {
		return nil, false, nil
	}
	// 多取一条只为判断「还有没有更早的」
	rows, err := s.pool.Query(ctx, `
		SELECT `+msgCols+` FROM message
		WHERE conversation_id=$1 AND seq < $2 AND kind='event'
		  AND metadata->>'kind' = ANY($3)
		  AND COALESCE((metadata->>'withdrawn')::boolean, false) = false
		ORDER BY seq DESC LIMIT $4`, conversationID, beforeSeq, publicRecordKinds, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("latest public record of %s: %w", conversationID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var m Message
		if err := scanMessage(rows, &m); err != nil {
			return nil, false, fmt.Errorf("scan public record: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return reverse(out[:limit]), true, nil
	}
	return reverse(out), false, nil
}

func reverse(ms []Message) []Message {
	for i, j := 0, len(ms)-1; i < j; i, j = i+1, j-1 {
		ms[i], ms[j] = ms[j], ms[i]
	}
	return ms
}
