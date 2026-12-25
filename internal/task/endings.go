package task

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/logx"
)

// EndingRecord 是一次结束的不可变快照。未采集的清单为 nil，已采集但没有事项是空清单。
// 整体异议只适用于收敛：空串表示明确没有，nil 表示不适用或旧记录没有采集。
type EndingRecord struct {
	ID              string                            `json:"ending_id"`
	TaskID          string                            `json:"task_id"`
	Status          Status                            `json:"status"`
	Ending          Ending                            `json:"ending"`
	EndingNote      string                            `json:"ending_note"`
	EndedAt         time.Time                         `json:"ended_at"`
	Outstanding     *explorationgraph.Outstanding     `json:"outstanding"`
	Disputed        []explorationgraph.SettlementItem `json:"disputed"`
	WrapUpObjection *string                           `json:"wrap_up_objection"`
}

// StatusFields 只从当次提交的快照构造终态通知。通知发出时任务可能已续接，不能回查当前任务或图。
func (r EndingRecord) StatusFields() map[string]any {
	fields := map[string]any{"task_id": r.TaskID, "ending_id": r.ID, "ending": string(r.Ending)}
	if r.Outstanding != nil {
		fields["outstanding"] = r.Outstanding.Count()
	}
	if r.Disputed != nil {
		fields["disputed_count"] = len(r.Disputed)
	}
	if r.WrapUpObjection != nil {
		fields["wrap_up_objection"] = *r.WrapUpObjection
	}
	if r.Status == StatusAborted && r.EndingNote != "" {
		fields["reason"] = r.EndingNote
	}
	return fields
}

var endingLog = logx.New("task.ending")

func (r *EndingRecord) save(ctx context.Context, tx pgx.Tx) error {
	// 用保存点隔离只读结算：明细不可得时仍须允许人停止；记录本身写失败则回滚整个迁移。
	var outstanding, disputed any
	var st explorationgraph.Settlement
	err := pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error {
		var err error
		st, err = explorationgraph.SettlementTx(ctx, sub, r.TaskID)
		return err
	})
	if err != nil {
		endingLog.Warn().Err(err).Str("task_id", r.TaskID).Msg("结束结算失败，遗留和事项异议记为未知")
	} else {
		st = st.WithEmptyLists()
		r.Outstanding, r.Disputed = &st.Outstanding, st.Disputed
		outstanding, disputed = r.Outstanding, r.Disputed
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO task_ending (task_id, status, ending, ending_note, ended_at, outstanding, disputed, wrap_up_objection)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`,
		r.TaskID, r.Status, r.Ending, r.EndingNote, r.EndedAt, outstanding, disputed, r.WrapUpObjection).Scan(&r.ID); err != nil {
		return fmt.Errorf("保存任务结束记录: %w", err)
	}
	return nil
}

// ListEndings 最新一次在前；即使任务已重开也不改写或重新计算任何一条记录。
func (s *Store) ListEndings(ctx context.Context, taskID string) ([]EndingRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, task_id, status, ending, ending_note, ended_at, outstanding, disputed, wrap_up_objection
		FROM task_ending WHERE task_id=$1 ORDER BY ended_at DESC, id DESC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("查询结束记录: %w", err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[EndingRecord])
	if err != nil {
		return nil, fmt.Errorf("读取结束记录: %w", err)
	}
	if len(items) == 0 {
		var id string
		if err := s.pool.QueryRow(ctx, `SELECT id FROM task WHERE id=$1`, taskID).Scan(&id); err != nil {
			return nil, fmt.Errorf("查询任务: %w", err)
		}
	}
	return items, nil
}
