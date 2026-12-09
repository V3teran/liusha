package finding

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/builtin"
	"github.com/V3teran/liusha/internal/evaluator"
)

// 词表内的取值大小写与空白从宽，词表之外的与空值归入「其他」。
func TestNormalizeClass(t *testing.T) {
	for raw, want := range map[string]string{
		"sql_injection":             "sql_injection",
		" SQL_Injection ":           "sql_injection",
		"flag":                      "flag",
		"other":                     ClassOther,
		"hidden_directory_exposure": ClassOther,
		"other_race_condition":      ClassOther,
		"":                          ClassOther,
	} {
		if got := NormalizeClass(raw); got != want {
			t.Errorf("NormalizeClass(%q) = %q，期望 %q", raw, got, want)
		}
	}
}

// 判定只认词表里的取值（大小写与空白从宽）；空值与词表之外为否——台账筛选据此报 400，而不是筛出空表。
// ClassCodes 与 Classes 同序，取值一一对应。
func TestValidClass(t *testing.T) {
	for in, want := range map[string]bool{
		"sql_injection": true, " SQL_Injection ": true, "other": true,
		"": false, "hidden_directory_exposure": false, "xss": false,
	} {
		if got := ValidClass(in); got != want {
			t.Errorf("ValidClass(%q) = %v，期望 %v", in, got, want)
		}
	}
	infos, codes := Classes(), ClassCodes()
	if len(infos) != len(codes) {
		t.Fatalf("ClassCodes 与 Classes 长度不一: %d vs %d", len(codes), len(infos))
	}
	for i, info := range infos {
		if codes[i] != info.Code {
			t.Fatalf("ClassCodes[%d]=%q 与 Classes[%d].Code=%q 不对应", i, codes[i], i, info.Code)
		}
	}
}

// 词表项各有展示名，取值唯一；不在词表里的按「其他」。CWE 写成 CWE-<编号>。
func TestClassVocabulary(t *testing.T) {
	seen := map[string]bool{}
	cwe := regexp.MustCompile(`^CWE-[1-9][0-9]*$`)
	for _, c := range Classes() {
		if seen[c.Code] {
			t.Errorf("取值重复: %s", c.Code)
		}
		seen[c.Code] = true
		if c.Name == "" {
			t.Errorf("%s 缺展示名", c.Code)
		}
		if c.CWE != "" && !cwe.MatchString(c.CWE) {
			t.Errorf("%s 的 CWE 写法不对: %q", c.Code, c.CWE)
		}
	}
	if Class("nonexistent").Code != ClassOther || Class("sql_injection").CWE != "CWE-89" {
		t.Fatal("按取值查词表不符")
	}
}

// 内置场景向评估者列出的类别与台账词表一致：渗透测试逐项写出「展示名=取值」并以 other 兜底，
// CTF 规定 flag。两边不一致时，评估者按场景给出的类别会被台账归入「其他」。
func TestBuiltinScenariosListVocabulary(t *testing.T) {
	pentest, ok := builtin.ScenarioByCode("pentest")
	if !ok {
		t.Fatal("缺内置场景 pentest")
	}
	ctf, ok := builtin.ScenarioByCode("ctf")
	if !ok {
		t.Fatal("缺内置场景 ctf")
	}
	listed := regexp.MustCompile(`([^，：\s][^，：]*?)=([a-z_]+)`).FindAllStringSubmatch(pentest.Body, -1)
	got := map[string]string{}
	for _, m := range listed {
		got[m[2]] = strings.TrimSpace(m[1])
	}
	for _, c := range Classes() {
		switch c.Code {
		case "flag":
			if !strings.Contains(ctf.Body, "类别填 flag") {
				t.Error("CTF 场景应规定 flag 的类别填 flag")
			}
		case ClassOther:
			if !strings.Contains(pentest.Body, "`other`") {
				t.Error("渗透测试场景应以 other 兜底")
			}
		default:
			if got[c.Code] != c.Name {
				t.Errorf("渗透测试场景应列出「%s=%s」，实际为 %q", c.Name, c.Code, got[c.Code])
			}
			delete(got, c.Code)
		}
	}
	for code := range got {
		t.Errorf("渗透测试场景列出了台账词表之外的类别 %s", code)
	}
}

// 最近一次定义类别约束的迁移列出的取值与词表一致（迁移只能写字面值；词表每加一类都要随一份
// 迁移改约束）。
func TestMigrationListsVocabulary(t *testing.T) {
	files, err := filepath.Glob("../../db/migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	latest, sql := "", ""
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "ADD CONSTRAINT finding_class_check") {
			latest, sql = filepath.Base(f), string(b)
		}
	}
	if latest == "" {
		t.Fatal("没有迁移定义类别约束")
	}
	var listed []string
	for _, m := range regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(sql[strings.Index(sql, "ADD CONSTRAINT finding_class_check"):], -1) {
		listed = append(listed, m[1])
	}
	codes := ClassCodes()
	slices.Sort(codes)
	slices.Sort(listed)
	if !slices.Equal(codes, listed) {
		t.Errorf("迁移 %s 的类别约束 %v 与词表 %v 不一致", latest, listed, codes)
	}
}

// 交付按词表规整类型：词表内的原样，词表之外的与未给出的归入「其他」。
func TestClaimSink_NormalizesClass(t *testing.T) {
	for raw, want := range map[string]string{"sql_injection": "sql_injection", "made_up": ClassOther, "": ClassOther} {
		store := &fakeFindingStore{}
		err := NewClaimSink(store, "run-1").Record(context.Background(), evaluator.ConfirmedClaim{
			TaskID: "t-1", ResultNodeID: "n-1", Statement: "s", Class: raw,
			Evidence: json.RawMessage(`{}`),
		})
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		if got := store.saved[0].Class; got != want {
			t.Errorf("交付 %q 落为 %q，期望 %q", raw, got, want)
		}
	}
}
