package llmstore

import (
	"context"
	"testing"

	"github.com/V3teran/liusha/internal/llmconfig"
)

// plainCipher 把「密文」当明文用（测试里的 seal：明文即可），密钥内容与解密结果一一对应。
type plainCipher struct{}

func (plainCipher) Encrypt(s string) ([]byte, error) { return []byte("seal:" + s), nil }
func (plainCipher) Decrypt(b []byte) (string, error) {
	const p = "seal:"
	if len(b) < len(p) || string(b[:len(p)]) != p {
		return "", errBadSeal
	}
	return string(b[len(p):]), nil
}

type sealErr struct{}

func (sealErr) Error() string { return "密文格式不对" }

var errBadSeal = sealErr{}

func sealed(key string) []byte {
	b, _ := plainCipher{}.Encrypt(key)
	return b
}

// 账号在途上限必须真的交到框架手里：GetProviderSpec 的 Concurrency 是那道闸门的唯一输入，
// 漏了它就是「页面填了上限、实际不限」——provider 行上写 4，闸门拿到 0。
func TestGetProviderSpec_CarriesDeclaredConcurrency(t *testing.T) {
	f := &fakeLLM{providers: []llmconfig.Provider{{
		Code: "solo", Enabled: true, BaseURL: "https://gw.example/v1", DefaultModel: "m",
		EncryptedAPIKey: sealed("k"), Concurrency: 7,
	}}}
	a := newLLMTestStore(t, f).AsRouterStore(plainCipher{})

	spec, err := a.GetProviderSpec(context.Background(), "solo")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Concurrency != 7 {
		t.Fatalf("行上填的上限应原样交到框架，得 %d", spec.Concurrency)
	}
}

// 同一个账号（地址与密钥都相同）上几行填了不同的上限：生效的是其中最小那个。名额按账号合并，
// 按任一行放行都会把账号推过另一行的承诺。
func TestGetProviderSpec_ConcurrencyIsMinWithinAccount(t *testing.T) {
	f := &fakeLLM{providers: []llmconfig.Provider{
		{Code: "generous", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 8},
		{Code: "strict", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 2},
		// 另一把密钥：另一个账号，不参与比较
		{Code: "other", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("else"), Concurrency: 1},
		// 同一把密钥但换了地址：也是另一个账号
		{Code: "elsewhere", Enabled: true, BaseURL: "https://other.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 1},
	}}
	a := newLLMTestStore(t, f).AsRouterStore(plainCipher{})
	ctx := context.Background()

	for code, want := range map[string]int{"generous": 2, "strict": 2, "other": 1, "elsewhere": 1} {
		spec, err := a.GetProviderSpec(ctx, code)
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		if spec.Concurrency != want {
			t.Fatalf("%s 的生效上限应为 %d，得 %d", code, want, spec.Concurrency)
		}
	}
}

// 0 = 不限：它不参与「取最小」，只有在同账号每一行都不限时才生效——否则一行故意不限、另一行
// 写 4，账号实际会被放宽到不限。
func TestGetProviderSpec_UnlimitedDoesNotWinMinimum(t *testing.T) {
	f := &fakeLLM{providers: []llmconfig.Provider{
		{Code: "unlimited", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 0},
		{Code: "limited", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 3},
	}}
	a := newLLMTestStore(t, f).AsRouterStore(plainCipher{})
	ctx := context.Background()

	for _, code := range []string{"unlimited", "limited"} {
		spec, err := a.GetProviderSpec(ctx, code)
		if err != nil {
			t.Fatal(err)
		}
		if spec.Concurrency != 3 {
			t.Fatalf("%s：同账号有一行写了 3，生效上限应为 3，得 %d", code, spec.Concurrency)
		}
	}

	// 每一行都不限时，生效的就是不限
	f.providers = []llmconfig.Provider{
		{Code: "a", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same")},
		{Code: "b", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same")},
	}
	spec, err := newLLMTestStore(t, f).AsRouterStore(plainCipher{}).GetProviderSpec(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Concurrency != 0 {
		t.Fatalf("同账号每一行都不限时应为 0（不限），得 %d", spec.Concurrency)
	}
}

// 别的行的密钥解不开（加密密钥换过）：按本行声明生效，不因为邻居坏了把这道闸门一起废掉。
func TestGetProviderSpec_BrokenPeerKeyFallsBackToOwnLimit(t *testing.T) {
	f := &fakeLLM{providers: []llmconfig.Provider{
		{Code: "mine", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 5},
		{Code: "rot", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: []byte("别的密钥加密的"), Concurrency: 1},
	}}
	spec, err := newLLMTestStore(t, f).AsRouterStore(plainCipher{}).GetProviderSpec(context.Background(), "mine")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Concurrency != 5 {
		t.Fatalf("邻居密钥解不开时应按本行声明，得 %d", spec.Concurrency)
	}
}

// SameAccount 是保存时提示的依据：只列同一个账号（地址与密钥都相同）的其它行。
func TestSameAccount_ListsSameAccountPeersOnly(t *testing.T) {
	f := &fakeLLM{providers: []llmconfig.Provider{
		{Code: "self", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 4},
		{Code: "twin", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 8},
		{Code: "otherkey", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("else"), Concurrency: 1},
		{Code: "otheraddr", Enabled: true, BaseURL: "https://other.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 1},
	}}
	s := newLLMTestStore(t, f)

	got := s.Accounts(plainCipher{}).SameAccount(context.Background(), "self")
	if len(got) != 1 || got[0].Code != "twin" {
		t.Fatalf("只应列出同账号的 twin，得 %+v", got)
	}
	// 没有解密器就认不出账号：不提示，也不报错
	if got := s.Accounts(nil).SameAccount(context.Background(), "self"); len(got) != 0 {
		t.Fatalf("没有解密器时不该认出任何同账号行，得 %+v", got)
	}
}

// 停用中的同账号行不参与取最小：它一个请求都不会发，参与比较只会让启用中的行莫名变窄
// （用户停用一行、忘了它写过 1，在用的那行就只剩 1，而页面上看到的是 4）。也不进保存时的提示。
func TestGetProviderSpec_DisabledPeerDoesNotConstrain(t *testing.T) {
	f := &fakeLLM{providers: []llmconfig.Provider{
		{Code: "active", Enabled: true, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 4},
		{Code: "paused", Enabled: false, BaseURL: "https://gw.example/v1", EncryptedAPIKey: sealed("same"), Concurrency: 1},
	}}
	s := newLLMTestStore(t, f)

	spec, err := s.AsRouterStore(plainCipher{}).GetProviderSpec(context.Background(), "active")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Concurrency != 4 {
		t.Fatalf("停用行的声明不该约束在用的行，得 %d", spec.Concurrency)
	}
	if peers := s.Accounts(plainCipher{}).SameAccount(context.Background(), "active"); len(peers) != 0 {
		t.Fatalf("停用的同账号行不该出现在提示里，得 %+v", peers)
	}
}
