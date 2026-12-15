package api

import (
	"errors"
	"strings"
	"testing"

	"github.com/V3teran/liusha/internal/embedding"
	"github.com/V3teran/liusha/internal/llmconfig"
)

// fakeKeyDecrypter 解密总是成功，并数着被调了几次：被挡下的实测不得去解已存的密钥。
type fakeKeyDecrypter struct{ calls int }

func (f *fakeKeyDecrypter) Decrypt([]byte) (string, error) {
	f.calls++
	return "sk-stored", nil
}

// 已存的密钥只属于它原来那家服务：表单的地址与已存的地址（空 = 出厂默认）同源才取；不同源回
// ErrInvalid（接口层收敛为 400），不去解密。没有密钥可取时说明未配置。
func TestRetrievalStoredKey_StaysWithStoredOrigin(t *testing.T) {
	dec := &fakeKeyDecrypter{}
	same := []struct{ name, storedBase, probeBase string }{
		{"都是出厂默认", "", ""},
		{"表单留空即出厂默认", "", embedding.DefaultBaseURL},
		{"自定义地址，同源改路径", "https://emb.example.com/v1", "https://emb.example.com/v2"},
	}
	for _, tc := range same {
		row := llmconfig.RetrievalModel{BaseURL: tc.storedBase, EncryptedAPIKey: []byte("sealed")}
		got, err := retrievalStoredKey(tc.probeBase, row, dec)
		if err != nil || got != "sk-stored" {
			t.Errorf("%s：同源应取到已存的密钥，得 %q、%v", tc.name, got, err)
		}
	}
	if dec.calls != len(same) {
		t.Fatalf("同源各解密一次，得 %d 次", dec.calls)
	}

	dec.calls = 0
	different := []struct{ name, storedBase, probeBase string }{
		{"出厂默认的密钥，表单换了主机", "", "https://emb.example.com/v1"},
		{"自定义地址的密钥，表单换回出厂默认", "https://emb.example.com/v1", ""},
		{"换了协议", "https://emb.example.com/v1", "http://emb.example.com/v1"},
		{"换了端口", "https://emb.example.com/v1", "https://emb.example.com:8443/v1"},
	}
	for _, tc := range different {
		row := llmconfig.RetrievalModel{BaseURL: tc.storedBase, EncryptedAPIKey: []byte("sealed")}
		got, err := retrievalStoredKey(tc.probeBase, row, dec)
		if got != "" || !errors.Is(err, llmconfig.ErrInvalid) || !strings.Contains(err.Error(), "已存的密钥只属于") {
			t.Errorf("%s：不同源应回 ErrInvalid 并说明原因，得 %q、%v", tc.name, got, err)
		}
	}
	if dec.calls != 0 {
		t.Fatalf("被挡下的实测不得解密已存的密钥：解密 %d 次", dec.calls)
	}

	if _, err := retrievalStoredKey("", llmconfig.RetrievalModel{}, dec); err == nil || !strings.Contains(err.Error(), "未配置") {
		t.Fatalf("没有密钥时应说明未配置，得 %v", err)
	}
}
