// Package workgroup 是工作群讨论的形状与校验。提及是消息的投递地址：被点到的工作成员会被唤起
// 处理这条消息（谁被点到见 mention.go，怎么处理由产品层的路由决定）；引用是为了追溯与阅读，
// 不代替正文。
package workgroup

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
)

var ErrInvalid = errors.New("讨论消息不合法")

// ErrRefInvalid 表示消息引用的工作项写得不对：编号不是合法格式，或一条消息引用得太多。
// 编号指向的东西在不在、属于哪个任务，由探索图核对（explorationgraph.ErrNotWorkItem）。
var ErrRefInvalid = errors.New("引用的工作项不合法")

// ErrNoWorkItems：工作项都在任务上，还没绑定任务的会话没有可引用的东西。
var ErrNoWorkItems = fmt.Errorf("%w：这个会话还没有任务，没有可引用的工作项", ErrRefInvalid)

// MaxRefs 是一条消息最多引用的工作项数：引用与附件一样是随消息携带的东西，上限同一个量级。
const MaxRefs = 10

// Ref 是消息引用的一件工作项在引用那一刻的样子：编号、类别与主文本。标题在引用时取定，
// 节点之后被改、被删都不影响已经发出的消息。客户端只交编号，服务端按任务核对并取定标题，
// 随消息落库的是这一份。
type Ref struct {
	ID    string `json:"node_id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

// NormalizeRefIDs 去掉客户端引用编号的首尾空白和空项，按 UUID 首次出现的顺序去重，
// 返回可直接用于查询的小写带连字符编号，至多 MaxRefs 个。
func NormalizeRefIDs(ids []string) ([]string, error) {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		parsed, err := uuid.Parse(id)
		// Parse 对 38 字节的输入只解析中间 36 字节，另核对两端确实是花括号。
		if err != nil || (len(id) == 38 && uuid.Validate(id) != nil) {
			return nil, fmt.Errorf("%w：编号格式不对", ErrRefInvalid)
		}
		id = parsed.String()
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) > MaxRefs {
		return nil, fmt.Errorf("%w：一条消息至多引用 %d 个工作项", ErrRefInvalid, MaxRefs)
	}
	return out, nil
}

// Discussion 是一条公开讨论的草稿。不接受客户端指定作者或撤回状态。
type Discussion struct {
	Content  string   `json:"content"`
	Mentions []string `json:"mentions"`
	ReplyTo  *int64   `json:"reply_to,omitempty"`
	// RefIDs 是请求里引用的工作项编号（客户端只交编号）；Refs 是服务端按编号取定的引用，
	// 随草稿交给存储层落库。两者分开：请求里交来的只有编号，标题不由客户端说了算。
	RefIDs []string `json:"refs,omitempty"`
	Refs   []Ref    `json:"-"`
}

// Normalize 保留提及与引用的首次出现顺序。会话范围、回复目标与引用是否属于本任务由服务端
// 对着实况核对，这里只管形状。
func (d Discussion) Normalize(members []string) (Discussion, error) {
	d.Content = strings.TrimSpace(d.Content)
	if d.Content == "" || strings.ContainsRune(d.Content, 0) {
		return Discussion{}, fmt.Errorf("%w：正文不能为空或包含空字符", ErrInvalid)
	}
	if d.ReplyTo != nil && *d.ReplyTo <= 0 {
		return Discussion{}, fmt.Errorf("%w：reply_to 必须是正整数", ErrInvalid)
	}
	mentions := []string{}
	for _, name := range d.Mentions {
		if name == "" || !slices.Contains(members, name) {
			return Discussion{}, fmt.Errorf("%w：不能提及非本群成员", ErrInvalid)
		}
		if !slices.Contains(mentions, name) {
			mentions = append(mentions, name)
		}
	}
	d.Mentions = mentions
	refs := []Ref{}
	for _, ref := range d.Refs {
		if ref.ID == "" {
			return Discussion{}, fmt.Errorf("%w：引用的工作项缺少编号", ErrRefInvalid)
		}
		if !slices.ContainsFunc(refs, func(r Ref) bool { return r.ID == ref.ID }) {
			refs = append(refs, ref)
		}
	}
	if len(refs) > MaxRefs {
		return Discussion{}, fmt.Errorf("%w：一条消息至多引用 %d 个工作项", ErrRefInvalid, MaxRefs)
	}
	d.Refs = refs
	d.RefIDs = nil
	return d, nil
}
