package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/logx"
)

// fakeLogs 是 LogsAPI 的替身：记下收到的查询，返回给定的结果。
type fakeLogs struct {
	got logx.ReadQuery
	res logx.ReadResult
}

func (f *fakeLogs) LogProcesses() []logx.ProcessInfo { return nil }
func (f *fakeLogs) ReadLogs(q logx.ReadQuery) (logx.ReadResult, error) {
	f.got = q
	return f.res, nil
}

func getLogs(api LogsAPI, rawQuery string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/logs", readLogsHandler(api))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/logs?"+rawQuery, nil))
	return w
}

// 游标带文件身份往返：响应里是 {file, offset}，回传 name:file:offset 原样解析回来——
// 身份丢了，读取端就认不出「文件已轮转」，旧偏移会落进新文件中间。
func TestReadLogs_CursorCarriesFileIdentity(t *testing.T) {
	api := &fakeLogs{res: logx.ReadResult{
		Entries:   []logx.Entry{},
		Cursors:   map[string]logx.Cursor{"serve": {File: "1000004-2a", Offset: 4096}},
		Reset:     []string{"serve"},
		Truncated: []string{},
	}}
	w := getLogs(api, "cursor="+url.QueryEscape("serve:1000004-2a:120,api::0"))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	want := map[string]logx.Cursor{"serve": {File: "1000004-2a", Offset: 120}, "api": {Offset: 0}}
	if len(api.got.Cursors) != 2 || api.got.Cursors["serve"] != want["serve"] || api.got.Cursors["api"] != want["api"] {
		t.Fatalf("游标解析不符: %+v", api.got.Cursors)
	}
	var body struct {
		Cursors map[string]logx.Cursor `json:"cursors"`
		Reset   []string               `json:"reset"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Cursors["serve"] != (logx.Cursor{File: "1000004-2a", Offset: 4096}) || len(body.Reset) != 1 {
		t.Fatalf("响应游标应带文件身份、reset 照常下发: %s", w.Body.String())
	}
}

// 同一组件的每份日志文件（runner、runner-2）各有一份游标；不是日志文件名的游标段（runnerx、runner-a）
// 忽略，不报错。
func TestReadLogs_ReplicaCursors(t *testing.T) {
	api := &fakeLogs{res: logx.ReadResult{Entries: []logx.Entry{}, Cursors: map[string]logx.Cursor{}, Reset: []string{}, Truncated: []string{}}}
	w := getLogs(api, "process=runner&cursor="+url.QueryEscape("runner:1-2:10,runner-2::0,runnerx:9-9:5,runner-a:9-9:5"))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	got := api.got.Cursors
	if len(got) != 2 || got["runner"] != (logx.Cursor{File: "1-2", Offset: 10}) || got["runner-2"] != (logx.Cursor{}) {
		t.Fatalf("副本游标应按文件名解析、别的名字忽略: %+v", got)
	}
	if len(api.got.Processes) != 1 || api.got.Processes[0] != "runner" {
		t.Fatalf("进程筛选仍按组件名: %+v", api.got.Processes)
	}
}

// 游标语法错误显式 400：缺文件身份段的旧格式、负偏移、非数字偏移。
func TestReadLogs_BadCursorIs400(t *testing.T) {
	for _, c := range []string{"serve:120", "serve:abc:-1", "serve:abc:x", ":abc:1"} {
		w := getLogs(&fakeLogs{}, "cursor="+url.QueryEscape(c))
		if w.Code != http.StatusBadRequest {
			t.Errorf("cursor=%q 应回 400，得 %d", c, w.Code)
		}
	}
}
