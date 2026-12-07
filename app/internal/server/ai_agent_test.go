package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"renwutong/internal/agent"
	"renwutong/internal/ai"
	"renwutong/internal/crypto"
	"renwutong/internal/netx"
	"renwutong/internal/rulesync"
	"renwutong/internal/sites"
	"renwutong/internal/store"
)

// newAITestServer 构造最小可用的 Server（调度器/更新器不参与这几条链路，置 nil）。
func newAITestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	// 不关的话 Windows 上 t.TempDir 清理时 db 文件还开着，RemoveAll 会失败。
	t.Cleanup(func() { _ = st.Close() })
	key, err := crypto.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	// rulesync 用真实实例（progDir 也指临时目录，避免加载到仓库自带规则）：
	// chat accept 与 user_rules 测试要走 reloadRules，它内部会调 LocalRulesDir。
	return New(st, sites.NewRegistry(), nil, key, nil, netx.New(), dir, "", "test",
		rulesync.New(netx.New(), dir, dir))
}

// callHandler 直调 handler 并断言状态码，返回解码后的 JSON 响应。
func callHandler(t *testing.T, srv *Server, method, path string, body any, wantCode int) map[string]any {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	switch {
	case path == "/api/settings/ai" && method == "GET":
		srv.handleGetAISettings(rec, req)
	case path == "/api/settings/ai" && method == "PUT":
		srv.handlePutAISettings(rec, req)
	case path == "/api/settings/ai/test":
		srv.handleAITest(rec, req)
	case path == "/api/settings/ai/models":
		srv.handleAIModels(rec, req)
	case path == "/api/agent/explore":
		srv.handleAgentExplore(rec, req)
	default:
		t.Fatalf("未知的测试路径：%s %s", method, path)
	}

	if rec.Code != wantCode {
		t.Fatalf("%s %s = %d, want %d；body=%s", method, path, rec.Code, wantCode, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON：%v；body=%s", err, rec.Body.String())
	}
	return out
}

// waitAgentTerminal 轮询等探索任务结束。
func waitAgentTerminal(t *testing.T, srv *Server, id string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if run, ok := srv.agentSvc.Get(id); ok &&
			(run.Status == agent.StatusDone || run.Status == agent.StatusFailed) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("探索任务超时未结束")
}

// blockingLLM 是 agent.Service 的桩 LLM，行为由 chatFn 决定。
type blockingLLM struct {
	chatFn func() (string, error)
}

func (b blockingLLM) Chat(ctx context.Context, req ai.ChatRequest) (string, error) {
	return b.chatFn()
}

// ---- M1：409 响应带运行中任务 id ----

func TestAgentExploreBusyReturnsRunningID(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body>hi</body></html>")
	}))
	defer site.Close()

	srv := newAITestServer(t)
	// 先存一份 AI 配置，否则 Start 直接 400（ErrNoSettings）。
	callHandler(t, srv, "PUT", "/api/settings/ai", map[string]string{
		"baseUrl": "http://llm.example.com", "apiKey": "k", "model": "m",
	}, 200)

	unblock := make(chan struct{})
	srv.agentSvc.SetClientFactory(func(a agent.AISettings) ai.Client {
		return blockingLLM{chatFn: func() (string, error) {
			<-unblock
			return "", errors.New("stop")
		}}
	})

	first := callHandler(t, srv, "POST", "/api/agent/explore",
		map[string]string{"url": site.URL}, 200)
	id1, _ := first["id"].(string)
	if id1 == "" {
		t.Fatalf("第一个任务没有返回 id：%v", first)
	}

	// 运行中再发起：409，body 必须带非空 id 且等于第一个任务的 id。
	busy := callHandler(t, srv, "POST", "/api/agent/explore",
		map[string]string{"url": site.URL}, 409)
	id2, _ := busy["id"].(string)
	if id2 == "" {
		t.Fatalf("409 响应缺 id 字段：%v", busy)
	}
	if id2 != id1 {
		t.Fatalf("409 响应 id = %q, want 运行中任务的 %q", id2, id1)
	}
	if msg, _ := busy["error"].(string); msg == "" {
		t.Fatalf("409 响应缺 error 说明：%v", busy)
	}

	close(unblock)
	waitAgentTerminal(t, srv, id1, 10*time.Second)

	// 结束后可再次发起（回归：并发位已释放）。
	callHandler(t, srv, "POST", "/api/agent/explore", map[string]string{"url": site.URL}, 200)
}

// ---- M2：/api/settings/ai/test 支持请求体覆盖（不落盘） ----

// llmHit 记录一次假 LLM 收到的关键信息。
type llmHit struct {
	auth  string
	model string
}

// fakeLLM 起一个记录请求的假 OpenAI 兼容端点。
func fakeLLM(t *testing.T, hits chan llmHit) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		hits <- llmHit{auth: r.Header.Get("Authorization"), model: body.Model}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"成功"}}]}`)
	}))
}

func waitLLMHit(t *testing.T, hits chan llmHit) llmHit {
	t.Helper()
	select {
	case h := <-hits:
		return h
	case <-time.After(2 * time.Second):
		t.Fatal("假 LLM 没有收到请求")
		return llmHit{}
	}
}

func TestAITestUsesRequestBodyOverrides(t *testing.T) {
	oldHits := make(chan llmHit, 8)
	newHits := make(chan llmHit, 8)
	llmOld := fakeLLM(t, oldHits)
	defer llmOld.Close()
	llmNew := fakeLLM(t, newHits)
	defer llmNew.Close()

	srv := newAITestServer(t)
	callHandler(t, srv, "PUT", "/api/settings/ai", map[string]string{
		"baseUrl": llmOld.URL, "apiKey": "sk-stored-key", "model": "m-old",
	}, 200)

	// body 带新 baseUrl/model、apiKey 空 → 本次用新地址 + 已存 key 测试。
	out := callHandler(t, srv, "POST", "/api/settings/ai/test",
		map[string]string{"baseUrl": llmNew.URL, "apiKey": "", "model": "m-new"}, 200)
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("测试应成功：%v", out)
	}
	hit := waitLLMHit(t, newHits)
	if hit.auth != "Bearer sk-stored-key" {
		t.Errorf("新端点收到的 Authorization = %q, want 用已存 key", hit.auth)
	}
	if hit.model != "m-new" {
		t.Errorf("新端点收到的 model = %q, want m-new", hit.model)
	}
	select {
	case h := <-oldHits:
		t.Errorf("旧配置端点不应被调用：%+v", h)
	default:
	}

	// 覆盖值不落盘：GET 回来的还是旧 baseUrl。
	get := callHandler(t, srv, "GET", "/api/settings/ai", nil, 200)
	if get["baseUrl"] != llmOld.URL {
		t.Errorf("baseUrl 被意外落盘 = %v, want %s", get["baseUrl"], llmOld.URL)
	}
	if get["hasKey"] != true {
		t.Errorf("hasKey = %v, want true", get["hasKey"])
	}

	// 全空 body → 行为与旧版一致：用已存配置打 llmOld。
	out2 := callHandler(t, srv, "POST", "/api/settings/ai/test", map[string]string{}, 200)
	if ok, _ := out2["ok"].(bool); !ok {
		t.Fatalf("全空 body 测试应成功：%v", out2)
	}
	hit2 := waitLLMHit(t, oldHits)
	if hit2.auth != "Bearer sk-stored-key" {
		t.Errorf("旧端点收到的 Authorization = %q", hit2.auth)
	}

	// 连 body 都不发（格式层面"没有 body"）也不报错，走已存配置。
	out3 := callHandler(t, srv, "POST", "/api/settings/ai/test", nil, 200)
	if ok, _ := out3["ok"].(bool); !ok {
		t.Fatalf("空请求体测试应成功：%v", out3)
	}
	waitLLMHit(t, oldHits)
}

func TestAITestMissingConfigStillReported(t *testing.T) {
	srv := newAITestServer(t)
	// 什么都没配、body 也空：报「未配置 Base URL」（原有行为保持）。
	out := callHandler(t, srv, "POST", "/api/settings/ai/test", map[string]string{}, 200)
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("未配置时不应 ok：%v", out)
	}
	if msg, _ := out["message"].(string); msg != "未配置 Base URL" {
		t.Fatalf("message = %q, want 未配置 Base URL", msg)
	}

	// body 给了 baseUrl 和 model 但没给 key（也没存过 key）：报「未配置 API Key」。
	out2 := callHandler(t, srv, "POST", "/api/settings/ai/test",
		map[string]string{"baseUrl": "http://x.example.com", "model": "m"}, 200)
	if msg, _ := out2["message"].(string); msg != "未配置 API Key" {
		t.Fatalf("message = %q, want 未配置 API Key", msg)
	}
}

func TestAIModelsListsEndpointModels(t *testing.T) {
	var gotAuth, gotPath string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"cn:deep-model"},{"id":"qwen3"},{"id":"abc"}]}`))
	}))
	defer llm.Close()
	unsupported := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer unsupported.Close()

	srv := newAITestServer(t)
	// 什么都没配：明确提示，而不是抛一个 URL 解析错误。
	out := callHandler(t, srv, "POST", "/api/settings/ai/models", map[string]string{}, 200)
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("未配置时不应 ok：%v", out)
	}
	if msg, _ := out["message"].(string); msg != "未配置 Base URL" {
		t.Fatalf("message = %q", msg)
	}

	callHandler(t, srv, "PUT", "/api/settings/ai", map[string]string{
		"baseUrl": llm.URL, "apiKey": "sk-stored-key", "model": "whatever",
	}, 200)

	// 空 body：用已存配置拉模型；已存 key 要带上，模型名不需要。
	out = callHandler(t, srv, "POST", "/api/settings/ai/models", map[string]string{}, 200)
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("应成功：%v", out)
	}
	models, _ := out["models"].([]any)
	if len(models) != 3 || models[0] != "abc" || models[2] != "qwen3" {
		t.Fatalf("models = %v（应按字典序）", out["models"])
	}
	if gotAuth != "Bearer sk-stored-key" || gotPath != "/v1/models" {
		t.Fatalf("auth=%q path=%q", gotAuth, gotPath)
	}

	// body 里的 baseUrl 覆盖本次请求（未保存的表单值也能拉），不落盘。
	out = callHandler(t, srv, "POST", "/api/settings/ai/models",
		map[string]string{"baseUrl": unsupported.URL}, 200)
	if ok, _ := out["ok"].(bool); ok {
		t.Fatalf("404 的服务不应 ok：%v", out)
	}
	if msg, _ := out["message"].(string); !strings.Contains(msg, "不支持列出模型") {
		t.Fatalf("message = %q", msg)
	}
	get := callHandler(t, srv, "GET", "/api/settings/ai", nil, 200)
	if get["baseUrl"] != llm.URL {
		t.Fatalf("baseUrl 被意外改写 = %v", get["baseUrl"])
	}
}
