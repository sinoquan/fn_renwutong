package agent

import (
	"context"
	"encoding/json"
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
	"renwutong/internal/netx"
)

// waitForChat 轮询等会话离开 running，超时判失败。
func waitForChat(t *testing.T, svc *Service, id string, timeout time.Duration) *ChatSession {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c, ok := svc.Chat(id); ok && c.Status != ChatStatusRunning {
			return c
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("会话超时未结束")
	return nil
}

// chatSiteYAML 构造一份能试跑通过的规则草稿（指向 httptest 站点）。
func chatSiteYAML(base string) string {
	main := mainDomain(base)
	fullHost := base[strings.Index(base, "//")+2:]
	return fmt.Sprintf(`id: %s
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
}

const chatAnalysisJSON = `{"siteName":"测试站","siteDesc":"一个测试站点",` +
	`"signinHints":[{"type":"api","url":"/sign","method":"GET","note":"签到接口"}],` +
	`"fieldsNeeded":[{"key":"cookie","label":"Cookie","why":"登录态"}]}`

// newChatSite 起一个测试站点：首页带签到链接，/sign 回显收到的 Cookie 并判成功。
func newChatSite(t *testing.T) (*httptest.Server, chan string) {
	t.Helper()
	cookieCh := make(chan string, 16)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body><h1>测试站</h1><a href='/sign'>每日签到</a></body></html>")
	})
	mux.HandleFunc("/sign", func(w http.ResponseWriter, r *http.Request) {
		cookieCh <- r.Header.Get("Cookie")
		fmt.Fprint(w, "签到成功，获得积分 5")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, cookieCh
}

// dispatchLLM 按 system prompt 的关键词分派回复：分析 / 草稿 / 对话轮。
// draftYAMLs 依次供草稿轮使用（用尽后重复最后一份）。
func dispatchLLM(m *mockLLM, analysisJSON string, draftYAMLs []string, turnFn func(req ai.ChatRequest) string) {
	draftN := 0
	m.chatFn = func(req ai.ChatRequest) (string, error) {
		sys := req.System
		switch {
		case strings.Contains(sys, "调研助手"):
			return analysisJSON, nil
		case strings.Contains(sys, "规则包作者"):
			idx := draftN
			if idx >= len(draftYAMLs) {
				idx = len(draftYAMLs) - 1
			}
			draftN++
			return "```yaml\n" + draftYAMLs[idx] + "\n```", nil
		case strings.Contains(sys, "接入助手"):
			if turnFn != nil {
				return turnFn(req), nil
			}
			return `{"reply":"好的。","retry":false}`, nil
		default:
			return "", fmt.Errorf("mock 未识别的 system prompt：%s", sys[:60])
		}
	}
}

// ---- 全链路：创建 → 开场 → 贴凭据 → ready → accept → contribute ----

func TestChatFullFlow(t *testing.T) {
	site, cookieCh := newChatSite(t)
	good := chatSiteYAML(site.URL)

	m := &mockLLM{}
	dispatchLLM(m, chatAnalysisJSON, []string{good}, nil)
	dir := t.TempDir()
	svc := newTestService(t, dir, m)

	// ① 创建：text 里夹带 URL 与其他话。
	id, err := svc.StartChat(context.Background(), ChatStartRequest{
		Text: site.URL + " 帮我把这个站接入自动打卡",
	})
	if err != nil {
		t.Fatalf("StartChat() err = %v", err)
	}
	// ② 开场：需要凭据 → waiting，引导消息提到 Cookie。
	c := waitForChat(t, svc, id, 10*time.Second)
	if c.Status != ChatStatusWaiting {
		t.Fatalf("开场后 status = %s, want waiting；error=%s", c.Status, c.Error)
	}
	if c.URL != site.URL {
		t.Fatalf("提取的 URL = %s, want %s", c.URL, site.URL)
	}
	if svc.ChatRunningID() != "" {
		t.Fatalf("开场结束后并发位未释放：%s", svc.ChatRunningID())
	}
	last := c.Messages[len(c.Messages)-1]
	if last.Role != ChatRoleAI || !strings.Contains(last.Text, "Cookie") {
		t.Fatalf("开场引导没有提到 Cookie：%+v", last)
	}

	// ③ 贴凭据 → 流水线 → ready。
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{
		Credentials: map[string]string{"cookie": "uid=1; sid=x"},
	}); err != nil {
		t.Fatalf("ReplyChat() err = %v", err)
	}
	c = waitForChat(t, svc, id, 20*time.Second)
	if c.Status != ChatStatusReady {
		t.Fatalf("凭据后 status = %s, want ready；error=%s", c.Status, c.Error)
	}
	if c.Draft == nil || c.Draft.Trial.Status != "success" {
		t.Fatalf("草稿试跑不是 success：%+v", c.Draft)
	}
	select {
	case got := <-cookieCh:
		if !strings.Contains(got, "uid=1") {
			t.Fatalf("试跑请求没带上用户凭据：%q", got)
		}
	default:
		t.Fatal("没有探测/试跑请求到达站点")
	}

	// ④ accept：agent 层乐观置 accepted。
	cp, err := svc.AcceptChat(id)
	if err != nil {
		t.Fatalf("AcceptChat() err = %v", err)
	}
	if cp.Status != ChatStatusAccepted {
		t.Fatalf("AcceptChat 后 status = %s", cp.Status)
	}
	if err := svc.MarkChatAccepted(id, 42, c.Draft.YAML[:0]+ruleIDForHost(mainDomain(site.URL))); err != nil {
		t.Fatalf("MarkChatAccepted() err = %v", err)
	}

	// ⑤ contribute：markdown 含 YAML 与规则 id，绝不含凭据值。
	content, err := svc.ContributeChat(id)
	if err != nil {
		t.Fatalf("ContributeChat() err = %v", err)
	}
	if !strings.Contains(content, "```yaml") || !strings.Contains(content, "qd-ai-") {
		t.Fatalf("投稿包缺 YAML 或规则 id：%.200s", content)
	}
	if strings.Contains(content, "uid=1") {
		t.Fatal("投稿包泄露了凭据值")
	}

	// ⑥ 落盘检查：会话 JSON 存在且不含凭据值。
	b, err := os.ReadFile(filepath.Join(dir, "agent_chats", id+".json"))
	if err != nil {
		t.Fatalf("会话没落盘：%v", err)
	}
	if strings.Contains(string(b), "uid=1") {
		t.Fatal("会话落盘泄露了凭据值")
	}
}

// ---- 单并发：409（ErrChatBusy）与并发位释放 ----

func TestChatBusy(t *testing.T) {
	unblock := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		<-unblock
		fmt.Fprint(w, "<html>hi</html>")
	})
	site := httptest.NewServer(mux)
	defer site.Close()

	m := &mockLLM{responses: []string{chatAnalysisJSON}}
	svc := newTestService(t, t.TempDir(), m)

	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: site.URL})
	if err != nil {
		t.Fatalf("StartChat() err = %v", err)
	}
	if got := svc.ChatRunningID(); got != id {
		t.Fatalf("ChatRunningID() = %q, want %q", got, id)
	}
	if _, err := svc.StartChat(context.Background(), ChatStartRequest{Text: site.URL}); !errors.Is(err, ErrChatBusy) {
		t.Fatalf("第二个 StartChat err = %v, want ErrChatBusy", err)
	}
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{Text: "继续"}); !errors.Is(err, ErrChatBusy) {
		t.Fatalf("running 时 ReplyChat err = %v, want ErrChatBusy", err)
	}
	close(unblock)
	waitForChat(t, svc, id, 10*time.Second)
	if got := svc.ChatRunningID(); got != "" {
		t.Fatalf("结束后并发位未释放：%q", got)
	}
}

// ---- 重试：试跑 failed → 用户反馈 → 重试成功，预算递减 ----

func TestChatRetryOnFailedTrial(t *testing.T) {
	site, _ := newChatSite(t)
	good := chatSiteYAML(site.URL)
	// 第一稿：id 前缀不对 → lint 必挂 → 试跑判 failed（绝不改判）。
	bad := strings.Replace(good, "qd-ai-", "bad-", 1)

	m := &mockLLM{}
	// 对话轮识别用户的反馈并请求重试。
	dispatchLLM(m, chatAnalysisJSON, []string{bad, good}, func(req ai.ChatRequest) string {
		for _, msg := range req.Messages {
			if strings.Contains(msg.Content, "签到接口") {
				return `{"reply":"我来改","retry":true,"feedback":"规则 id 不对，签到接口路径也要检查"}`
			}
		}
		return `{"reply":"好的。","retry":false}`
	})
	svc := newTestService(t, t.TempDir(), m)

	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: site.URL})
	if err != nil {
		t.Fatalf("StartChat() err = %v", err)
	}
	waitForChat(t, svc, id, 10*time.Second)
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{
		Credentials: map[string]string{"cookie": "uid=1; sid=x"},
	}); err != nil {
		t.Fatalf("ReplyChat() err = %v", err)
	}
	c := waitForChat(t, svc, id, 20*time.Second)
	if c.Status != ChatStatusFailed || c.Draft == nil || c.Draft.Trial.Status != "failed" {
		t.Fatalf("第一稿应 failed（trial failed）：status=%s draft=%+v", c.Status, c.Draft)
	}
	if c.RetryBudget != chatRetryBudget {
		t.Fatalf("RetryBudget = %d, want %d", c.RetryBudget, chatRetryBudget)
	}

	// 用户反馈 → 对话轮请求重试 → 第二稿通过。
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{
		Text: "规则 id 不对，签到接口路径也要检查一下",
	}); err != nil {
		t.Fatalf("ReplyChat(text) err = %v", err)
	}
	c = waitForChat(t, svc, id, 20*time.Second)
	if c.Status != ChatStatusReady {
		for _, msg := range c.Messages {
			t.Logf("调试消息[%s/%s] step=%s: %.160s", msg.Role, msg.Kind, msg.Step, msg.Text)
		}
		if c.Draft != nil {
			t.Logf("调试 draft trial=%+v lint=%d", c.Draft.Trial, len(c.Draft.Lint))
			t.Logf("调试 draft yaml:\n%s", c.Draft.YAML)
		}
		t.Fatalf("重试后 status = %s, want ready；error=%s", c.Status, c.Error)
	}
	if c.RetryBudget != chatRetryBudget-1 {
		t.Fatalf("重试后 RetryBudget = %d, want %d", c.RetryBudget, chatRetryBudget-1)
	}
	// 第二次草稿调用的 user prompt 必须带上了用户反馈。
	draftCalls := 0
	found := false
	for _, call := range m.calls {
		if strings.Contains(call.System, "规则包作者") {
			draftCalls++
			if strings.Contains(call.Messages[0].Content, "用户反馈") &&
				strings.Contains(call.Messages[0].Content, "签到接口") {
				found = true
			}
		}
	}
	if draftCalls != 2 {
		t.Fatalf("草稿调用了 %d 次, want 2", draftCalls)
	}
	if !found {
		t.Fatal("重试 prompt 没有携带用户反馈")
	}
}

// ---- 凭据绝不进 LLM 上下文 ----

func TestChatCredentialsNotInContext(t *testing.T) {
	site, _ := newChatSite(t)
	good := chatSiteYAML(site.URL)

	m := &mockLLM{}
	dispatchLLM(m, chatAnalysisJSON, []string{good}, nil)
	svc := newTestService(t, t.TempDir(), m)

	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: site.URL})
	if err != nil {
		t.Fatalf("StartChat() err = %v", err)
	}
	waitForChat(t, svc, id, 10*time.Second)
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{
		Credentials: map[string]string{"cookie": "uid=1; sid=x"},
	}); err != nil {
		t.Fatalf("ReplyChat() err = %v", err)
	}
	waitForChat(t, svc, id, 20*time.Second)
	// 对话轮：历史里也不允许出现凭据值。
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{Text: "为什么要点确认"}); err != nil {
		t.Fatalf("ReplyChat(text) err = %v", err)
	}
	waitForChat(t, svc, id, 20*time.Second)

	for i, call := range m.calls {
		for j, msg := range call.Messages {
			if strings.Contains(msg.Content, "uid=1") || strings.Contains(msg.Content, "sid=x") {
				t.Fatalf("第 %d 次调用第 %d 条消息泄露凭据值：%s", i+1, j+1, msg.Content)
			}
		}
		if strings.Contains(call.System, "uid=1") {
			t.Fatalf("第 %d 次调用的 system prompt 泄露凭据值", i+1)
		}
	}
}

// ---- 文本里贴凭据：LLM 提取 + 消息脱敏 ----

func TestChatCredentialsFromText(t *testing.T) {
	site, cookieCh := newChatSite(t)
	good := chatSiteYAML(site.URL)

	m := &mockLLM{}
	// 对话轮把用户贴的凭据「提取」回来（模拟模型的结构化输出）。
	dispatchLLM(m, chatAnalysisJSON, []string{good}, func(req ai.ChatRequest) string {
		for _, msg := range req.Messages {
			if strings.Contains(msg.Content, "uid=1") {
				return `{"reply":"收到凭据","retry":false,"credentials":{"cookie":"uid=1; sid=x"}}`
			}
		}
		return `{"reply":"好的。","retry":false}`
	})
	svc := newTestService(t, t.TempDir(), m)

	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: site.URL})
	if err != nil {
		t.Fatalf("StartChat() err = %v", err)
	}
	waitForChat(t, svc, id, 10*time.Second)
	// 用户把 cookie 直接贴在文本里。
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{
		Text: `这是我的登录信息 cookie: uid=1; sid=x  帮我接上`,
	}); err != nil {
		t.Fatalf("ReplyChat(text) err = %v", err)
	}
	c := waitForChat(t, svc, id, 20*time.Second)
	if c.Status != ChatStatusReady {
		t.Fatalf("文本贴凭据后 status = %s, want ready；error=%s", c.Status, c.Error)
	}
	select {
	case got := <-cookieCh:
		if !strings.Contains(got, "uid=1") {
			t.Fatalf("流水线没带上提取出的凭据：%q", got)
		}
	default:
		t.Fatal("没有请求到达站点")
	}
	// 存盘的用户消息必须脱敏。
	for _, msg := range c.Messages {
		if msg.Role == ChatRoleUser && strings.Contains(msg.Text, "uid=1") {
			t.Fatalf("用户消息没脱敏：%q", msg.Text)
		}
	}
}

// ---- 结构化凭据 + 文字一起发：文字原样显示，凭据值不落盘 ----

func TestChatCredentialsWithTextKeepsWords(t *testing.T) {
	site, _ := newChatSite(t)
	good := chatSiteYAML(site.URL)

	m := &mockLLM{}
	dispatchLLM(m, chatAnalysisJSON, []string{good}, nil)
	dir := t.TempDir()
	svc := newTestService(t, dir, m)

	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: site.URL})
	if err != nil {
		t.Fatalf("StartChat() err = %v", err)
	}
	waitForChat(t, svc, id, 10*time.Second)
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{
		Text:        "这是那个站的 cookie，帮我接上",
		Credentials: map[string]string{"value": "uid=1; sid=x"},
	}); err != nil {
		t.Fatalf("ReplyChat(text+creds) err = %v", err)
	}
	c := waitForChat(t, svc, id, 20*time.Second)
	want := "这是那个站的 cookie，帮我接上"
	shown := false
	for _, msg := range c.Messages {
		if msg.Role != ChatRoleUser || msg.Kind != ChatKindText {
			continue
		}
		if strings.Contains(msg.Text, "uid=1") {
			t.Fatalf("用户消息里带了凭据值：%q", msg.Text)
		}
		if msg.Text == want && msg.HasCreds {
			shown = true
		}
	}
	if !shown {
		t.Fatalf("随凭据一起发的文字没有原样显示：\n%+v", c.Messages)
	}
	b, err := os.ReadFile(filepath.Join(dir, "agent_chats", id+".json"))
	if err != nil {
		t.Fatalf("会话没落盘：%v", err)
	}
	if strings.Contains(string(b), "uid=1") || !strings.Contains(string(b), want) {
		t.Fatalf("落盘内容不对（应含原话、不含凭据值）：%s", b)
	}
}

// ---- 重启恢复：running 会话按进度改判 ----

func TestChatRecoverOnRestart(t *testing.T) {
	dir := t.TempDir()
	chatsDir := filepath.Join(dir, "agent_chats")
	if err := os.MkdirAll(chatsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// c1：探测阶段中断（分析已产出）→ waiting，可继续。
	c1 := map[string]any{
		"id": "c1", "url": "https://a.example.com", "status": "running", "stage": "probe",
		"messages":    []map[string]any{{"role": "ai", "kind": "text", "text": "开场", "at": 1}},
		"analysis":    map[string]any{"siteName": "A", "signinHints": []any{}},
		"retryBudget": 2, "createdAt": 1, "updatedAt": 1,
	}
	b1, _ := json.Marshal(c1)
	if err := os.WriteFile(filepath.Join(chatsDir, "c1.json"), b1, 0o600); err != nil {
		t.Fatal(err)
	}
	// c2：开场阶段中断（无分析）→ failed。
	c2 := map[string]any{
		"id": "c2", "url": "https://b.example.com", "status": "running", "stage": "analyze",
		"messages": []map[string]any{}, "retryBudget": 2, "createdAt": 1, "updatedAt": 1,
	}
	b2, _ := json.Marshal(c2)
	if err := os.WriteFile(filepath.Join(chatsDir, "c2.json"), b2, 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dir, fakeProv{set: testSettings()}, netx.New())
	got1, ok := svc.Chat("c1")
	if !ok {
		t.Fatal("c1 没有恢复")
	}
	if got1.Status != ChatStatusWaiting {
		t.Fatalf("c1 恢复状态 = %s, want waiting", got1.Status)
	}
	got2, ok := svc.Chat("c2")
	if !ok {
		t.Fatal("c2 没有恢复")
	}
	if got2.Status != ChatStatusFailed {
		t.Fatalf("c2 恢复状态 = %s, want failed", got2.Status)
	}
	if got1.Credentials != nil || got2.Credentials != nil {
		t.Fatal("恢复时会话凭据应为空")
	}
}

// ---- accept 守卫 ----

func TestAcceptGuards(t *testing.T) {
	site, _ := newChatSite(t)
	good := chatSiteYAML(site.URL)
	bad := strings.Replace(good, "qd-ai-", "bad-", 1)

	// 未知 id。
	m := &mockLLM{}
	dispatchLLM(m, chatAnalysisJSON, []string{good}, nil)
	svc := newTestService(t, t.TempDir(), m)
	if _, err := svc.AcceptChat("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AcceptChat(unknown) err = %v, want ErrNotFound", err)
	}

	// 运行中：开场被站点阻塞，状态 running。
	unblock := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		<-unblock
		fmt.Fprint(w, "<html>hi</html>")
	})
	busySite := httptest.NewServer(mux)
	defer busySite.Close()
	svc2 := newTestService(t, t.TempDir(), &mockLLM{})
	id2, err := svc2.StartChat(context.Background(), ChatStartRequest{Text: busySite.URL})
	if err != nil {
		t.Fatalf("StartChat() err = %v", err)
	}
	if _, err := svc2.AcceptChat(id2); err == nil || strings.Contains(err.Error(), "不存在") {
		t.Fatalf("running 会话应拒绝 accept，got %v", err)
	}
	close(unblock)

	// 试跑 failed 的草稿不能入库。
	m3 := &mockLLM{}
	dispatchLLM(m3, chatAnalysisJSON, []string{bad}, nil)
	svc4 := newTestService(t, t.TempDir(), m3)
	id4, err := svc4.StartChat(context.Background(), ChatStartRequest{Text: site.URL})
	if err != nil {
		t.Fatalf("StartChat() err = %v", err)
	}
	waitForChat(t, svc4, id4, 10*time.Second)
	if err := svc4.ReplyChat(context.Background(), id4, ChatReplyRequest{
		Credentials: map[string]string{"cookie": "uid=1"},
	}); err != nil {
		t.Fatalf("ReplyChat() err = %v", err)
	}
	c := waitForChat(t, svc4, id4, 20*time.Second)
	if c.Status != ChatStatusFailed {
		t.Fatalf("坏稿应 failed，got %s", c.Status)
	}
	if _, err := svc4.AcceptChat(id4); err == nil {
		t.Fatal("试跑 failed 的草稿应拒绝入库")
	}
}

// ---- 解析与小工具 ----

func TestParseChatTurn(t *testing.T) {
	turn, err := ParseChatTurn(`{"reply":"好的","retry":true,"feedback":"修 id"}`)
	if err != nil {
		t.Fatalf("ParseChatTurn() err = %v", err)
	}
	if !turn.Retry || turn.Feedback != "修 id" {
		t.Fatalf("turn 解析不对：%+v", turn)
	}
	turn, err = ParseChatTurn("```json\n{\"reply\":\"在呢\",\"credentials\":{\"cookie\":\"uid=1\"}}\n```")
	if err != nil {
		t.Fatalf("带围栏解析 err = %v", err)
	}
	if turn.Reply != "在呢" || turn.Credentials["cookie"] != "uid=1" {
		t.Fatalf("围栏 turn 解析不对：%+v", turn)
	}
	if _, err := ParseChatTurn("这不是 JSON"); err == nil {
		t.Fatal("非 JSON 应报错")
	}
}

func TestExtractSiteURL(t *testing.T) {
	cases := map[string]string{
		"https://a.com 帮我接入":       "https://a.com",
		"看看 http://b.com/x?y=1 这个": "http://b.com/x?y=1",
		"www.c.com 试试":             "https://www.c.com",
		"没有网址的一段话":                 "",
		"":                         "",
		"https://www.52pojie.cn帮我做每日签到":    "https://www.52pojie.cn",
		"帮我打开https://www.52pojie.cn然后每天签到": "https://www.52pojie.cn",
		"http://127.0.0.1:49890帮我做每日积分领取":  "http://127.0.0.1:49890",
		"看这个（https://x.com/a?b=1）。":        "https://x.com/a?b=1",
		"看看www.d.com试试":                    "https://www.d.com",
		"邮箱 someone@a.com 不算网址":            "",
	}
	for in, want := range cases {
		if got := extractSiteURL(in); got != want {
			t.Fatalf("extractSiteURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// ---- 用户消息脱敏：只遮蔽凭据值，普通消息原样保留 ----

func TestMaskedUserText(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		creds map[string]string
		want  string // 期望的落盘文本（逐字）
	}{
		{"网址+中文说明（没有空格，远超 24 字）原样显示",
			"帮我接入 https://www.52pojie.cn/，做一个每日签到任务", nil,
			"帮我接入 https://www.52pojie.cn/，做一个每日签到任务"},
		{"中文长句原样显示",
			"这个网站怎么自动签到我想每天自动领积分然后签到", nil,
			"这个网站怎么自动签到我想每天自动领积分然后签到"},
		{"带 cookie 字样的提问原样显示",
			"cookie 过期了怎么办？", nil,
			"cookie 过期了怎么办？"},
		{"无协议头的域名+路径原样显示",
			"帮我接入 bbs.52pojie.cn/forum-16-1-1.html 做签到", nil,
			"帮我接入 bbs.52pojie.cn/forum-16-1-1.html 做签到"},
		{"网址里的长查询参数是网址的一部分，不遮",
			"打开 https://example.com/invite?token=abcdefghijklmnopqrstuvwxyz123456 帮我签到", nil,
			"打开 https://example.com/invite?token=abcdefghijklmnopqrstuvwxyz123456 帮我签到"},
		{"文件路径、版本号、纯字母长单词不是凭据",
			"日志在 /var/apps/renwutong/data/agent_chats 里，版本 2.0.188.20261207，aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil,
			"日志在 /var/apps/renwutong/data/agent_chats 里，版本 2.0.188.20261207，aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"一句话里夹了 cookie：只遮值，前后的说明保留",
			"这是我的登录信息 cookie: uid=1; sid=x  帮我接上", nil,
			"这是我的登录信息 cookie: [凭据已隐藏]  帮我接上"},
		{"整串 Cookie 键值对",
			"c_secure_uid=100; c_secure_pass=abcdef0123456789", nil,
			"[凭据已隐藏]"},
		{"密码：值",
			"账号是 zhangsan，密码：abc123456，帮我接入 https://x.example", nil,
			"账号是 zhangsan，密码：[凭据已隐藏]，帮我接入 https://x.example"},
		{"长 token",
			"token 一长串 ABCDEFGHIJKLMNOPQRSTUVWXYZ123456", nil,
			"token 一长串 [凭据已隐藏]"},
		{"JWT",
			"Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc", nil,
			"Authorization: [凭据已隐藏]"},
		{"已识别的凭据值在原文里出现也遮掉",
			"密码是 abcd1234", map[string]string{"password": "abcd1234"},
			"密码是 [凭据已隐藏]"},
		{"模型幻觉出的「凭据」（像一句中文）不遮",
			"帮我做每日签到任务", map[string]string{"cookie": "签到任务"},
			"帮我做每日签到任务"},
		{"模型没提取出凭据但文本里有 cookie 值：仍遮值",
			"cookie: uid=1; sid=x", map[string]string{"cookie": "uid=1"},
			"cookie: [凭据已隐藏]"},
		{"旧版占位文本幂等（不会被二次改写）", "[已提供凭据：cookie（值已隐藏）]", nil, "[已提供凭据：cookie（值已隐藏）]"},
		{"旧版误判占位文本幂等", "[用户消息含疑似凭据，已隐藏]", nil, "[用户消息含疑似凭据，已隐藏]"},
		{"带数字的裸域名不是 token", "帮我接入 bbs52pojie123.examplecommunity.com 做签到", nil,
			"帮我接入 bbs52pojie123.examplecommunity.com 做签到"},
		{"英文句子原样显示", "Please help me sign in to https://example.com every day, thanks", nil,
			"Please help me sign in to https://example.com every day, thanks"},
		{"账号=…; 密码=…：两段的值都遮掉，标签留着",
			"账号=zhangsan; 密码=abc12345", nil, "账号=[凭据已隐藏] 密码=[凭据已隐藏]"},
		{"Cookie: 单个键值对", "Cookie: abc=1", nil, "Cookie: [凭据已隐藏]"},
		{"网址两侧是中文括号和标点", "（https://x.example/a?b=1），帮我看看", nil, "（https://x.example/a?b=1），帮我看看"},
	}
	for _, tc := range cases {
		got := maskedUserText(tc.text, tc.creds)
		if got != tc.want {
			t.Errorf("%s:\n maskedUserText(%q) =\n  %q\n want\n  %q", tc.name, tc.text, got, tc.want)
		}
		// 幂等：再过一遍结果不变（chatOpen 的兼容回写依赖这一点）。
		if again := maskedUserText(got, tc.creds); again != got {
			t.Errorf("%s: 不幂等：再脱敏一次变成 %q", tc.name, again)
		}
		if tc.creds != nil {
			for _, v := range tc.creds {
				if credValueMaskable(v) && strings.Contains(got, v) {
					t.Errorf("%s: 凭据值 %q 仍留在文本里：%q", tc.name, v, got)
				}
			}
		}
	}
}
