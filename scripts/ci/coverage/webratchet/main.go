// webratchet 是前端覆盖率的本地棘轮工具：读 vitest --coverage（json-summary）产出，按目录聚合
// （src/<一级目录> 与 src/features/<领域>），与已提交的基线逐目录比较；任何一个目录下降了就失败。
//
// 用法：
//
//	go run ./scripts/ci/coverage/webratchet -baseline scripts/ci/coverage/web-baseline.json -summary web/coverage/coverage-summary.json
//	go run ./scripts/ci/coverage/webratchet -baseline ... -summary ... -update   # 重新生成基线
//
// 基线是 JSON：目录 → 行覆盖率百分数（一位小数）。豁免内建：测试自己的代码（src/test）不参与。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path"
	"sort"
	"strings"
)

// summaryEntry 是 json-summary 里一个文件的条目。只用行覆盖的行数：目录覆盖率由行数算出，
// 不读每文件已经算好的百分数（istanbul 对没有语句的文件把它写成文本 "Unknown"）。
type summaryEntry struct {
	Lines struct {
		Total   int `json:"total"`
		Covered int `json:"covered"`
	} `json:"lines"`
}

// sourceRel 取文件路径里前端源码根之后的部分（`src/…`），不在源码根下返回 false。
// 汇总的键是绝对路径：仓库若检出在本身带 src/ 的路径下（如 ~/src/liusha），第一个 `src/`
// 是别人的——取最后一个，且它前面必须是路径分隔符（`mysrc/` 不算）。分隔符先统一成正斜杠。
func sourceRel(file string) (string, bool) {
	file = strings.ReplaceAll(file, `\`, "/")
	i := strings.LastIndex(file, "src/")
	if i < 0 || i > 0 && file[i-1] != '/' {
		return "", false
	}
	return file[i:], true
}

// dirOf 报告源码文件归哪个目录：features 按领域分，其余一级目录各成一目录，不在这几个
// 目录下的（pages/ 下的页面与源码根下的文件）按所在目录；测试自己的代码（src/test）不参与。
func dirOf(rel string) (string, bool) {
	for _, top := range []string{"features/", "api/", "components/", "lib/", "hooks/", "stores/", "layout/"} {
		if strings.HasPrefix(rel, "src/"+top) {
			rest := strings.TrimPrefix(rel, "src/"+top)
			if top == "features/" {
				if i := strings.IndexByte(rest, '/'); i >= 0 {
					return "src/features/" + rest[:i], true
				}
			} else {
				return "src/" + strings.TrimSuffix(top, "/"), true
			}
		}
	}
	if strings.HasPrefix(rel, "src/test/") {
		return "", false
	}
	return path.Dir(rel), true // 汇总的键一律是正斜杠路径，不用 filepath（Windows 上会给出反斜杠）
}

// aggregate 按目录聚合各文件的行覆盖：目录覆盖率是它下面全部文件的覆盖行数之和除以总行数之和
// （以行数计权重）。等权的百分数平均让一个十行的小文件与一个两千行的大文件同权，增删一个小文件
// 就能把目录的数字拉过容忍线。
func aggregate(files map[string]summaryEntry) map[string]float64 {
	type lines struct{ covered, total int }
	dirs := map[string]*lines{}
	for file, e := range files {
		rel, ok := sourceRel(file)
		if !ok {
			continue
		}
		dir, ok := dirOf(rel)
		if !ok {
			continue
		}
		a := dirs[dir]
		if a == nil {
			a = &lines{}
			dirs[dir] = a
		}
		a.covered += e.Lines.Covered
		a.total += e.Lines.Total
	}
	out := make(map[string]float64, len(dirs))
	for dir, a := range dirs {
		if a.total == 0 {
			continue // 只有类型与常量的目录没有可覆盖的行
		}
		out[dir] = round(float64(a.covered) / float64(a.total) * 100)
	}
	return out
}

// compare 逐目录比较：返回失败的目录与原因（空即通过），以及基线里没有的新目录。
// 新目录不拦（新增代码的覆盖从下一次基线更新收进来），只说明。
func compare(baseline, current map[string]float64, tolerance float64) (failures, added []string) {
	for dir, want := range baseline {
		got, ok := current[dir]
		switch {
		case !ok:
			failures = append(failures, fmt.Sprintf("%s：基线里有、本次覆盖率里没有（目录改名了？）", dir))
		case got < want-tolerance:
			failures = append(failures, fmt.Sprintf("%s：%s 下降到 %s（容忍 %.1f）", dir, pct(want), pct(got), tolerance))
		}
	}
	for dir, got := range current {
		if _, ok := baseline[dir]; !ok {
			added = append(added, fmt.Sprintf("%s：%s", dir, pct(got)))
		}
	}
	sort.Strings(failures)
	sort.Strings(added)
	return failures, added
}

func main() {
	baselinePath := flag.String("baseline", "scripts/ci/coverage/web-baseline.json", "基线 JSON（目录 → 行覆盖率百分数）")
	summaryPath := flag.String("summary", "web/coverage/coverage-summary.json", "vitest --coverage --coverage.reporter=json-summary 的产出")
	update := flag.Bool("update", false, "不比较，把当前覆盖率写成新基线")
	tolerance := flag.Float64("tolerance", 0.2, "允许的下降幅度（百分点），吸收浮点抖动")
	flag.Parse()

	raw, err := os.ReadFile(*summaryPath)
	if err != nil {
		fatal("覆盖率汇总 %s: %v（先在 web/ 下跑 pnpm test:coverage）", *summaryPath, err)
	}
	var files map[string]summaryEntry
	if err := json.Unmarshal(raw, &files); err != nil {
		fatal("覆盖率汇总解析: %v", err)
	}
	current := aggregate(files)

	if *update {
		writeBaseline(*baselinePath, current)
		fmt.Printf("基线已更新：%d 个目录\n", len(current))
		return
	}

	baseline := map[string]float64{}
	raw, err = os.ReadFile(*baselinePath)
	if err != nil {
		fatal("基线 %s: %v（先 -update 生成）", *baselinePath, err)
	}
	if err := json.Unmarshal(raw, &baseline); err != nil {
		fatal("基线解析: %v", err)
	}

	failures, added := compare(baseline, current, *tolerance)
	for _, f := range failures {
		fmt.Printf("✗ %s\n", f)
	}
	for _, a := range added {
		fmt.Printf("… 新目录 %s（不参与本次比较）\n", a)
	}
	if len(failures) > 0 {
		os.Exit(1)
	}
	fmt.Printf("前端覆盖率棘轮通过：%d 个目录\n", len(baseline))
}

func round(v float64) float64 { return math.Round(v*10) / 10 }
func pct(v float64) string    { return fmt.Sprintf("%.1f%%", v) }

func writeBaseline(path string, m map[string]float64) {
	raw, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		fatal("写基线: %v", err)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}
