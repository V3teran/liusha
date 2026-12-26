// web 是前端覆盖率的本地棘轮工具：读 vitest --coverage（json-summary）产出，按目录聚合
// （src/<一级目录> 与 src/features/<领域>），与已提交的基线逐目录比较；任何一个目录下降了就失败。
//
// 用法：
//
//	go run ./scripts/ci/coverage/web -baseline scripts/ci/coverage/web-baseline.json -summary web/coverage/coverage-summary.json
//	go run ./scripts/ci/coverage/web -baseline ... -summary ... -update   # 重新生成基线
//
// 基线是 JSON：目录 → 行覆盖率百分数（一位小数）。豁免内建：测试自己的代码（src/test）不参与。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type summaryEntry struct {
	Lines struct {
		Pct float64 `json:"pct"`
	} `json:"lines"`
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

	// 按目录聚合：行覆盖的加权平均（以覆盖行数计权重）。
	type agg struct {
		covered, total float64
	}
	dirs := map[string]*agg{}
	strip := "src/"
	for file, e := range files {
		if strings.HasSuffix(file, "*") || !strings.Contains(file, "src/") {
			continue // 汇总文件的「All files」行与测试目录外的产物
		}
		rel := file[strings.Index(file, "src/"):]
		rel = strings.TrimPrefix(rel, strip)
		dir := filepath.Dir("src/" + rel)
		switch {
		case strings.HasPrefix(rel, "features/"):
			parts := strings.SplitN(rel, "/", 3)
			dir = "src/features/" + parts[1]
		case strings.HasPrefix(rel, "api/"), strings.HasPrefix(rel, "components/"), strings.HasPrefix(rel, "lib/"),
			strings.HasPrefix(rel, "hooks/"), strings.HasPrefix(rel, "stores/"), strings.HasPrefix(rel, "layout/"):
			dir = "src/" + rel[:strings.Index(rel, "/")]
		case strings.HasPrefix(rel, "test/"):
			continue // 测试自己的代码不参与
		default:
			dir = filepath.Dir(dir)
		}
		if a, ok := dirs[dir]; ok {
			a.covered += e.Lines.Pct
			a.total++
		} else {
			dirs[dir] = &agg{covered: e.Lines.Pct, total: 1}
		}
	}

	current := map[string]float64{}
	for dir, a := range dirs {
		current[dir] = round(a.covered / a.total)
	}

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

	names := make([]string, 0, len(baseline))
	for dir := range baseline {
		names = append(names, dir)
	}
	sort.Strings(names)
	failed := false
	for _, dir := range names {
		cur, ok := current[dir]
		if !ok {
			fmt.Printf("✗ %s：基线里有、本次覆盖率里没有（目录改名了？）\n", dir)
			failed = true
			continue
		}
		if cur < baseline[dir]-*tolerance {
			fmt.Printf("✗ %s：%s 下降到 %s（基线 %s，容忍 %.1f）\n",
				dir, pct(baseline[dir]), pct(cur), pct(baseline[dir]), *tolerance)
			failed = true
		}
	}
	// 新目录不拦（新增代码的覆盖从下一次基线更新收进来），只在 stdout 说明。
	for dir, cur := range current {
		if _, ok := baseline[dir]; !ok {
			fmt.Printf("… 新目录 %s：%s（不参与本次比较）\n", dir, pct(cur))
		}
	}
	if failed {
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
