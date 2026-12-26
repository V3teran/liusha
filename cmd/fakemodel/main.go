// Package main 是独立进程的假模型：给端到端测试、手工联调这些没法把假模型放进同一个进程的
// 场合。应答的编排与三种协议的实现都在 internal/llmtest，这里只负责监听与一个控制接口。
// 它是开发工具，不进发布包。
//
// 用法：
//
//	go run ./cmd/fakemodel                                            # 在 127.0.0.1:8599 上讲 OpenAI Chat Completions
//	go run ./cmd/fakemodel -listen 127.0.0.1:8600 -protocol anthropic_messages
//
// liusha 里 provider 的服务地址填 http://<监听地址>/<角色名>（planner、executor、evaluator、
// monitor、compaction、distill、assistant，别的角色一律落 default），密钥填 -key 给的那一把。
// 模型请求按这个地址进来；脚本经控制接口整份换上，调用经它读回：
//
//	POST /~llmtest/script   {"steps":[…]}                 整份换上全局脚本（步骤的写法见 llmtest.StepSpec）
//	                        {"role":"planner","steps":[…]}  只给 planner 换脚本（角色脚本优先于全局）
//	GET  /~llmtest/status   记下的调用与脚本用完后又来的调用数
//	POST /~llmtest/reset    清空脚本与调用
//
// 缺省只监听回环地址：控制接口没有鉴权，谁都连得上就能改脚本，别把它暴露到外面。
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"slices"
	"time"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/llmtest"
	"github.com/V3teran/liusha/internal/logx"
)

// maxScriptBytes 是一份脚本的大小上限：脚本是一串应答，远小于它。
const maxScriptBytes = 4 << 20

// controlPrefix 是控制接口的前缀。「~」不是任何角色名能带的字符，不会和模型请求的路径撞上。
const controlPrefix = "/~llmtest/"

func main() {
	listen := flag.String("listen", "127.0.0.1:8599", "监听地址")
	protocol := flag.String("protocol", llm.ProviderTypeOpenAIChatCompletions, "讲的协议：openai_chat_completions | openai_responses | anthropic_messages")
	key := flag.String("key", "llmtest-key", "认的密钥；liusha 里 provider 的密钥要填它")
	flag.Parse()
	logger := logx.New("fakemodel")
	if !slices.Contains(llm.ProviderTypes, *protocol) {
		flag.Usage()
		logger.Fatal().Str("protocol", *protocol).Msg("不认识的协议")
	}

	model := llmtest.New(llmtest.WithProtocol(*protocol), llmtest.WithKey(*key))
	server := &http.Server{Addr: *listen, Handler: newMux(model), ReadHeaderTimeout: 10 * time.Second}
	logger.Info().Str("listen", *listen).Str("protocol", *protocol).Msg("假模型已启动")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Fatal().Err(err).Msg("假模型退出")
	}
}

// newMux 装配路由：模型请求交给假模型，控制接口管脚本的换、看、清。
func newMux(model *llmtest.Model) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+controlPrefix+"script", loadScript(model))
	mux.HandleFunc("GET "+controlPrefix+"status", status(model))
	mux.HandleFunc("POST "+controlPrefix+"reset", reset(model))
	mux.Handle("/", model.Handler())
	return mux
}

// loadScript 整份换上脚本；有一步不合法就回 400，一份都不换。
func loadScript(model *llmtest.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Role  string             `json:"role,omitempty"`
			Steps []llmtest.StepSpec `json:"steps"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxScriptBytes)).Decode(&body); err != nil {
			http.Error(w, "脚本不是合法 JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := model.LoadScriptForRole(body.Role, body.Steps); body.Role != "" && err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := model.LoadScript(body.Steps); body.Role == "" && err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int{"steps": len(body.Steps)})
	}
}

func status(model *llmtest.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, model.Snapshot())
	}
}

func reset(model *llmtest.Model) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		model.Reset()
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
