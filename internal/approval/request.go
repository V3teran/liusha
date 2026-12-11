package approval

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/V3teran/liusha/internal/registry"
)

// Requester 是审批的申请方：谁的调用被拦下，审批就记在谁名下，也建在谁的节点上——执行者的
// 建在它正在做的动作上，评估者的建在它正在验证的假设上。两者被拦下的方式完全相同（见 Assess）。
type Requester string

const (
	RequestedByExecutor  Requester = "executor"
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

// Call 是一个工具调用：工具名与参数原样。被拦下的是它，批准后系统原样执行的也是它。
type Call struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

// Request 是一次审批：一次调用被拦下，等人决定。
type Request struct {
	ID          string    `json:"id"`
	TaskID      string    `json:"task_id"`
	NodeID      string    `json:"node_id"`
	RequestedBy Requester `json:"requested_by"`
	RuleCode    string    `json:"rule_code"`
	RuleName    string    `json:"rule_name"`
	// Reason 写明是哪条规则的哪条触发条件拦下的（系统生成）。
	Reason string `json:"reason"`
	// Call 是被拦下的调用：批准后系统原样执行它。
	Call Call `json:"call"`
	// Operations 是这次调用里比中规则的操作：人决定的就是它们，决定在本任务里对同样的操作作数。
	Operations []registry.Operation `json:"operations"`
	Status     Status               `json:"status"`
	Note       string               `json:"note"`
	// VetoAction 记下人驳回执行者的这次申请时连动作一起否决了：动作的其余部分不再做，执行者认领后
	// 只把已经查明的事实交回来（见 executor）。只在已驳回的审批上有意义。
	VetoAction bool       `json:"veto_action"`
	DecidedBy  *string    `json:"decided_by,omitempty"`
	DecidedAt  *time.Time `json:"decided_at,omitempty"`
	// ResumedAt 是被拦下的运行取走决定、从断点继续的时刻：每个决定至多续跑一次。
	ResumedAt *time.Time `json:"resumed_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// Decided 报告审批是否已由人决定（批准或驳回）。
func (r Request) Decided() bool {
	return r.Status == StatusApproved || r.Status == StatusRejected
}

// Decision 是人对一次审批的决定。
type Decision struct {
	Approve bool
	By      string // 决定人
	Note    string // 批准时的批注（可空）；驳回时的理由（必填，调用方校验）
	// VetoAction：人驳回执行者的这次申请时连动作一起否决——动作的其余部分不再做，执行者认领后
	// 只交回已经查明的事实，动作以被人否决收尾（见 executor）。只有驳回执行者的申请可以这样
	// （Validate：ErrVetoNotAllowed）；假设的申请驳回后本来就落为无定论。
	VetoAction bool
}

// Validate 核对决定用在这份审批上是否成立：连动作一起否决只对驳回执行者的申请成立。
func (d Decision) Validate(r Request) error {
	if d.VetoAction && (d.Approve || r.RequestedBy != RequestedByExecutor) {
		return ErrVetoNotAllowed
	}
	return nil
}

// Covers 报告这次审批决定的操作里有没有 op。
func (r Request) Covers(op registry.Operation) bool {
	for _, o := range r.Operations {
		if o.Equal(op) {
			return true
		}
	}
	return false
}

// Suspension 是一次调用被拦下时，工具链上的拦截交给被拦下的一方的内容：比中的规则、理由、
// 调用本身与比中规则的操作。它据此建审批、存下检查点。
type Suspension struct {
	Rule       Rule                 `json:"rule"`
	Reason     string               `json:"reason"`
	Call       Call                 `json:"call"`
	Operations []registry.Operation `json:"operations"`
}

// Draft 是一次申请：被拦下的内容，连同挂起时运行时交出的检查点（批准后据它从断点继续；还没开始
// 运行就被拦下的没有检查点，批准后从头开始）。
type Draft struct {
	Suspension
	Checkpoint json.RawMessage
}

// 长度上限：人的批注是给人与智能体看的短文。
const MaxNoteRunes = 1000

// 审批的错误。
var (
	// ErrNotFound 标记审批不存在（接口层映射为 404）。
	ErrNotFound = errors.New("审批不存在")
	// ErrSettled 标记审批已经不在待批准：已被决定，或节点已不在等批准（已收回）——接口层
	// 映射为 409。
	ErrSettled = errors.New("审批已处理或已收回")
	// ErrNoteRequired 标记驳回没写理由：理由是人对智能体的指示，没有它智能体只知道这一调用不能做、
	// 不知道接下来怎么做（接口层映射为 400）。
	ErrNoteRequired = errors.New("驳回要写明理由")
	// ErrVetoNotAllowed 标记连动作一起否决用在了不适用的审批上：只有驳回执行者的申请可以，假设的
	// 申请驳回后本来就落为无定论（接口层映射为 400）。
	ErrVetoNotAllowed = errors.New("只有驳回执行者的申请时才能连动作一起否决")
)

// NormalizeNote 校验人的批注（可空）。
func NormalizeNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > MaxNoteRunes {
		return "", fmt.Errorf("%w：批注至多 %d 字", ErrInvalid, MaxNoteRunes)
	}
	return note, nil
}
