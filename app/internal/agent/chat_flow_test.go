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

// ---- 无 URL 闲聊：建会话 → idle → 用户补网址 → 启动探索 → {value:整串} 凭据 → ready ----

func TestChatNoURLSmallTalk(t *testing.T) {
	site, cookieCh := newChatSite(t)
	good := chatSiteYAML(site.URL)

	m := &mockLLM{}
	dispatchLLM(m, chatAnalysisJSON, []string{good}, func(req ai.ChatRequest) string {
		// 只看本轮用户原文（最后一条 user 消息）。
		last := req.Messages[len(req.Messages)-1].Content
		switch {
		case strings.Contains(last, site.URL):
			return `{"reply":"收到，我这就去看看这个站。","retry":false}`
		case strings.Contains(last, "你能做什么"):
			return `{"reply":"我能帮你把站点接成每日自动任务。发个网址吧，例如：帮我打开 xxx.com，然后做每日积分领取。","retry":false}`
		}
		return `{"reply":"好的。","retry":false}`
	})
	dir := t.TempDir()
	svc := newTestService(t, dir, m)

	// ① 首句没网址：会话能建，对话轮结束后落 idle。
	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: "你好，你能做什么？"})
	if err != nil {
		t.Fatalf("StartChat(无 URL) err = %v", err)
	}
	c := waitForChat(t, svc, id, 10*time.Second)
	if c.Status != ChatStatusIdle {
		t.Fatalf("闲聊后 status = %s, want idle；error=%s", c.Status, c.Error)
	}
	if c.URL != "" {
		t.Fatalf("闲聊会话 URL 应为空，got %q", c.URL)
	}
	if c.Stage != ChatStageIdle {
		t.Fatalf("闲聊后 stage = %s, want idle", c.Stage)
	}
	if len(c.Messages) != 2 || c.Messages[0].Role != ChatRoleUser || c.Messages[1].Role != ChatRoleAI {
		t.Fatalf("闲聊消息流不对：%+v", c.Messages)
	}
	if !strings.Contains(c.Messages[1].Text, "xxx.com") {
		t.Fatalf("AI 引导没有给出网址示例：%q", c.Messages[1].Text)
	}
	if svc.ChatRunningID() != "" {
		t.Fatalf("闲聊结束后并发位未释放：%q", svc.ChatRunningID())
	}

	// 列表标题：无 URL 会话取首条用户消息（≤30 字）。
	sums := svc.ListChatSummaries()
	if len(sums) != 1 || !strings.HasPrefix(sums[0].Title, "你好，你能做什么？") {
		t.Fatalf("会话标题不对：%+v", sums)
	}

	// ② 用户补网址 → 自动设置 URL 并启动探索，对话不中断（AI 回复照常落盘）。
	// 网址后面紧跟中文、中间没有空格：这正是旧版被误判成「含疑似凭据」的形态。
	msgText := site.URL + "帮我做每日积分领取"
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{Text: msgText}); err != nil {
		t.Fatalf("ReplyChat(URL) err = %v", err)
	}
	c = waitForChat(t, svc, id, 20*time.Second)
	if c.URL != site.URL {
		t.Fatalf("补网址后 URL = %q, want %q", c.URL, site.URL)
	}
	if c.Status != ChatStatusWaiting || c.Analysis == nil {
		t.Fatalf("补网址后 status = %s analysis=%v error=%s", c.Status, c.Analysis, c.Error)
	}
	shown := false
	for _, msg := range c.Messages {
		if msg.Role == ChatRoleUser && msg.Kind == ChatKindText && msg.Text == msgText && !msg.HasCreds {
			shown = true
		}
	}
	if !shown {
		t.Fatalf("用户发的「网址+说明」没有原样显示：\n%+v", c.Messages)
	}
	hasReply := false
	for _, msg := range c.Messages {
		if msg.Role == ChatRoleAI && msg.Kind == ChatKindText && strings.Contains(msg.Text, "我这就去看看") {
			hasReply = true
		}
	}
	if !hasReply {
		t.Fatal("补网址那一轮的 AI 回复丢了（对话被中断）")
	}

	// ③ credentials 用 {value:"整串"}：识别成整串 Cookie 头，站点收到的不是 "value=整串"。
	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{
		Credentials: map[string]string{"value": "uid=1; sid=x"},
	}); err != nil {
		t.Fatalf("ReplyChat(value) err = %v", err)
	}
	c = waitForChat(t, svc, id, 20*time.Second)
	if c.Status != ChatStatusReady {
		t.Fatalf("value 凭据后 status = %s, want ready；error=%s", c.Status, c.Error)
	}
	if !drainedCookieContains(cookieCh, "uid=1; sid=x") {
		t.Fatal("站点没有收到原样的整串 Cookie 头")
	}

	// 落盘的会话 JSON：凭据值不出现，card 字段按契约序列化。
	b, err := os.ReadFile(filepath.Join(dir, "agent_chats", id+".json"))
	if err != nil {
		t.Fatalf("会话没落盘：%v", err)
	}
	if strings.Contains(string(b), "uid=1") {
		t.Fatal("会话落盘泄露了凭据值")
	}
	if !strings.Contains(string(b), msgText) {
		t.Fatal("会话落盘里没有用户那句原话（网址+说明应原样保存）")
	}
}

// drainedCookieContains 在 cookieCh 里找一条「包含 want 且不含 value=」的 Cookie 头。
func drainedCookieContains(ch chan string, want string) bool {
	deadline := time.After(2 * time.Second)
	for {
		select {
		case got := <-ch:
			if strings.Contains(got, want) && !strings.Contains(got, "value=") {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

// ---- 开场失败 → 「重试」重开；Analysis nil 守卫 ----

// flakyLLM 前 failN 次分析调用返回非 JSON（模拟把思考过程当回答的模型），之后正常。
// siteURL 是草稿模板指向的测试站；turnFn 生成对话轮回复（nil 给默认）。
type flakyLLM struct {
	siteURL string
	failN   int
	seen    int
	turnFn  func(ai.ChatRequest) string
	calls   []ai.ChatRequest
}

func (f *flakyLLM) Chat(_ context.Context, req ai.ChatRequest) (string, error) {
	f.calls = append(f.calls, req)
	switch {
	case strings.Contains(req.System, "调研助手"):
		f.seen++
		if f.seen <= f.failN {
			return "我需要完成的是站点调研，首先分析页面结构……", nil
		}
		return chatAnalysisJSON, nil
	case strings.Contains(req.System, "规则包作者"):
		return "```yaml\n" + chatSiteYAML(f.siteURL) + "\n```", nil
	case strings.Contains(req.System, "接入助手"):
		if f.turnFn != nil {
			return f.turnFn(req), nil
		}
		return `{"reply":"好的。","retry":false}`, nil
	}
	return "", fmt.Errorf("mock 未识别的 system prompt")
}

func newFlakyService(t *testing.T, siteURL string, failN int, turnFn func(ai.ChatRequest) string) (*Service, *flakyLLM) {
	t.Helper()
	m := &flakyLLM{siteURL: siteURL, failN: failN, turnFn: turnFn}
	svc := NewService(t.TempDir(), fakeProv{set: testSettings()}, netx.New())
	svc.SetClientFactory(func(AISettings) ai.Client { return m })
	return svc, m
}

func TestChatReopenAfterOpenFail(t *testing.T) {
	site, _ := newChatSite(t)

	// 模型按 prompt 置 reopen=true → 重跑开场。
	t.Run("模型置 reopen", func(t *testing.T) {
		svc, _ := newFlakyService(t, site.URL, 2, func(ai.ChatRequest) string {
			return `{"reply":"好，我再访问一次。","reopen":true}`
		})
		id := startAndFailOpen(t, svc, site.URL)
		if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{Text: "重试"}); err != nil {
			t.Fatalf("ReplyChat(重试) err = %v", err)
		}
		c := assertReopened(t, svc, id)
		if !hasAIText(c, "我再访问一次") {
			t.Fatalf("模型回复没落盘：%+v", c.Messages)
		}
	})

	// 模型漏判 reopen：用户明说「继续」也要兜底重开（以前「继续」永远不会再访问站点）。
	t.Run("模型漏判时按「继续」兜底", func(t *testing.T) {
		svc, _ := newFlakyService(t, site.URL, 2, func(ai.ChatRequest) string {
			return `{"reply":"好的。","retry":false}`
		})
		id := startAndFailOpen(t, svc, site.URL)
		if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{Text: "继续"}); err != nil {
			t.Fatalf("ReplyChat err = %v", err)
		}
		assertReopened(t, svc, id)
	})
}

// hasAIText 判断会话里有没有包含 want 的 AI 文本消息。
func hasAIText(c *ChatSession, want string) bool {
	for _, msg := range c.Messages {
		if msg.Role == ChatRoleAI && msg.Kind == ChatKindText && strings.Contains(msg.Text, want) {
			return true
		}
	}
	return false
}

// startAndFailOpen 建会话并等开场分析失败，返回会话 id；顺带断言失败消息流契约。
func startAndFailOpen(t *testing.T, svc *Service, siteURL string) string {
	t.Helper()
	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: siteURL})
	if err != nil {
		t.Fatalf("StartChat err = %v", err)
	}
	c := waitForChat(t, svc, id, 20*time.Second)
	if c.Status != ChatStatusFailed {
		t.Fatalf("开场失败后 status = %s, want failed；error=%s", c.Status, c.Error)
	}
	if c.Analysis != nil {
		t.Fatal("分析失败不应产出 Analysis")
	}
	// 失败消息流：最后一条是 error 卡，倒数第二条是人话 text；顶层 error 是技术细节。
	if len(c.Messages) < 2 {
		t.Fatalf("失败消息流太短：%+v", c.Messages)
	}
	card := c.Messages[len(c.Messages)-1]
	text := c.Messages[len(c.Messages)-2]
	if card.Kind != ChatKindCard || card.Card == nil || card.Card.Type != ChatCardError {
		t.Fatalf("失败卡缺失或类型不对：%+v", card)
	}
	if card.Card.Title != errTitleModelOutput || card.Card.Detail == "" || card.Card.Technical == "" {
		t.Fatalf("失败卡字段不对：%+v", card.Card)
	}
	if card.Card.Technical != c.Error {
		t.Fatalf("顶层 error 应等于卡里的 technical：%q vs %q", c.Error, card.Card.Technical)
	}
	if text.Kind != ChatKindText || text.Role != ChatRoleAI || !strings.Contains(text.Text, "换一个模型") {
		t.Fatalf("失败人话 text 不对：%+v", text)
	}
	for _, msg := range c.Messages {
		if msg.Kind == ChatKindText && strings.Contains(msg.Text, "JSON 解析失败") {
			t.Fatalf("技术报错原文泄进了文本气泡：%q", msg.Text)
		}
	}
	return id
}

func assertReopened(t *testing.T, svc *Service, id string) *ChatSession {
	t.Helper()
	c := waitForChat(t, svc, id, 20*time.Second)
	if c.Status != ChatStatusWaiting || c.Analysis == nil {
		t.Fatalf("重开后 status = %s analysis=%v error=%s", c.Status, c.Analysis, c.Error)
	}
	if c.Error != "" {
		t.Fatalf("重开成功后 error 应清空，got %q", c.Error)
	}
	return c
}

// TestChatPipelineNilAnalysisGuard：开场失败（Analysis nil）后直接贴凭据 →
// chatPipeline 的守卫先重跑开场，再接着跑流水线，绝不空指针。
func TestChatPipelineNilAnalysisGuard(t *testing.T) {
	site, _ := newChatSite(t)
	svc, m := newFlakyService(t, site.URL, 2, nil)
	id := startAndFailOpen(t, svc, site.URL)

	if err := svc.ReplyChat(context.Background(), id, ChatReplyRequest{
		Credentials: map[string]string{"cookie": "uid=1"},
	}); err != nil {
		t.Fatalf("ReplyChat(creds) err = %v", err)
	}
	c := waitForChat(t, svc, id, 30*time.Second)
	if c.Status != ChatStatusReady || c.Draft == nil || c.Draft.Trial.Status != "success" {
		t.Fatalf("nil 守卫后应重跑开场并跑完流水线：status=%s error=%s draft=%+v", c.Status, c.Error, c.Draft)
	}
	// 流水线只跑一遍：草稿生成只应调用 1 次。
	draftCalls := 0
	for _, call := range m.calls {
		if strings.Contains(call.System, "规则包作者") {
			draftCalls++
		}
	}
	if draftCalls != 1 {
		t.Fatalf("草稿调用了 %d 次, want 1（chatOpen 内部已跑过流水线时不应再跑）", draftCalls)
	}
}

// ---- goroutine recover：panic 只结束会话，不杀进程 ----

func TestChatGoroutineRecover(t *testing.T) {
	site := newPanickySite(t)
	m := &mockLLM{chatFn: func(ai.ChatRequest) (string, error) { panic("boom in llm") }}
	svc := newTestService(t, t.TempDir(), m)

	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: site})
	if err != nil {
		t.Fatalf("StartChat err = %v", err)
	}
	c := waitForChat(t, svc, id, 10*time.Second)
	if c.Status != ChatStatusFailed || !strings.Contains(c.Error, "内部错误") {
		t.Fatalf("panic 后 status=%s error=%q, want failed + 内部错误", c.Status, c.Error)
	}
	if svc.ChatRunningID() != "" {
		t.Fatal("panic 后并发位未释放")
	}
	last := c.Messages[len(c.Messages)-1]
	if last.Kind != ChatKindCard || last.Card == nil || last.Card.Type != ChatCardError {
		t.Fatalf("panic 后应有失败卡：%+v", last)
	}

	// 对话轮 panic 同样兜底；进程活着，后续会话照常。
	id2, err := svc.StartChat(context.Background(), ChatStartRequest{Text: "你好"})
	if err != nil {
		t.Fatalf("panic 之后 StartChat err = %v", err)
	}
	c2 := waitForChat(t, svc, id2, 10*time.Second)
	if c2.Status != ChatStatusFailed || !strings.Contains(c2.Error, "boom in llm") {
		t.Fatalf("对话轮 panic 后 status=%s error=%q", c2.Status, c2.Error)
	}
}

func newPanickySite(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body>hi</body></html>")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// ---- credentials {value:"整串"} 识别 ----

func TestCredentialsValueAsCookie(t *testing.T) {
	cases := []struct {
		in   map[string]string
		want map[string]string
	}{
		{map[string]string{"value": "uid=1; sid=x"}, map[string]string{"cookie": "uid=1; sid=x"}},
		{map[string]string{"value": "abc123"}, map[string]string{"value": "abc123"}},
		{map[string]string{"token": "a=1; b=2"}, map[string]string{"cookie": "a=1; b=2"}},
		{map[string]string{"cookie_str": "a=1"}, map[string]string{"cookie": "a=1"}},
		{map[string]string{"authorization": "Bearer a=b"}, map[string]string{"authorization": "Bearer a=b"}},
		{map[string]string{" Cookie ": " a=1 "}, map[string]string{"cookie": "a=1"}},
	}
	for _, tc := range cases {
		got := normalizeCreds(tc.in)
		if len(got) != len(tc.want) {
			t.Fatalf("normalizeCreds(%v) = %v, want %v", tc.in, got, tc.want)
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Fatalf("normalizeCreds(%v)[%s] = %q, want %q", tc.in, k, got[k], v)
			}
		}
	}

	req, _ := http.NewRequest(http.MethodGet, "http://x.example/", nil)
	attachCredentials(req, map[string]string{"cookie": "uid=1; sid=x"})
	if got := req.Header.Get("Cookie"); got != "uid=1; sid=x" {
		t.Fatalf("整串 Cookie 头被改写了：%q", got)
	}
	req2, _ := http.NewRequest(http.MethodGet, "http://x.example/", nil)
	attachCredentials(req2, map[string]string{"value": "abc123"})
	if got := req2.Header.Get("Cookie"); got != "value=abc123" {
		t.Fatalf("单值应挂成 name=value：%q", got)
	}
}

// ---- humanizeError 三类映射 ----

func TestHumanizeError(t *testing.T) {
	cases := []struct {
		err   error
		title string
		has   string
	}{
		{errors.New("AI 分析失败: AI 返回无法解析：JSON 解析失败: invalid character 'å'（第一次响应开头：我需要完成的是站点调研）"),
			errTitleModelOutput, "换一个模型"},
		{errors.New("AI 分析失败: AI 返回了空内容：当前模型可能把思考过程占满了输出"),
			errTitleModelOutput, "换一个模型"},
		{errors.New("访问站点失败: dial tcp 1.2.3.4:443: i/o timeout"),
			errTitleSiteUnreach, "重试"},
		{fmt.Errorf("AI 生成规则失败: %w", errors.New("AI 请求失败: Post \"https://llm\": context deadline exceeded")),
			errTitleAITimeout, "重试"},
		{errors.New("AI 请求失败: dial tcp: connection refused"),
			errTitleAINetwork, "Base URL"},
		{ErrNoSettings, errTitleNoSettings, "AI 配置"},
		{errors.New("AI 服务返回 401：invalid api key"), errTitleAIService, "API Key"},
		{errors.New("YAML 里出了个奇怪东西"), errTitleGeneric, "重试"},
	}
	for _, tc := range cases {
		title, detail, technical := humanizeError(tc.err)
		if title != tc.title {
			t.Errorf("humanizeError(%q).title = %q, want %q", tc.err, title, tc.title)
		}
		if !strings.Contains(detail, tc.has) {
			t.Errorf("humanizeError(%q).detail = %q, want contains %q", tc.err, detail, tc.has)
		}
		if technical != tc.err.Error() {
			t.Errorf("technical 应是原始错误：%q", technical)
		}
	}
}

// ---- LLM 历史只送 text，progress/draft/card 一律不进 ----

func TestHistoryExcludesProgress(t *testing.T) {
	svc := newTestService(t, t.TempDir(), &mockLLM{})
	sess := &ChatSession{ID: "h1", URL: "https://x.example", Messages: []ChatMessage{
		{Role: ChatRoleUser, Kind: ChatKindText, Text: "用户一", At: 1},
		{Role: ChatRoleAI, Kind: ChatKindText, Text: "AI 一", At: 2},
		{Role: ChatRoleAI, Kind: ChatKindProgress, Text: "正在访问站点…", Step: StepVisit, At: 3},
		{Role: ChatRoleAI, Kind: ChatKindProgress, Text: "探测了 1 个入口", Step: StepProbe, At: 4},
		{Role: ChatRoleAI, Kind: ChatKindDraft, Text: "规则草稿", Draft: &Draft{}, At: 5},
		{Role: ChatRoleAI, Kind: ChatKindCard, Text: "失败", Card: &ChatCard{Type: ChatCardError, Title: "失败"}, At: 6},
		{Role: ChatRoleUser, Kind: ChatKindText, Text: "帮我接入 https://x.example，cookie: [凭据已隐藏]", HasCreds: true, At: 7},
		{Role: ChatRoleUser, Kind: ChatKindText, Text: "[已提供凭据：cookie（值已隐藏）]", HasCreds: true, At: 8},
		{Role: ChatRoleUser, Kind: ChatKindText, Text: "本轮原文（应被 skip）", At: 9},
	}}
	got := svc.chatHistoryForLLM(sess, 8)
	want := []ai.Message{
		{Role: ChatRoleUser, Content: "用户一"},
		{Role: ChatRoleAI, Content: "AI 一"},
		// 已遮蔽凭据值的文本原样送（网址、说明是有用上下文）；整句只是凭据的才换成统一占位符。
		{Role: ChatRoleUser, Content: "帮我接入 https://x.example，cookie: [凭据已隐藏]"},
		{Role: ChatRoleUser, Content: "[用户已提供凭据，值保密]"},
	}
	if len(got) != len(want) {
		t.Fatalf("history = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("history[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// ---- card 契约：JSON 形态逐字对齐 ----

func TestChatCardJSONShape(t *testing.T) {
	errCard := ChatMessage{Role: ChatRoleAI, Kind: ChatKindCard, Text: "t",
		Card: &ChatCard{Type: ChatCardError, Title: "标题", Detail: "人话", Technical: "技术"}, At: 1}
	b, _ := json.Marshal(errCard)
	for _, s := range []string{`"kind":"card"`, `"card":{"type":"error","title":"标题","detail":"人话","technical":"技术"}`} {
		if !strings.Contains(string(b), s) {
			t.Fatalf("error 卡 JSON 不符契约：缺 %s，got %s", s, b)
		}
	}
	if strings.Contains(string(b), "taskId") || strings.Contains(string(b), "ruleId") {
		t.Fatalf("error 卡不应带 taskId/ruleId：%s", b)
	}
	okCard := ChatMessage{Role: ChatRoleAI, Kind: ChatKindCard, Text: "t",
		Card: &ChatCard{Type: ChatCardAccepted, TaskID: 42, RuleID: "qd-ai-x"}, At: 1}
	b, _ = json.Marshal(okCard)
	if !strings.Contains(string(b), `"card":{"type":"accepted","taskId":42,"ruleId":"qd-ai-x"}`) {
		t.Fatalf("accepted 卡 JSON 不符契约：%s", b)
	}
}

// MarkChatAccepted 只追加一张 accepted 卡，不再追加重复 text。
func TestMarkChatAcceptedOnlyCard(t *testing.T) {
	svc := newTestService(t, t.TempDir(), &mockLLM{})
	sess := &ChatSession{ID: "a1", Status: ChatStatusAccepted, Messages: []ChatMessage{{Role: ChatRoleAI, Kind: ChatKindText, Text: "x", At: 1}}}
	svc.mu.Lock()
	svc.chats["a1"] = sess
	svc.mu.Unlock()
	if err := svc.MarkChatAccepted("a1", 42, "qd-ai-internal"); err != nil {
		t.Fatalf("MarkChatAccepted err = %v", err)
	}
	c, ok := svc.Chat("a1")
	if !ok {
		t.Fatal("会话丢失")
	}
	if len(c.Messages) != 2 {
		t.Fatalf("应只追加 1 条消息，got %d", len(c.Messages))
	}
	last := c.Messages[1]
	if last.Kind != ChatKindCard || last.Card == nil || last.Card.Type != ChatCardAccepted ||
		last.Card.TaskID != 42 || last.Card.RuleID != "qd-ai-internal" {
		t.Fatalf("accepted 卡不对：%+v", last)
	}
	if strings.Contains(last.Text, "qd-ai-internal") {
		t.Fatalf("文案不应把内部 ruleId 给用户看：%q", last.Text)
	}
}

// ---- 会话标题回退：Note → URL → 首条用户消息，且截到 30 字 ----

func TestChatTitleFallback(t *testing.T) {
	long := strings.Repeat("很长的首句", 20)
	if got := chatTitleOf(&ChatSession{Note: long}); got != clipTitle(long) || len([]rune(got)) != chatTitleLimit+1 {
		t.Fatalf("Note 标题应截断：%q", got)
	}
	if got := chatTitleOf(&ChatSession{URL: "https://u.example"}); got != "https://u.example" {
		t.Fatalf("URL 标题 = %q", got)
	}
	if got := chatTitleOf(&ChatSession{Messages: []ChatMessage{
		{Role: ChatRoleAI, Kind: ChatKindText, Text: "ai"},
		{Role: ChatRoleUser, Kind: ChatKindText, Text: "首条用户\n消息"},
	}}); got != "首条用户 消息" {
		t.Fatalf("首条用户消息标题 = %q", got)
	}
}

// ---- 对话轮 LLM 失败：用户消息不丢，落人话 + 失败卡，状态恢复 ----

func TestChatTurnLLMFailureKeepsUserMessage(t *testing.T) {
	m := &mockLLM{chatFn: func(req ai.ChatRequest) (string, error) {
		if strings.Contains(req.System, "接入助手") {
			return "", errors.New("AI 请求失败: dial tcp: connection refused")
		}
		return chatAnalysisJSON, nil
	}}
	svc := newTestService(t, t.TempDir(), m)
	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: "你好"})
	if err != nil {
		t.Fatalf("StartChat err = %v", err)
	}
	// running 期间用户消息就已落盘（先落盘再调 LLM）。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, _ := svc.Chat(id)
		if len(c.Messages) >= 1 && c.Messages[0].Role == ChatRoleUser {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	c := waitForChat(t, svc, id, 10*time.Second)
	if c.Status != ChatStatusIdle {
		t.Fatalf("对话轮失败后 status = %s, want idle（恢复轮前状态）；error=%q", c.Status, c.Error)
	}
	if len(c.Messages) != 3 || c.Messages[0].Role != ChatRoleUser || c.Messages[0].Text != "你好" {
		t.Fatalf("用户消息丢了或顺序不对：%+v", c.Messages)
	}
	last := c.Messages[2]
	if last.Kind != ChatKindCard || last.Card.Type != ChatCardError || last.Card.Title != errTitleAINetwork {
		t.Fatalf("失败卡不对：%+v", last)
	}
}
