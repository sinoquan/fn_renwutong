package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"renwutong/internal/ai"
	"renwutong/internal/netx"
)

// streamingLLM 是支持流式的假 LLM：先吐两段思考片段，然后阻塞等测试放行，再给出正文。
type streamingLLM struct {
	release chan struct{}
	started chan struct{}
	turn    func(req ai.ChatRequest) string
}

func (l *streamingLLM) Chat(ctx context.Context, req ai.ChatRequest) (string, error) {
	return l.turn(req), nil
}

func (l *streamingLLM) ChatStream(ctx context.Context, req ai.ChatRequest,
	onDelta func(reasoning, content string)) (string, error) {
	onDelta("先想想用户想要什么", "")
	time.Sleep(320 * time.Millisecond) // 越过观察者的 250ms 节流窗口
	onDelta("再组织一句回答", "")
	l.started <- struct{}{}
	<-l.release
	return l.turn(req), nil
}

// 用户的核心诉求：AI 处理的两分钟里要能看到它在想什么。
// 这里验证思考片段在调用期间能从会话快照里读到，结束后清空，且绝不落盘。
func TestChatThinkingVisibleDuringLLMCall(t *testing.T) {
	llm := &streamingLLM{release: make(chan struct{}), started: make(chan struct{}, 1),
		turn: func(ai.ChatRequest) string {
			return `{"reply":"你好，把网址发我吧。","retry":false}`
		}}
	dir := t.TempDir()
	svc := NewService(dir, fakeProv{set: testSettings()}, netx.New())
	svc.SetClientFactory(func(AISettings) ai.Client { return llm })

	id, err := svc.StartChat(context.Background(), ChatStartRequest{Text: "你好"})
	if err != nil {
		t.Fatalf("StartChat err = %v", err)
	}
	select {
	case <-llm.started:
	case <-time.After(5 * time.Second):
		t.Fatal("LLM 调用没有开始")
	}

	mid, ok := svc.Chat(id)
	if !ok {
		t.Fatal("会话不存在")
	}
	if mid.Status != ChatStatusRunning {
		t.Fatalf("调用期间 status = %s, want running", mid.Status)
	}
	if mid.Thinking != "先想想用户想要什么再组织一句回答" {
		t.Fatalf("调用期间 Thinking = %q", mid.Thinking)
	}

	// 落盘文件里不能有思考片段（它是过程噪音，还可能带站点的敏感内容）。
	raw, err := os.ReadFile(filepath.Join(dir, "agent_chats", id+".json"))
	if err != nil {
		t.Fatalf("读会话文件：%v", err)
	}
	if strings.Contains(string(raw), "先想想") || strings.Contains(string(raw), `"thinking"`) {
		t.Fatalf("思考片段不应落盘：%s", raw)
	}

	close(llm.release)
	done := waitForChat(t, svc, id, 10*time.Second)
	if done.Status != ChatStatusIdle {
		t.Fatalf("结束后 status = %s, error=%s", done.Status, done.Error)
	}
	if done.Thinking != "" {
		t.Fatalf("结束后 Thinking 应清空，got %q", done.Thinking)
	}
}

func TestTailRunes(t *testing.T) {
	if got := tailRunes("abcdef", 3); got != "def" {
		t.Fatalf("tailRunes = %q", got)
	}
	if got := tailRunes("中文片段", 10); got != "中文片段" {
		t.Fatalf("短串应原样返回，got %q", got)
	}
}

func TestThinkingObserverThrottlesAndTails(t *testing.T) {
	svc := NewService(t.TempDir(), fakeProv{set: testSettings()}, netx.New())
	sess := &ChatSession{ID: "x"}
	obs := svc.thinkingObserver(sess)
	obs("一", "")
	obs("二", "") // 250ms 内：只节流「写入」，文本照常累积，不丢字
	svc.mu.Lock()
	got := sess.Thinking
	svc.mu.Unlock()
	if got != "一" {
		t.Fatalf("节流窗口内 Thinking = %q, want 一", got)
	}
	time.Sleep(300 * time.Millisecond)
	obs("", `{"a":`)
	svc.mu.Lock()
	got = sess.Thinking
	svc.mu.Unlock()
	if got != "一二{\"a\":" {
		t.Fatalf("窗口过后应写入累积的全部内容，got %q", got)
	}
	// 只保留尾部：超长内容不无限占用内存
	long := strings.Repeat("长", chatThinkingRunes+50)
	svc.setThinking(sess, long)
	svc.mu.Lock()
	got = sess.Thinking
	svc.mu.Unlock()
	if n := []rune(got); len(n) != chatThinkingRunes {
		t.Fatalf("应截到 %d 个 rune，got %d", chatThinkingRunes, len(n))
	}
}
