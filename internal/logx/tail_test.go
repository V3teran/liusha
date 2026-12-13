package logx

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeLog 落一份 JSON lines 日志文件（行内容与写入端 zerolog 的字段形态一致）。
func writeLog(t *testing.T, dir, process string, lines []string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	var b []byte
	for _, l := range lines {
		b = append(b, []byte(l+"\n")...)
	}
	if err := os.WriteFile(filepath.Join(dir, process+".log"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func logLine(ts string, level, service, instance, caller, msg string) string {
	return fmt.Sprintf(`{"time":"%s","level":"%s","service":"%s","instance":"%s","caller":"%s","message":"%s"}`,
		ts, level, service, instance, caller, msg)
}

func newTestReader(dir string) *Reader {
	r := NewReader(dir)
	r.scanWindow = 512 // 收小窗口驱动截窗逻辑
	r.instanceWindow = 256
	return r
}

func TestReadLogsInitial(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "api", []string{
		logLine("2026-01-01T10:00:01Z", "info", "api", "1@h", "httpapi/a.go:1", "第一条"),
		logLine("2026-01-01T10:00:02Z", "error", "api", "1@h", "httpapi/b.go:2", "第二条"),
		`{"time":"2026-01-01T10:00:03Z","level":"error","service":"api","instance":"1@h","message":"带错误","error":"connect refused","task_id":"t-1"}`,
		"非 JSON 行应被跳过",
		`{"半截`,
	})
	r := newTestReader(dir)
	res, err := r.ReadLogs(ReadQuery{Processes: []string{"api"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 3 {
		t.Fatalf("应取到 3 条（跳过坏行），got %d", len(res.Entries))
	}
	last := res.Entries[2]
	if last.Error != "connect refused" {
		t.Errorf("error 字段未解析: %+v", last)
	}
	if last.Fields["task_id"] != "t-1" {
		t.Errorf("业务键应收进 fields: %+v", last.Fields)
	}
	if res.Cursors["api"].Offset <= last.Offset {
		t.Errorf("游标应越过最后一行行首: cursor=%d offset=%d", res.Cursors["api"].Offset, last.Offset)
	}
	if len(res.Reset) != 0 || len(res.Truncated) != 0 {
		t.Errorf("冷读不该有 reset/truncated: %+v", res)
	}
}

func TestReadLogsIncrementalCursor(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "runner", []string{
		logLine("2026-01-01T10:00:01Z", "info", "runner", "1@h", "c/a.go:1", "旧一条"),
	})
	r := newTestReader(dir)
	first, err := r.ReadLogs(ReadQuery{Processes: []string{"runner"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}

	// 追加两行后带游标读：只返回增量
	f, _ := os.OpenFile(filepath.Join(dir, "runner.log"), os.O_APPEND|os.O_WRONLY, 0o600)
	newLines := []string{
		logLine("2026-01-01T10:00:02Z", "warn", "runner", "1@h", "c/b.go:2", "新一条"),
		logLine("2026-01-01T10:00:03Z", "info", "runner", "1@h", "c/c.go:3", "更新一条"),
	}
	for _, l := range newLines {
		_, _ = f.WriteString(l + "\n")
	}
	_ = f.Close()

	res, err := r.ReadLogs(ReadQuery{Processes: []string{"runner"}, Limit: 100, Cursors: first.Cursors})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("增量应只含 2 条新行，got %d", len(res.Entries))
	}
	if res.Entries[0].Message != "新一条" || res.Entries[1].Message != "更新一条" {
		t.Errorf("增量内容不符: %+v", res.Entries)
	}
}

func TestReadLogsPartialTrailingLine(t *testing.T) {
	dir := t.TempDir()
	r := newTestReader(dir)
	writeLog(t, dir, "api", []string{
		logLine("2026-01-01T10:00:01Z", "info", "api", "1@h", "a.go:1", "完整行"),
	})
	// 模拟写了一半的尾行（无 \n）
	path := filepath.Join(dir, "api.log")
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`{"time":"2026-01-01T10:00:02Z","level":"info"`)
	_ = f.Close()

	res, err := r.ReadLogs(ReadQuery{Processes: []string{"api"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 1 {
		t.Fatalf("半截尾行不该被返回，got %d 条", len(res.Entries))
	}
	pending := res.Cursors["api"]

	// 写完整后（补上剩余字节 + \n）带游标读：半截行应被完整取回
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`,"message":"迟到行"}` + "\n")
	_ = f.Close()

	res2, err := r.ReadLogs(ReadQuery{Processes: []string{"api"}, Limit: 100, Cursors: map[string]Cursor{"api": pending}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Entries) != 1 || res2.Entries[0].Message != "迟到行" {
		t.Errorf("补全后的行应被读回: %+v", res2.Entries)
	}
}

func TestReadLogsRotationReset(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "proxy", []string{
		logLine("2026-01-01T10:00:01Z", "info", "proxy", "1@h", "p/a.go:1", "轮转前的长内容xxxxxxxxxxxxxxxx"),
		logLine("2026-01-01T10:00:02Z", "info", "proxy", "1@h", "p/b.go:2", "轮转前第二条xxxxxxxxxxxxxxxx"),
	})
	r := newTestReader(dir)
	first, err := r.ReadLogs(ReadQuery{Processes: []string{"proxy"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}

	// 轮转：文件被截短重写
	writeLog(t, dir, "proxy", []string{
		logLine("2026-01-01T11:00:00Z", "info", "proxy", "1@h", "p/c.go:3", "轮转后"),
	})
	res, err := r.ReadLogs(ReadQuery{Processes: []string{"proxy"}, Limit: 100, Cursors: first.Cursors})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Reset) != 1 || res.Reset[0] != "proxy" {
		t.Errorf("文件变短应置 reset: %+v", res.Reset)
	}
	if len(res.Entries) != 1 || res.Entries[0].Message != "轮转后" {
		t.Errorf("reset 后应返回整段新内容: %+v", res.Entries)
	}
}

// 轮转成一个比旧游标更长的新文件（lumberjack 改名旧文件、新建同名文件；页面后台暂停轮询很久后
// 新文件已长过旧游标）：单看「文件比游标短」认不出，旧游标会落进新文件中间、漏掉开头且不提示。
// 游标带文件身份，身份不符即从新文件开头读并置 reset。
func TestReadLogsRotationIntoLongerFileResets(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "serve", []string{
		logLine("2026-01-01T10:00:01Z", "info", "serve", "1@h", "s/a.go:1", "轮转前"),
	})
	r := NewReader(dir)
	first, err := r.ReadLogs(ReadQuery{Processes: []string{"serve"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}

	// 轮转：旧文件改名为备份，新建同名文件，且新文件写得比旧游标更长
	if err := os.Rename(filepath.Join(dir, "serve.log"), filepath.Join(dir, "serve-2026-01-01T10-30-00.000.log")); err != nil {
		t.Fatal(err)
	}
	writeLog(t, dir, "serve", []string{
		logLine("2026-01-01T11:00:00Z", "info", "serve", "1@h", "s/b.go:2", "新文件第一条xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"),
		logLine("2026-01-01T11:00:01Z", "info", "serve", "1@h", "s/c.go:3", "新文件第二条xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"),
	})

	res, err := r.ReadLogs(ReadQuery{Processes: []string{"serve"}, Limit: 100, Cursors: first.Cursors})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Reset) != 1 || res.Reset[0] != "serve" {
		t.Errorf("文件身份变了应置 reset: %+v", res.Reset)
	}
	if len(res.Entries) != 2 || res.Entries[0].Message != "新文件第一条xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" {
		t.Errorf("应从新文件开头读，不漏开头: %+v", res.Entries)
	}
}

func TestReadLogsScanWindowTruncation(t *testing.T) {
	dir := t.TempDir()
	// scanWindow=512：写多行长内容，让窗口只盖住尾部若干行
	var lines []string
	for i := 0; i < 20; i++ {
		lines = append(lines, logLine(
			time.Date(2026, 1, 1, 10, 0, i, 0, time.UTC).Format(time.RFC3339Nano),
			"info", "api", "1@h", "a.go:1", fmt.Sprintf("第%d条内容填充填充填充填充填充填充", i)))
	}
	writeLog(t, dir, "api", lines)
	r := newTestReader(dir)

	res, err := r.ReadLogs(ReadQuery{Processes: []string{"api"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) == 0 || len(res.Entries) >= 20 {
		t.Fatalf("窗口应只覆盖尾部若干行，got %d", len(res.Entries))
	}
	if len(res.Truncated) != 1 || res.Truncated[0] != "api" {
		t.Errorf("窗口外有行应置 truncated: %+v", res.Truncated)
	}
	// 窗口内的行必须是最新的那些
	lastMsg := res.Entries[len(res.Entries)-1].Message
	if lastMsg != "第19条内容填充填充填充填充填充填充" {
		t.Errorf("窗口内最后一行应是最新行: %s", lastMsg)
	}
}

func TestReadLogsLimitKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	var lines []string
	for i := 0; i < 10; i++ {
		lines = append(lines, logLine(
			time.Date(2026, 1, 1, 10, 0, i, 0, time.UTC).Format(time.RFC3339Nano),
			"info", "api", "1@h", "a.go:1", fmt.Sprintf("行%d", i)))
	}
	writeLog(t, dir, "api", lines)
	r := newTestReader(dir)

	res, err := r.ReadLogs(ReadQuery{Processes: []string{"api"}, Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 3 {
		t.Fatalf("limit=3 应保留 3 条, got %d", len(res.Entries))
	}
	want := []string{"行7", "行8", "行9"}
	for i, w := range want {
		if res.Entries[i].Message != w {
			t.Errorf("应保留最新 3 条: [%d]=%s, want %s", i, res.Entries[i].Message, w)
		}
	}
	if len(res.Truncated) != 1 {
		t.Errorf("超限丢弃应置 truncated: %+v", res.Truncated)
	}
}

func TestReadLogsFilters(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "api", []string{
		logLine("2026-01-01T10:00:01Z", "info", "api", "1@h", "a.go:1", "GET /healthz 200"),
		logLine("2026-01-01T10:00:02Z", "error", "api", "1@h", "b.go:2", "connect refused"),
		logLine("2026-01-01T10:00:03Z", "info", "api", "2@other", "c.go:3", "另一个实例"),
		`{"time":"2026-01-01T10:00:04Z","level":"info","service":"api","instance":"1@h","message":"普通消息","task_id":"task-abc"}`,
	})
	r := newTestReader(dir)

	byLevel, _ := r.ReadLogs(ReadQuery{Processes: []string{"api"}, Level: "error", Limit: 100})
	if len(byLevel.Entries) != 1 || byLevel.Entries[0].Level != "error" {
		t.Errorf("level 筛选不符: %+v", byLevel.Entries)
	}

	byInstance, _ := r.ReadLogs(ReadQuery{Processes: []string{"api"}, Instance: "2@other", Limit: 100})
	if len(byInstance.Entries) != 1 || byInstance.Entries[0].Instance != "2@other" {
		t.Errorf("instance 筛选不符: %+v", byInstance.Entries)
	}

	bySearch, _ := r.ReadLogs(ReadQuery{Processes: []string{"api"}, Search: "HEALTHZ", Limit: 100})
	if len(bySearch.Entries) != 1 {
		t.Errorf("search 大小写不敏感匹配失败: %+v", bySearch.Entries)
	}

	// 业务键（fields）参与搜索
	byField, _ := r.ReadLogs(ReadQuery{Processes: []string{"api"}, Search: "task-abc", Limit: 100})
	if len(byField.Entries) != 1 {
		t.Errorf("fields 应参与搜索: %+v", byField.Entries)
	}
}

func TestReadLogsCrossProcessMerge(t *testing.T) {
	dir := t.TempDir()
	// 故意让 proxy 的行时间更晚，验证归并排序与文件读取顺序无关
	writeLog(t, dir, "api", []string{
		logLine("2026-01-01T10:00:01Z", "info", "api", "1@h", "a.go:1", "api 早上"),
	})
	writeLog(t, dir, "proxy", []string{
		logLine("2026-01-01T10:00:02Z", "info", "proxy", "1@h", "p.go:1", "proxy 晚些"),
	})
	r := newTestReader(dir)
	res, err := r.ReadLogs(ReadQuery{Limit: 100}) // 空 Processes = 全部
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("应读到 2 条, got %d", len(res.Entries))
	}
	if res.Entries[0].Service != "api" || res.Entries[1].Service != "proxy" {
		t.Errorf("应按时间升序归并: %+v", res.Entries)
	}
	// 游标按日志文件给：没有文件就没有游标，文件之后出现时下一轮按冷读从头取
	if len(res.Cursors) != 2 {
		t.Errorf("游标只给有文件的日志: %+v", res.Cursors)
	}
}

// 同一个组件起多份：每份按编号一个日志文件（runner、runner-2）、各自一份游标；按组件筛选读它的每一份，
// 行带着来自哪个文件。轮转出来的旧文件与不是编号的名字不算一份。
func TestReadLogsReplicaFiles(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "runner", []string{
		logLine("2026-01-01T10:00:01Z", "info", "runner", "1@h1", "r.go:1", "a 的第一条"),
		logLine("2026-01-01T10:00:03Z", "info", "runner", "1@h1", "r.go:2", "a 的第二条"),
	})
	writeLog(t, dir, "runner-2", []string{
		logLine("2026-01-01T10:00:02Z", "info", "runner", "2@h2", "r.go:1", "b 的第一条"),
	})
	writeLog(t, dir, "api", []string{
		logLine("2026-01-01T10:00:00Z", "info", "httpapi", "3@h3", "a.go:1", "api"),
	})
	writeLog(t, dir, "runner-2026-01-01T09-00-00.000", []string{ // 轮转出来的旧文件
		logLine("2026-01-01T09:00:00Z", "info", "runner", "1@h1", "r.go:1", "旧文件"),
	})
	for _, other := range []string{"runnerx", "runner-a"} { // 不是 runner 的编号
		writeLog(t, dir, other, []string{
			logLine("2026-01-01T09:00:00Z", "info", "runner", "9@h9", "r.go:1", "别的文件"),
		})
	}
	r := newTestReader(dir)

	ps := r.LogProcesses()
	var got []string
	for _, p := range ps {
		got = append(got, p.Component+"/"+p.Name)
	}
	if strings.Join(got, ",") != "api/api,runner/runner,runner/runner-2" {
		t.Fatalf("应列出每一份（按组件、文件名排序），不含旧文件与别的名字: %v", got)
	}
	if ps[1].Instances[0] != "1@h1" || ps[2].Instances[0] != "2@h2" {
		t.Errorf("每份的实例来自它自己的文件: %+v", ps)
	}

	res, err := r.ReadLogs(ReadQuery{Processes: []string{"runner"}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, e := range res.Entries {
		order = append(order, e.File+":"+e.Message)
	}
	if strings.Join(order, ",") != "runner:a 的第一条,runner-2:b 的第一条,runner:a 的第二条" {
		t.Fatalf("按组件筛选读它的每一份、跨文件按时间归并: %v", order)
	}
	if _, ok := res.Cursors["runner"]; !ok {
		t.Errorf("游标按文件给: %+v", res.Cursors)
	}
	if _, ok := res.Cursors["runner-2"]; !ok {
		t.Errorf("游标按文件给: %+v", res.Cursors)
	}
	if len(res.Cursors) != 2 {
		t.Errorf("只给 runner 的文件游标: %+v", res.Cursors)
	}

	// 增量：只有 b 写了新行，a 的游标不动、不重复返回
	f, err := os.OpenFile(filepath.Join(dir, "runner-2.log"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(logLine("2026-01-01T10:00:04Z", "warn", "runner", "2@h2", "r.go:3", "b 的新行") + "\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	next, err := r.ReadLogs(ReadQuery{Processes: []string{"runner"}, Limit: 100, Cursors: res.Cursors})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Entries) != 1 || next.Entries[0].File != "runner-2" || next.Entries[0].Message != "b 的新行" {
		t.Fatalf("增量只取 b 的新行: %+v", next.Entries)
	}
	if next.Cursors["runner"] != res.Cursors["runner"] {
		t.Errorf("a 没有新行，游标不动: %+v → %+v", res.Cursors["runner"], next.Cursors["runner"])
	}
}

// 日志名只有两种：组件名（1 号）与组件名接 2 起的编号（见 slot.go 的 slotName）。
func TestIsLogName(t *testing.T) {
	for name, want := range map[string]bool{
		"runner":                         true,
		"runner-2":                       true,
		"runner-10":                      true,
		"serve":                          true,
		"sandbox-3":                      true,
		"runner-1":                       false, // 1 号不带编号
		"runner-0":                       false,
		"runner-02":                      false,
		"runner-a":                       false, // 不是编号
		"runnerx":                        false, // 不是 runner 的编号
		"runner-":                        false,
		"runner-2-3":                     false,
		"runner-2026-01-01T09-00-00.000": false, // lumberjack 轮转出来的旧文件
		"worker":                         false,
		"../runner":                      false,
	} {
		if got := IsLogName(name); got != want {
			t.Errorf("IsLogName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestProcessesInventory(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "api", []string{
		logLine("2026-01-01T10:00:01Z", "info", "api", "72661@hohehoe.local", "a.go:1", "x"),
		logLine("2026-01-01T10:00:02Z", "info", "api", "72661@hohehoe.local", "a.go:2", "y"),
		logLine("2026-01-01T10:00:03Z", "info", "api", "8912@docker-host-2", "a.go:3", "z"),
	})
	// 刚创建、还没写入的文件：进程已在运行，照常列出
	if err := os.WriteFile(filepath.Join(dir, "proxy.log"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := newTestReader(dir)
	ps := r.LogProcesses()
	// 一种部署只产生一种布局：没有日志文件的进程（serve / runner / sandbox）不列出
	if len(ps) != 2 || ps[0].Name != "api" || ps[1].Name != "proxy" {
		t.Fatalf("应只列出有日志文件的进程（按视图域顺序）, got %+v", ps)
	}
	api := ps[0]
	if api.SizeBytes == 0 {
		t.Errorf("api 文件大小应非零: %+v", api)
	}
	if len(api.Instances) != 2 || api.Instances[0] != "72661@hohehoe.local" || api.Instances[1] != "8912@docker-host-2" {
		t.Errorf("实例枚举不符（去重+首现序）: %+v", api.Instances)
	}
	// 没有实例的进程 instances 也是空数组而非 null：前端按数组迭代，null 会让「服务器」页渲染崩溃。
	raw, err := json.Marshal(ps[1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"instances":[]`) {
		t.Errorf("无实例进程的 instances 应序列化为 []，得 %s", raw)
	}
}

// 窗口里的实例超过上限：留最近出现的，正在跑的那个（写在最尾）一定在列。此前自头向尾收集、
// 凑满即停——代理的日志文件久不轮转，当前实例被早已退出的旧实例挤出清单，日志页按实例筛选选不到它。
func TestProcessesInventory_KeepsNewestInstances(t *testing.T) {
	dir := t.TempDir()
	var lines []string
	for i := 1; i <= instanceCap+5; i++ {
		lines = append(lines, logLine("2026-01-01T10:00:00Z", "info", "proxy", fmt.Sprintf("%d@host", i), "a.go:1", "x"))
	}
	// 最尾一个实例重复出现：去重后仍是它排在最后
	lines = append(lines, logLine("2026-01-01T10:00:01Z", "info", "proxy", fmt.Sprintf("%d@host", instanceCap+5), "a.go:2", "y"))
	writeLog(t, dir, "proxy", lines)

	r := newTestReader(dir)
	r.instanceWindow = 1 << 20 // 这组用例的行数超过测试替身收小的实例窗口
	ps := r.LogProcesses()
	if len(ps) != 1 || ps[0].Name != "proxy" {
		t.Fatalf("应只列出 proxy: %+v", ps)
	}
	got := ps[0].Instances
	if len(got) != instanceCap {
		t.Fatalf("实例应截至 %d 个，得 %d: %v", instanceCap, len(got), got)
	}
	for i, inst := range got {
		want := fmt.Sprintf("%d@host", i+6) // 最旧的 5 个被截掉，其余按出现先后
		if inst != want {
			t.Fatalf("第 %d 个实例应为 %s，得 %s（全部: %v）", i, want, inst, got)
		}
	}
	if got[len(got)-1] != fmt.Sprintf("%d@host", instanceCap+5) {
		t.Fatalf("最近出现的实例应排在最后: %v", got)
	}
}
