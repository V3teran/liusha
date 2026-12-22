package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

var ErrNotDiscussionAuthor = errors.New("只能撤回自己的讨论消息")

// PostDiscussion 只写时间线事件，不写会话消息。回复只存序号，不复制可能被撤回的正文；引用的
// 工作项由调用方按任务核对后随草稿交来，这里只管落下。撤回时引用与提及一并去掉。
// 可以回复的：普通消息、各智能体一轮的结论、讨论、坐实的发现——正式结果也要能就地讨论；
// 步与工具过程不是成员说过的话，状态与审批这类系统节点由各自的操作入口交代，都不作回复对象。
func (s *Store) PostDiscussion(ctx context.Context, id string, accountID int64, draft workgroup.Discussion) (Message, error) {
	var msg Message
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var hasTask, canReply bool
		err := tx.QueryRow(ctx, `
			SELECT c.task_id IS NOT NULL, $2::bigint IS NULL OR EXISTS (
				SELECT 1 FROM message m WHERE m.conversation_id=c.id AND m.seq=$2
				AND (m.kind='message' OR (m.kind='event' AND m.metadata->>'kind' IN ('reasoning','discussion','finding')))
			) FROM conversation c WHERE c.id=$1 FOR NO KEY UPDATE`, id, draft.ReplyTo).Scan(&hasTask, &canReply)
		if err != nil {
			return err
		}
		// 可点到的成员：普通会话只有助手，工作群另有全体与四个工作成员（名册与别处同一个来源）
		members := []string{"assistant"}
		if hasTask {
			members = append(members, "all")
			members = append(members, agent.TeamCodes()...)
		}
		d, err := draft.Normalize(members)
		if err != nil {
			return err
		}
		if !canReply {
			return fmt.Errorf("%w：请回复本会话的普通消息、工作轮、坐实的发现或讨论", workgroup.ErrInvalid)
		}
		// 展示名与撤回用的主键取自同一账号，不接受请求正文里的身份。引用的工作项是正文之外的
		// 追溯线索，随消息留下（为空时整个键不出现）。
		var refs any
		if len(d.Refs) > 0 {
			raw, err := json.Marshal(d.Refs)
			if err != nil {
				return err
			}
			refs = raw
		}
		return scanMessage(tx.QueryRow(ctx, `
			INSERT INTO message (conversation_id, role, kind, content, discussion_author_id, metadata)
			SELECT $1, 'user', 'event', $2, a.id, jsonb_strip_nulls(jsonb_build_object(
				'kind','discussion', 'actor',a.username, 'mentions',$4::text[], 'reply_to',$5::bigint, 'refs',$6::jsonb))
			FROM account a WHERE a.id=$3
			RETURNING `+msgCols, id, d.Content, accountID, d.Mentions, d.ReplyTo, refs), &msg)
	})
	if err != nil {
		return Message{}, fmt.Errorf("发送讨论消息: %w", err)
	}
	return msg, nil
}

// WithdrawDiscussion 原地清正文，另追加新序号的撤回事件，让已经看过原消息的窗口也能补到。
// 同一作者重复撤回仍返回原消息，但不再追加事件。
func (s *Store) WithdrawDiscussion(ctx context.Context, id string, accountID, seq int64) (Message, *Message, error) {
	var msg Message
	var event *Message
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// 先锁会话再锁消息，与删除会话的锁序一致；并发撤回只让第一笔写入。
		var author, withdrawn bool
		err := tx.QueryRow(ctx, `
			SELECT COALESCE(m.discussion_author_id=$3, false), m.metadata @> '{"withdrawn":true}'
			FROM conversation c JOIN message m ON m.conversation_id=c.id
			WHERE c.id=$1 AND m.seq=$2 AND m.kind='event' AND m.role='user' AND m.metadata->>'kind'='discussion'
			FOR NO KEY UPDATE OF c FOR UPDATE OF m`, id, seq, accountID).Scan(&author, &withdrawn)
		if err != nil {
			return err
		}
		if !author {
			return ErrNotDiscussionAuthor
		}
		if withdrawn {
			return scanMessage(tx.QueryRow(ctx, `SELECT `+msgCols+` FROM message WHERE conversation_id=$1 AND seq=$2`, id, seq), &msg)
		}
		err = scanMessage(tx.QueryRow(ctx, `
			UPDATE message SET content='', metadata=(metadata - 'mentions' - 'refs') || '{"withdrawn":true}'::jsonb
			WHERE conversation_id=$1 AND seq=$2 RETURNING `+msgCols, id, seq), &msg)
		if err != nil {
			return err
		}
		meta, err := json.Marshal(map[string]any{"kind": "withdrawal", "target_seq": seq})
		if err != nil {
			return err
		}
		notice, err := AppendMessageTx(ctx, tx, id, RoleUser, KindEvent, "", meta)
		if err != nil {
			return err
		}
		event = &notice
		return nil
	})
	if err != nil {
		return Message{}, nil, fmt.Errorf("撤回讨论消息: %w", err)
	}
	return msg, event, nil
}
