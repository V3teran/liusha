package core

import "testing"

// 落定只有三种：坐实、证伪、无定论；还在复现门里的（待验证、验证中、待批准）都不算。
// 「还剩哪些假设」按它判，新增状态时别漏。
func TestVerificationStatus_Settled(t *testing.T) {
	for _, s := range []VerificationStatus{VerificationConfirmed, VerificationRefuted, VerificationInconclusive} {
		if !s.Settled() {
			t.Errorf("%s 应已落定", s)
		}
	}
	for _, s := range []VerificationStatus{VerificationPending, VerificationVerifying, VerificationAwaitingApproval, VerificationStatus("")} {
		if s.Settled() {
			t.Errorf("%q 不该算落定", s)
		}
	}
}
