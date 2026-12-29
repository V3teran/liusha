// Package attachment 管理会话附件：上传落位、暂存、下发任务时搬进任务所属沙盒的工作区。
//
// 附件生命周期与渗透主流程对齐（先传字典/目标清单 → 再一句话下发扫描）：
//   - 会话已绑任务 → 文件直落任务所属沙盒的 <assignment>/<task>/inbox/（agent 经 prompt 里的
//     绝对路径可读）；
//   - 会话未绑任务（含会话尚未创建的 pending 态）→ 暂存在 api 本机（树里显示为 .staging/，文件面
//     不展示、不进沙盒）：任务还没建，不属于任何一台沙盒；任务建立的那一刻整批搬进它所属沙盒的 inbox；
//   - 从未随消息下发的暂存件随会话删除清理（pending 态另有超期清扫兜底）。
//
// 引用防伪造：前端提交的 Ref 只当作提示，路径必须落在该会话的合法根
// （inbox / 自身暂存区 / pending 区）内且真实存在，Name/Size 一律以实况为准——
// 客户端声明不进事实链。
package attachment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/taskfiles"
	"github.com/V3teran/liusha/internal/workspace"
)

// MaxInlineBytes 是单附件可内联进对话 prompt 的内容上限（助手回答里
// 直接引用小文本）。助手回答对整条用户消息另有 32000 rune 的上下文钳制：
// 24 KiB 留出 brief、清单框架与多字节膨胀的余量，满载内联不再顶掉尾部。
// 超限或二进制只给占位说明，下发扫描后 agent 从工作区读。
const MaxInlineBytes = 24 << 10 // 24 KiB

// ErrRefExpired 报告引用落在合法根内但文件已不存在（最常见：pending 暂存
// 超期被清扫后旧草稿才发送）。与 ErrInvalidRef（伪造/越权路径）分开——
// 前者是人话可恢复操作（重新上传），后者是安全事件须保留原始路径供排查。
var ErrRefExpired = errors.New("附件已过期或不存在，请重新上传")

// Ref 是一条附件引用：随消息 metadata 落库、随指令注入 prompt 的最小描述。
// Path 是文件树里的相对斜杠路径（暂存的以 .staging/ 开头，落位后是任务的 inbox 路径）。
type Ref struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Path string `json:"path"`
}

// Sandboxes 是附件包要用的沙盒池能力（*sandbox.Pool 满足）：按名字取任务文件接口与工作区根。
type Sandboxes interface {
	Files(name string) (sandbox.Files, error)
	WorkspaceDir(ctx context.Context, name string) (string, error)
}

// Store 是附件操作的入口：暂存在 api 本机（staging），落位后的文件在任务所属沙盒上。
type Store struct {
	staging   *workspace.Store
	sandboxes Sandboxes
}

// NewStore 构造附件 Store：staging 是 api 本机的暂存目录。
func NewStore(staging *workspace.Store, sandboxes Sandboxes) *Store {
	return &Store{staging: staging, sandboxes: sandboxes}
}

// ErrInvalidRef 报告附件引用非法：路径不在合法根内、不存在或不是普通文件。
var ErrInvalidRef = errors.New("附件引用非法")

// sanitizeName 把客户端文件名收敛为安全的单段路径：剥目录成分、控制字符、
// 前后空白；空/全剥光时回退 attachment。字符白名单不做——中文/空格文件名
// 是真实需求（与 workspace.isSafeSegment 同口径）。
func sanitizeName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Trim(name, " \t.")
	var b strings.Builder
	for _, r := range name {
		if r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	name = strings.TrimSpace(b.String())
	if name == "" {
		return "attachment"
	}
	return name
}

// inboxRel 是任务附件目录的相对路径（assignment/task 两级 + inbox，与沙盒自建的 out/state 同层）。
func inboxRel(assignmentID, taskID string) string {
	return path.Join(assignmentID, taskID, "inbox")
}

// convStagingRel 是会话暂存目录在树里的路径。
func convStagingRel(conversationID string) string {
	return path.Join(taskfiles.StagingTop, "conv", conversationID)
}

// pendingStagingRel 是「会话尚未创建」上传的暂存目录在树里的路径（随机目录名由调用方
// 生成并随响应返回，发送消息时凭 Ref.Path 认领）。
func pendingStagingRel(uploadID string) string {
	return path.Join(taskfiles.StagingTop, "pending", uploadID)
}

// local 把树里的暂存路径换成暂存目录里的相对路径。
func local(rel string) string {
	r, _ := taskfiles.StagingRel(rel)
	return r
}

// Dest 是一次上传/落位的目标描述，三种域态由非空字段表达：
//   - TaskID 非空：任务在编 → 直落任务所属沙盒（Sandbox）的 <AssignmentID>/<TaskID>/inbox；
//   - ConversationID 非空：会话暂存 → .staging/conv/<id>/；
//   - 仅 UploadID 非空：会话尚未创建 → .staging/pending/<id>/。
type Dest struct {
	ConversationID string
	AssignmentID   string
	TaskID         string
	Sandbox        string // 任务所属的沙盒（TaskID 非空时必填）
	UploadID       string
}

// candidateRel 返回 dir 下 name 的第 i 个候选落点：i=0 直名，之后「名-i.ext」。
func candidateRel(dir, name string, i int) string {
	if i == 0 {
		return path.Join(dir, name)
	}
	ext := path.Ext(name)
	return path.Join(dir, fmt.Sprintf("%s-%d%s", strings.TrimSuffix(name, ext), i, ext))
}

// placeUnique 依次尝试 dir 下 name 的候选落点，直到 place 不再报 workspace.ErrExists。
// 占名与创建是同一个原子操作（独占新建），并发同名不会互相覆盖。
func placeUnique(dir, name string, place func(rel string) error) (string, error) {
	for i := 0; ; i++ {
		rel := candidateRel(dir, name, i)
		err := place(rel)
		if errors.Is(err, workspace.ErrExists) {
			continue
		}
		return rel, err
	}
}

// createInSandbox 把 r 独占新建到沙盒的 dir 下（重名自动 -N 后缀）。每次尝试前把 r 倒回开头：
// 撞名的那次请求体可能已经发出去一部分。
func createInSandbox(ctx context.Context, files sandbox.Files, dir, name string, r io.ReadSeeker, sizeCap int64) (string, int64, error) {
	var n int64
	rel, err := placeUnique(dir, name, func(rel string) error {
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return err
		}
		var werr error
		n, werr = files.Create(ctx, rel, r, sizeCap)
		return werr
	})
	return rel, n, err
}

// taskFiles 取任务所属沙盒的文件接口。
func (s *Store) taskFiles(dest Dest) (sandbox.Files, error) {
	if dest.Sandbox == "" {
		return nil, fmt.Errorf("attachment: 任务 %s 没有给出所属沙盒", dest.TaskID)
	}
	return s.sandboxes.Files(dest.Sandbox)
}

// SaveUpload 把一个上传流按 dest 落位（域态语义见 Dest）。返回的 Ref 以落盘实况为准。r 须可倒回
// （落到沙盒时撞名要重发，见 createInSandbox）。
func (s *Store) SaveUpload(ctx context.Context, dest Dest, r io.ReadSeeker, filename string, sizeCap int64) (Ref, error) {
	name := sanitizeName(filename)
	if dest.TaskID != "" {
		files, err := s.taskFiles(dest)
		if err != nil {
			return Ref{}, err
		}
		rel, n, err := createInSandbox(ctx, files, inboxRel(dest.AssignmentID, dest.TaskID), name, r, sizeCap)
		if err != nil {
			return Ref{}, fmt.Errorf("attachment: 写入 %s: %w", rel, err)
		}
		return Ref{Name: name, Size: n, Path: rel}, nil
	}
	dir := pendingStagingRel(dest.UploadID)
	if dest.ConversationID != "" {
		dir = convStagingRel(dest.ConversationID)
	}
	var n int64
	rel, err := placeUnique(dir, name, func(rel string) error {
		var werr error
		n, werr = s.staging.WriteFrom(local(rel), r, sizeCap)
		return werr
	})
	if err != nil {
		// 暂存是中转层：失败不留垃圾（空目录一并移走；非空说明有并发上传，no-op）。
		_ = s.staging.RemoveIfEmptyDir(local(dir))
		return Ref{}, fmt.Errorf("attachment: 写入 %s: %w", rel, err)
	}
	return Ref{Name: name, Size: n, Path: rel}, nil
}

// Materialize 把随消息提交的附件引用整批落位到 dest 的任务 inbox（任务创建/续接的收口点）：inbox
// 内的直接沿用；暂存区的搬进任务所属沙盒（重名自动 -N 后缀）。引用必须逐条通过合法根校验（本任务
// inbox / 本会话暂存 / pending 区），任何一条非法即拒绝整批——半落位的批次比全拒更难收拾。搬入
// 中途失败时删掉已搬进沙盒的件，暂存件全部搬完才删：要么全落位、要么全不动，重试时引用仍然有效。
// 返回落位后的引用（Name/Size 以实况重取，Path 更新为 inbox 路径）。
func (s *Store) Materialize(ctx context.Context, dest Dest, refs []Ref) ([]Ref, error) {
	files, err := s.taskFiles(dest)
	if err != nil {
		return nil, err
	}
	inbox := inboxRel(dest.AssignmentID, dest.TaskID)

	// 阶段一：整批校验，任何一条非法 / 已过期都在动文件之前拒绝整批。
	type planned struct {
		src     string
		size    int64
		staging bool
	}
	plan := make([]planned, 0, len(refs))
	for _, ref := range refs {
		src, err := validateRef(ref.Path, dest.ConversationID, inbox)
		if err != nil {
			return nil, err
		}
		p := planned{src: src}
		if _, p.staging = taskfiles.StagingRel(src); p.staging {
			info, err := s.staging.Stat(local(src))
			if err != nil {
				return nil, fmt.Errorf("attachment: %s: %w", ref.Name, ErrRefExpired)
			}
			if info.IsDir() {
				return nil, fmt.Errorf("attachment: %w: %s 是目录", ErrInvalidRef, ref.Path)
			}
			p.size = info.Size()
		} else {
			info, err := files.Stat(ctx, src)
			if err != nil {
				return nil, fmt.Errorf("attachment: %s: %w", ref.Name, ErrRefExpired)
			}
			if info.IsDir {
				return nil, fmt.Errorf("attachment: %w: %s 是目录", ErrInvalidRef, ref.Path)
			}
			p.size = info.Size
		}
		plan = append(plan, p)
	}

	// 阶段二：暂存件搬进沙盒的 inbox。
	var created, moved []string
	rollback := func() {
		for _, rel := range created {
			_ = files.Delete(context.WithoutCancel(ctx), rel)
		}
	}
	out := make([]Ref, 0, len(plan))
	for _, p := range plan {
		dst := p.src
		if p.staging {
			rel, err := s.copyIn(ctx, files, inbox, p.src, p.size)
			if err != nil {
				rollback()
				return nil, fmt.Errorf("attachment: 搬入 %s: %w", p.src, err)
			}
			created, moved = append(created, rel), append(moved, p.src)
			dst = rel
		}
		out = append(out, Ref{Name: path.Base(dst), Size: p.size, Path: dst})
	}
	for _, src := range moved {
		_ = s.staging.Delete(local(src))
	}
	return out, nil
}

// copyIn 把一个暂存件流式新建到沙盒的 inbox，返回落点。
func (s *Store) copyIn(ctx context.Context, files sandbox.Files, inbox, src string, size int64) (string, error) {
	f, _, err := s.staging.OpenFile(local(src))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	rel, _, err := createInSandbox(ctx, files, inbox, path.Base(src), f, size+1)
	return rel, err
}

// validateRef 校验一条引用路径落在该会话的合法根内，返回规范化后的路径。
func validateRef(p, conversationID, inbox string) (string, error) {
	clean := path.Clean("/" + strings.ReplaceAll(p, "\\", "/"))
	clean = strings.TrimPrefix(clean, "/")
	if clean == "." || clean == "" {
		return "", fmt.Errorf("attachment: %w: 空 path", ErrInvalidRef)
	}
	within := func(root string) bool { return root != "" && (clean == root || strings.HasPrefix(clean, root+"/")) }
	switch {
	case inbox != "" && within(inbox):
	case conversationID != "" && within(convStagingRel(conversationID)):
	case within(pendingStagingRel("")):
	default:
		return "", fmt.Errorf("attachment: %w: %s", ErrInvalidRef, p)
	}
	return clean, nil
}

// RemoveStaging 删除会话的暂存目录（会话删除时收口；目录不存在为 no-op）。
func (s *Store) RemoveStaging(conversationID string) error {
	if err := s.staging.Delete(local(convStagingRel(conversationID))); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("attachment: 清理暂存 %s: %w", conversationID, err)
	}
	return nil
}

// SweepStalePending 清扫超期未认领的 pending 暂存目录（每次上传顺手执行，
// 不需要独立定时器）：目录 mtime 早于 maxAge 即整目录删除。
func (s *Store) SweepStalePending(maxAge time.Duration) {
	pendingRoot := local(pendingStagingRel(""))
	dirs, err := s.staging.ReadDir(pendingRoot)
	if err != nil {
		return // 根不存在=从无 pending 上传，静默返回
	}
	for _, d := range dirs {
		if !d.IsDir() || time.Since(d.ModTime()) <= maxAge {
			continue
		}
		_ = s.staging.Delete(pendingRoot + "/" + d.Name())
	}
}

// InlineTexts 渲染附件进对话 prompt 的形态（助手回答用，对话侧无沙盒工具、读文件只有内联
// 这一条通道）。引用与 Materialize 走同一份来源校验——助手回答不落位不等于免检，工作区任意文件不得
// 经伪造引用流进 prompt。≤MaxInlineBytes 且为纯文本（无二进制标记、无控制字符——NUL 字节串是合法
// UTF-8，utf8 判定放行，必须显式排除）的直接内联原文；其余按失效/过大分别给占位说明。refs 为空时
// 返回空串（调用方不拼接）。
func (s *Store) InlineTexts(ctx context.Context, dest Dest, refs []Ref) (string, error) {
	if len(refs) == 0 {
		return "", nil
	}
	inbox := ""
	if dest.TaskID != "" {
		inbox = inboxRel(dest.AssignmentID, dest.TaskID)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[附件 %d 个]\n", len(refs))
	for i, ref := range refs {
		if i > 0 {
			b.WriteString("\n")
		}
		size := ref.Size
		reason := "过大或为二进制，未内联；下发任务后智能体可从沙盒工作区直接读取"
		p, verr := validateRef(ref.Path, dest.ConversationID, inbox)
		if verr != nil {
			// 引用越权/失效：不进内容、不中断回答——占位行给操作者可见信号
			fmt.Fprintf(&b, "附件 %d：%s（%s）——已失效（引用非法），请重新上传", i+1, ref.Name, humanSize(size))
			continue
		}
		fc, info, err := s.readSmall(ctx, dest, p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			reason = ErrRefExpired.Error()
		case err != nil:
			// 沙盒暂时不可达、读取出错：文件本身可能很小、是纯文本。说成「过大或为二进制」是把故障
			// 伪装成文件的属性，助手据它回答，排障的人也会去查文件而不是查沙盒。
			reason = "此刻读取失败（沙盒可能暂时不可达），未内联；稍后重试，或下发任务后由智能体从沙盒工作区读取"
		case err == nil && fc != nil && !fc.Binary && !fc.Truncated && !hasControlRune(fc.Content):
			size = info // 实况为准（与引用防伪造同一纪律）
			fmt.Fprintf(&b, "----- 附件 %d：%s（%s）原文 -----\n%s\n----- 附件 %d 结束 -----", i+1, ref.Name, humanSize(size), fc.Content, i+1)
			continue
		}
		fmt.Fprintf(&b, "附件 %d：%s（%s）——%s", i+1, ref.Name, humanSize(size), reason)
	}
	return b.String(), nil
}

// readSmall 读一个可内联的附件：不超过 MaxInlineBytes 的普通文件读出内容，否则 fc 为 nil（只有大小）。
// 暂存件在 api 本机，落位的在任务所属沙盒。
func (s *Store) readSmall(ctx context.Context, dest Dest, rel string) (*workspace.FileContent, int64, error) {
	if _, staging := taskfiles.StagingRel(rel); staging {
		info, err := s.staging.Stat(local(rel))
		if err != nil {
			return nil, 0, err
		}
		if info.IsDir() || info.Size() > MaxInlineBytes {
			return nil, info.Size(), nil
		}
		fc, err := s.staging.Read(local(rel))
		return &fc, info.Size(), err
	}
	files, err := s.taskFiles(dest)
	if err != nil {
		return nil, 0, err
	}
	info, err := files.Stat(ctx, rel)
	if err != nil {
		return nil, 0, err
	}
	if info.IsDir || info.Size > MaxInlineBytes {
		return nil, info.Size, nil
	}
	fc, err := files.Read(ctx, rel)
	return &fc, info.Size, err
}

// hasControlRune 报告文本是否含不可打印控制字符（\t \n \r 除外）——
// 含即按二进制占位处理，不进 prompt。
func hasControlRune(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return r < 0x20 && r != '\t' && r != '\n' && r != '\r'
	})
}

// Manifest 渲染注入扫描指令 prompt 的附件清单（agent 经工具直接读取的绝对路径）：任务所属沙盒的
// 工作区根（它自己报告的，交给 agent 的形式）加相对路径。refs 为空返回空串。
func (s *Store) Manifest(ctx context.Context, dest Dest, refs []Ref) (string, error) {
	if len(refs) == 0 {
		return "", nil
	}
	root, err := s.sandboxes.WorkspaceDir(ctx, dest.Sandbox)
	if err != nil {
		return "", fmt.Errorf("attachment: 取沙盒的工作区根: %w", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n[附件 %d 个，已存入沙盒工作区，可直接读取]\n", len(refs))
	for _, ref := range refs {
		fmt.Fprintf(&b, "- %s（%s）→ %s\n", ref.Name, humanSize(ref.Size), strings.TrimRight(root, "/")+"/"+ref.Path)
	}
	return b.String(), nil
}

// humanSize 是附件尺寸的人类可读形式（清单/占位行共用一套口径）。
func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
