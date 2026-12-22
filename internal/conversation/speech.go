package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Speech 是工作成员在群里的一条公开发言：智能体经群内工具发出的消息，与人的讨论消息同一种
// （kind=discussion），只是作者是成员。作者由调用方按发言的一方给出，不接受模型指定。
// Mentions 是它点到的成员（成员代码或 all）：成员的发言只是送达，不触发谁去处理——工作成员
// 之间不能互相派活，要人决定的事由群主来定；要对方回应用求答（Ask）。
type Speech struct {
	AgentName string
	Content   string
	Mentions  []string
	// Ask 为真表示这是一条求答：发言的一方停在原地，等群主或被点到的成员回应（见 Replies、
	// CloseAsk）。回应是对这条消息的回复（reply_to 指向它）。
	Ask bool
}

// 一条求答的处境（metadata.ask.state）：waiting 还在等群里回应；closed 已经结束，怎么结束的写在
// metadata.ask.outcome。
const (
	AskWaiting = "waiting"
	AskClosed  = "closed"
)

// 求答怎么结束的（metadata.ask.outcome）。
const (
	AskAnswered   = "answered"   // 有人回应了
	AskUnanswered = "unanswered" // 等到时限没有人回应
	AskAbandoned  = "abandoned"  // 求答的一方没等到就中断了（任务暂停、停止、运行中断）
)

var errNotSpeech = errors.New("这条消息不是成员的发言")

// PostSpeech 落一条工作成员的公开发言并返回它。会话必须存在；正文非空。
func (s *Store) PostSpeech(ctx context.Context, id string, sp Speech) (Message, error) {
	if sp.AgentName == "" || sp.Content == "" {
		return Message{}, fmt.Errorf("%w：作者与正文不能为空", errNotSpeech)
	}
	meta := map[string]any{"kind": "discussion", "agent_name": sp.AgentName}
	if len(sp.Mentions) > 0 {
		meta["mentions"] = sp.Mentions
	}
	if sp.Ask {
		meta["ask"] = map[string]any{"state": AskWaiting}
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return Message{}, err
	}
	msg, err := s.AppendMessage(ctx, id, RoleAssistant, KindEvent, sp.Content, raw)
	if err != nil {
		return Message{}, fmt.Errorf("落成员发言: %w", err)
	}
	return msg, nil
}

// GetMessage 取会话里指定序号的那条消息。
func (s *Store) GetMessage(ctx context.Context, id string, seq int64) (Message, error) {
	var m Message
	if err := scanMessage(s.pool.QueryRow(ctx, `SELECT `+msgCols+` FROM message WHERE conversation_id=$1 AND seq=$2`, id, seq), &m); err != nil {
		return Message{}, fmt.Errorf("read message %s#%d: %w", id, seq, err)
	}
	return m, nil
}

// AskWaiting 报告 seq 这条消息是不是一条还在等回应的求答：群主回复它就是在作答，不再按用途分派。
func (s *Store) AskWaiting(ctx context.Context, id string, seq int64) (bool, error) {
	var waiting bool
	err := s.pool.QueryRow(ctx, `SELECT COALESCE((metadata->'ask'->>'state') = $3, false)
		FROM message WHERE conversation_id=$1 AND seq=$2 AND role='assistant' AND metadata->>'kind'='discussion'`,
		id, seq, AskWaiting).Scan(&waiting)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read ask state of %s#%d: %w", id, seq, err)
	}
	return waiting, nil
}

// CloseAsk 结束一条还在等的求答，记下怎么结束的；返回更新后的消息（要重新广播，时间线上
// 「等待回应」的状态随之变化）与是否由这次调用结束。已经结束的（别的回应方先一步、或求答的
// 一方自己收尾了）不改，msg 零值。
func (s *Store) CloseAsk(ctx context.Context, id string, seq int64, outcome string) (msg Message, closed bool, err error) {
	err = scanMessage(s.pool.QueryRow(ctx, `
		UPDATE message SET metadata = metadata || jsonb_build_object('ask',
			jsonb_build_object('state', $3::text, 'outcome', $4::text, 'closed_at', now()))
		WHERE conversation_id=$1 AND seq=$2 AND metadata->'ask'->>'state' = $5
		RETURNING `+msgCols, id, seq, AskClosed, outcome, AskWaiting), &msg)
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, false, nil
	}
	if err != nil {
		return Message{}, false, fmt.Errorf("close ask %s#%d: %w", id, seq, err)
	}
	return msg, true, nil
}

// Replies 取对 seq 这条消息的回应，按先后：人对它的讨论回复（撤回的不算）与工作成员被点到之后
// 的回应轮（metadata.reply_to 指向它）。求答的一方据此拿到群里的回答；话题面板把同一串消息
// 归成一个话题。
func (s *Store) Replies(ctx context.Context, id string, seq int64) ([]Message, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+msgCols+` FROM message
		WHERE conversation_id=$1 AND seq > $2 AND metadata->>'reply_to' = $2::text
		  AND ((role='user' AND metadata->>'kind'='discussion' AND COALESCE((metadata->>'withdrawn')::boolean, false) = false)
		    OR (role='assistant' AND metadata->>'kind'='reasoning'))
		ORDER BY seq`, id, seq)
	if err != nil {
		return nil, fmt.Errorf("list replies to %s#%d: %w", id, seq, err)
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		if err := scanMessage(rows, &m); err != nil {
			return nil, fmt.Errorf("scan reply: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ReplyPollInterval 是求答的一方回头看看群里有没有回应的间隔。
const ReplyPollInterval = 2 * time.Second
