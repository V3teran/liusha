package approval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/V3teran/liusha/internal/builtinsync"
)

// RuleStore 读写审批规则（表 approval_rule）。运行期读取经三级缓存（configstore），不直连
// 本 Store。
type RuleStore struct {
	pool *pgxpool.Pool
}

// NewRuleStore 构造 RuleStore。
func NewRuleStore(pool *pgxpool.Pool) *RuleStore { return &RuleStore{pool: pool} }

// 各查询的结果列都按 id, seq, code, name, description, body, scenarios, enabled, is_builtin,
// seed_hash, 是否已删除, created_at, updated_at 的顺序（scanRule 按这个顺序读）。
//
// 新建与修改点名的场景必须存在：同一条语句里先锁住这些场景行（FOR UPDATE）再写规则，与场景的
// 删除串行——删除场景在锁住场景行之后核对没有规则引用它。点名的场景少了任何一个，语句不写入、
// 不返回行。
const (
	sqlListRules = `
		SELECT id, seq, code, name, description, body, scenarios, enabled, is_builtin, seed_hash, deleted_at IS NOT NULL, created_at, updated_at
		  FROM approval_rule ORDER BY seq`
	sqlInsertRule = `
		WITH named AS (
			SELECT code FROM scenario WHERE code = ANY($4::text[]) AND deleted_at IS NULL FOR UPDATE
		)
		INSERT INTO approval_rule (name, description, body, scenarios, enabled)
		SELECT $1, $2, $3, $4::text[], $5
		 WHERE $4::text[] IS NULL OR (SELECT count(*) FROM named) = cardinality($4::text[])
		RETURNING id, seq, code, name, description, body, scenarios, enabled, is_builtin, seed_hash, deleted_at IS NOT NULL, created_at, updated_at`
	sqlUpdateRule = `
		WITH named AS (
			SELECT code FROM scenario WHERE code = ANY($5::text[]) AND deleted_at IS NULL FOR UPDATE
		)
		UPDATE approval_rule SET name = $2, description = $3, body = $4, scenarios = $5::text[], enabled = $6, updated_at = now()
		 WHERE id = $1 AND deleted_at IS NULL
		   AND ($5::text[] IS NULL OR (SELECT count(*) FROM named) = cardinality($5::text[]))
		RETURNING id, seq, code, name, description, body, scenarios, enabled, is_builtin, seed_hash, deleted_at IS NOT NULL, created_at, updated_at`
	sqlRuleExists      = `SELECT EXISTS (SELECT 1 FROM approval_rule WHERE id = $1 AND deleted_at IS NULL)`
	sqlMissingScenario = `
		SELECT c FROM unnest($1::text[]) AS c
		 WHERE NOT EXISTS (SELECT 1 FROM scenario WHERE code = c AND deleted_at IS NULL)
		 ORDER BY c`
	// 自建的规则直接删除，出厂的留删除标记（同步据它不补回）；返回被删的各行（审计要记下删的是哪一条）
	sqlDeleteRules = `
		WITH gone AS (DELETE FROM approval_rule WHERE id = ANY($1::uuid[]) AND NOT is_builtin
		              RETURNING id, seq, code, name, description, body, scenarios, enabled, is_builtin, seed_hash, deleted_at IS NOT NULL, created_at, updated_at),
		     marked AS (UPDATE approval_rule SET deleted_at = now(), updated_at = now()
		                 WHERE id = ANY($1::uuid[]) AND is_builtin AND deleted_at IS NULL
		                 RETURNING id, seq, code, name, description, body, scenarios, enabled, is_builtin, seed_hash, deleted_at IS NOT NULL, created_at, updated_at)
		SELECT * FROM gone UNION ALL SELECT * FROM marked ORDER BY seq`
	// 只改启停与要设的不同的行（被删除的不改）；返回改过的各行（审计要记下改的是哪一条）
	sqlSetRulesEnabled = `
		UPDATE approval_rule SET enabled = $2, updated_at = now()
		 WHERE id = ANY($1::uuid[]) AND deleted_at IS NULL AND enabled <> $2
		 RETURNING id, seq, code, name, description, body, scenarios, enabled, is_builtin, seed_hash, deleted_at IS NOT NULL, created_at, updated_at`
	sqlRulesOfScenario = `SELECT name FROM approval_rule WHERE $1 = ANY(scenarios) AND deleted_at IS NULL ORDER BY seq`
)

func scanRule(row pgx.Row) (Rule, error) {
	var r Rule
	var seq int64
	var body string
	var seedHash *string
	if err := row.Scan(&r.ID, &seq, &r.SeedCode, &r.Name, &r.Description, &body, &r.Scenarios, &r.Enabled, &r.Builtin, &seedHash,
		&r.Deleted, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return Rule{}, err
	}
	if err := json.Unmarshal([]byte(body), &r.Triggers); err != nil {
		return Rule{}, fmt.Errorf("规则 %s 的触发条件无法解析: %w", ruleCode(seq), err)
	}
	r.Code = ruleCode(seq)
	if r.Builtin {
		r.Modified = seedHash == nil || *seedHash != builtinsync.Hash(r.Name, r.Description, body)
	}
	return r, nil
}

// triggersBody 把触发条件写成存进 body 列的 JSON 文本。出厂种子与用户的修改都经它写：同样的
// 触发条件写出同样的文本，出厂同步才能据哈希分辨「没改过」。
func triggersBody(ts []Trigger) (string, error) {
	b, err := json.Marshal(ts)
	if err != nil {
		return "", fmt.Errorf("编码触发条件: %w", err)
	}
	return string(b), nil
}

// List 按编号列出全部规则（含停用的与被删除的出厂规则——后者可恢复，运行时不生效）。
func (s *RuleStore) List(ctx context.Context) ([]Rule, error) {
	rows, err := s.pool.Query(ctx, sqlListRules)
	if err != nil {
		return nil, fmt.Errorf("列出审批规则: %w", err)
	}
	defer rows.Close()
	out := []Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, fmt.Errorf("读取审批规则: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Create 新建一条规则（d 须已经 Normalize）。点名的场景不存在返回 ErrInvalid。
func (s *RuleStore) Create(ctx context.Context, d RuleDraft) (Rule, error) {
	body, err := triggersBody(d.Triggers)
	if err != nil {
		return Rule{}, err
	}
	r, err := scanRule(s.pool.QueryRow(ctx, sqlInsertRule, d.Name, d.Description, body, d.Scenarios, d.Enabled))
	if errors.Is(err, pgx.ErrNoRows) {
		return Rule{}, s.missingScenarios(ctx, d.Scenarios)
	}
	if err != nil {
		return Rule{}, fmt.Errorf("新建审批规则: %w", err)
	}
	return r, nil
}

// Update 修改一条规则；不存在返回 ErrRuleNotFound，点名的场景不存在返回 ErrInvalid。
func (s *RuleStore) Update(ctx context.Context, id string, d RuleDraft) (Rule, error) {
	body, err := triggersBody(d.Triggers)
	if err != nil {
		return Rule{}, err
	}
	r, err := scanRule(s.pool.QueryRow(ctx, sqlUpdateRule, id, d.Name, d.Description, body, d.Scenarios, d.Enabled))
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := s.pool.QueryRow(ctx, sqlRuleExists, id).Scan(&exists); err != nil {
			return Rule{}, fmt.Errorf("查询审批规则: %w", err)
		}
		if !exists {
			return Rule{}, ErrRuleNotFound
		}
		return Rule{}, s.missingScenarios(ctx, d.Scenarios)
	}
	if err != nil {
		return Rule{}, fmt.Errorf("修改审批规则: %w", err)
	}
	return r, nil
}

// missingScenarios 给「点名的场景不存在」写出是哪几个。
func (s *RuleStore) missingScenarios(ctx context.Context, codes []string) error {
	rows, err := s.pool.Query(ctx, sqlMissingScenario, codes)
	if err != nil {
		return fmt.Errorf("查询场景: %w", err)
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("读取场景: %w", err)
	}
	return fmt.Errorf("%w：场景 %s 不存在", ErrInvalid, strings.Join(missing, "、"))
}

// Delete 删除一条规则，返回被删的那一条：自建的直接删除，出厂的留删除标记（同步不补回，可恢复）。
// 不存在或已被删除返回 ErrRuleNotFound。已发起的审批保留申请时的规则名称快照。
func (s *RuleStore) Delete(ctx context.Context, id string) (Rule, error) {
	deleted, err := s.DeleteMany(ctx, []string{id})
	if err != nil {
		return Rule{}, err
	}
	if len(deleted) == 0 {
		return Rule{}, ErrRuleNotFound
	}
	return deleted[0], nil
}

// DeleteMany 一次删除多条规则（一条语句），口径同 Delete；返回实际删掉的各条（不存在或已被删除的
// 不计），按编号排。
func (s *RuleStore) DeleteMany(ctx context.Context, ids []string) ([]Rule, error) {
	rows, err := s.pool.Query(ctx, sqlDeleteRules, ids)
	if err != nil {
		return nil, fmt.Errorf("删除审批规则: %w", err)
	}
	defer rows.Close()
	return collectRules(rows)
}

// SetEnabled 一次启用或停用多条规则（一条语句）；返回实际改动的各条，带着改完之后的启停（被删除
// 的、已经是这个状态的不计）。合计上限由调用方按改完之后的样子先核对。
func (s *RuleStore) SetEnabled(ctx context.Context, ids []string, enabled bool) ([]Rule, error) {
	rows, err := s.pool.Query(ctx, sqlSetRulesEnabled, ids, enabled)
	if err != nil {
		return nil, fmt.Errorf("改审批规则的启停: %w", err)
	}
	defer rows.Close()
	return collectRules(rows)
}

// collectRules 把一条语句返回的各行读成规则；没有一行时是空切片。
func collectRules(rows pgx.Rows) ([]Rule, error) {
	out := []Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, fmt.Errorf("读取审批规则: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ruleTable 是出厂规则同步的表描述：触发条件存在 body 列（JSON 文本，见 triggersBody）。出厂规则
// 写入时停用（approval_rule.enabled 缺省 false）：哪些操作要先问人是部署方的取舍，出厂只给出可选的规则。
var ruleTable = builtinsync.Table{Name: "approval_rule"}

// RuleSeed 是一条出厂规则（种子见 internal/builtin）。
type RuleSeed struct {
	Code        string
	Name        string
	Description string
	Triggers    []Trigger
}

func (s RuleSeed) row() (builtinsync.SeedRow, error) {
	body, err := triggersBody(s.Triggers)
	if err != nil {
		return builtinsync.SeedRow{}, err
	}
	return builtinsync.SeedRow{Code: s.Code, Name: s.Name, Description: s.Description, Body: body}, nil
}

// Restore 把被删除的出厂规则 r 恢复成当前出厂内容（与出厂写入时一样停用）。r 不是被删除的出厂规则、或出厂已不再
// 提供它时返回 ErrRuleNotFound。
func (s *RuleStore) Restore(ctx context.Context, r Rule, seeds []RuleSeed) error {
	if !r.Builtin || !r.Deleted || r.SeedCode == nil {
		return ErrRuleNotFound
	}
	for _, seed := range seeds {
		if seed.Code != *r.SeedCode {
			continue
		}
		row, err := seed.row()
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return ruleTable.Restore(ctx, tx, row) })
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRuleNotFound
		}
		return err
	}
	return ErrRuleNotFound
}

// SyncBuiltins 把出厂规则同步进表（见 internal/builtinsync）：用户没改过的跟随新版，改过的不动，
// 删除的不补回。出厂规则写入时停用，之后启停由用户决定。
func (s *RuleStore) SyncBuiltins(ctx context.Context, seeds []RuleSeed) ([]builtinsync.Action, error) {
	rows := make([]builtinsync.SeedRow, len(seeds))
	for i, seed := range seeds {
		row, err := seed.row()
		if err != nil {
			return nil, err
		}
		rows[i] = row
	}
	return builtinsync.Sync(ctx, s.pool, ruleTable, rows, nil)
}

// Querier 是 ReferencingRules 需要的查询能力（场景删除的事务）。
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ReferencingRules 返回引用了场景 code 的规则名称（含停用的）——场景删除前、锁住场景行之后
// 在同一事务里核对。
func ReferencingRules(ctx context.Context, q Querier, code string) ([]string, error) {
	rows, err := q.Query(ctx, sqlRulesOfScenario, code)
	if err != nil {
		return nil, fmt.Errorf("查询引用场景的审批规则: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
