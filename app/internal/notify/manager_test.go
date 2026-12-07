package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

// memStore 是测试用的内存 settings 存储。
type memStore struct{ m map[string]string }

func (s *memStore) GetSetting(k, def string) string {
	if v, ok := s.m[k]; ok {
		return v
	}
	return def
}
func (s *memStore) SetSetting(k, v string) error { s.m[k] = v; return nil }

// capture 把 Manager 的发送换成记录器：不发网络，只记收到了什么。
type capture struct {
	msgs []Message
}

func (c *capture) send(_ context.Context, chs []Channel, msg Message) map[string]string {
	c.msgs = append(c.msgs, msg)
	return nil
}

// newTestManager 建一个带单个渠道（订阅 failed）、固定时钟、捕获发送器的 Manager。
func newTestManager(t *testing.T, quiet bool) (*Manager, *capture, *time.Time) {
	t.Helper()
	st := &memStore{m: map[string]string{}}
	m := NewManager(st)
	chs := []Channel{{ID: "ch_test", Type: "webhook", Name: "测试", Enabled: true,
		Config: map[string]string{"url": "http://127.0.0.1:1/x"},
		Events: []string{EventFailed, EventNotLogin, EventManual}, Verbosity: "standard"}}
	if err := m.SaveChannels(chs); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultSettings()
	if quiet {
		// 用 00:00-23:59 把"现在"（正午）整个包进静默期。
		cfg.QuietStart, cfg.QuietEnd = "00:00", "23:59"
	}
	if err := m.SaveSettings(cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 4, 42, 0, 0, time.Local)
	m.now = func() time.Time { return now }
	cap := &capture{}
	m.send = cap.send
	return m, cap, &now
}

// TestQuietHoursDefersAndFlushes：静默期里的失败通知不丢 —— 先攒着，
// 静默期结束（或下一次非静默期的 Dispatch）时合并成一条「静默期间有 N 条」补发。
func TestQuietHoursDefersAndFlushes(t *testing.T) {
	m, cap, now := newTestManager(t, true)

	// 04:42：36 条模拟登录任务失败，和线上一样的场景（取 3 条代表）。
	evs := []Event{
		{Kind: EventFailed, TaskID: 1, SiteName: "soulvoice", Message: "HTTP 502"},
		{Kind: EventFailed, TaskID: 2, SiteName: "ubits", Message: "需要人工"},
		{Kind: EventFailed, TaskID: 3, SiteName: "linkai", Message: "需要人工"},
	}
	if n := m.Dispatch(context.Background(), evs); n != 0 {
		t.Fatalf("静默期不应立即发送，got channels=%d", n)
	}
	if len(cap.msgs) != 0 {
		t.Fatalf("静默期不应有消息发出，got %d", len(cap.msgs))
	}
	if m.DeferredCount() != 3 {
		t.Fatalf("应暂存 3 条事件，got %d", m.DeferredCount())
	}

	// 静默期结束（23:59:30 已不在 00:00-23:59 内）：再来一条新事件，连同积压一起补发。
	*now = time.Date(2026, 12, 4, 23, 59, 30, 0, time.Local)
	m.Dispatch(context.Background(), []Event{
		{Kind: EventFailed, TaskID: 4, SiteName: "demo", Message: "超时"},
	})
	if m.DeferredCount() != 0 {
		t.Fatalf("静默期结束后积压应清空，got %d", m.DeferredCount())
	}
	if len(cap.msgs) != 1 {
		t.Fatalf("应合并成一条消息补发，got %d", len(cap.msgs))
	}
	msg := cap.msgs[0]
	if !strings.HasPrefix(msg.Brief, "静默期间有 3 条执行失败：") {
		t.Fatalf("摘要应说明静默期间积压 3 条，got %q", msg.Brief)
	}
	if len(msg.Lines) != 4 {
		t.Fatalf("明细应含 3 条积压 + 1 条新事件，got %d 行", len(msg.Lines))
	}
	for _, s := range []string{"soulvoice", "ubits", "linkai", "demo"} {
		if !strings.Contains(strings.Join(msg.Lines, "\n"), s) {
			t.Fatalf("补发消息缺少站点 %s：%v", s, msg.Lines)
		}
	}
}

// TestQuietHoursFlushByTimer：没有新事件到来时，定时补发也能把积压清掉。
func TestQuietHoursFlushByTimer(t *testing.T) {
	m, cap, _ := newTestManager(t, true)
	m.Dispatch(context.Background(), []Event{
		{Kind: EventFailed, TaskID: 9, SiteName: "soulvoice", Message: "x"},
	})
	if n := m.FlushDeferred(context.Background()); n != 1 {
		t.Fatalf("FlushDeferred 应发出 1 个渠道，got %d", n)
	}
	if len(cap.msgs) != 1 || !strings.Contains(cap.msgs[0].Brief, "静默期间有 1 条") {
		t.Fatalf("补发消息不对：%+v", cap.msgs)
	}
	if m.DeferredCount() != 0 {
		t.Fatal("补发后积压应清空")
	}
}

// TestAutoPauseForcesNotify：带 Force 标记的事件（调度器自动暂停任务时打上）不受静默限制，立刻发送；
// 同一批里没带标记的普通事件仍然暂存。
func TestAutoPauseForcesNotify(t *testing.T) {
	m, cap, _ := newTestManager(t, true)

	n := m.Dispatch(context.Background(), []Event{{
		Kind: EventFailed, TaskID: 7, SiteName: "soulvoice", TaskName: "模拟登录",
		Message: "连续 3 天失败，已自动暂停；修好后重新启用", Force: true,
	}})
	if n != 1 || len(cap.msgs) != 1 {
		t.Fatalf("强制事件应立即发送，channels=%d msgs=%d", n, len(cap.msgs))
	}
	if !strings.Contains(cap.msgs[0].Brief, "已自动暂停") {
		t.Fatalf("消息应带自动暂停说明，got %q", cap.msgs[0].Brief)
	}
	// 同一批里混着的普通事件仍然暂存，不被强制事件带着一起发
	m.Dispatch(context.Background(), []Event{
		{Kind: EventFailed, TaskID: 9, SiteName: "a", Message: "连续 3 天失败，已自动暂停", Force: true},
		{Kind: EventFailed, TaskID: 10, SiteName: "b", Message: "普通失败"},
	})
	if len(cap.msgs) != 2 || m.DeferredCount() != 1 {
		t.Fatalf("普通事件应暂存：msgs=%d deferred=%d", len(cap.msgs), m.DeferredCount())
	}
	// 没有标记、只是文案里带「自动暂停」的事件不走强推（口径只认标记，不认文案）
	m.Dispatch(context.Background(), []Event{
		{Kind: EventFailed, TaskID: 11, SiteName: "c", Message: "文案里提到自动暂停"},
	})
	if len(cap.msgs) != 2 || m.DeferredCount() != 2 {
		t.Fatalf("无标记事件应暂存：msgs=%d deferred=%d", len(cap.msgs), m.DeferredCount())
	}
}

// TestChannelEventsDefaultIncludesManual：新建渠道默认订阅 manual；老默认值迁移时补上 manual，
// 用户自定义过的订阅不动。
func TestChannelEventsDefaultIncludesManual(t *testing.T) {
	if !containsEvent(DefaultChannelEvents, EventManual) {
		t.Fatalf("新渠道默认订阅应含 manual，got %v", DefaultChannelEvents)
	}
	got := MigrateChannelEvents([]string{EventFailed, EventNotLogin, EventDigest})
	if !sameEvents(got, DefaultChannelEvents) {
		t.Fatalf("旧默认值应补上 manual，got %v", got)
	}
	custom := []string{EventFailed, EventDigest}
	if !sameEvents(MigrateChannelEvents(custom), custom) {
		t.Fatalf("自定义订阅不应被改动，got %v", MigrateChannelEvents(custom))
	}

	st := &memStore{m: map[string]string{}}
	m := NewManager(st)
	_ = st.SetSetting(keyChannels, `[{"id":"a","type":"webhook","name":"老渠道","enabled":true,
		"config":{"url":"http://x"},"events":["failed","notlogin","digest"],"verbosity":"standard"}]`)
	chs := m.LoadChannels()
	if len(chs) != 1 || !sameEvents(chs[0].Events, DefaultChannelEvents) {
		t.Fatalf("加载时应把旧默认订阅迁移为 %v，got %v", DefaultChannelEvents, chs[0].Events)
	}
}

// TestUntilQuietEnd 校验跨零点静默期的剩余时长计算。
func TestUntilQuietEnd(t *testing.T) {
	at := func(h, mi int) time.Time { return time.Date(2026, 1, 1, h, mi, 0, 0, time.Local) }
	if d := untilQuietEnd("23:00", "07:00", at(4, 42)); d != 2*time.Hour+18*time.Minute {
		t.Fatalf("04:42 距 07:00 应为 2h18m，got %v", d)
	}
	if d := untilQuietEnd("23:00", "07:00", at(23, 30)); d != 7*time.Hour+30*time.Minute {
		t.Fatalf("23:30 距次日 07:00 应为 7h30m，got %v", d)
	}
	if d := untilQuietEnd("23:00", "07:00", at(12, 0)); d != 0 {
		t.Fatalf("不在静默期应返回 0，got %v", d)
	}
}

func containsEvent(evs []string, want string) bool {
	for _, e := range evs {
		if e == want {
			return true
		}
	}
	return false
}
