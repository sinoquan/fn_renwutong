package server

// P0.1 chat 全链路测试：创建 → 开场 → 贴凭据 → ready → accept（库里见 user_ai
// 任务）→ contribute。LLM 用桩实现，站点用 httptest。
// 另含 user_rules 加载优先级测试（reloadRules 后 user_ai 覆盖内置同名规则）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"renwutong/internal/agent"
	"renwutong/internal/ai"
	"renwutong/internal/sites"
)

// chainLLM 是 chat 全链路的桩 LLM：按 system prompt 关键词分派回复。
type chainLLM struct {
	analysisJSON string
	goodYAML     string
	turnJSON     string
	mu           sync.Mutex
	draftCalls   int
}

func (l *chainLLM) Chat(ctx context.Context, req ai.ChatRequest) (string, error) {
	switch {
	case strings.Contains(req.System, "调研助手"):
		return l.analysisJSON, nil
	case strings.Contains(req.System, "规则包作者"):
		l.mu.Lock()
		l.draftCalls++
		l.mu.Unlock()
		return "```yaml\n" + l.goodYAML + "\n```", nil
	case strings.Contains(req.System, "接入助手"):
		return l.turnJSON, nil
	}
	return "", errors.New("桩未识别的 system prompt")
}

// chatSite 起一个测试站点：首页带签到链接；/sign 判签到成功。
func chatSite(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body><h1>测试站</h1><a href='/sign'>每日签到</a></body></html>")
	})
	mux.HandleFunc("/sign", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "签到成功，获得积分 5")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// chatCall 直调 chat handler 并断言状态码，返回解码后的 JSON。
func chatCall(t *testing.T, srv *Server, method, path, id string, body any, wantCode int) map[string]any {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	if id != "" {
		req.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	switch {
	case path == "/api/agent/chat" && method == "POST":
		srv.handleChatStart(rec, req)
	case path == "/api/agent/chat/"+id && method == "GET":
		srv.handleChatStatus(rec, req)
	case path == "/api/agent/chat/"+id+"/reply":
		srv.handleChatReply(rec, req)
	case path == "/api/agent/chat/"+id+"/accept":
		srv.handleChatAccept(rec, req)
	case path == "/api/agent/chat/"+id+"/contribute":
		srv.handleChatContribute(rec, req)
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

// pollChatTerminal 轮询等会话离开 running。
func pollChatTerminal(t *testing.T, srv *Server, id string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out := chatCall(t, srv, "GET", "/api/agent/chat/"+id, id, nil, 200)
		if s, _ := out["status"].(string); s != "running" {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("chat 会话超时未结束")
	return nil
}

func TestChatFullChainAcceptAndContribute(t *testing.T) {
	site := chatSite(t)
	main := strings.Replace(strings.TrimPrefix(site.URL, "http://"), ":"+fmt.Sprint(portOf(site.URL)), "", 1)
	ruleID := "qd-ai-" + strings.ReplaceAll(main, ".", "")
	fullHost := site.URL[len("http://"):]

	goodYAML := fmt.Sprintf(`id: %s
name: 测试站
version: "1.0.0"
updatedAt: "2025-01-01"
allowedHosts: [127.0.0.1]
fields:
  - key: cookie
    label: Cookie
    type: textarea
    required: true
steps:
  - name: 签到
    method: GET
    url: http://%s/sign
check:
  success:
    - "签到成功"
`, ruleID, fullHost)

	llm := &chainLLM{
		analysisJSON: `{"siteName":"测试站","siteDesc":"一个测试站点","signinHints":[{"type":"api","url":"/sign","method":"GET","note":"签到接口"}],"fieldsNeeded":[{"key":"cookie","label":"Cookie","why":"登录态"}]}`,
		goodYAML:     goodYAML,
		turnJSON:     `{"reply":"好的。","retry":false}`,
	}
	srv := newAITestServer(t)
	srv.agentSvc.SetClientFactory(func(agent.AISettings) ai.Client { return llm })

	// 存 AI 配置（否则 StartChat 400 ErrNoSettings）。
	callHandler(t, srv, "PUT", "/api/settings/ai", map[string]string{
		"baseUrl": "http://llm.example.com", "apiKey": "k", "model": "m",
	}, 200)

	// ① 创建：text 里夹带 URL。
	created := chatCall(t, srv, "POST", "/api/agent/chat", "",
		map[string]string{"text": site.URL + " 帮我接入"}, 200)
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("创建会话没有返回 id：%v", created)
	}

	// ② 开场 → waiting。
	out := pollChatTerminal(t, srv, id, 10*time.Second)
	if s, _ := out["status"].(string); s != "waiting" {
		t.Fatalf("开场后 status = %s, want waiting（error=%v）", s, out["error"])
	}

	// ③ 贴凭据 → ready。
	chatCall(t, srv, "POST", "/api/agent/chat/"+id+"/reply", id,
		map[string]any{"credentials": map[string]string{"cookie": "uid=1; sid=x"}}, 200)
	out = pollChatTerminal(t, srv, id, 20*time.Second)
	if s, _ := out["status"].(string); s != "ready" {
		t.Fatalf("凭据后 status = %s, want ready（error=%v）", s, out["error"])
	}
	draftMap, _ := out["draft"].(map[string]any)
	if draftMap == nil {
		t.Fatal("ready 会话没有草稿卡片")
	}

	// ④ accept → {ok, taskId}。
	acc := chatCall(t, srv, "POST", "/api/agent/chat/"+id+"/accept", id,
		map[string]string{"name": "我的号"}, 200)
	if ok, _ := acc["ok"].(bool); !ok {
		t.Fatalf("accept 没有返回 ok：%v", acc)
	}
	taskIDf, _ := acc["taskId"].(float64)
	taskID := int64(taskIDf)
	if taskID == 0 {
		t.Fatalf("accept 没有返回 taskId：%v", acc)
	}

	// ⑤ 库里断言：user_ai 来源、已验证、默认每日一次启用。
	task, err := srv.st.GetTask(taskID)
	if err != nil {
		t.Fatalf("任务 %d 不在库里：%v", taskID, err)
	}
	if task.Source != "user_ai" {
		t.Fatalf("task.Source = %q, want user_ai", task.Source)
	}
	if !task.Verified {
		t.Fatal("试跑成功的任务应 verified=true")
	}
	if !task.Enabled {
		t.Fatal("accept 建的任务应启用")
	}
	if task.RunsPerDay != 1 {
		t.Fatalf("RunsPerDay = %d, want 1", task.RunsPerDay)
	}
	if task.WindowStart != "08:00" || task.WindowEnd != "22:00" {
		t.Fatalf("窗口 = %s-%s, want 08:00-22:00", task.WindowStart, task.WindowEnd)
	}
	if task.SiteID != ruleID {
		t.Fatalf("SiteID = %q, want %q", task.SiteID, ruleID)
	}

	// ⑥ user_rules 文件与注册表断言。
	path := filepath.Join(srv.userRulesDir(), ruleID+".yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("user_rules 规则文件缺失：%v", err)
	}
	if !strings.Contains(string(b), ruleID) {
		t.Fatalf("规则文件内容不对：%.120s", string(b))
	}
	regSite, ok := srv.reg.Get(ruleID)
	if !ok {
		t.Fatal("规则没有注册进注册表")
	}
	if info := regSite.Info(); info.Source != "user_ai" {
		t.Fatalf("注册表站点来源 = %q, want user_ai", info.Source)
	}

	// ⑦ contribute → {ok, content}，含 YAML 与规则 id、不含凭据值。
	contrib := chatCall(t, srv, "POST", "/api/agent/chat/"+id+"/contribute", id, nil, 200)
	if ok, _ := contrib["ok"].(bool); !ok {
		t.Fatalf("contribute 没有返回 ok：%v", contrib)
	}
	content, _ := contrib["content"].(string)
	if !strings.Contains(content, "```yaml") || !strings.Contains(content, ruleID) {
		t.Fatalf("投稿包缺 YAML 或规则 id：%.200s", content)
	}
	if strings.Contains(content, "uid=1") {
		t.Fatal("投稿包泄露了凭据值")
	}

	// ⑧ 会话最终态：accepted + taskId/ruleId 回写。
	out = chatCall(t, srv, "GET", "/api/agent/chat/"+id, id, nil, 200)
	if s, _ := out["status"].(string); s != "accepted" {
		t.Fatalf("accept 后会话 status = %s, want accepted", s)
	}
	if tid, _ := out["taskId"].(float64); int64(tid) != taskID {
		t.Fatalf("会话 taskId = %v, want %d", out["taskId"], taskID)
	}
}

// portOf 从 URL 提取端口（测试辅助）。
func portOf(raw string) int {
	u := raw
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.Index(u, ":"); i >= 0 {
		u = u[i+1:]
	}
	if i := strings.Index(u, "/"); i >= 0 {
		u = u[:i]
	}
	n := 0
	for _, r := range u {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// TestUserRulesReloadPriority：user_rules 里的规则在 reloadRules 后覆盖同名内置规则，
// 来源标 user_ai，/api/sites 响应带 source。
func TestUserRulesReloadPriority(t *testing.T) {
	srv := newAITestServer(t)
	ruleID := "qd-priority-test"

	// 先注册一个同 id 的"内置"规则（模拟包内规则）。
	builtinPack := sites.RulePack{ID: ruleID, Name: "内置版测试站"}
	srv.reg.Register(sites.NewRuleSite(builtinPack, srv.client))

	// user_rules 落一份同 id 规则。
	dir := srv.userRulesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	userYAML := fmt.Sprintf(`id: %s
name: 用户版测试站
version: "1.0.0"
allowedHosts: [127.0.0.1]
fields:
  - key: cookie
    label: Cookie
    type: textarea
steps:
  - name: 保活
    url: http://127.0.0.1/keepalive
check:
  success:
    - "ok"
`, ruleID)
	if err := os.WriteFile(filepath.Join(dir, ruleID+".yaml"), []byte(userYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// reloadRules：user_rules 必须后注册（覆盖内置），来源 user_ai。
	srv.reloadRules()
	got, ok := srv.reg.Get(ruleID)
	if !ok {
		t.Fatal("reloadRules 后规则不在注册表")
	}
	info := got.Info()
	if info.Name != "用户版测试站" {
		t.Fatalf("规则没被 user_rules 覆盖：name = %q", info.Name)
	}
	if info.Source != "user_ai" {
		t.Fatalf("来源 = %q, want user_ai", info.Source)
	}

	// /api/sites 响应带 source（user_ai 不被缺省 builtin 覆盖）。
	req := httptest.NewRequest("GET", "/api/sites", nil)
	rec := httptest.NewRecorder()
	srv.handleSites(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET /api/sites = %d", rec.Code)
	}
	var resp struct {
		Sites []map[string]any `json:"sites"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应解析失败：%v", err)
	}
	found := false
	for _, it := range resp.Sites {
		if it["id"] == ruleID {
			found = true
			if it["source"] != "user_ai" {
				t.Fatalf("站点响应 source = %v, want user_ai", it["source"])
			}
		}
	}
	if !found {
		t.Fatal("站点列表里没有 user_ai 规则")
	}

	// builtin 来源缺省：其他站点/任务的 source 不能是空串。
	tasks, _ := srv.st.ListTasks()
	for _, tk := range tasks {
		if tk.Source == "" {
			t.Fatalf("任务 %d 的 source 是空串（应缺省 builtin）", tk.ID)
		}
	}
}
