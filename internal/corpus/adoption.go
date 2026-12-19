package corpus

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// 采用回执：规划者在动作上写下「这个做法出自哪几条知识」，记在这里；动作了结后按它的结局落定
// （做成 / 没做成）。知识好不好，要看照它做的动作后来做没做成——只记「检索过」说明不了知识有没有用。
// 结局的判定不在本包（要看探索图，见 distill 的 SettleAdoptions），本包只存与读。

// adopt 记下一个动作用到了一条知识（幂等：同一个动作对同一条知识只记一次）。actionID 须是
// taskID 名下已落图的动作，taskID 须是已落图的任务。
func (s *Store) adopt(ctx context.Context, entryID, taskID, actionID string) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO corpus_adoption (entry_id, task_id, action_id) VALUES ($1, $2, $3)
		ON CONFLICT DO NOTHING`, entryID, taskID, actionID); err != nil {
		return fmt.Errorf("记录采用: %w", err)
	}
	return nil
}

// getBySeq 按永久编号的数字部分读条目。
func (s *Store) getBySeq(ctx context.Context, seq int64) (Entry, error) {
	e, err := scanEntry(s.pool.QueryRow(ctx, `SELECT `+entryCols+` FROM corpus c WHERE c.seq = $1`, seq))
	if errors.Is(err, pgx.ErrNoRows) {
		return Entry{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	if err != nil {
		return Entry{}, fmt.Errorf("读取知识条目 K%d: %w", seq, err)
	}
	return e, nil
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
			&a.ActionID, &a.ActionStatus, &a.Instruction, &a.Outcome, &a.AdoptedAt, &a.SettledAt); err != nil {
			return nil, fmt.Errorf("读取采用记录: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// adoptions 列出采用过条目的记录（新的在前）。任务与动作可能已被删除（记录随之级联删除，
// 这里只是稳妥起见用左连接）。
func (s *Store) adoptions(ctx context.Context, entryID string) ([]Adoption, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+adoptionRowCols+` FROM corpus_adoption a
		JOIN corpus c ON c.id = a.entry_id
		LEFT JOIN task t ON t.id = a.task_id
		LEFT JOIN exploration_node n ON n.id = a.action_id
		WHERE a.entry_id = $1 ORDER BY a.created_at DESC, a.action_id`, entryID)
	if err != nil {
		return nil, fmt.Errorf("读取采用记录: %w", err)
	}
	return collectAdoptions(rows)
}

// adoptionsOfTask 列出一个任务的采用记录。
func (s *Store) adoptionsOfTask(ctx context.Context, taskID string) ([]Adoption, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+adoptionRowCols+` FROM corpus_adoption a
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

// Adopt 记下 taskID 的动作 actionID 用到了编号为 code 的知识。编号不是知识的编号、或知识
// 不存在时返回错误（调用方记日志即可：采用回执是尽力而为的记录，不影响动作本身）。
func (s *Service) Adopt(ctx context.Context, taskID, actionID, code string) error {
	seq, err := ParseCode(code)
	if err != nil {
		return err
	}
	e, err := s.store.getBySeq(ctx, seq)
	if err != nil {
		return err
	}
	return s.store.adopt(ctx, e.ID, taskID, actionID)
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
