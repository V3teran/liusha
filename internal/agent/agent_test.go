package agent

import (
	"errors"
	"slices"
	"testing"

	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/override"
)

func catalog() Catalog {
	return Catalog{
		FunctionTools: func() []string { return []string{"a", "b"} },
		CliTools:      func() []string { return []string{"nmap", "sqlmap", "nuclei"} },
		Skills:        func() []string { return []string{"bac", "browser-use"} },
	}
}

func TestResolve_DefaultsWithoutOverrides(t *testing.T) {
	b, _ := builtin.AgentByCode("executor")
	p, err := Resolve(b, nil, catalog())
	if err != nil {
		t.Fatal(err)
	}
	if p.Code != "executor" || p.Charter != b.Charter || !slices.Equal(p.CliTools, []string{"*"}) {
		t.Fatalf("无自定义时生效值即出厂值: %+v", p.Config)
	}
}

// 出厂为「全部」时取消某 CLI 工具：按全集展开再减去。
func TestResolve_WildcardMinusOne(t *testing.T) {
	b, _ := builtin.AgentByCode("executor")
	ov := override.Overrides{FieldCliTools: {Removed: override.Strings([]string{"sqlmap"})}}
	p, err := Resolve(b, ov, catalog())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.CliTools, []string{"nmap", "nuclei"}) {
		t.Fatalf("生效 CLI 工具 = %v", p.CliTools)
	}
}

// 名册固定四个人、固定次序：给进来的生效配置是什么次序不影响名册，缺的成员沿用出厂的——名册不因为
// 读不到某一份自定义而少一个人；读得到的那一份（改过的显示名与职责）照它显示。
func TestTeam(t *testing.T) {
	monitor, _ := builtin.AgentByCode("monitor")
	team := Team([]Agent{
		{Code: "evaluator", Name: "自定义评估者", Config: Config{Description: "自定义职责"}},
		{Code: monitor.Code, Name: monitor.Name, Config: Defaults(monitor)},
	})
	codes := TeamCodes()
	if len(team) != len(codes) {
		t.Fatalf("名册有 %d 个成员，期望 %d 个", len(team), len(codes))
	}
	for i, code := range codes {
		if team[i].Code != code {
			t.Errorf("名册第 %d 位是 %s，期望 %s", i+1, team[i].Code, code)
		}
	}
	if team[2].Name != "自定义评估者" || team[2].Description != "自定义职责" {
		t.Errorf("读得到的生效配置照它显示: %+v", team[2])
	}
	executor, _ := builtin.AgentByCode("executor")
	if team[1].Name != executor.Name || team[1].Description != executor.Description || team[1].Charter != executor.Charter {
		t.Errorf("缺的成员应沿用出厂配置: %+v", team[1])
	}
	if got := Team(nil); len(got) != len(codes) {
		t.Errorf("没有生效配置时名册仍有四个人，得 %d 个", len(got))
	}
}

func TestValidate(t *testing.T) {
	ok := Config{Charter: "c", Description: "d", MaxIterations: 10}
	if err := Validate(ok); err != nil {
		t.Fatal(err)
	}
	// 0 = 不限；步数没有可设置的上界
	for _, n := range []int{0, 100000} {
		unbounded := ok
		unbounded.MaxIterations = n
		if err := Validate(unbounded); err != nil {
			t.Errorf("每轮最多步数 %d 应被接受：%v", n, err)
		}
	}
	for _, bad := range []Config{
		{Charter: " ", Description: "d", MaxIterations: 10},
		{Charter: "c", Description: "", MaxIterations: 10},
		{Charter: "c", Description: "d", MaxIterations: -1},
	} {
		if err := Validate(bad); !errors.Is(err, override.ErrInvalid) {
			t.Errorf("%+v 应被拒，得 %v", bad, err)
		}
	}
}

// 字段表与 Config 的 json 字段一一对应：漏登记的字段无法自定义，多登记的字段无出厂值。
func TestSchemaCoversConfig(t *testing.T) {
	doc, _ := override.ToDocument(Config{})
	schema := Schema(catalog())
	for name := range doc {
		if _, ok := schema[name]; !ok {
			t.Errorf("Config 字段 %s 未登记到 Schema", name)
		}
	}
	for name := range schema {
		if _, ok := doc[name]; !ok {
			t.Errorf("Schema 字段 %s 不在 Config 中", name)
		}
	}
}
