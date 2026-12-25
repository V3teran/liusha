// Package corpus 是跨任务长期知识库：持久化、检索与写入。
//
// 检索有两种模式，由是否配置了向量模型服务决定：
//   - 语义：向量近邻与词元两路召回，合并后经重排模型打分，按相关度门槛过滤；
//   - 字面：按词元匹配，以 IDF 加权的查询词覆盖率打分，按覆盖率门槛过滤。
//
// 语义检索运行期出故障时退回字面检索，并在结果里标明（Result.Fallback）。两种模式都宁可
// 返回空，也不拿不相关的条目凑数。
//
// 每条知识归属一个场景（空 = 通用）：任务只看得到本场景与通用的知识。source 记录当前内容的
// 作者——任务沉淀（agent）或人工（expert）；人工内容只能被印证，不被收尾整合改写。
package corpus

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Source 取值：当前内容的作者。
const (
	SourceAgent  = "agent"  // 任务收尾沉淀
	SourceExpert = "expert" // 人工编写：录入、导入，或人工改写过
)

// 条目体量上限。正文上限对齐重排模型单篇文档的有效长度，超出的导入内容按段落切分。
const (
	MaxTitleRunes   = 80
	MaxContentRunes = 1000
)

var (
	// ErrNotFound 表示条目不存在（包装 pgx.ErrNoRows，HTTP 层收敛为 404）。
	ErrNotFound = errors.New("知识条目不存在")
	// ErrDuplicate 表示已有正文相同的条目（errors.As 取 *DuplicateError 拿到已有条目）。
	ErrDuplicate = errors.New("已有正文相同的知识条目")
	// ErrInvalid 表示提交的条目不合法。
	ErrInvalid = errors.New("知识条目不合法")
)

// Entry 是一条知识。
type Entry struct {
	ID       string
	Seq      int64 // 永久编号的数字部分（见 Code）
	Title    string
	Content  string
	Scenario *string // 所属场景标识；nil = 通用
	Source   string
	// Indexed 表示已有当前向量模型算的向量（语义召回可见）；没有的（向量化失败、换了向量模型）
	// 由 IndexPending 补齐。由 Service 按当前向量模型标出（见 indexedIn）。
	Indexed bool
	// Confirmations 是印证过它的任务数。
	Confirmations int
	// Adoptions 是采用回执的计数（只数已了结的：做成 / 没做成；还没了结的不计）。
	Adoptions AdoptionStats
	CreatedAt time.Time
	UpdatedAt time.Time

	// vectorModel 是算出它向量的模型（空 = 没有向量）。不同模型的向量不在一个空间里，
	// 只有当前向量模型算的才算建好了索引。
	vectorModel string
}

// Code 是条目的永久编号（K<seq>）：建立时分配、不复用，与审批规则的 H、通用约束的 C 同一做法。
// 检索结果按它引用，规划者在动作上写下用到了哪几条知识。
func (e Entry) Code() string { return "K" + strconv.FormatInt(e.Seq, 10) }

// ParseCode 解析知识的永久编号（不分大小写、忽略首尾空白），返回它的数字部分。
func ParseCode(code string) (int64, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if !strings.HasPrefix(code, "K") {
		return 0, fmt.Errorf("%w：不是知识的编号（K…）", ErrInvalid)
	}
	n, err := strconv.ParseInt(code[1:], 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%w：不是知识的编号（K…）", ErrInvalid)
	}
	return n, nil
}

// AdoptionStats 是一条知识被采用的次数，按结局分。
type AdoptionStats struct {
	Succeeded int // 做成：照它做的动作做完且有产出
	Failed    int // 没做成：照它做的动作失败、被否决，或做完却没有任何产出
}

// AdoptionOutcome 是一次采用的结局：照着这条知识做的动作后来做没做成。
type AdoptionOutcome string

const (
	// AdoptionUnresolved 是没有可判的结局：动作还在途或被交回重做（任务还在进行，以后会落定），
	// 或者这条知识根本没被检验——动作被人否决、被收回后没再排上。动作状态只供展示，不能把未结算当成失败。
	AdoptionUnresolved AdoptionOutcome = "unresolved"
	AdoptionSucceeded  AdoptionOutcome = "succeeded"
	AdoptionFailed     AdoptionOutcome = "failed"
)

// CitationSnapshot 仅保留规划者检索时收到的版本，供人工回看。
type CitationSnapshot struct {
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	Source    string    `json:"source"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Citation 是动作对原条目的引用。旧回执没有记录原编号与版本，二者都为空。
type Citation struct {
	Code      *string           `json:"code"`
	AdoptedAt time.Time         `json:"adopted_at"`
	Snapshot  *CitationSnapshot `json:"snapshot"`
}

// Adoption 是一次采用：哪个任务的哪个动作用到了哪条知识，结局如何。
type Adoption struct {
	EntryID      string
	EntrySeq     int64  // 知识的永久编号的数字部分
	EntryTitle   string // 知识的标题
	TaskID       string
	TaskGoal     string
	TaskStatus   string // 任务的状态（active / completed / aborted）；任务已删除时为空
	ActionID     string
	ActionStatus string     // 动作的状态（open / running / completed / failed / rejected …）；动作已删除时为空
	Instruction  string     // 采用它的动作的指令
	Citations    []Citation // 仅人工详情加载；多个条目合并后仍逐条保留
	Outcome      AdoptionOutcome
	AdoptedAt    time.Time
	SettledAt    *time.Time // 结局落定的时刻；还没了结的为 nil
}

// EntryCode 是被采用的那条知识的永久编号（K…）。
func (a Adoption) EntryCode() string { return Entry{Seq: a.EntrySeq}.Code() }

// Text 是条目参与向量化与重排的文本：标题 + 正文（与词元生成列 corpus_terms(title || ' ' || content) 同一范围）。
func (e Entry) Text() string { return Text(e.Title, e.Content) }

// Text 拼出标题与正文的检索文本。
func Text(title, content string) string { return title + "\n" + content }

// Confirmation 是一次印证：哪个任务、何时。
type Confirmation struct {
	TaskID      string
	TaskGoal    string
	ConfirmedAt time.Time
}

// Draft 是待写入的新条目。
type Draft struct {
	Title    string
	Content  string
	Scenario *string
	Source   string
}

// Normalize 去掉首尾空白并校验，返回规范化后的草稿。
func (d Draft) Normalize() (Draft, error) {
	d.Title = strings.TrimSpace(d.Title)
	d.Content = strings.TrimSpace(d.Content)
	if d.Scenario != nil && strings.TrimSpace(*d.Scenario) == "" {
		d.Scenario = nil
	}
	if err := validate(d.Title, d.Content); err != nil {
		return Draft{}, err
	}
	if d.Source != SourceAgent && d.Source != SourceExpert {
		return Draft{}, fmt.Errorf("%w：来源 %q 不合法", ErrInvalid, d.Source)
	}
	return d, nil
}

func validate(title, content string) error {
	switch {
	case title == "":
		return fmt.Errorf("%w：标题不能为空", ErrInvalid)
	case utf8.RuneCountInString(title) > MaxTitleRunes:
		return fmt.Errorf("%w：标题不超过 %d 字", ErrInvalid, MaxTitleRunes)
	case content == "":
		return fmt.Errorf("%w：正文不能为空", ErrInvalid)
	case utf8.RuneCountInString(content) > MaxContentRunes:
		return fmt.Errorf("%w：正文不超过 %d 字", ErrInvalid, MaxContentRunes)
	}
	return nil
}

// contentHash 是正文去重键（去掉首尾空白后的 SHA-256）。
func contentHash(content string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return hex.EncodeToString(sum[:])
}

// DuplicateError 是写入撞上已有正文时的错误，带出已有条目的 ID。
type DuplicateError struct{ ExistingID string }

func (e *DuplicateError) Error() string { return ErrDuplicate.Error() }

// Unwrap 让 errors.Is(err, ErrDuplicate) 成立。
func (e *DuplicateError) Unwrap() error { return ErrDuplicate }
