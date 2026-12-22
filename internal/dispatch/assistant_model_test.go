package dispatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnswerFailureNotice(t *testing.T) {
	if got := answerFailureNotice(errors.New("别的错")); got != "（回答生成失败，请重试）" {
		t.Fatalf("别的失败照旧提示重试，得 %q", got)
	}
	got := answerFailureNotice(fmt.Errorf("生成回答: %w", errAssistantModelUnavailable))
	if !strings.Contains(got, "给助手选的模型现在用不了") || !strings.Contains(got, "换一个模型或改回缺省") {
		t.Fatalf("所选的模型用不了时要说明是这件事、该怎么办，得 %q", got)
	}
}

// 助手没能回答的提示只有一个出处。回答有好几个入口（首条消息、普通会话里的追问、工作群里的回答），
// 哪一处自己写了一句「回答生成失败」，给助手选的模型停用之后群主在那一处看到的就只是「请重试」，
// 重试多少次都一样。
func TestAnswerFailureNotice_IsTheOnlyWording(t *testing.T) {
	const generic = "（回答生成失败，请重试）"
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if file != "assistant_model.go" && strings.Contains(string(src), generic) {
			t.Errorf("%s 自己写了一句「回答生成失败」：助手没能回答的提示一律经 answerFailureNotice 落", file)
		}
	}
}
