package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 覆盖率工具是 CI 的门禁：这里钉住棘轮与下限的判定口径——profile 的解析（拼接块取
// 「出现过即算覆盖」）、包归属（模块路径与相对路径两种写法）、逐包比较与豁免、按
// 最长前缀取下限。

const module = "github.com/V3teran/liusha/"

func write(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const twoPkgProfile = "mode: set\n" +
	module + "internal/alpha/a.go:1.1,2.5 2 1\n" + // alpha：2/2 全覆盖
	module + "internal/beta/b.go:1.1,2.5 2 1\n" + // beta：4 语句，覆盖一半
	module + "internal/beta/b.go:3.1,4.5 2 0\n"

func TestParseProfile_PerPackageAndMerged(t *testing.T) {
	// 拼接的两份 profile（单测 + 集成）：beta 的第二块在第二份里被跑到
	merged := twoPkgProfile + module + "internal/beta/b.go:3.1,4.5 2 1\n"
	got := parseProfile(write(t, "p.out", merged))
	if got["internal/alpha"] < 99.9 {
		t.Fatalf("alpha 应全覆盖: %v", got)
	}
	if got["internal/beta"] < 99.9 {
		t.Fatalf("beta 的块在任一份出现即算覆盖: %v", got)
	}

	got = parseProfile(write(t, "p.out", twoPkgProfile))
	if got["internal/beta"] > 50.1 {
		t.Fatalf("只跑一半时 beta 应是 50%%: %v", got)
	}
}

func TestParseProfile_RelativePathsBelongToSamePackage(t *testing.T) {
	// go test 从模块根跑时 profile 里是相对路径，两种写法归同一个包
	rel := "mode: set\ninternal/gamma/g.go:1.1,2.5 4 1\n"
	got := parseProfile(write(t, "p.out", rel))
	if _, ok := got["internal/gamma"]; !ok {
		t.Fatalf("相对路径应归到 internal/gamma: %v", got)
	}
}

func TestPackageOf_ModulePathAndRelative(t *testing.T) {
	if p := packageOf(module + "internal/foo/bar.go"); p != "internal/foo" {
		t.Fatalf("模块路径: %q", p)
	}
	if p := packageOf("internal/foo/bar.go"); p != "internal/foo" {
		t.Fatalf("相对路径: %q", p)
	}
	if p := packageOf("main.go"); p != "." {
		t.Fatalf("模块根: %q", p)
	}
}

func TestLongestPrefix_ComponentBoundary(t *testing.T) {
	table := map[string]int{"internal/app/": 1, "internal/app/api/": 2, "cmd": 3}
	cases := map[string]struct {
		want int
		ok   bool
	}{
		"internal/app":         {1, true},  // 没有子目录的包自己：清单的键带尾斜杠也命中
		"internal/app/api":     {2, true},  // 最长前缀说了算
		"internal/appx":        {0, false}, // 只是开头相同的另一个包
		"internal/app/api/zzz": {2, true},
		"cmd/liusha":           {3, true}, // 键不带尾斜杠，子包照常命中
		"cmd":                  {3, true},
		"cmdbin":               {0, false},
		"web":                  {0, false},
	}
	for pkg, want := range cases {
		prefix, got, ok := longestPrefix(pkg, table)
		if ok != want.ok || got != want.want {
			t.Fatalf("%s: 得到 (%q, %d, %v)，想要 (…, %d, %v)", pkg, prefix, got, ok, want.want, want.ok)
		}
	}
}

// evalCompare 用构造的清单跑一遍完整比较，返回退出码与输出（runCompare 自身不退出）。
// 判定函数与 main 从文件装配出来的是同两个（exemptIn / floorOf），不另写一份。
func evalCompare(t *testing.T, baselineJSON string, profile string, exemptions map[string]string, floors map[string]float64) (int, string) {
	t.Helper()
	perPkg := parseProfile(write(t, "p.out", profile))
	var base map[string]float64
	if err := json.Unmarshal([]byte(baselineJSON), &base); err != nil {
		t.Fatal(err)
	}

	saved := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := runCompare(base, perPkg, exemptIn(exemptions), floorOf(floors), len(floors) > 0, 0.05)
	os.Stdout = saved
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return code, string(out)
}

const fullBaseline = `{"internal/alpha":100,"internal/beta":50}`

func TestRatchet_FailOnRegressionAndVanish(t *testing.T) {
	// beta 100 基线对 50 现值是下降；基线里有而 profile 里没有的包算消失
	code, out := evalCompare(t,
		`{"internal/alpha":100,"internal/beta":100,"internal/gone":50}`,
		twoPkgProfile, nil, nil)
	if code != 1 {
		t.Fatalf("下降与消失都该失败: %s", out)
	}
	if !strings.Contains(out, "下降") || !strings.Contains(out, "消失") {
		t.Fatalf("输出应写明下降与消失: %s", out)
	}
}

func TestRatchet_PassesWhenNothingRegressed(t *testing.T) {
	code, out := evalCompare(t, fullBaseline, twoPkgProfile, nil, nil)
	if code != 0 {
		t.Fatalf("无下降应通过: %s", out)
	}
	if !strings.Contains(out, "棘轮通过") {
		t.Fatalf("只开棘轮时说棘轮通过: %s", out)
	}
}

func TestRatchet_ExemptPackagesIgnored(t *testing.T) {
	code, out := evalCompare(t,
		`{"internal/alpha":100,"internal/beta":100}`,
		twoPkgProfile, map[string]string{"internal/beta": "装配代码"}, nil)
	if code != 0 {
		t.Fatalf("豁免的包不参与比较: %s", out)
	}
}

func TestRatchet_ExemptPrefixCoversThePackageItself(t *testing.T) {
	// 清单里的键习惯带尾斜杠（`internal/beta/`）：没有子目录的包自己也要被豁免，否则它照常
	// 参与棘轮与下限门。beta 的基线 100 对现值 50 本该报下降，豁免之后应当通过。
	code, out := evalCompare(t,
		`{"internal/alpha":100,"internal/beta":100}`,
		twoPkgProfile, map[string]string{"internal/beta/": "测试基建"}, map[string]float64{"internal/": 80})
	if code != 0 {
		t.Fatalf("带尾斜杠的豁免键没豁免包自己: %s", out)
	}
}

func TestFloors_PrefixStaysWithinThePackageTree(t *testing.T) {
	// `internal/gam` 的 90 只是它自己这一棵的下限：开头相同的另一个包 internal/gamma 不受它约束，
	// 只受 `internal/` 的 10。gamma 一半覆盖，介于两条线之间——下限若按字符串前缀匹配，
	// 它会被 90 判成未达标。
	profile := twoPkgProfile + "internal/gamma/g.go:1.1,2.5 2 1\ninternal/gamma/g.go:3.1,4.5 2 0\n"
	code, out := evalCompare(t, fullBaseline, profile, nil,
		map[string]float64{"internal/gam": 90, "internal/": 10})
	if code != 0 || strings.Contains(out, "未达标") {
		t.Fatalf("`internal/gam` 的下限不得波及 internal/gamma: code=%d %s", code, out)
	}
}

func TestFloors_UnderFloorFailsAndPassMessageNamesFloors(t *testing.T) {
	// 两个前缀都命中时最长前缀说了算；beta 50 低于它的 80 下限，即使没下降也失败
	code, out := evalCompare(t, fullBaseline, twoPkgProfile, nil,
		map[string]float64{"internal/": 30, "internal/beta": 80})
	if code != 1 {
		t.Fatalf("低于下限应失败: %s", out)
	}
	if !strings.Contains(out, "未达标") {
		t.Fatalf("输出应写明未达标: %s", out)
	}

	// 下限都在线之内：通过的消息写明「不低于分层下限」
	code, out = evalCompare(t, fullBaseline, twoPkgProfile, nil,
		map[string]float64{"internal/": 30})
	if code != 0 {
		t.Fatalf("都过线应通过: %s", out)
	}
	if !strings.Contains(out, "不低于分层下限") {
		t.Fatalf("开下限时通过消息不同: %s", out)
	}
}

func TestFloors_AbsentMeansRatchetOnly(t *testing.T) {
	// 空下限清单（文件缺席的等价形态）：只做棘轮
	code, out := evalCompare(t, fullBaseline, twoPkgProfile, nil, map[string]float64{})
	if code != 0 {
		t.Fatalf("空下限清单照常棘轮: %s", out)
	}
	if !strings.Contains(out, "棘轮通过") {
		t.Fatalf("未开下限时说棘轮通过: %s", out)
	}
}
