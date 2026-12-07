package assignment

import (
	"context"
	"fmt"

	"github.com/V3teran/liusha/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store 封装 assignment 表的持久化操作。
type Store struct {
	pool *pgxpool.Pool
}

// NewStore 用 pgxpool 构造 Store。
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// colsSelect 是所有 SELECT / RETURNING 路径的统一列序，与 scan() 字段一一对应。
const colsSelect = "id, source, title, constraints, schedule_id, created_at"

// Create 建一个新 assignment（下发分组）。
// 调用方随后据返回的 assignment.ID 展开子 task（task.assignment_id 强外键）。
func (s *Store) Create(ctx context.Context, p NewParams) (Assignment, error) {
	switch p.Source {
	case SourceDirect, SourceProxy:
	default:
		return Assignment{}, fmt.Errorf("create assignment: 非法 source %q", p.Source)
	}
	if p.Title == "" {
		return Assignment{}, fmt.Errorf("create assignment: title 必填（未填写时由下发入口取首个目标）")
	}
	row := s.pool.QueryRow(ctx, `
		INSERT INTO assignment (source, title, constraints, schedule_id)
		VALUES ($1, $2, $3, $4)
		RETURNING `+colsSelect,
		string(p.Source), p.Title, p.Constraints, p.ScheduleID)
	var a Assignment
	if err := scan(row, &a); err != nil {
		return Assignment{}, fmt.Errorf("create assignment: %w", err)
	}
	return a, nil
}

// GetByID 按主键读取。
func (s *Store) GetByID(ctx context.Context, id string) (Assignment, error) {
	row := s.pool.QueryRow(ctx, "SELECT "+colsSelect+" FROM assignment WHERE id=$1", id)
	var a Assignment
	if err := scan(row, &a); err != nil {
		return Assignment{}, fmt.Errorf("get assignment %s: %w", id, err)
	}
	return a, nil
}

// Constraints 读批次约束：智能体每次推理开始时现取，批次约束改了从下一次推理起生效。
func (s *Store) Constraints(ctx context.Context, id string) (string, error) {
	var text string
	if err := s.pool.QueryRow(ctx, `SELECT constraints FROM assignment WHERE id = $1`, id).Scan(&text); err != nil {
		return "", fmt.Errorf("read assignment %s constraints: %w", id, err)
	}
	return text, nil
}

// Execer 是 SetConstraintsTx 需要的写能力（调用方的事务）。
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// SetConstraintsTx 在调用方事务里改写批次约束（text 须已经 constraint.NormalizeBatch）；
// 批次不存在返回 pgx.ErrNoRows。
func SetConstraintsTx(ctx context.Context, db Execer, id, text string) error {
	tag, err := db.Exec(ctx, `UPDATE assignment SET constraints = $2 WHERE id = $1`, id, text)
	if err != nil {
		return fmt.Errorf("update assignment %s constraints: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("assignment %s: %w", id, pgx.ErrNoRows)
	}
	return nil
}

// DeriveStatus 读时从子 task 聚合派生 assignment 整体状态（不落存储）。
//
// 规则（整体状态由子 task 聚合派生）：
//   - 无子 task            → empty
//   - 任一子 task status='active' → running
//   - 全部终态、含 completed     → completed
//   - 全部终态、无 completed     → aborted
func (s *Store) DeriveStatus(ctx context.Context, assignmentID string) (Status, error) {
	var total, active, completed int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE status='active'),
		       count(*) FILTER (WHERE status='completed')
		FROM task WHERE assignment_id=$1`, assignmentID).Scan(&total, &active, &completed)
	if err != nil {
		return "", fmt.Errorf("derive assignment %s status: %w", assignmentID, err)
	}
	switch {
	case total == 0:
		return StatusEmpty, nil
	case active > 0:
		return StatusRunning, nil
	case completed > 0:
		return StatusCompleted, nil
	default:
		return StatusAborted, nil
	}
}

// scan 是 colsSelect 列序的统一反序列化点。
func scan(r db.RowScanner, a *Assignment) error {
	var source string
	if err := r.Scan(&a.ID, &source, &a.Title, &a.Constraints, &a.ScheduleID, &a.CreatedAt); err != nil {
		return err
	}
	a.Source = Source(source)
	return nil
}
