// Package logx 提供统一的结构化日志器。
//
// 字段约定：time / level / service / instance / caller / message / error / stack
// 输出形态：标准输出（console 彩色或 json）+ 文件（永远 json，按大小轮转）。
//
// 输出参数来自配置（log 段与 <data_dir>/logs），入口加载配置后调用 Configure 一次。输出端进程内
// 唯一：所有 New() 写同一个输出端，它在首条日志写出时才按当时的参数构建——包级 logger 在包
// 初始化时就已建好，惰性构建让它们与入口配置后的 logger 同一口径。Configure 之前（如单测）
// 只写标准输出、console 格式、info 级。
//
// 文件聚合：同一组件写一个 <日志目录>/{组件名}.log。组件名由入口经 SetProcess 设定（liusha 的
// 子命令名），未设定时取 os.Args[0] 的 basename。同一个日志目录里同时跑着几份同名组件时，每份在
// 首次需要日志名时按顺序占一个编号（见 slot.go）：第一份写 {组件名}.log，其后是 {组件名}-2.log、
// {组件名}-3.log……几份共写一个文件会丢日志：轮转靠「改名再新建」，另一份仍拿着旧句柄，写进改了名
// 的文件。
package logx

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"gopkg.in/natefinch/lumberjack.v2"
)

// New 返回带 service / instance / caller / timestamp 的 logger。
// 同进程多次调用安全；所有 logger 共写进程内唯一的输出端。
func New(service string) zerolog.Logger {
	cfg := loadConfig()
	applyGlobals(cfg)
	return zerolog.New(output).With().
		Timestamp().
		Caller().
		Str("service", service).
		Str("instance", cfg.instance).
		Logger()
}

// output 是进程内全部 logger 共用的输出端。
var output = &lazyOutput{}

// lazyOutput 在首次写入时按当时的环境构建真正的输出端。
type lazyOutput struct {
	mu sync.Mutex
	w  atomic.Pointer[io.Writer]
}

func (o *lazyOutput) Write(p []byte) (int, error) {
	if w := o.w.Load(); w != nil {
		return (*w).Write(p)
	}
	o.mu.Lock()
	w := o.w.Load()
	if w == nil {
		cfg := loadConfig()
		applyGlobals(cfg)
		built := buildWriter(cfg)
		w = &built
		o.w.Store(w)
	}
	o.mu.Unlock()
	return (*w).Write(p)
}

// reset 让下一次写入重新构建输出端。
func (o *lazyOutput) reset() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.w.Store(nil)
}

const (
	serviceField  = "service"
	instanceField = "instance"

	ansiCyan  = "\x1b[36m"
	ansiReset = "\x1b[0m"
)

// newConsoleWriter 构造 dev 形态的 ConsoleWriter：
//   - service 提前到 LEVEL 后渲染为 [api] 标签（彩色 cyan）
//   - instance 在 dev console 完全隐藏（多副本/容器再单独打开）
//   - 行尾只剩业务字段
func newConsoleWriter(out io.Writer, noColor bool) zerolog.ConsoleWriter {
	return zerolog.ConsoleWriter{
		Out:        out,
		TimeFormat: "15:04:05.000",
		NoColor:    noColor,
		PartsOrder: []string{
			zerolog.TimestampFieldName,
			zerolog.LevelFieldName,
			serviceField,
			zerolog.CallerFieldName,
			zerolog.MessageFieldName,
		},
		FieldsExclude: []string{serviceField, instanceField},
		FormatPartValueByName: func(i any, name string) string {
			if name != serviceField || i == nil {
				if i == nil {
					return ""
				}
				return fmt.Sprint(i)
			}
			tag := "[" + fmt.Sprint(i) + "]"
			if noColor {
				return tag
			}
			return ansiCyan + tag + ansiReset
		},
	}
}

// Options 是日志输出参数，取自配置的 log 段；Dir 是 <data_dir>/logs。
type Options struct {
	Level        string // debug / info / warn / error
	Format       string // 标准输出格式：json / console
	ToStdout     bool
	ToFile       bool
	Dir          string
	MaxSizeBytes int64 // 单个文件轮转大小（按 MiB 轮转）
	MaxBackups   int
	MaxAgeDays   int
	Compress     bool
}

type config struct {
	level      zerolog.Level
	format     string // "json" | "console"
	toStdout   bool
	toFile     bool
	dir        string
	instance   string
	maxSizeMB  int
	maxBackups int
	maxAgeDays int
	compress   bool
}

// instance 是本进程在日志里的身份：进程号@主机名（多副本、同主机多进程都能区分）。
var instance = func() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	return fmt.Sprintf("%d@%s", os.Getpid(), host)
}()

var (
	configMu sync.Mutex
	// current 是生效的输出参数；Configure 之前只写标准输出（console、info 级）。
	current = config{level: zerolog.InfoLevel, format: "console", toStdout: true, instance: instance}
)

// Configure 设定日志输出参数并让下一条日志按它重建输出端。入口加载配置后、业务日志写出之前调用。
func Configure(o Options) {
	configMu.Lock()
	current = config{
		level:      parseLevel(o.Level),
		format:     o.Format,
		toStdout:   o.ToStdout,
		toFile:     o.ToFile,
		dir:        o.Dir,
		instance:   instance,
		maxSizeMB:  int(o.MaxSizeBytes >> 20),
		maxBackups: o.MaxBackups,
		maxAgeDays: o.MaxAgeDays,
		compress:   o.Compress,
	}
	configMu.Unlock()
	// 日志目录可能变了：交还旧目录里的编号，下一次需要日志名时在新目录里重新占
	processMu.Lock()
	releaseSlotLocked()
	processMu.Unlock()
	output.reset()
}

func loadConfig() config {
	configMu.Lock()
	defer configMu.Unlock()
	return current
}

var (
	processMu   sync.Mutex
	processName string
	// held 是本进程占着的编号：首次需要日志名时按当时的日志目录与组件名占，两者变了即交还。
	held *slot
)

// SetProcess 设定本进程的组件名（日志文件 logs/<组件>[-<编号>].log）。入口在补齐环境之后、写出任何
// 日志之前调用一次：之后的首条日志按此时的环境构建输出端。
func SetProcess(name string) {
	processMu.Lock()
	processName = name
	releaseSlotLocked()
	processMu.Unlock()
	output.reset()
}

// LogName 返回本进程的日志名：日志文件名去掉 .log。只有一份时是组件名（runner），同一个日志目录里
// 已有同名组件在跑时是组件名接编号（runner-2）；serve 部署是 serve。运行记录（agent_run.process）
// 存的就是它，从一轮 run 找到它的日志靠两处同一个写法。不写日志文件时没有编号可占，是组件名。
func LogName() string { return currentProcess() }

// currentProcess 返回日志名，需要时先占编号。
func currentProcess() string {
	cfg := loadConfig()
	processMu.Lock()
	defer processMu.Unlock()
	component := componentName()
	if !cfg.toFile || cfg.dir == "" {
		return component
	}
	if held == nil || held.component != component || held.dir != cfg.dir {
		releaseSlotLocked()
		held = claimSlot(cfg.dir, component)
	}
	return held.name
}

// releaseSlotLocked 交还占着的编号。调用方持 processMu。
func releaseSlotLocked() {
	if held != nil {
		_ = held.close()
		held = nil
	}
}

// componentName 返回组件名。调用方持锁。
func componentName() string {
	if processName != "" {
		return processName
	}
	if len(os.Args) == 0 || os.Args[0] == "" {
		return "app"
	}
	return filepath.Base(os.Args[0])
}

// zerolog 的字段名、时间格式、caller 格式是普通包级变量，每条日志都会读：只能在任何日志写出
// 之前设定一次。它们不随环境变化，放在包初始化里。
func init() {
	zerolog.MessageFieldName = "message"
	zerolog.ErrorFieldName = "error"
	zerolog.TimeFieldFormat = time.RFC3339Nano
	zerolog.CallerMarshalFunc = shortCaller
}

// applyGlobals 应用随环境变化的全局设置（级别；zerolog 以原子操作读写，可随时调用）。
func applyGlobals(cfg config) {
	zerolog.SetGlobalLevel(cfg.level)
}

// shortCaller 把 /abs/path/to/pkg/file.go 缩成 pkg/file.go:line。
// 规则：去掉前导 /，保留最后两段（不足两段就保留全部）。
func shortCaller(_ uintptr, file string, line int) string {
	s := strings.TrimLeft(file, "/")
	count := 0
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' {
			count++
			if count == 2 {
				s = s[i+1:]
				break
			}
		}
	}
	return s + ":" + strconv.Itoa(line)
}

// fileWriters 进程内共享 *lumberjack.Logger 缓存，键为绝对文件路径。
// 所有 logx.New 拿到同一个实例，避免多 fd 同写一个文件交错 + 轮转踩踏。
var (
	fileWritersMu sync.Mutex
	fileWriters   = map[string]*lumberjack.Logger{}
)

func sharedFileWriter(path string, cfg config) *lumberjack.Logger {
	fileWritersMu.Lock()
	defer fileWritersMu.Unlock()
	if w, ok := fileWriters[path]; ok {
		return w
	}
	w := &lumberjack.Logger{
		Filename:   path,
		MaxSize:    cfg.maxSizeMB,
		MaxBackups: cfg.maxBackups,
		MaxAge:     cfg.maxAgeDays,
		Compress:   cfg.compress,
	}
	fileWriters[path] = w
	return w
}

// closeFiles 关闭并忘掉全部日志文件、交还编号，下一条日志重新打开（测试用：Windows 上打开着的
// 文件删不掉）。
func closeFiles() {
	fileWritersMu.Lock()
	for path, w := range fileWriters {
		_ = w.Close()
		delete(fileWriters, path)
	}
	fileWritersMu.Unlock()
	processMu.Lock()
	releaseSlotLocked()
	processMu.Unlock()
	output.reset()
}

// colorful 报告控制台输出是否着色：只在输出是终端时着色（被 systemd / launchd / Windows 服务
// 接管或重定向到文件时，颜色控制码会成为日志里的乱码），并遵守 NO_COLOR 约定。
func colorful(f *os.File) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func buildWriter(cfg config) io.Writer {
	var ws []io.Writer
	if cfg.toStdout {
		if cfg.format == "console" {
			ws = append(ws, newConsoleWriter(os.Stdout, !colorful(os.Stdout)))
		} else {
			ws = append(ws, os.Stdout)
		}
	}
	if cfg.toFile {
		if err := os.MkdirAll(cfg.dir, 0o750); err == nil {
			ws = append(ws, sharedFileWriter(filepath.Join(cfg.dir, currentProcess()+".log"), cfg))
		} else {
			fmt.Fprintf(os.Stderr, "logx: 创建日志目录 %s 失败: %v\n", cfg.dir, err)
		}
	}
	switch len(ws) {
	case 0:
		return io.Discard
	case 1:
		return ws[0]
	default:
		return zerolog.MultiLevelWriter(ws...)
	}
}

func parseLevel(s string) zerolog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return zerolog.DebugLevel
	case "warn", "warning":
		return zerolog.WarnLevel
	case "error":
		return zerolog.ErrorLevel
	default:
		return zerolog.InfoLevel
	}
}

// Recover 返回 defer 用的 recover 处理：panic 转错误日志。
func Recover(service, msg string) {
	if r := recover(); r != nil {
		logger := New(service)
		logger.Error().
			Interface("panic", r).
			Msg(msg)
	}
}

// Go 以带 recover 的独立 goroutine 启动 fn：panic 转错误日志，避免单个后台
// 协程 panic 拖垮整个进程（runner 是长驻服务，agent 循环/持久化循环/事件
// 总线等均经此启动）。
func Go(logger zerolog.Logger, name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Error().
					Interface("panic", r).
					Str("goroutine", name).
					Msg("后台协程 panic 已捕获")
			}
		}()
		fn()
	}()
}
