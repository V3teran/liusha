package toolinvocation

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	// SearchContextRunes 是搜索命中处前后各列出多少个字。
	SearchContextRunes = 80
	// SearchMaxHits 是一次搜索至多列出的命中处数。
	SearchMaxHits = 20
)

// OutputSearch 是在一次调用的完整输出里找一个词的结果。
type OutputSearch struct {
	Tool      string // 这次调用的工具名
	ArgsBrief string // 这次调用的参数摘要：内容出自哪里（如一个网址）
	Total     int    // 留存下来的全文共多少字符
	Truncated bool   // 输出超过留存上限，全文不完整
	Hits      []SearchHit
	More      bool // 命中处多于列出的，Hits 只是前面的那些
}

// SearchHit 是命中的一处。位置按字符计，与 Read 的 offset 同一口径。
type SearchHit struct {
	Offset     int    // 命中的第一个字在全文里的位置
	Before     string // 命中处之前的内容，至多 SearchContextRunes 个字
	Match      string // 命中的原文
	After      string // 命中处之后的内容，至多 SearchContextRunes 个字
	MoreBefore bool   // Before 之前还有内容
	MoreAfter  bool   // After 之后还有内容
}

// Search 在一次调用的完整输出里找一个词（按字面、不分大小写），至多 maxHits 处，每处带着它的位置
// 与前后文。调用不存在或不属于这个任务时返回 ErrNotFound。
//
// 全文取回来在这里找：输出越长，一次找全越比逐段读过一遍省。
func (s *Store) Search(ctx context.Context, taskID string, id int64, query string, maxHits int) (OutputSearch, error) {
	re, err := regexp.Compile(`(?i)` + regexp.QuoteMeta(query))
	if err != nil {
		return OutputSearch{}, fmt.Errorf("search tool_invocation %d: %w", id, err)
	}
	if maxHits <= 0 {
		maxHits = SearchMaxHits
	}
	var (
		name    string
		args    []byte
		output  string
		truncat int64
	)
	err = s.pool.QueryRow(ctx, `
		SELECT tool_name, args, output, output_truncated_bytes
		  FROM tool_invocation WHERE id=$1 AND task_id=$2::uuid`, id, taskID).
		Scan(&name, &args, &output, &truncat)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OutputSearch{}, ErrNotFound
		}
		return OutputSearch{}, fmt.Errorf("search tool_invocation %d: %w", id, err)
	}
	found := re.FindAllStringIndex(output, maxHits+1)
	out := OutputSearch{Tool: name, ArgsBrief: ArgsBrief(args), Truncated: truncat > 0}
	if len(found) > maxHits {
		found, out.More = found[:maxHits], true
	}
	// 字节位置换成字符位置：顺着命中处从前往后数，全文只数一遍
	pos, chars := 0, 0
	for _, loc := range found {
		chars += utf8.RuneCountInString(output[pos:loc[0]])
		hit := SearchHit{Offset: chars, Match: output[loc[0]:loc[1]]}
		hit.Before, hit.MoreBefore = runesBefore(output, loc[0], SearchContextRunes)
		hit.After, hit.MoreAfter = runesAfter(output, loc[1], SearchContextRunes)
		out.Hits = append(out.Hits, hit)
		chars += utf8.RuneCountInString(output[loc[0]:loc[1]])
		pos = loc[1]
	}
	out.Total = chars + utf8.RuneCountInString(output[pos:])
	return out, nil
}

// runesBefore 取 end 之前至多 n 个字（不截出半个字），并说明之前是否还有内容。
func runesBefore(s string, end, n int) (string, bool) {
	i, count := end, 0
	for i > 0 && count < n {
		i--
		if utf8.RuneStart(s[i]) {
			count++
		}
	}
	return s[i:end], i > 0
}

// runesAfter 取 start 起至多 n 个字，并说明之后是否还有内容。
func runesAfter(s string, start, n int) (string, bool) {
	i, count := start, 0
	for i < len(s) && count < n {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		count++
	}
	return s[start:i], i < len(s)
}
