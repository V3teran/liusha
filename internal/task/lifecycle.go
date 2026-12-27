package task

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// ErrConflict 是终态迁移被拒（另一终态已先落，不覆盖）的哨兵；API 层据此映射 409。
var ErrConflict = fmt.Errorf("task 状态迁移冲突")

// ErrStaleConvergence 是收敛依据已失效的哨兵：运行协调器裁定收敛之后任务被暂停、目标被改写、
// 或图上又有了待执行的动作，任务不能按那次收敛结束。
var ErrStaleConvergence = fmt.Errorf("收敛依据已失效：目标已调整或有了新的待执行动作")

// ErrNotActive 是「操作仅对进行中任务有效」的哨兵（暂停/继续打到终态任务）；
// API 层据此映射 409。
var ErrNotActive = fmt.Errorf("任务已结束，仅进行中的任务可执行该操作")

// FinishParams 描述一次结束。只有收敛需要目标依据和整体复核结论。
type FinishParams struct {
	Ending          Ending
	Note            string
	GoalBasis       explorationgraph.GoalBasis
	WrapUpObjection *string
}

// Abort 是不需要通知的终止入口（如建好任务但不能开始）。
func (s *Store) Abort(ctx context.Context, id string, ending Ending, note string) (*EndingRecord, error) {
	if ending.Status() != StatusAborted {
		return nil, fmt.Errorf("task %s：%q 不是终止的结束原因", id, ending)
	}
	return s.Finish(ctx, id, FinishParams{Ending: ending, Note: note})
}

// Finish 在同一事务内落任务终态、收口任务图、按收口后的图留档。仅完成迁移的一方拿到记录；
// 同终态重复写入返回 nil，不得据此重复落时间线。
func (s *Store) Finish(ctx context.Context, id string, p FinishParams) (*EndingRecord, error) {
	to := p.Ending.Status()
	if to == "" {
		return nil, fmt.Errorf("task %s：未知结束原因 %q", id, p.Ending)
	}
	var record *EndingRecord
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var status Status
		var paused bool
		if err := tx.QueryRow(ctx, `SELECT status, paused FROM task WHERE id=$1 FOR UPDATE`, id).
			Scan(&status, &paused); err != nil {
			return fmt.Errorf("锁定任务: %w", err)
		}
		if status == to {
			return nil
		}
		if status != StatusActive {
			return fmt.Errorf("%w: task %s 当前 %s，拒绝迁入 %s", ErrConflict, id, status, to)
		}
		r := &EndingRecord{TaskID: id, Status: to, Ending: p.Ending, EndingNote: p.Note}
		if p.Ending == EndingConverged {
			if paused {
				return ErrStaleConvergence
			}
			holds, err := explorationgraph.ConvergenceHolds(ctx, tx, id, p.GoalBasis)
			if err != nil {
				return err
			}
			if !holds {
				return ErrStaleConvergence
			}
			r.WrapUpObjection = p.WrapUpObjection
		}
		if err := tx.QueryRow(ctx, `UPDATE task SET status=$2, ending=$3, ending_note=$4, ended_at=clock_timestamp()
			WHERE id=$1 AND status='active' RETURNING ended_at`, id, to, p.Ending, explorationgraph.WrapUpNote(p.Note, r.WrapUpObjection)).Scan(&r.EndedAt); err != nil {
			return err
		}
		if err := explorationgraph.SyncWithTask(ctx, tx, []string{id}, graphStatus(to)); err != nil {
			return err
		}
		if err := r.save(ctx, tx); err != nil {
			return err
		}
		record = r
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("task %s 迁入 %s: %w", id, to, err)
	}
	return record, nil
}

// graphStatus 把任务状态映射为任务图的生命周期状态。
func graphStatus(st Status) explorationgraph.TaskStatus {
	switch st {
	case StatusCompleted:
		return explorationgraph.TaskCompleted
	case StatusAborted:
		return explorationgraph.TaskAborted
	default:
		return explorationgraph.TaskActive
	}
}

// ReopenTx 在调用方事务内把已终态的 task 置回 active（对话里续接已结束的任务），清
// ended_at/结束原因与说明/paused。paused 必须一并清：上轮生命周期结束时若停在暂停中，
// 残留标记会让新跑的循环被误读为「已暂停」。
//
// 累计停顿：复活前把「上次 ended_at → 现在」的用户停顿累加进 paused_ms（PG UPDATE 表达式用行旧值），
// Task.Elapsed 据此扣除停顿。ended_at 为空则不累加（COALESCE 兜底 0）。
//
// 中断次数从续接这一刻重新数起（retry_floor_seq 推到当时最大的 run 序号，见运行恢复器）：因中断达
// 上限被中止的任务，续接之后不能第一次中断就又被中止。
func ReopenTx(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE task SET
			status='active',
			paused=false,
			paused_ms = paused_ms + COALESCE((EXTRACT(EPOCH FROM (now() - ended_at)) * 1000)::bigint, 0),
			ended_at=NULL,
			ending='',
			ending_note='',
			retry_floor_seq = (SELECT COALESCE(max(seq), 0) FROM agent_run WHERE task_id = $1)
		WHERE id=$1`, id); err != nil {
		return fmt.Errorf("reopen task %s: %w", id, err)
	}
	// 根目标代表任务本身，随任务回到 open。
	return explorationgraph.SyncWithTask(ctx, tx, []string{id}, explorationgraph.TaskActive)
}

// MarkPaused 把 active 任务置为暂停中（CAS：已暂停的行不重复迁移）。返回是否
// 发生了迁移——false 即已是暂停态，调用方据此跳过重复的时间线/通知动作。
func (s *Store) MarkPaused(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE task SET paused = true
		WHERE id = $1 AND status = 'active' AND NOT paused`, id)
	if err != nil {
		return false, fmt.Errorf("mark paused: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// MarkResumed 解除暂停（CAS：仅暂停中的行）。返回是否发生迁移——false 即
// 未在暂停（或已终态），调用方视为幂等 no-op。
func (s *Store) MarkResumed(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE task SET paused = false
		WHERE id = $1 AND status = 'active' AND paused`, id)
	if err != nil {
		return false, fmt.Errorf("mark resumed: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
