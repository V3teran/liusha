package corpus

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// 采用回执按动作计数，结局由 distill.SettleAdoptions 落定。原始引用仅供人工详情回看。
// 只在新建回执时写引用，重投不覆盖原文，也不替已经合并过的旧回执猜测编号。
func (s *Store) adopt(ctx context.Context, seq int64, taskID, actionID string, snapshot *CitationSnapshot) error {
	var found bool
	err := s.pool.QueryRow(ctx, `
		WITH entry AS (SELECT id FROM corpus WHERE seq = $1 FOR KEY SHARE),
		added AS (
			INSERT INTO corpus_adoption (entry_id, task_id, action_id)
			SELECT id, $2, $3 FROM entry ON CONFLICT DO NOTHING
			RETURNING entry_id, action_id, created_at
		), cited AS (
			INSERT INTO corpus_citation (entry_id, action_id, original_seq, adopted_at, snapshot)
			SELECT entry_id, action_id, $1, created_at, $4::jsonb FROM added
		)
		SELECT EXISTS (SELECT FROM entry)`, seq, taskID, actionID, snapshot).Scan(&found)
	if err != nil {
		return fmt.Errorf("记录采用: %w", err)
	}
	if !found {
		return ErrNotFound
	}
	return nil
}

// adoptionRowCols 是读取采用记录的列（与 collectAdoptions 一一对应）。
const adoptionRowCols = `a.entry_id, c.seq, c.title, a.task_id, coalesce(t.goal, ''), coalesce(t.status, ''),
	a.action_id, coalesce(n.state, ''), coalesce(n.content->>'instruction', ''), a.outcome, a.created_at, a.settled_at`

func collectAdoptions(rows pgx.Rows) ([]Adoption, error) {
	defer rows.Close()
	out := []Adoption{}
	for rows.Next() {
		var a Adoption
		if err := rows.Scan(&a.EntryID, &a.EntrySeq, &a.EntryTitle, &a.TaskID, &a.TaskGoal, &a.TaskStatus,
			&a.ActionID, &a.ActionStatus, &a.Instruction, &a.Outcome, &a.AdoptedAt, &a.SettledAt, &a.Citations); err != nil {
			return nil, fmt.Errorf("读取采用记录: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// adoptions 列出采用过条目的记录（新的在前）。任务与动作可能已被删除（记录随之级联删除，
// 这里只是稳妥起见用左连接）。
func (s *Store) adoptions(ctx context.Context, entryID string) ([]Adoption, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+adoptionRowCols+`,
			(SELECT coalesce(jsonb_agg(jsonb_build_object(
				'code', 'K' || r.original_seq, 'adopted_at', r.adopted_at, 'snapshot', r.snapshot
			) ORDER BY r.adopted_at, r.id), '[]'::jsonb)
			FROM corpus_citation r WHERE r.entry_id = a.entry_id AND r.action_id = a.action_id)
		FROM corpus_adoption a
		JOIN corpus c ON c.id = a.entry_id
		LEFT JOIN task t ON t.id = a.task_id
		LEFT JOIN exploration_node n ON n.id = a.action_id
		WHERE a.entry_id = $1 ORDER BY a.created_at DESC, a.action_id`, entryID)
	if err != nil {
		return nil, fmt.Errorf("读取采用记录: %w", err)
	}
	return collectAdoptions(rows)
}

// adoptionsOfTask 供结算与经验沉淀使用，不读取原始引用。
func (s *Store) adoptionsOfTask(ctx context.Context, taskID string) ([]Adoption, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+adoptionRowCols+`, NULL::jsonb FROM corpus_adoption a
		JOIN corpus c ON c.id = a.entry_id
		LEFT JOIN task t ON t.id = a.task_id
		LEFT JOIN exploration_node n ON n.id = a.action_id
		WHERE a.task_id = $1 ORDER BY a.created_at, a.action_id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("读取采用记录: %w", err)
	}
	return collectAdoptions(rows)
}

// settleAdoptions 落定一个任务里采用记录的结局：outcomes 是各动作的结局（动作编号 → 做成 /
// 没做成），还没了结的不在其中。只改写仍未了的记录——已落定的结局不再改（动作的结局是终态）。
func (s *Store) settleAdoptions(ctx context.Context, taskID string, outcomes map[string]AdoptionOutcome) error {
	if len(outcomes) == 0 {
		return nil
	}
	ids := make([]string, 0, len(outcomes))
	verdicts := make([]string, 0, len(outcomes))
	for id, outcome := range outcomes {
		if outcome == AdoptionUnresolved {
			continue
		}
		ids = append(ids, id)
		verdicts = append(verdicts, string(outcome))
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE corpus_adoption a SET outcome = o.outcome::text, settled_at = now()
		FROM unnest($1::text[], $2::text[]) AS o(action_id, outcome)
		WHERE a.task_id = $3 AND a.action_id::text = o.action_id AND a.outcome = 'unresolved'`,
		ids, verdicts, taskID); err != nil {
		return fmt.Errorf("落定采用结局: %w", err)
	}
	return nil
}

// ── 服务层 ──────────────────────────────────────────────────────────────────

// Adopt 记下已落图动作引用的原编号。没有确切的检索版本时不从当前条目补原文。
func (s *Service) Adopt(ctx context.Context, taskID, actionID, code string, snapshot *CitationSnapshot) error {
	seq, err := ParseCode(code)
	if err != nil {
		return err
	}
	return s.store.adopt(ctx, seq, taskID, actionID, snapshot)
}

// Adoptions 列出采用过这条知识的记录。
func (s *Service) Adoptions(ctx context.Context, entryID string) ([]Adoption, error) {
	return s.store.adoptions(ctx, entryID)
}

// AdoptionsOfTask 列出一个任务里全部的采用记录。
func (s *Service) AdoptionsOfTask(ctx context.Context, taskID string) ([]Adoption, error) {
	return s.store.adoptionsOfTask(ctx, taskID)
}

// SettleAdoptions 落定一个任务里采用记录的结局（见 Store.settleAdoptions）。
func (s *Service) SettleAdoptions(ctx context.Context, taskID string, outcomes map[string]AdoptionOutcome) error {
	return s.store.settleAdoptions(ctx, taskID, outcomes)
}
