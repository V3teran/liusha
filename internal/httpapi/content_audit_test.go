package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/configstore"
	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/finding"
	"github.com/V3teran/liusha/internal/scenariostore"
	"github.com/V3teran/liusha/internal/search"
)

// 处置发现、知识库、搜索服务顺序、通用约束与审批规则的删除恢复的写操作审计。口径与出厂内容一致：
// 按字段修改的记各字段写入前后的值，没变的不落；删除记下删的是哪一个；没做成的不落。

// 人工处置发现落 finding.set：目标是发现，详情认得出是哪一条（序号与摘要），并记状态、严重级别、
// 备注写入前后的值。三样都没变的处置不算发生过的操作，不落；不合法、不存在的也不落。
func TestFindingTriage_Audited(t *testing.T) {
	const id = "99999999-9999-4999-8999-999999999999"
	fk := &fakeFindings{rows: []finding.LedgerRow{{Finding: finding.Finding{
		ID: id, Seq: 7, Host: "t.local", Summary: "登录接口未鉴权", Severity: "medium", Status: "open",
	}}}}
	aud := &fakeOpAudit{}
	_, do := auditServer(t, Deps{Findings: fk}, aud)

	if code, resp := do(http.MethodPatch, "/findings/"+id+"/status", map[string]any{"status": "confirmed", "severity": "high", "note": "已复现"}); code != http.StatusOK {
		t.Fatalf("处置应 200，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionFindingSet, "finding", id, map[string]any{
		"seq": float64(7), "summary": "登录接口未鉴权",
		"changes": map[string]any{
			"status":   change("open", "confirmed"),
			"severity": change("medium", "high"),
			"note":     change("", "已复现"),
		},
	})

	// 同样的处置再提交一次：没变
	if code, _ := do(http.MethodPatch, "/findings/"+id+"/status", map[string]any{"status": "confirmed", "severity": "high", "note": "已复现"}); code != http.StatusOK {
		t.Fatalf("处置应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "同样的处置")

	// 只改备注：只记备注；严重级别留空即保留原值，不算改动
	if code, _ := do(http.MethodPatch, "/findings/"+id+"/status", map[string]any{"status": "confirmed", "note": "误报，接口有网关鉴权"}); code != http.StatusOK {
		t.Fatalf("处置应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionFindingSet, "finding", id, map[string]any{
		"seq": float64(7), "summary": "登录接口未鉴权",
		"changes": map[string]any{"note": change("已复现", "误报，接口有网关鉴权")},
	})

	// 没做成的：状态不合法、发现不存在
	if code, _ := do(http.MethodPatch, "/findings/"+id+"/status", map[string]any{"status": "maybe"}); code != http.StatusBadRequest {
		t.Fatalf("状态不合法应 400，得 %d", code)
	}
	if code, _ := do(http.MethodPatch, "/findings/"+missingID+"/status", map[string]any{"status": "open"}); code != http.StatusNotFound {
		t.Fatalf("发现不存在应 404，得 %d", code)
	}
	assertNoAudit(t, aud, "没做成的处置")
}

// importCorpus 带会话往知识库导入 Markdown（dryRun 为真时只预览），返回状态码与 JSON 响应。
func importCorpus(t *testing.T, srv *httptest.Server, files map[string]string, scenario string, dryRun bool) (int, map[string]any) {
	t.Helper()
	body, contentType := corpusImportBody(t, files, scenario)
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/corpus/import", body)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(testSessionCookie())
	req.Header.Set("Content-Type", contentType)
	if dryRun {
		if err := req.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		req.MultipartForm.Value["dry_run"] = []string{"true"}
	}
	w := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.NewDecoder(w.Body).Decode(&out)
	return w.Code, out
}

// 知识库的四个写操作：录入与删除记这条知识的身份（标题、正文的预览、归属与来源），修改记各字段
// 前后的值，导入记条数与文件名；没写进去的（修改没改动、导入全是重复、正文重复、不存在）不落，
// 导入中途出错时出错那份之前导进去的照记。
func TestCorpusWrites_Audited(t *testing.T) {
	ctf := "ctf"
	kb := &fakeCorpus{entry: corpus.Entry{ID: corpusID, Title: "诱饵", Content: "正文", Scenario: &ctf, Source: corpus.SourceAgent}}
	scenarios := &fakeScenarios{items: []configstore.ScenarioDetail{{Scenario: scenariostore.Scenario{Code: "ctf", Name: "CTF"}}}}
	aud := &fakeOpAudit{}
	srv, do := auditServer(t, Deps{Corpus: kb, ScenarioStore: scenarios}, aud)

	// 录入
	if code, resp := do(http.MethodPost, "/corpus", map[string]any{"title": "越权", "content": "改参数即越权"}); code != http.StatusCreated {
		t.Fatalf("录入应 201，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionCorpusSet, "corpus", corpusID, map[string]any{
		"title": "越权", "content": "改参数即越权", "scenario": nil, "source": "expert",
	})

	// 修改标题
	if code, resp := do(http.MethodPatch, "/corpus/"+corpusID, map[string]any{"title": "改过的标题"}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionCorpusSet, "corpus", corpusID, map[string]any{"changes": map[string]any{
		"title": change("诱饵", "改过的标题"),
	}})

	// 归属改成它本来就在的场景：没变
	if code, _ := do(http.MethodPatch, "/corpus/"+corpusID, map[string]any{"scenario": "ctf"}); code != http.StatusOK {
		t.Fatalf("修改应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "修改没改动")

	// 删除：记下删的是哪一条
	if code, _ := do(http.MethodDelete, "/corpus/"+corpusID, nil); code != http.StatusNoContent {
		t.Fatalf("删除应 204，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionCorpusDelete, "corpus", corpusID, map[string]any{
		"title": "改过的标题", "content": "正文", "scenario": "ctf", "source": "agent",
	})

	// 没做成的：删除不存在的、录入重复的正文
	if code, _ := do(http.MethodDelete, "/corpus/"+missingID, nil); code != http.StatusNotFound {
		t.Fatalf("删除不存在的应 404，得 %d", code)
	}
	kb.dupOn = "库里已有的正文"
	if code, _ := do(http.MethodPost, "/corpus", map[string]any{"title": "重复", "content": kb.dupOn}); code != http.StatusConflict {
		t.Fatalf("正文重复应 409，得 %d", code)
	}
	assertNoAudit(t, aud, "没做成的")

	// 导入：记导入条数、重复条数、归属的场景与文件名
	aud.events = nil
	if code, resp := importCorpus(t, srv, map[string]string{"a.md": "# 甲\n内容", "b.md": "# 乙\n内容"}, "ctf", false); code != http.StatusOK {
		t.Fatalf("导入应 200，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionCorpusImport, "corpus", targetAll, map[string]any{
		"imported": float64(4), "duplicates": float64(2), "scenario": "ctf", "files": []any{"a.md", "b.md"},
	})

	// 全是重复的：一条都没导进去
	aud.events = nil
	kb.importRes = &corpus.ImportResult{}
	if code, _ := importCorpus(t, srv, map[string]string{"c.md": "# 丙\n内容"}, "", false); code != http.StatusOK {
		t.Fatalf("导入应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "导入全是重复")

	// 预览不写入，不落
	aud.events = nil
	if code, _ := importCorpus(t, srv, map[string]string{"c.md": "# 丙\n内容"}, "", true); code != http.StatusOK {
		t.Fatalf("预览应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "预览")

	// 中途失败（文件按文件名先后导入，第二份出错）：出错那份之前已经导进去的照记，文件名带上出错的那一份
	aud.events = nil
	kb.importRes, kb.importErrOn = nil, "# 乙\n内容"
	if code, resp := importCorpus(t, srv, map[string]string{"a.md": "# 甲\n内容", "b.md": "# 乙\n内容"}, "ctf", false); code != http.StatusInternalServerError {
		t.Fatalf("导入中途出错应 500，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionCorpusImport, "corpus", targetAll, map[string]any{
		"imported": float64(2), "duplicates": float64(1), "scenario": "ctf", "files": []any{"a.md", "b.md"},
	})
}

// 调整搜索服务的先后顺序落 search_service.reorder：目标记 all，详情是新的顺序（协议与地址）；
// 顺序没变的、没列全的（409）不落。
func TestSearchServiceReorder_Audited(t *testing.T) {
	f := &fakeSearchServices{recs: []search.Record{
		{ID: svcA, Protocol: search.ProtocolTavily, Endpoint: "https://api.tavily.com/search", Enabled: true, Position: 1},
		{ID: svcB, Protocol: search.ProtocolSearXNG, Endpoint: "http://127.0.0.1:8888/search", Enabled: true, Position: 2},
	}}
	aud := &fakeOpAudit{}
	_, do := auditServer(t, Deps{SearchServices: f}, aud)

	if code, resp := do(http.MethodPut, "/search-services/order", map[string]any{"ids": []string{svcB, svcA}}); code != http.StatusOK {
		t.Fatalf("调整顺序应 200，得 %d (%v)", code, resp)
	}
	assertOneAudit(t, aud, audit.ActionSearchServiceReorder, "search_service", targetAll, map[string]any{
		"order": []any{
			map[string]any{"protocol": "searxng_search", "endpoint": "http://127.0.0.1:8888/search"},
			map[string]any{"protocol": "tavily_search", "endpoint": "https://api.tavily.com/search"},
		},
	})

	// 原样再排一次：顺序没变
	if code, _ := do(http.MethodPut, "/search-services/order", map[string]any{"ids": []string{svcB, svcA}}); code != http.StatusOK {
		t.Fatalf("调整顺序应 200，得 %d", code)
	}
	assertNoAudit(t, aud, "顺序没变")

	// 没列全：409
	if code, _ := do(http.MethodPut, "/search-services/order", map[string]any{"ids": []string{svcA}}); code != http.StatusConflict {
		t.Fatalf("没列全应 409，得 %d", code)
	}
	assertNoAudit(t, aud, "没列全")
}

// 删除通用约束落 constraint.delete，详情来自被删的那一条：行已经不在了，审计是它唯一的痕迹。
func TestConstraintDelete_Audited(t *testing.T) {
	aud := &fakeOpAudit{}
	_, do := auditServer(t, Deps{Constraints: fakeConstraints{}}, aud)

	if code, _ := do(http.MethodDelete, "/constraints/"+approvalID, nil); code != http.StatusOK {
		t.Fatalf("删除应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionConstraintDelete, "constraint", approvalID, map[string]any{
		"code": "C1", "body": "不得删除数据", "enabled": true,
	})
	if code, _ := do(http.MethodDelete, "/constraints/"+missingID, nil); code != http.StatusNotFound {
		t.Fatalf("删除不存在的应 404，得 %d", code)
	}
	assertNoAudit(t, aud, "删除不存在的约束")
}

// 删除审批规则（单条与批量）落 approval_rule.delete，每条详情都是规则本身；恢复出厂规则落
// approval_rule.restore；批量启停只记真正改了的那些。
func TestApprovalRuleDeleteRestore_Audited(t *testing.T) {
	aud := &fakeOpAudit{}
	srv, do := auditServer(t, Deps{ApprovalRules: &fakeRules{}}, aud)
	deletedMeta := map[string]any{"code": "H2", "name": "写操作", "description": "", "triggers": nil, "scenarios": nil, "enabled": true}

	if code, _ := do(http.MethodDelete, "/approval-rules/"+approvalID, nil); code != http.StatusOK {
		t.Fatalf("删除应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionApprovalRuleDelete, "approval_rule", approvalID, deletedMeta)

	if code, _ := do(http.MethodDelete, "/approval-rules/"+missingID, nil); code != http.StatusNotFound {
		t.Fatalf("删除不存在的应 404，得 %d", code)
	}
	assertNoAudit(t, aud, "删除不存在的规则")

	// 批量删除：删掉几条就落几条，每条带着规则本身
	aud.events = nil
	batch := srv.URL + "/api/approval-rules/batch"
	if code, resp := doJSON(t, http.MethodPost, batch, map[string]any{"ids": []any{approvalID, deletedRuleID}, "action": "delete"}); code != http.StatusOK || resp["affected"] != float64(2) {
		t.Fatalf("批量删除应 200、改 2 条，得 %d (%v)", code, resp)
	}
	if len(aud.events) != 2 {
		t.Fatalf("批量删除应落两条审计，得 %d 条: %+v", len(aud.events), aud.events)
	}
	for i, id := range []string{approvalID, deletedRuleID} {
		one := &fakeOpAudit{events: []audit.Event{aud.events[i]}}
		assertOneAudit(t, one, audit.ActionApprovalRuleDelete, "approval_rule", id, deletedMeta)
	}

	// 批量启用：点名几条、真正改了几条就记几条，每条带着规则本身与「批量」标记
	aud.events = nil
	if code, _ := doJSON(t, http.MethodPost, batch, map[string]any{"ids": []any{approvalID}, "action": "enable"}); code != http.StatusOK {
		t.Fatalf("批量启用应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionApprovalRuleSet, "approval_rule", approvalID, map[string]any{
		"code": "H2", "name": "写操作", "description": "", "triggers": nil, "scenarios": nil, "enabled": true, "batch": true,
	})

	// 恢复出厂规则：认得出恢复的是哪一条（与场景、技能的恢复内置同一个名字）
	aud.events = nil
	if code, _ := doJSON(t, http.MethodPost, srv.URL+"/api/approval-rules/"+deletedRuleID+"/restore", nil); code != http.StatusOK {
		t.Fatalf("恢复应 200，得 %d", code)
	}
	assertOneAudit(t, aud, audit.ActionApprovalRuleRestore, "approval_rule", deletedRuleID, map[string]any{
		"code": "H1", "name": "删库删表",
	})
	aud.events = nil
	if code, _ := doJSON(t, http.MethodPost, srv.URL+"/api/approval-rules/"+approvalID+"/restore", nil); code != http.StatusNotFound {
		t.Fatalf("不是被删除的出厂规则应 404，得 %d", code)
	}
	assertNoAudit(t, aud, "恢复不成立的规则")
}
