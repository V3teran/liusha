package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/V3teran/liusha/internal/override"
	"github.com/V3teran/liusha/internal/settingstore"
)

// fakeSettings 是系统设置的内存桩：一组生效值（改动真的落上来，审计才比得出改了什么）与它的出厂值，
// 并记下最近一次写入的入参。
type fakeSettings struct {
	values override.Document // 生效值；第一次读之前是空的，读出来即出厂值

	patchedGroup settingstore.Group
	patched      override.Document
	resetGroup   settingstore.Group
	resetFields  []string
	patchErr     error
}

var settingsDefaults = override.Document{"tool_output_window_bytes": json.RawMessage(`65536`)}

// Detail 返回生效值的一份拷贝：调用方会拿写入前后的两份比，不能是同一个映射。
func (f *fakeSettings) Detail(_ context.Context, g settingstore.Group) (settingstore.GroupDetail, error) {
	if f.values == nil {
		f.values = override.Document{}
		for k, v := range settingsDefaults {
			f.values[k] = v
		}
	}
	values := make(override.Document, len(f.values))
	for k, v := range f.values {
		values[k] = v
	}
	return settingstore.GroupDetail{
		Values:    values,
		Defaults:  settingsDefaults,
		Overrides: map[string]override.State{},
	}, nil
}

func (f *fakeSettings) Patch(_ context.Context, g settingstore.Group, changes override.Document) error {
	f.patchedGroup, f.patched = g, changes
	if f.patchErr != nil {
		return f.patchErr
	}
	for k, v := range changes {
		f.values[k] = v
	}
	return nil
}

func (f *fakeSettings) Reset(_ context.Context, g settingstore.Group, fields ...string) error {
	f.resetGroup, f.resetFields = g, fields
	for k := range f.values {
		if len(fields) == 0 || slices.Contains(fields, k) {
			f.values[k] = settingsDefaults[k]
		}
	}
	return nil
}

func settingsRouter(api SettingsAPI) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerSettingsRoutes(r, Deps{Settings: api})
	return r
}

func TestSettings_UnknownGroupIs404(t *testing.T) {
	r := settingsRouter(&fakeSettings{})
	// 路由段即分组取值，逐字匹配：proxy_filter 合法，连字符变体 proxy-filter 不是。
	for _, path := range []string{"/settings/proxy-filter", "/settings/nope"} {
		if w := serve(r, http.MethodGet, path, ""); w.Code != http.StatusNotFound {
			t.Errorf("GET %s 应 404，得 %d", path, w.Code)
		}
	}
}

func TestSettings_GetReturnsDetail(t *testing.T) {
	r := settingsRouter(&fakeSettings{})
	w := serve(r, http.MethodGet, "/settings/runtime", "")
	if w.Code != http.StatusOK {
		t.Fatalf("得 %d", w.Code)
	}
	var body map[string]json.RawMessage
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	for _, k := range []string{"values", "defaults", "overrides"} {
		if _, ok := body[k]; !ok {
			t.Errorf("响应缺 %s: %s", k, w.Body.String())
		}
	}
}

func TestSettings_PatchWiresGroupAndChanges(t *testing.T) {
	fs := &fakeSettings{}
	r := settingsRouter(fs)
	w := serve(r, http.MethodPatch, "/settings/proxy_filter", `{"exclude_hosts":{"on":["cdn.example"]}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("得 %d (%s)", w.Code, w.Body.String())
	}
	if fs.patchedGroup != settingstore.GroupProxyFilter || string(fs.patched["exclude_hosts"]) != `{"on":["cdn.example"]}` {
		t.Fatalf("接线错误: group=%s changes=%v", fs.patchedGroup, fs.patched)
	}
}

func TestSettings_PatchRejectsEmptyAndInvalid(t *testing.T) {
	r := settingsRouter(&fakeSettings{})
	if w := serve(r, http.MethodPatch, "/settings/runtime", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("空提交应 400，得 %d", w.Code)
	}
	r = settingsRouter(&fakeSettings{patchErr: fmt.Errorf("%w：tool_output_window_bytes 必须 > 0", override.ErrInvalid)})
	if w := serve(r, http.MethodPatch, "/settings/runtime", `{"tool_output_window_bytes":0}`); w.Code != http.StatusBadRequest {
		t.Fatalf("校验失败应 400，得 %d", w.Code)
	}
}

func TestSettings_ResetFieldAndGroup(t *testing.T) {
	fs := &fakeSettings{}
	r := settingsRouter(fs)
	if w := serve(r, http.MethodDelete, "/settings/runtime/overrides/tool_output_window_bytes", ""); w.Code != http.StatusOK {
		t.Fatalf("得 %d", w.Code)
	}
	if fs.resetGroup != settingstore.GroupRuntime || len(fs.resetFields) != 1 || fs.resetFields[0] != "tool_output_window_bytes" {
		t.Fatalf("单字段恢复接线错误: %s %v", fs.resetGroup, fs.resetFields)
	}
	if w := serve(r, http.MethodDelete, "/settings/compaction/overrides", ""); w.Code != http.StatusOK || len(fs.resetFields) != 0 {
		t.Fatalf("整组恢复应不带字段: %d %v", w.Code, fs.resetFields)
	}
}

func TestSettingsRoutes_NotRegisteredWhenNil(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerSettingsRoutes(r, Deps{})
	if w := serve(r, http.MethodGet, "/settings/runtime", ""); w.Code != http.StatusNotFound {
		t.Fatalf("未注入时路由不应注册，得 %d", w.Code)
	}
}
