package llmconfig

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/V3teran/liusha/internal/db"
	fwllm "github.com/V3teran/liusha/internal/framework/llm"
)

// Store 封装 llm_provider / llm_pool_member 两表的持久化操作。
// 运行期消费不直连本包，走 internal/llmstore（多级缓存 + 跨进程失效）。
type Store struct {
	pool *pgxpool.Pool
}

// NewStore 用 pgxpool 构造 Store。
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// provColsSelect 是 provider 所有 SELECT/RETURNING 的统一列序，与 scanProvider 一一对应。
const provColsSelect = "code, type, base_url, default_model, encrypted_api_key, api_key_last4, auth_scheme, output_limit_param, max_tokens, supports_tools, supports_vision, context_window, display_name, description, sort_order, enabled, reasoning_effort, concurrency, created_at, updated_at"

// ── provider CRUD ─────────────────────────────────────────────────────

// CreateProvider 插入一行 provider，返回回读完整行。
func (s *Store) CreateProvider(ctx context.Context, p ProviderParams) (Provider, error) {
	p.Normalize()
	if err := p.Validate(); err != nil {
		return Provider{}, err
	}
	row := s.pool.QueryRow(ctx, `
		INSERT INTO llm_provider (code, type, base_url, default_model, encrypted_api_key, api_key_last4, max_tokens, supports_tools, supports_vision, context_window, display_name, description, sort_order, enabled, reasoning_effort, auth_scheme, output_limit_param, concurrency)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		RETURNING `+provColsSelect,
		p.Code, p.Type, p.BaseURL, p.DefaultModel, p.EncryptedAPIKey, nullableText(p.APIKeyLast4),
		p.MaxTokens, p.SupportsTools, p.SupportsVision, p.ContextWindow, p.DisplayName, p.Description, p.SortOrder, p.Enabled, p.ReasoningEffort,
		p.AuthScheme, p.OutputLimitParam, p.Concurrency)
	var pr Provider
	if err := scanProvider(row, &pr); err != nil {
		if conflict := uniqueViolation(err, p); conflict != nil {
			return Provider{}, conflict
		}
		return Provider{}, fmt.Errorf("create provider %q: %w", p.Code, err)
	}
	return pr, nil
}

// uniqueViolation 把唯一约束冲突翻译为面向操作者的 ErrConflict：显示名称重名，或 code 已存在；
// 其余错误返回 nil。
func uniqueViolation(err error, p ProviderParams) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return nil
	}
	if pgErr.ConstraintName == displayNameUniqueIndex {
		return conflictf("显示名称 %q 已被其他 provider 使用", p.DisplayName)
	}
	return conflictf("provider %q 已存在", p.Code)
}

// displayNameUniqueIndex 是显示名称不区分大小写唯一的索引名（迁移 0204）。
const displayNameUniqueIndex = "uq_llm_provider_display_name"

// UpdateProvider 按 code 全量更新一行 provider（code 是稳定引用标识，不可改）；
// 行不存在时包装 pgx.ErrNoRows。
// KeepExistingKey=true 时 SET 子句用 COALESCE 跳过 encrypted_api_key 列——前端编辑表单
// 不重新填密钥即保留原密文，不会被本次更新误清空。
func (s *Store) UpdateProvider(ctx context.Context, p ProviderParams) (Provider, error) {
	p.Normalize()
	if err := p.Validate(); err != nil {
		return Provider{}, err
	}
	keyExpr := "$5"   // encrypted_api_key
	last4Expr := "$6" // api_key_last4（与密钥列成对：改则一起改，保留则一起 COALESCE）
	if p.KeepExistingKey {
		keyExpr = "COALESCE($5, encrypted_api_key)" // $5=NULL 时保留原密文
		last4Expr = "COALESCE($6, api_key_last4)"   // $6=NULL 时保留原尾号
	}
	row := s.pool.QueryRow(ctx, `
		UPDATE llm_provider
		SET type=$2, base_url=$3, default_model=$4, encrypted_api_key=`+keyExpr+`, api_key_last4=`+last4Expr+`, max_tokens=$7,
		    supports_tools=$8, supports_vision=$9, context_window=$10, display_name=$11, description=$12, sort_order=$13, enabled=$14, reasoning_effort=$15,
		    auth_scheme=$16, output_limit_param=$17, concurrency=$18, updated_at=now()
		WHERE code=$1
		RETURNING `+provColsSelect,
		p.Code, p.Type, p.BaseURL, p.DefaultModel, p.EncryptedAPIKey, nullableText(p.APIKeyLast4),
		p.MaxTokens, p.SupportsTools, p.SupportsVision, p.ContextWindow, p.DisplayName, p.Description, p.SortOrder, p.Enabled, p.ReasoningEffort,
		p.AuthScheme, p.OutputLimitParam, p.Concurrency)
	var pr Provider
	if err := scanProvider(row, &pr); err != nil {
		if conflict := uniqueViolation(err, p); conflict != nil {
			return Provider{}, conflict
		}
		return Provider{}, fmt.Errorf("update provider %q: %w", p.Code, err)
	}
	return pr, nil
}

// nullableText 把空串转 nil：尾号与密文成对，KeepExistingKey 时 NULL 经 COALESCE 保留原值。
func nullableText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// DeleteProvider 按 code 删 provider，返回被删的那一行——行已经不在了，操作审计靠它说清删的是
// 哪一个（接口层只取名称、地址这类非密钥字段）。被模型池 FK 引用（ON DELETE RESTRICT）时撞约束，
// 错误透传。给助手选了这一行的会话回到跟随缺省：模型那一列由外键置空，另选的思考深度一并清掉
// （选择是冲着这个模型做的），两步在同一事务里——删不成时会话上的选择原样留着。
func (s *Store) DeleteProvider(ctx context.Context, code string) (Provider, error) {
	var pr Provider
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE conversation SET assistant_reasoning_effort=NULL WHERE assistant_model=$1`, code); err != nil {
			return fmt.Errorf("clear assistant model choice: %w", err)
		}
		row := tx.QueryRow(ctx, "DELETE FROM llm_provider WHERE code=$1 RETURNING "+provColsSelect, code)
		if err := scanProvider(row, &pr); err != nil {
			return fmt.Errorf("delete provider %q: %w", code, err)
		}
		return nil
	})
	if err != nil {
		return Provider{}, err
	}
	return pr, nil
}

// GetProvider 按 key 读一行 provider（运行期热路径 + admin :key）。
func (s *Store) GetProvider(ctx context.Context, code string) (Provider, error) {
	row := s.pool.QueryRow(ctx, "SELECT "+provColsSelect+" FROM llm_provider WHERE code=$1", code)
	var pr Provider
	if err := scanProvider(row, &pr); err != nil {
		return Provider{}, fmt.Errorf("get provider %q: %w", code, err)
	}
	return pr, nil
}

// ListProviders 按 sort_order,key 列出全部 provider；onlyEnabled 时过滤 enabled=false。
func (s *Store) ListProviders(ctx context.Context, onlyEnabled bool) ([]Provider, error) {
	q := "SELECT " + provColsSelect + " FROM llm_provider"
	if onlyEnabled {
		q += " WHERE enabled=true"
	}
	q += " ORDER BY sort_order ASC, code ASC"
	rows, err := s.pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list providers: %w", err)
	}
	defer rows.Close()
	var out []Provider
	for rows.Next() {
		var pr Provider
		if err := scanProvider(rows, &pr); err != nil {
			return nil, fmt.Errorf("scan provider: %w", err)
		}
		out = append(out, pr)
	}
	return out, rows.Err()
}

// ── 模型池（角色 → 有序成员）──────────────────────────────────────────

// ListPoolMembers 列出全部池成员，按角色、顺位、provider code 升序（运行期快照与池页面共用）。
func (s *Store) ListPoolMembers(ctx context.Context) ([]PoolMember, error) {
	return s.poolMembers(ctx, "")
}

// SetPool 用一个角色的完整成员表替换它的池：删旧插新在同一个事务里，要么整份生效要么都不改。
// 空成员表即清空该角色的池（运行期落缺省池）。成员表的校验在这里做（HTTP 写入与脚本调用同一
// 口径），见 validatePoolMembers。
func (s *Store) SetPool(ctx context.Context, role string, members []PoolMemberParams) ([]PoolMember, error) {
	if !fwllm.CallRole(role).Valid() {
		return nil, invalidf("非法角色 %q（应为 %s 或 default）", role, roleNames())
	}
	if err := validatePoolMembers(members); err != nil {
		return nil, err
	}
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM llm_pool_member WHERE role=$1", role); err != nil {
			return err
		}
		for _, m := range members {
			if _, err := tx.Exec(
				ctx, "INSERT INTO llm_pool_member (role, provider_code, tier) VALUES ($1,$2,$3)",
				role, m.ProviderCode, m.Tier); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("set pool %q: %w", role, err)
	}
	return s.poolMembers(ctx, role)
}

// validatePoolMembers 核对一份成员表能不能成为一个角色的池：同一角色里一个 provider 只出现一次；
// 顺位从 1 起连续。顺位是完整的次序——取模型只看谁顺位小，中间的空档没有含义，却会在池页面上
// 多出一个配不了的「顺位」：移走一名成员后，后面的要往前补上再交上来。
func validatePoolMembers(members []PoolMemberParams) error {
	seen := make(map[string]bool, len(members))
	tiers := make([]int, 0, len(members))
	for _, m := range members {
		if seen[m.ProviderCode] {
			return invalidf("provider %q 在同一个池里出现了两次", m.ProviderCode)
		}
		seen[m.ProviderCode] = true
		tiers = append(tiers, m.Tier)
	}
	slices.Sort(tiers)
	tiers = slices.Compact(tiers)
	for i, tier := range tiers {
		if tier != i+1 {
			return invalidf("顺位须从 1 起连续，得到 %v", tiers)
		}
	}
	return nil
}

// ClearPool 清空一个角色的池（此后该角色落缺省池），返回被清掉的成员。幂等：池本来为空也成功，
// 此时返回空——什么都没清掉，操作审计据此不记。
func (s *Store) ClearPool(ctx context.Context, role string) ([]PoolMember, error) {
	rows, err := s.pool.Query(ctx, `
		DELETE FROM llm_pool_member WHERE role=$1
		RETURNING role, provider_code, tier, created_at, updated_at`, role)
	if err != nil {
		return nil, fmt.Errorf("clear pool %q: %w", role, err)
	}
	defer rows.Close()
	var out []PoolMember
	for rows.Next() {
		var m PoolMember
		if err := rows.Scan(&m.Role, &m.ProviderCode, &m.Tier, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, fmt.Errorf("clear pool %q: %w", role, err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// poolMembers 读池成员；role 为空时读全部。
func (s *Store) poolMembers(ctx context.Context, role string) ([]PoolMember, error) {
	q := `SELECT role, provider_code, tier, created_at, updated_at FROM llm_pool_member`
	var args []any
	if role != "" {
		q += ` WHERE role=$1`
		args = append(args, role)
	}
	q += ` ORDER BY role ASC, tier ASC, provider_code ASC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("read pool members: %w", err)
	}
	defer rows.Close()
	var out []PoolMember
	for rows.Next() {
		var m PoolMember
		if err := rows.Scan(&m.Role, &m.ProviderCode, &m.Tier, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan pool member: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// roleNames 是角色词表的一行展示（校验提示用）。
func roleNames() string {
	names := make([]string, 0, len(fwllm.CallRoles))
	for _, r := range fwllm.CallRoles {
		names = append(names, string(r))
	}
	return strings.Join(names, " / ")
}

// ── scan ──────────────────────────────────────────────────────────────

// scanProvider 是 provColsSelect 列序的统一反序列化点。
// api_key_last4 列可空，经 sql.NullString 中转，NULL 时留空串。
func scanProvider(r db.RowScanner, p *Provider) error {
	var apiKeyLast4 sql.NullString
	var displayName sql.NullString
	if err := r.Scan(&p.Code, &p.Type, &p.BaseURL, &p.DefaultModel, &p.EncryptedAPIKey, &apiKeyLast4,
		&p.AuthScheme, &p.OutputLimitParam, &p.MaxTokens, &p.SupportsTools, &p.SupportsVision, &p.ContextWindow, &displayName,
		&p.Description, &p.SortOrder, &p.Enabled, &p.ReasoningEffort, &p.Concurrency, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return err
	}
	p.APIKeyLast4 = apiKeyLast4.String
	p.DisplayName = displayName.String
	return nil
}
