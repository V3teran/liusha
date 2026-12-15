package constraint

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store 读写通用约束（表 standing_constraint）。运行期读取经三级缓存（configstore），
// 不直连本 Store。
type Store struct {
	pool *pgxpool.Pool
}

// NewStore 构造 Store。
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

const standingCols = "id, seq, body, enabled, created_at, updated_at"

func scanStanding(row pgx.Row) (Standing, error) {
	var c Standing
	var seq int64
	if err := row.Scan(&c.ID, &seq, &c.Body, &c.Enabled, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return Standing{}, err
	}
	c.Code = codeOf(seq)
	return c, nil
}

// List 按编号列出全部通用约束（含停用的）。
func (s *Store) List(ctx context.Context) ([]Standing, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+standingCols+" FROM standing_constraint ORDER BY seq")
	if err != nil {
		return nil, fmt.Errorf("列出通用约束: %w", err)
	}
	defer rows.Close()
	out := []Standing{}
	for rows.Next() {
		c, err := scanStanding(rows)
		if err != nil {
			return nil, fmt.Errorf("读取通用约束: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Create 新建一条通用约束（body 须已经 NormalizeStanding）。
func (s *Store) Create(ctx context.Context, body string, enabled bool) (Standing, error) {
	c, err := scanStanding(s.pool.QueryRow(ctx,
		"INSERT INTO standing_constraint (body, enabled) VALUES ($1, $2) RETURNING "+standingCols, body, enabled))
	if err != nil {
		return Standing{}, fmt.Errorf("新建通用约束: %w", err)
	}
	return c, nil
}

// Update 修改一条通用约束；不存在返回 ErrNotFound。
func (s *Store) Update(ctx context.Context, id, body string, enabled bool) (Standing, error) {
	c, err := scanStanding(s.pool.QueryRow(ctx, `
		UPDATE standing_constraint SET body = $2, enabled = $3, updated_at = now()
		 WHERE id = $1 RETURNING `+standingCols, id, body, enabled))
	if errors.Is(err, pgx.ErrNoRows) {
		return Standing{}, ErrNotFound
	}
	if err != nil {
		return Standing{}, fmt.Errorf("修改通用约束: %w", err)
	}
	return c, nil
}

// Delete 删除一条通用约束，返回被删的那一条（审计要记下删的是哪一个）；不存在返回 ErrNotFound。
// 编号不会被以后的约束复用。
func (s *Store) Delete(ctx context.Context, id string) (Standing, error) {
	c, err := scanStanding(s.pool.QueryRow(ctx, "DELETE FROM standing_constraint WHERE id = $1 RETURNING "+standingCols, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Standing{}, ErrNotFound
	}
	if err != nil {
		return Standing{}, fmt.Errorf("删除通用约束: %w", err)
	}
	return c, nil
}
