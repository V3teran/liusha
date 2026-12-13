package logx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// ── 日志文件视图（「服务器日志」页数据面）────────────────────────────────────────
// 写入端（New）把每个进程写成 dir/{组件}[-{副本}].log 的 JSON lines；本文件是同一布局的读取端：
// 从文件尾部取窗口、逐行解析、按筛选保留最新 limit 条。
//
// 视图的单位是**日志文件**，不是组件：同一个组件起多份时（多副本部署、沙盒池里的几台、同机开发时
// 起两个 runner）每份各写一个文件，各有一份游标与续读点。按组件聚合会把两份文件的行混进一条流，
// 而游标只能指向其中一个文件——增量轮询必然漏读另一份。
//
// 游标（文件身份 + 字节偏移）支撑增量轮询：客户端带上次响应的 cursors，之后每轮只读
// 增量字节。文件身份变了（lumberjack 轮转：旧文件改名、新建同名文件）或文件比游标短
// （外部截断）时对该文件置 reset、从文件开头重取——只看长度认不出轮转：页面长时间不轮询，
// 新文件早已长过旧游标，旧偏移会落进新文件中间、漏掉开头。
// 不引入第二日志事实源——UI 看到的与文件落地的永远一致。

// ViewProcesses 是日志视图的组件域：组件名即 liusha 子命令名。serve 是单进程全组件
// （二进制 / 单镜像部署），其余是分进程部署（多镜像、本地开发）的各组件；一种部署只会产生
// 其中一种布局，所以「服务器」页只列出有日志文件的组件（LogProcesses）。
var ViewProcesses = []string{"serve", "api", "proxy", "runner", "sandbox"}

// logNameRe 认日志文件名（去掉 .log）：组件名（1 号），或组件名接「-编号」（2 号起，见 slot.go）。
// 轮转出来的旧文件（<名>-yyyy-mm-ddTHH-MM-SS.mmm）与别的名字都不算一份。
var logNameRe = regexp.MustCompile(`^(` + strings.Join(ViewProcesses, "|") + `)(-([2-9]|[1-9][0-9]+))?$`)

// IsLogName 报告 name 是不是本视图认的日志文件名（不含 .log）。
func IsLogName(name string) bool { return logNameRe.MatchString(name) }

// defaultReadLimit 是 Limit 非法时的兜底值（handler 已 clamp，这里再守一道）。
const defaultReadLimit = 500

// instanceCap 是单进程实例枚举的上限：日志页的实例下拉只列得下个位数；超出时留最近出现的
// （见 recentInstances）——久不轮转的日志文件里，窗口内退出的旧实例可以远多于此。
const instanceCap = 16

// ProcessInfo 是一个日志文件的概况。Name 是文件名去掉 .log（单副本即组件名，多副本是
// <组件>-<副本>）；Component 是它所属的组件，前端按它分组。
type ProcessInfo struct {
	Name      string    `json:"name"`
	Component string    `json:"component"`
	SizeBytes int64     `json:"size_bytes"`
	ModTime   time.Time `json:"mod_time"`
	// Instances 是文件尾窗口内出现过的实例（pid@host），按首次出现序。
	Instances []string `json:"instances"`
}

// Entry 是一行日志的解析形态；Offset 是行首在文件中的字节偏移（增量游标事实源）。File 是这条
// 日志来自哪个日志文件（视图单位、行的身份），Service 是写它的那个包（同一文件里可以有多个），
// 归不进已知字段的业务键（task_id、observation_id 之类）收进 Fields，详情展开显示。
type Entry struct {
	Offset   int64          `json:"offset"`
	File     string         `json:"file"`
	Time     time.Time      `json:"time"`
	Level    string         `json:"level"`
	Service  string         `json:"service"`
	Instance string         `json:"instance"`
	Caller   string         `json:"caller,omitempty"`
	Message  string         `json:"message"`
	Error    string         `json:"error,omitempty"`
	Fields   map[string]any `json:"fields,omitempty"`
}

// Cursor 是一个日志文件的续读点：File 是读到的那个文件的身份（取不到或文件不存在时为空，
// 只按长度判断轮转），Offset 是其中下一次开始读的字节偏移。客户端原样回传，不解读 File。
type Cursor struct {
	File   string `json:"file"`
	Offset int64  `json:"offset"`
}

// ReadQuery 描述一次尾读。Cursors 缺项的日志文件做尾窗口冷读（首次加载/筛选变化）。
type ReadQuery struct {
	// Processes 是组件名（ViewProcesses 的子集）；空 = 全部。同一个组件起多份时读它的每一个日志
	// 文件——按组件筛选是人的心智（「看 runner 的日志」），副本是组件的实现细节。
	Processes []string
	Level     string // 等值：debug|info|warn|error；空 = 不筛
	Instance  string // 等值：pid@host；空 = 不筛
	Search    string // 跨 message/error/caller/service/instance/fields 的大小写不敏感子串；空 = 不筛
	Limit     int    // 每个日志文件保留的最新条数
	// Cursors 按日志文件名（ProcessInfo.Name，不是组件名）给续读点：一个组件是几个文件就有几份游标。
	Cursors map[string]Cursor
}

// ReadResult 里 Entries 跨文件按时间升序；Reset/Truncated 列日志文件名（缺省为空表）。
type ReadResult struct {
	Entries []Entry           `json:"entries"`
	Cursors map[string]Cursor `json:"cursors"`
	// Reset：游标作废（文件已轮转或被截断），该文件的数据已在本响应从文件开头重取。
	Reset []string `json:"reset"`
	// Truncated：更早的匹配行可能存在但未返回（只扫到尾窗口，或窗口内匹配超过
	// Limit 丢了旧条）。冷窗口语义的诚实信号，前端据此提示「窗口外未加载」。
	Truncated []string `json:"truncated"`
}

// Reader 读 dir 下的进程日志文件；无状态，可并发复用。
type Reader struct {
	dir string
	// 尾窗口与实例枚举窗口的字节上限（测试收小以驱动窗口逻辑）。
	scanWindow     int64
	instanceWindow int64
}

// NewReader 构造读 dir 目录的 Reader。dir 与写入端同为 <data_dir>/logs（多镜像部署时各组件
// 以同一路径挂载这个目录），api 经它读全体进程的文件。
func NewReader(dir string) *Reader {
	return &Reader{dir: dir, scanWindow: 16 << 20, instanceWindow: 512 << 10}
}

// LogProcesses 列出有日志文件的每一份（含同组件的多个副本），按组件名再按文件名排序：没有文件的
// 不算——选它必然为空。文件存在但读不了（权限等）照常列出，由读取时报出真实错误，不伪装成没有日志。
func (r *Reader) LogProcesses() []ProcessInfo {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return []ProcessInfo{}
	}
	out := make([]ProcessInfo, 0, len(entries))
	for _, de := range entries {
		name, ok := strings.CutSuffix(de.Name(), ".log")
		if !ok || !IsLogName(name) {
			continue
		}
		info := ProcessInfo{Name: name, Component: componentOf(name), Instances: []string{}} // 无实例也是空数组：前端按数组迭代
		if fi, err := de.Info(); err == nil && fi.Mode().IsRegular() {
			info.SizeBytes, info.ModTime = fi.Size(), fi.ModTime()
			if inst := r.recentInstances(name); inst != nil {
				info.Instances = inst
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Component != out[j].Component {
			return out[i].Component < out[j].Component
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// componentOf 从日志文件名取组件名（<组件>-<副本> → 组件）。
func componentOf(name string) string {
	for _, c := range ViewProcesses {
		if name == c || strings.HasPrefix(name, c+"-") {
			return c
		}
	}
	return name
}

// ReadLogs 按 query 读若干组件（及其每一份副本）的日志文件并归并。单个文件读取出错即整体出错
// （调用方 500）。
func (r *Reader) ReadLogs(q ReadQuery) (ReadResult, error) {
	names := r.namesFor(q.Processes)
	res := ReadResult{
		Entries:   []Entry{},
		Cursors:   make(map[string]Cursor, len(names)),
		Reset:     []string{},
		Truncated: []string{},
	}
	for _, name := range names {
		entries, next, reset, truncated, err := r.readFile(name, q)
		if err != nil {
			return ReadResult{}, err
		}
		res.Cursors[name] = next
		if reset {
			res.Reset = append(res.Reset, name)
		}
		if truncated {
			res.Truncated = append(res.Truncated, name)
		}
		res.Entries = append(res.Entries, entries...)
	}
	sort.SliceStable(res.Entries, func(i, j int) bool {
		return res.Entries[i].Time.Before(res.Entries[j].Time)
	})
	return res, nil
}

// namesFor 返回 components 名下全部日志文件名（含各副本）；components 为空即全部。结果有序，
// 读的顺序与列表的顺序一致。
func (r *Reader) namesFor(components []string) []string {
	infos := r.LogProcesses()
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		if len(components) == 0 || slices.Contains(components, info.Component) {
			names = append(names, info.Name)
		}
	}
	return names
}

// readFile 读单个日志文件：取 [max(cursor, size-scanWindow), size) 窗口内
// 最新 limit 条匹配行。返回匹配行（升序）、续读偏移、是否轮转、是否截窗。
//
// 性能关键：先只做行边界字节扫描（GB/s 级），再从尾部倒序解析、凑满 limit
// 即停——大文件的窗口内可能有几十万行，全量 json 解析只为了取最新几百条
// 是数量级浪费；只有罕见的「筛选极少命中」才退化为整窗解析。
func (r *Reader) readFile(name string, q ReadQuery) (entries []Entry, next Cursor, reset, truncated bool, err error) {
	f, err := os.Open(r.filePath(name))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, Cursor{}, false, false, nil
		}
		return nil, Cursor{}, false, false, err
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return nil, Cursor{}, false, false, err
	}
	size := fi.Size()
	id := fileIdentity(f, fi)

	prev := q.Cursors[name]
	cursor := prev.Offset
	// 游标指向的不是这个文件（已轮转），或文件比续读点短（被截断）：老游标作废、从开头重取。
	// 游标没有文件身份（上次文件还不存在，或平台取不到身份）时只能按长度判断。
	if (prev.File != "" && prev.File != id) || cursor > size {
		reset = true
		cursor = 0
	}
	start := cursor
	if size-start > r.scanWindow {
		start = size - r.scanWindow
		truncated = start > cursor
	}
	if start >= size {
		return []Entry{}, Cursor{File: id, Offset: size}, reset, truncated, nil
	}

	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, Cursor{}, false, false, err
	}
	buf = buf[:n] // stat 与 read 之间文件可能变短（轮转竞态），按实读截断

	// 行边界扫描：记录完整行行尾（\n）的位置
	newlines := make([]int32, 0, len(buf)/128+1)
	for i := 0; i < len(buf); i++ {
		if buf[i] == '\n' {
			newlines = append(newlines, int32(i))
		}
	}

	match := compileMatcher(q)
	keep := q.Limit
	if keep <= 0 {
		keep = defaultReadLimit
	}

	// 从尾行倒序解析，凑满 keep 即停
	for i := len(newlines) - 1; i >= 0; i-- {
		nl := int(newlines[i])
		lineStart := 0
		if i > 0 {
			lineStart = int(newlines[i-1]) + 1
		}
		if e := parseEntry(buf[lineStart:nl], start+int64(lineStart), name); e != nil && match(e) {
			entries = append(entries, *e)
			if len(entries) == keep {
				// 停下时窗口内还有未扫的行 → 更早的匹配可能存在
				if lineStart > 0 {
					truncated = true
				}
				break
			}
		}
	}
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 { // 倒序收集 → 反转成升序
		entries[i], entries[j] = entries[j], entries[i]
	}

	// 续读点 = 最后一个完整行的行尾。尾行没有 \n 说明正在被写入，本轮不取，
	// 游标停在它行首，写完整后下一轮读回；窗口内一个完整行都没有则游标不动。
	next = Cursor{File: id, Offset: start}
	if len(newlines) > 0 {
		next.Offset = start + int64(newlines[len(newlines)-1]) + 1
	}
	return entries, next, reset, truncated, nil
}

// recentInstances 扫文件尾 instanceWindow 窗口，留最近出现的至多 instanceCap 个实例，对外按
// 出现的先后给。自尾向头收集：窗口里堆着很多早已退出的旧实例时，正在跑的那个一定在列——此前
// 自头向尾收集、凑满上限就停，代理的日志文件久不轮转（它写得少），近 512 KiB 里有十七个旧实例，
// 当前实例被挤出清单，日志页按实例筛选选不到它。
func (r *Reader) recentInstances(name string) []string {
	f, err := os.Open(r.filePath(name))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return nil
	}
	start := int64(0)
	if fi.Size() > r.instanceWindow {
		start = fi.Size() - r.instanceWindow
	}
	buf := make([]byte, fi.Size()-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	buf = buf[:n]

	// recent 自尾向头：下标越大越早出现。
	var recent []string
	seen := make(map[string]bool)
	lines := bytes.Split(buf, []byte("\n"))
	for i := len(lines) - 1; i >= 0 && len(recent) < instanceCap; i-- {
		e := parseEntry(lines[i], 0, name)
		if e == nil || e.Instance == "" || seen[e.Instance] {
			continue
		}
		seen[e.Instance] = true
		recent = append(recent, e.Instance)
	}
	out := make([]string, len(recent))
	for i, inst := range recent {
		out[len(recent)-1-i] = inst
	}
	return out
}

// filePath 是文件布局的唯一权威：dir/{日志文件名}.log，与写入端 buildWriter 一致。
func (r *Reader) filePath(name string) string {
	return filepath.Join(r.dir, name+".log")
}

// entryJSONKeys 是 Entry 的已知字段；其余键全部收进 Fields。
var entryJSONKeys = []string{"time", "level", "service", "instance", "caller", "message", "error"}

// parseEntry 解析一行 JSON 日志；非 JSON/空行返回 nil（文件只应有 JSON lines，
// 半截尾行由调用方按「游标停在行首」处理，不走这里）。
//
// file 是这条日志所在的日志文件名，写进 Entry.File；行里没写 service 时用它的组件名兜底
// （同一组件有多个包各写各的 service，文件本身只有一个）。
func parseEntry(line []byte, offset int64, file string) *Entry {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return nil
	}
	var raw map[string]any
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil
	}

	e := &Entry{Offset: offset, File: file, Service: componentOf(file)}
	if v, ok := raw["time"].(string); ok {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			e.Time = t
		}
	}
	if v, ok := raw["level"].(string); ok {
		e.Level = v
	}
	if v, ok := raw["service"].(string); ok && v != "" {
		e.Service = v
	}
	if v, ok := raw["instance"].(string); ok {
		e.Instance = v
	}
	if v, ok := raw["caller"].(string); ok {
		e.Caller = v
	}
	if v, ok := raw["message"].(string); ok {
		e.Message = v
	}
	if v, ok := raw["error"].(string); ok {
		e.Error = v
	}
	for _, k := range entryJSONKeys {
		delete(raw, k)
	}
	if len(raw) > 0 {
		e.Fields = raw
	}
	return e
}

// compileMatcher 把筛选编译成谓词，避免逐行重复解析筛选参数。
func compileMatcher(q ReadQuery) func(*Entry) bool {
	needle := strings.ToLower(strings.TrimSpace(q.Search))
	return func(e *Entry) bool {
		if q.Level != "" && e.Level != q.Level {
			return false
		}
		if q.Instance != "" && e.Instance != q.Instance {
			return false
		}
		if needle != "" {
			hay := strings.ToLower(e.Message + "\n" + e.Error + "\n" + e.Caller + "\n" + e.Service + "\n" + e.File + "\n" + e.Instance)
			if len(e.Fields) > 0 {
				// 业务键（task_id 等）参与搜索：详情里看得到的就搜得到
				if fb, err := json.Marshal(e.Fields); err == nil {
					hay += "\n" + strings.ToLower(string(fb))
				}
			}
			if !strings.Contains(hay, needle) {
				return false
			}
		}
		return true
	}
}
