package websearch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Record 是一个接入的搜索服务的配置行（表 web_search_service）。密钥只存密文。
type Record struct {
	ID              string
	Protocol        Protocol
	Endpoint        string
	EncryptedAPIKey []byte // AES-256-GCM 密文；零长度 = 未设置
	APIKeyLast4     string // 明文末 4 位（辨识用，不是密钥）
	Position        int    // 检索顺序：小的先试
	Enabled         bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// HasKey 报告是否设置了密钥。
func (r Record) HasKey() bool { return len(r.EncryptedAPIKey) > 0 }

// Params 是新建或修改一个搜索服务的入参（已校验、密钥已加密）。
type Params struct {
	Protocol        Protocol
	Endpoint        string
	Enabled         bool
	EncryptedAPIKey []byte
	APIKeyLast4     string
	// KeepExistingKey：修改时沿用已存的密钥（表单没重填密钥）。为 false 时以 EncryptedAPIKey
	// 为准，nil 即清除。新建时忽略。
	KeepExistingKey bool
}

// ErrNotFound 是搜索服务不存在。
var ErrNotFound = errors.New("搜索服务不存在")

// ErrOrderMismatch 是排序请求没有恰好列出全部搜索服务（并发的新建或删除让页面上的列表过时了）。
var ErrOrderMismatch = errors.New("排序没有恰好列出全部搜索服务：列表已变化，刷新后再排")

// Store 读写搜索服务的配置。
type Store struct {
	pool *pgxpool.Pool
}

// NewStore 构造 Store。
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// scanRecord 按 id, protocol, endpoint, encrypted_api_key, api_key_last4, position, enabled,
// created_at, updated_at 的列序读一行（各查询的列表都按这个顺序写）。
func scanRecord(row pgx.Row) (Record, error) {
	var r Record
	err := row.Scan(&r.ID, &r.Protocol, &r.Endpoint, &r.EncryptedAPIKey, &r.APIKeyLast4, &r.Position, &r.Enabled, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

// List 按检索顺序列出全部搜索服务。
func (s *Store) List(ctx context.Context) ([]Record, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, protocol, endpoint, encrypted_api_key, api_key_last4, position, enabled, created_at, updated_at
		FROM web_search_service
		ORDER BY position, created_at`)
	if err != nil {
		return nil, fmt.Errorf("list web search services: %w", err)
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("scan web search service: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Get 取一个搜索服务；不存在返回 ErrNotFound。
func (s *Store) Get(ctx context.Context, id string) (Record, error) {
	r, err := scanRecord(s.pool.QueryRow(ctx, `
		SELECT id, protocol, endpoint, encrypted_api_key, api_key_last4, position, enabled, created_at, updated_at
		FROM web_search_service
		WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("get web search service: %w", err)
	}
	return r, nil
}

// Create 新建一个搜索服务，排在最后。
func (s *Store) Create(ctx context.Context, p Params) (Record, error) {
	r, err := scanRecord(s.pool.QueryRow(ctx, `
		INSERT INTO web_search_service (protocol, endpoint, encrypted_api_key, api_key_last4, enabled, position)
		VALUES ($1, $2, COALESCE($3::bytea, ''::bytea), $4, $5,
		        (SELECT COALESCE(MAX(position), 0) + 1 FROM web_search_service))
		RETURNING id, protocol, endpoint, encrypted_api_key, api_key_last4, position, enabled, created_at, updated_at`,
		p.Protocol, p.Endpoint, p.EncryptedAPIKey, p.APIKeyLast4, p.Enabled))
	if err != nil {
		return Record{}, fmt.Errorf("create web search service: %w", err)
	}
	return r, nil
}

// Update 修改一个搜索服务；不存在返回 ErrNotFound。KeepExistingKey 时密文与尾号沿用行上的当前值。
func (s *Store) Update(ctx context.Context, id string, p Params) (Record, error) {
	var keyArg, last4Arg any = p.EncryptedAPIKey, p.APIKeyLast4
	if p.KeepExistingKey {
		keyArg, last4Arg = nil, nil
	} else if p.EncryptedAPIKey == nil {
		keyArg, last4Arg = []byte{}, ""
	}
	r, err := scanRecord(s.pool.QueryRow(ctx, `
		UPDATE web_search_service
		SET protocol = $2, endpoint = $3, enabled = $4,
		    encrypted_api_key = COALESCE($5::bytea, encrypted_api_key),
		    api_key_last4 = COALESCE($6::text, api_key_last4),
		    updated_at = now()
		WHERE id = $1
		RETURNING id, protocol, endpoint, encrypted_api_key, api_key_last4, position, enabled, created_at, updated_at`,
		id, p.Protocol, p.Endpoint, p.Enabled, keyArg, last4Arg))
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("update web search service: %w", err)
	}
	return r, nil
}

// Delete 删除一个搜索服务；不存在返回 ErrNotFound。
func (s *Store) Delete(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM web_search_service WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete web search service: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Reorder 按 ids 的顺序重排检索顺序。ids 必须恰好是全部搜索服务（不多不少、不重复），否则
// ErrOrderMismatch：并发的新建或删除之后，按旧列表排会把新来的那个排到哪里都说不清。
// 核对与重排是同一条语句，看到的是同一份快照。
func (s *Store) Reorder(ctx context.Context, ids []string) error {
	tag, err := s.pool.Exec(ctx, `
		WITH wanted AS (
		    SELECT id, ord FROM unnest($1::uuid[]) WITH ORDINALITY AS o(id, ord)
		), exact AS (
		    SELECT (SELECT count(*) FROM wanted) = (SELECT count(DISTINCT id) FROM wanted)
		       AND (SELECT count(*) FROM wanted) = (SELECT count(*) FROM web_search_service)
		       AND NOT EXISTS (SELECT 1 FROM web_search_service w WHERE w.id NOT IN (SELECT id FROM wanted)) AS ok
		)
		UPDATE web_search_service AS w
		SET position = wanted.ord
		FROM wanted, exact
		WHERE w.id = wanted.id AND exact.ok`, ids)
	if err != nil {
		return fmt.Errorf("reorder web search services: %w", err)
	}
	if int(tag.RowsAffected()) != len(ids) || len(ids) == 0 {
		return ErrOrderMismatch
	}
	return nil
}

// KeyDecrypter 解开密钥密文（*cryptx.Cipher 满足）。
type KeyDecrypter interface {
	Decrypt(sealed []byte) (string, error)
}

// Services 按检索顺序取出启用中的搜索服务并解开密钥，供一轮运行装配检索链。密钥解不开的服务
// 跳过，原因合在 error 里一并交回（其余服务照常可用）。
func (s *Store) Services(ctx context.Context, dec KeyDecrypter) ([]Service, error) {
	recs, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	var (
		out  []Service
		errs []error
	)
	for _, r := range recs {
		if !r.Enabled {
			continue
		}
		svc := Service{ID: r.ID, Protocol: r.Protocol, Endpoint: r.Endpoint, Revision: r.UpdatedAt}
		if r.HasKey() {
			key, err := dec.Decrypt(r.EncryptedAPIKey)
			if err != nil {
				errs = append(errs, fmt.Errorf("搜索服务 %s（%s）的密钥解不开: %w", r.Protocol.Label(), r.ID, err))
				continue
			}
			svc.APIKey = key
		}
		out = append(out, svc)
	}
	return out, errors.Join(errs...)
}

// AnyEnabled 报告有没有启用中的搜索服务（web_search 是否可用的判定口径）。
func (s *Store) AnyEnabled(ctx context.Context) (bool, error) {
	var ok bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM web_search_service WHERE enabled)`).Scan(&ok); err != nil {
		return false, fmt.Errorf("check web search services: %w", err)
	}
	return ok, nil
}
