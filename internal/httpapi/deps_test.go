package httpapi

import "testing"

// 生产装配缺了审计出口不会有任何动静：系统照常运行，只是审计从此不落。MissingRequired 把这几项
// 报出来，装配处据此拒绝启动；其余依赖为 nil 时是响亮的（整组路由 404、认证 fail-closed），不在此列。
func TestDeps_MissingRequired(t *testing.T) {
	eq := func(got, want []string) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}

	all := []string{"Auth", "AuthAudit", "OpAudit", "CredentialAudit"}
	if got := (Deps{}).MissingRequired(); !eq(got, all) {
		t.Fatalf("什么都没配应报出全部必配项，得 %v", got)
	}

	// 只配了认证：三个审计出口照旧报出——它们正是缺了没动静的那几项
	d := Deps{Auth: newFakeAuthStore()}
	if got := d.MissingRequired(); !eq(got, all[1:]) {
		t.Fatalf("缺审计出口应报 %v，得 %v", all[1:], got)
	}

	aud := &fakeAudit{}
	d = Deps{
		Auth:            newFakeAuthStore(),
		AuthAudit:       aud,
		OpAudit:         aud,
		CredentialAudit: aud,
	}
	if got := d.MissingRequired(); len(got) != 0 {
		t.Fatalf("必配项齐全应为空，得 %v", got)
	}
}
