package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"renwutong/internal/ai"
	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// mockLLM 是 LLM 的假实现：按顺序回放 responses，或交给 chatFn 处理。
type mockLLM struct {
	responses []string
	chatFn    func(req ai.ChatRequest) (string, error)
	calls     []ai.ChatRequest
}

func (m *mockLLM) Chat(ctx context.Context, req ai.ChatRequest) (string, error) {
	m.calls = append(m.calls, req)
	if m.chatFn != nil {
		return m.chatFn(req)
	}
	if len(m.responses) == 0 {
		return "", errors.New("mock 响应用尽")
	}
	r := m.responses[0]
	m.responses = m.responses[1:]
	return r, nil
}

// fakeProv 是 SettingsProvider 的假实现。
type fakeProv struct {
	set AISettings
	err error
}

func (f fakeProv) AISettings() (AISettings, error) { return f.set, f.err }

func testSettings() AISettings {
	return AISettings{BaseURL: "http://llm.example.com", APIKey: "sk-test", Model: "test-model"}
}

// waitFor 轮询等任务结束，超时判失败。
func waitFor(t *testing.T, svc *Service, id string, timeout time.Duration) *Run {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		run, ok := svc.Get(id)
		if ok && (run.Status == StatusDone || run.Status == StatusFailed) {
			return run
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("探索任务超时未结束")
	return nil
}

func newTestService(t *testing.T, dir string, m *mockLLM) *Service {
	t.Helper()
	svc := NewService(dir, fakeProv{set: testSettings()}, netx.New())
	svc.SetClientFactory(func(AISettings) ai.Client { return m })
	return svc
}

func TestExploreHappyPath(t *testing.T) {
	cookieCh := make(chan string, 8)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body><h1>测试站</h1><a href='/sign'>每日签到</a></body></html>")
	})
	mux.HandleFunc("/sign", func(w http.ResponseWriter, r *http.Request) {
		cookieCh <- r.Header.Get("Cookie")
		fmt.Fprint(w, "签到成功，获得积分 5")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	main := mainDomain(srv.URL)
	fullHost := srv.URL[strings.Index(srv.URL, "//")+2:]
	draftYAML := fmt.Sprintf(`id: %s
name: 测试站
version: "1.0.0"
updatedAt: "2025-01-01"
allowedHosts: [%s]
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
`, ruleIDForHost(main), main, fullHost)

	analysis := `{"siteName":"测试站","siteDesc":"一个测试站点","signinHints":[{"type":"api","url":"/sign","method":"GET","note":"签到接口"}],"fieldsNeeded":[{"key":"cookie","label":"Cookie","why":"登录态"}]}`
	m := &mockLLM{responses: []string{analysis, "```yaml\n" + draftYAML + "\n```"}}

	dir := t.TempDir()
	svc := newTestService(t, dir, m)
	id, err := svc.Start(context.Background(), StartRequest{
		URL:         srv.URL,
		Credentials: map[string]string{"cookie": "uid=1; sid=x"},
		Note:        "这是备注",
	})
	if err != nil {
		t.Fatalf("Start() err = %v", err)
	}
	run := waitFor(t, svc, id, 10*time.Second)

	if run.Status != StatusDone {
		t.Fatalf("status = %s, error = %s, steps = %+v", run.Status, run.Error, run.Steps)
	}
	if len(run.Steps) != 6 {
		t.Fatalf("steps = %d, want 6", len(run.Steps))
	}
	for _, st := range run.Steps {
		if st.Status != StepDone {
			t.Errorf("step %q status = %s (%s)", st.Name, st.Status, st.Detail)
		}
	}
	if run.Draft == nil || run.Draft.YAML == "" {
		t.Fatal("draft missing")
	}
	if len(run.Draft.Lint) != 0 {
		t.Errorf("lint = %+v", run.Draft.Lint)
	}
	if run.Draft.Trial.Status != model.StatusSuccess {
		t.Errorf("trial = %+v, want success", run.Draft.Trial)
	}
	if len(m.calls) != 2 {
		t.Errorf("LLM 调用次数 = %d, want 2（分析 + 草稿）", len(m.calls))
	}
	// 探测请求必须带上了用户凭据
	select {
	case c := <-cookieCh:
		if !strings.Contains(c, "uid=1") {
			t.Errorf("探测请求 Cookie = %q, want 包含 uid=1", c)
		}
	case <-time.After(time.Second):
		t.Error("没有收到带凭据的探测请求")
	}
	// 落盘产物
	for _, f := range []string{"draft.yaml", "report.json", "state.json"} {
		if _, err := os.Stat(filepath.Join(dir, "agent_runs", id, f)); err != nil {
			t.Errorf("%s missing: %v", f, err)
		}
	}
}

func TestExploreSiteUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	u := srv.URL
	srv.Close() // 关掉制造连接失败

	m := &mockLLM{}
	svc := newTestService(t, t.TempDir(), m)
	id, err := svc.Start(context.Background(), StartRequest{URL: u})
	if err != nil {
		t.Fatalf("Start() err = %v", err)
	}
	run := waitFor(t, svc, id, 10*time.Second)
	if run.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", run.Status)
	}
	if run.Error == "" {
		t.Fatal("error 为空")
	}
	if len(m.calls) != 0 {
		t.Errorf("站点不可达时不应发生 LLM 调用，实际 %d 次", len(m.calls))
	}
	last := run.Steps[len(run.Steps)-1]
	if last.Status != StepFailed {
		t.Errorf("最后一步 = %+v, want failed", last)
	}
}

func TestExploreLLMFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body>hi</body></html>")
	}))
	defer srv.Close()

	m := &mockLLM{chatFn: func(ai.ChatRequest) (string, error) {
		return "", errors.New("余额不足")
	}}
	svc := newTestService(t, t.TempDir(), m)
	id, err := svc.Start(context.Background(), StartRequest{URL: srv.URL})
	if err != nil {
		t.Fatalf("Start() err = %v", err)
	}
	run := waitFor(t, svc, id, 15*time.Second)
	if run.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", run.Status)
	}
	if !strings.Contains(run.Error, "余额不足") {
		t.Errorf("error = %q, want 包含原始错误", run.Error)
	}
}

func TestExploreDraftLintFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body>签到页</body></html>")
	}))
	defer srv.Close()

	analysis := `{"siteName":"测试站","siteDesc":"d","signinHints":[],"fieldsNeeded":[]}`
	main := mainDomain(srv.URL)
	fullHost := srv.URL[strings.Index(srv.URL, "//")+2:]
	// formhash 未在 fields 里声明 → ruleslint 必须报 missing_var。
	draftYAML := fmt.Sprintf(`id: %s
name: 测试站
version: "1.0.0"
updatedAt: "2025-01-01"
allowedHosts: [%s]
fields:
  - key: cookie
    label: Cookie
steps:
  - name: 签到
    url: http://%s/sign?h={{formhash}}
check:
  success: ["签到成功"]
`, ruleIDForHost(main), main, fullHost)

	m := &mockLLM{responses: []string{analysis, "```yaml\n" + draftYAML + "\n```"}}
	svc := newTestService(t, t.TempDir(), m)
	id, err := svc.Start(context.Background(), StartRequest{URL: srv.URL})
	if err != nil {
		t.Fatalf("Start() err = %v", err)
	}
	run := waitFor(t, svc, id, 10*time.Second)

	// 草稿产出即 done：lint 问题如实挂在 draft 上，绝不静默丢弃。
	if run.Status != StatusDone {
		t.Fatalf("status = %s, error = %s", run.Status, run.Error)
	}
	if run.Draft == nil {
		t.Fatal("draft missing")
	}
	found := false
	for _, it := range run.Draft.Lint {
		if strings.Contains(it.Message, "formhash") {
			found = true
			if it.Line <= 0 {
				t.Errorf("lint 行号缺失: %+v", it)
			}
		}
	}
	if !found {
		t.Errorf("未发现 formhash 违规: %+v", run.Draft.Lint)
	}
	if run.Draft.Trial.Status != model.StatusFailed {
		t.Errorf("trial = %+v, want failed", run.Draft.Trial)
	}
	if !strings.Contains(run.Draft.Trial.Detail, "未进行试跑") {
		t.Errorf("trial detail = %q, want 说明未试跑", run.Draft.Trial.Detail)
	}
}

func TestParseAnalysis(t *testing.T) {
	raw := "```json\n{\"siteName\":\"站点\",\"siteDesc\":\"d\",\"signinHints\":[" +
		"{\"type\":\"API\",\"url\":\"/sign\",\"method\":\"POST\",\"note\":\"n\"},{\"url\":\"\"}]," +
		"\"fieldsNeeded\":[{\"key\":\"cookie\"}]}\n```"
	a, err := ParseAnalysis(raw)
	if err != nil {
		t.Fatalf("ParseAnalysis err = %v", err)
	}
	if a.SiteName != "站点" {
		t.Errorf("siteName = %q", a.SiteName)
	}
	if len(a.SigninHints) != 1 {
		t.Fatalf("hints = %d, want 1（空 url 的被过滤）", len(a.SigninHints))
	}
	if a.SigninHints[0].Type != "api" {
		t.Errorf("type = %q, want api（大小写归一）", a.SigninHints[0].Type)
	}
	if a.SigninHints[0].Method != "POST" {
		t.Errorf("method = %q", a.SigninHints[0].Method)
	}
	if _, err := ParseAnalysis("完全不是 JSON"); err == nil {
		t.Error("want error for non-json")
	}
}

func TestAttachCredentials(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/", nil)
	attachCredentials(req, map[string]string{
		"cookie":        "a=1",
		"token":         "t9",
		"x-app":         "v1",
		"authorization": "Bearer z",
		"empty":         "  ",
	})
	if req.Header.Get("Authorization") != "Bearer z" {
		t.Errorf("Authorization = %q", req.Header.Get("Authorization"))
	}
	if req.Header.Get("X-App") != "v1" {
		t.Errorf("X-App = %q", req.Header.Get("X-App"))
	}
	if req.Header.Get("Cookie") != "a=1; token=t9" {
		t.Errorf("Cookie = %q, want a=1; token=t9（排序确定）", req.Header.Get("Cookie"))
	}
}

func TestResolveHintURL(t *testing.T) {
	site := "https://www.example.com/forum/"
	cases := map[string]string{
		"/sign":           "https://www.example.com/sign",
		"plugin.php?id=1": "https://www.example.com/forum/plugin.php?id=1",
		"https://x.com/a": "https://x.com/a",
		"":                "",
	}
	for in, want := range cases {
		if got := resolveHintURL(site, in); got != want {
			t.Errorf("resolveHintURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMainDomainAndRuleID(t *testing.T) {
	cases := []struct{ url, host, id string }{
		{"https://www.example.com/a", "example.com", "qd-ai-examplecom"},
		{"http://Example.com:8080/", "example.com", "qd-ai-examplecom"},
		{"https://tieba.baidu.com", "tieba.baidu.com", "qd-ai-tiebabaiducom"},
	}
	for _, c := range cases {
		if got := mainDomain(c.url); got != c.host {
			t.Errorf("mainDomain(%q) = %q, want %q", c.url, got, c.host)
		}
		if got := ruleIDForHost(c.host); got != c.id {
			t.Errorf("ruleIDForHost(%q) = %q, want %q", c.host, got, c.id)
		}
	}
}
