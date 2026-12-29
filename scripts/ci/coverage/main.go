// coverage 是覆盖率棘轮的本地工具：读一份跨包的覆盖率 profile（go test -coverpkg=./...
// 产出），按包算覆盖率，与已提交的基线逐包比较；任何一个包下降了就失败。
//
// 用法：
//
//	go run ./scripts/ci/coverage -baseline scripts/ci/coverage/go-baseline.json -profile cover.out
//	go run ./scripts/ci/coverage -baseline ... -profile cover.out -update   # 重新生成基线
//
// 单测与集成两段各产一份 profile 时，把两份直接拼接喂进来即可（重复的块取「出现过
// 即算覆盖」，计数相加没有意义，这里只看 >0）。
//
// 基线是 JSON：包导入路径 → 覆盖率百分数（一位小数；encoding/json 对 map 按键排序，
// 重复生成时 diff 稳定）。豁免写在旁边的 go-exemptions.json：包前缀 → 理由；豁免的
// 包不参与比较（装配、入口这类只能靠系统测试触达的代码）。前缀按路径分量匹配，
// 写不写尾斜杠都认（见 longestPrefix）。
//
// 下限门（go-floors.json）：包前缀 → 覆盖率下限百分数。棘轮只防回退，下限是绝对线——
// 没到线的包（按最长前缀取值）即使没下降也算失败。文件缺席时不开下限（分层的线要在
// 各层补齐达标后才写数值）。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

func main() {
	baselinePath := flag.String("baseline", "", "基线 JSON（包路径 → 覆盖率百分数）")
	profilePath := flag.String("profile", "", "go test -coverpkg 产出的覆盖率 profile（多份直接拼接）")
	exemptionsPath := flag.String("exemptions", "scripts/ci/coverage/go-exemptions.json", "豁免清单 JSON（前缀 → 理由）")
	floorsPath := flag.String("floors", "scripts/ci/coverage/go-floors.json", "下限清单 JSON（前缀 → 下限百分数）；文件缺席时不开下限")
	update := flag.Bool("update", false, "不比较，把当前覆盖率写成新基线")
	tolerance := flag.Float64("tolerance", 0.5, "允许的下降幅度（百分点），吸收跨平台测量抖动（macOS 与 Linux 的集成覆盖贡献差 0.2–0.4 个点）")
	flag.Parse()
	if *baselinePath == "" || *profilePath == "" {
		flag.Usage()
		os.Exit(2)
	}

	perPkg := parseProfile(*profilePath)

	exemptions := map[string]string{}
	if raw, err := os.ReadFile(*exemptionsPath); err == nil { // #nosec G304 // 路径来自 CI/命令行参数
		if err := json.Unmarshal(raw, &exemptions); err != nil {
			fatal("豁免清单 %s: %v", *exemptionsPath, err)
		}
	}
	exempt := exemptIn(exemptions)

	// 下限清单缺席时不打开下限门（分层的线要在各层补齐达标后才写数值）。
	floors := map[string]float64{}
	if raw, err := os.ReadFile(*floorsPath); err == nil { // #nosec G304 // 路径来自 CI/命令行参数
		if err := json.Unmarshal(raw, &floors); err != nil {
			fatal("下限清单 %s: %v", *floorsPath, err)
		}
	}

	if *update {
		out := map[string]float64{}
		for pkg, pct := range perPkg {
			if _, why := exempt(pkg); why {
				continue
			}
			out[pkg] = round(pct)
		}
		raw, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			fatal("序列化基线: %v", err)
		}
		// 基线不是机密，但按 gosec 的口径收紧到属主可读写。
		err = os.WriteFile(*baselinePath, append(raw, '\n'), 0o600)
		if err != nil {
			fatal("写基线 %s: %v", *baselinePath, err)
		}
		fmt.Printf("基线已更新：%d 个包\n", len(out))
		return
	}

	os.Exit(runCompare(loadBaseline(*baselinePath), perPkg, exempt, floorOf(floors), len(floors) > 0, *tolerance))
}

// longestPrefix 报告 pkg 在表里命中的最长前缀。前缀按路径分量匹配：pkg 等于前缀，或在前缀
// 之后紧跟一个斜杠——前缀写不写尾斜杠都认，`internal/app` 与 `internal/app/api` 都命中
// `internal/app/`，`internal/appx` 不命中。字符串前缀会把同开头的另一个包也算进来，而漏掉
// 没有子目录的包自己。
func longestPrefix[V any](pkg string, table map[string]V) (prefix string, val V, ok bool) {
	for p, v := range table {
		p = strings.TrimSuffix(p, "/")
		if (pkg == p || strings.HasPrefix(pkg, p+"/")) && len(p) > len(prefix) {
			prefix, val, ok = p, v, true
		}
	}
	return prefix, val, ok
}

// exemptIn 把豁免清单变成判定：命中即豁免，连同命中的前缀与理由。
func exemptIn(table map[string]string) func(string) (string, bool) {
	return func(pkg string) (string, bool) {
		prefix, why, ok := longestPrefix(pkg, table)
		return why + "（前缀 " + prefix + "）", ok
	}
}

// floorOf 把下限清单变成判定：同一包命中多个前缀时最具体的那条说了算。
func floorOf(table map[string]float64) func(string) (float64, bool) {
	return func(pkg string) (float64, bool) {
		_, limit, ok := longestPrefix(pkg, table)
		return limit, ok
	}
}

// runCompare 执行棘轮与下限检查，返回退出码（0 通过 / 1 失败）。输入是构造好的三份清单与
// 两个判定闭包——main 从文件装配它们，工具自身的测试直接构造，同一个口径两种来源。
func runCompare(
	baseline map[string]float64,
	perPkg map[string]float64,
	exempt func(string) (string, bool),
	floor func(string) (float64, bool),
	floorsEnabled bool,
	tolerance float64,
) int {
	var regressed, gone []string
	for pkg, want := range baseline {
		if _, why := exempt(pkg); why {
			continue
		}
		got, ok := perPkg[pkg]
		if !ok {
			gone = append(gone, pkg)
			continue
		}
		if got < want-tolerance {
			regressed = append(regressed, fmt.Sprintf("%s: %.1f → %.1f", pkg, want, got))
		}
	}
	sort.Strings(regressed)
	sort.Strings(gone)
	for _, r := range regressed {
		fmt.Printf("下降  %s\n", r)
	}
	for _, g := range gone {
		fmt.Printf("消失  %s（包没了，或没有任何测试再碰到它）\n", g)
	}
	var under []string
	for pkg, got := range perPkg {
		if _, why := exempt(pkg); why {
			continue
		}
		if limit, ok := floor(pkg); ok && got < limit {
			under = append(under, fmt.Sprintf("%s: %.1f（下限 %.0f）", pkg, got, limit))
		}
	}
	sort.Strings(under)
	for _, u := range under {
		fmt.Printf("未达标  %s\n", u)
	}
	if len(regressed) > 0 || len(gone) > 0 || len(under) > 0 {
		return 1
	}
	if len(under) == 0 && len(regressed) == 0 && len(gone) == 0 && floorsEnabled {
		fmt.Printf("覆盖率通过：%d 个包无一下降，且都不低于分层下限\n", len(baseline))
		return 0
	}
	fmt.Printf("覆盖率棘轮通过：%d 个包无一下降\n", len(baseline))
	return 0
}

// loadBaseline 读基线 JSON（包路径 → 覆盖率百分数）。
func loadBaseline(path string) map[string]float64 {
	raw, err := os.ReadFile(path) // #nosec G304 // 路径来自 CI/命令行参数
	if err != nil {
		fatal("读基线 %s: %v", path, err)
	}
	var baseline map[string]float64
	if err := json.Unmarshal(raw, &baseline); err != nil {
		fatal("解析基线 %s: %v", path, err)
	}
	return baseline
}

// parseProfile 解析 profile 并按包聚合覆盖率。同一块的行在拼接的 profile 里可能出现多次
// （单测、集成各跑了一遍），出现过的任一行计数 >0 即算覆盖。
func parseProfile(path string) map[string]float64 {
	raw, err := os.ReadFile(path) // #nosec G304 // 路径来自 CI/命令行参数
	if err != nil {
		fatal("读 profile %s: %v", path, err)
	}
	type key struct {
		file           string
		sl, sc, el, ec int
	}
	stmts := map[key]int{}
	covered := map[key]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "mode:") {
			continue
		}
		// 形如 github.com/V3teran/liusha/internal/foo/bar.go:12.34,56.78 2 1
		parts := strings.Fields(line)
		if len(parts) != 3 {
			fatal("profile %s 有不认识的行: %s", path, line)
		}
		stmt, err1 := strconv.Atoi(parts[1])
		hits, err2 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil {
			fatal("profile %s 有不认识的行: %s", path, line)
		}
		block, tail, found := strings.Cut(parts[0], ":")
		if !found {
			fatal("profile %s 的块没有行列信息: %s", path, line)
		}
		s, e, ok := strings.Cut(tail, ",")
		if !ok {
			fatal("profile %s 的块没有区间: %s", path, line)
		}
		k := key{file: block, sl: num(s), sc: col(s), el: num(e), ec: col(e)}
		stmts[k] = stmt
		if hits > 0 {
			covered[k] = true
		}
	}
	perPkg := map[string]*[2]int{} // 包 → [覆盖语句数, 总语句数]
	for k, stmt := range stmts {
		pkg := packageOf(k.file)
		agg := perPkg[pkg]
		if agg == nil {
			agg = &[2]int{}
			perPkg[pkg] = agg
		}
		agg[1] += stmt
		if covered[k] {
			agg[0] += stmt
		}
	}
	out := map[string]float64{}
	for pkg, agg := range perPkg {
		if agg[1] == 0 {
			continue
		}
		out[pkg] = float64(agg[0]) / float64(agg[1]) * 100
	}
	return out
}

// packageOf 从 profile 的文件路径取包导入路径：模块路径之后的部分去掉文件名。
func packageOf(file string) string {
	const module = "github.com/V3teran/liusha/"
	if i := strings.LastIndex(file, module); i >= 0 {
		p := file[i+len(module):]
		if s := strings.LastIndexByte(p, '/'); s >= 0 {
			return p[:s]
		}
		return "." // 模块根的文件（main 包）
	}
	// 相对路径写法（go test 从模块根跑时）：internal/foo/bar.go
	if s := strings.LastIndexByte(file, '/'); s >= 0 {
		return file[:s]
	}
	return "."
}

// num 取 "12.34" 里的行号。
func num(s string) int {
	i := strings.IndexByte(s, '.')
	if i >= 0 {
		s = s[:i]
	}
	n, _ := strconv.Atoi(s)
	return n
}

// col 取 "12.34" 里的列号。
func col(s string) int {
	if i := strings.IndexByte(s, '.'); i >= 0 {
		n, _ := strconv.Atoi(s[i+1:])
		return n
	}
	return 0
}

func round(v float64) float64 { return math.Round(v*10) / 10 }

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}
