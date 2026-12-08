package toolinvocation

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/textx"
)

// OutputSearch 是在一次调用的完整输出里找一个词的结果。
type OutputSearch struct {
	Tool      string // 这次调用的工具名
	ArgsBrief string // 这次调用的参数摘要：内容出自哪里（如一个网址）
	Total     int    // 留存下来的全文共多少字符
	Truncated bool   // 输出超过留存上限，全文不完整
	Hits      []textx.Hit
	More      bool // 命中处多于列出的，Hits 只是前面的那些
}

// Search 在一次调用的完整输出里找一个词（按字面、不分大小写，见 textx.Find），至多 maxHits 处，
// 每处带前后各至多 around 个字。调用不存在或不在 scope 内时返回 ErrNotFound。
//
// 全文取回来在这里找：输出越长，一次找全越比逐段读过一遍省。
func (s *Store) Search(ctx context.Context, scope Scope, id int64, query string, maxHits, around int) (OutputSearch, error) {
	var (
		name    string
		args    []byte
		output  string
		truncat int64
	)
	err := s.pool.QueryRow(ctx, `
		SELECT i.tool_name, i.args, o.content, i.output_truncated_bytes
		  FROM tool_invocation i JOIN tool_output o ON o.digest = i.output_digest
		 WHERE i.id=$1 AND i.task_id=$2::uuid AND ($3::text[] IS NULL OR i.tool_name = ANY($3))`,
		id, scope.TaskID, scope.Tools).
		Scan(&name, &args, &output, &truncat)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OutputSearch{}, ErrNotFound
		}
		return OutputSearch{}, fmt.Errorf("search tool_invocation %d: %w", id, err)
	}
	hits, more := textx.Find(output, query, maxHits, around)
	return OutputSearch{
		Tool: name, ArgsBrief: ArgsBrief(args), Total: utf8.RuneCountInString(output), Truncated: truncat > 0,
		Hits: hits, More: more,
	}, nil
}
