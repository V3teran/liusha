package approval

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"
)

// Subject 是审批审的东西。
type Subject string

const (
	// SubjectAction：执行前申请，审的是执行者要执行的那一个工具调用；批准后系统原样执行它，
	// 执行者从断点继续。
	SubjectAction Subject = "action"
	// SubjectClaim：假设的复现配方含有规则所指的操作，审的是配方——复现验证会按它执行其中的
	// 操作，可能不止一次。执行者上报时申请，执行者没申请的由评估者在复现之前补上。
	SubjectClaim Subject = "claim"
)

// Requester 是发起申请的智能体。
type Requester string

const (
	// RequestedByExecutor：执行者在写下具体操作时申请（执行前的调用，或它上报的假设）。
	RequestedByExecutor Requester = "executor"
	// RequestedByEvaluator：评估者在复现之前核对配方，发现含规则所指的操作而执行者没有申请，
	// 替这条假设补上申请——只审假设，人批准之前不复现。
	RequestedByEvaluator Requester = "evaluator"
)

// Status 是审批的状态。
type Status string

const (
	StatusPending   Status = "pending"   // 待批准
	StatusApproved  Status = "approved"  // 已批准
	StatusRejected  Status = "rejected"  // 已驳回
	StatusWithdrawn Status = "withdrawn" // 已收回：节点不再等批准（目标调整、方向关闭、任务结束……）
)

// Call 是一个工具调用：工具名与参数原样。批准的就是它，批准后系统执行的也是它。
type Call struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

// Equal 报告两个调用是不是同一次调用：工具名相同，参数按 JSON 的意思相同（与键的先后、空白
// 无关；参数不是合法 JSON 时按原文比）。
func (c *Call) Equal(other *Call) bool {
	if c == nil || other == nil {
		return false
	}
	if c.Tool != other.Tool {
		return false
	}
	var a, b any
	if json.Unmarshal(c.Arguments, &a) != nil || json.Unmarshal(other.Arguments, &b) != nil {
		return string(c.Arguments) == string(other.Arguments)
	}
	return reflect.DeepEqual(a, b)
}

// Request 是一次审批申请。
type Request struct {
	ID            string     `json:"id"`
	TaskID        string     `json:"task_id"`
	NodeID        string     `json:"node_id"`
	Subject       Subject    `json:"subject"`
	RequestedBy   Requester  `json:"requested_by"`
	RuleCode      string     `json:"rule_code"`
	RuleName      string     `json:"rule_name"`
	RuleCondition string     `json:"rule_condition"`
	Reason        string     `json:"reason"`
	Call          *Call      `json:"call,omitempty"`
	Status        Status     `json:"status"`
	Note          string     `json:"note"`
	DecidedBy     *string    `json:"decided_by,omitempty"`
	DecidedAt     *time.Time `json:"decided_at,omitempty"`
	ResumedAt     *time.Time `json:"resumed_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// Draft 是智能体发起的一次申请（规则已经校验）。
type Draft struct {
	Rule   Rule
	Reason string
	// Call 与 Checkpoint 只属于执行前的申请（SubjectAction）：要执行的调用，与挂起时运行时
	// 交出的检查点（批准后执行者据此从断点继续）。
	Call       *Call
	Checkpoint json.RawMessage
}

// 长度上限：申请理由与人的批注都是给人看的短文。
const (
	MaxReasonRunes = 1000
	MaxNoteRunes   = 1000
)

// 审批的错误。
var (
	// ErrNotFound 标记审批不存在（接口层映射为 404）。
	ErrNotFound = errors.New("审批不存在")
	// ErrSettled 标记审批已经不在待处理状态：已被决定，或节点已不在等批准（已收回）——接口层
	// 映射为 409。
	ErrSettled = errors.New("审批已处理或已收回")
	// ErrNoteRequired 标记驳回没写理由：规划者据此避开等效的做法，理由不可省（接口层映射为 400）。
	ErrNoteRequired = errors.New("驳回要写明理由")
	// ErrRequest 标记一次申请不成立（规则不存在、不适用、调用不合法……）：原因交还给发起的
	// 智能体，由它改正或不再申请。
	ErrRequest = errors.New("申请不成立")
)

// Cite 按规则编号在适用的规则里找到被引用的那条，并校验申请理由。规则不存在、已停用或不
// 适用于本任务时返回 ErrRequest，原因里列出能引用的规则——没有规则就没有审批。
func Cite(applicable []Rule, code, reason string) (Rule, string, error) {
	reason = strings.TrimSpace(reason)
	r, ok := Find(applicable, code)
	if !ok {
		if len(applicable) == 0 {
			return Rule{}, "", fmt.Errorf("%w：本任务没有审批规则，不需要申请批准，直接执行", ErrRequest)
		}
		codes := make([]string, 0, len(applicable))
		for _, a := range applicable {
			codes = append(codes, a.Code)
		}
		return Rule{}, "", fmt.Errorf("%w：%q 不是本任务的审批规则（可引用的：%s）；不属于任何规则的操作不需要申请，直接执行",
			ErrRequest, strings.TrimSpace(code), strings.Join(codes, "、"))
	}
	switch {
	case reason == "":
		return Rule{}, "", fmt.Errorf("%w：要写明为什么这一步属于规则 %s、为什么要做", ErrRequest, r.Code)
	case utf8.RuneCountInString(reason) > MaxReasonRunes:
		return Rule{}, "", fmt.Errorf("%w：理由至多 %d 字", ErrRequest, MaxReasonRunes)
	}
	return r, reason, nil
}

// NormalizeNote 校验人的批注（可空）。
func NormalizeNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > MaxNoteRunes {
		return "", fmt.Errorf("%w：批注至多 %d 字", ErrInvalid, MaxNoteRunes)
	}
	return note, nil
}
