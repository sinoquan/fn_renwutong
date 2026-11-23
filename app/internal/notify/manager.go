package notify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// Store 是 manager 需要的最小存储接口（*store.Store 天然满足）。
type Store interface {
	GetSetting(key, def string) string
	SetSetting(key, val string) error
}

const (
	keyChannels = "notifyChannels"
	keySettings = "notifySettings"
	keyRecent   = "notifyRecent" // 去重 + 限流共用的发送记录，{"taskid|event": unix}
)

// Manager 负责读配置、判断该不该发、发完记账。
type Manager struct {
	st Store
	mu sync.Mutex
}

func NewManager(st Store) *Manager { return &Manager{st: st} }

// LoadChannels 读取渠道列表。空表示"用户还没配过"。
func (m *Manager) LoadChannels() []Channel {
	raw := m.st.GetSetting(keyChannels, "")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []Channel
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		slog.Warn("通知渠道配置解析失败，按空处理", "err", err)
		return nil
	}
	for i := range out {
		if out[i].ID == "" {
			out[i].ID = newID()
		}
		if out[i].Verbosity == "" {
			out[i].Verbosity = "standard"
		}
		if out[i].Config == nil {
			out[i].Config = map[string]string{}
		}
	}
	return out
}

func (m *Manager) SaveChannels(cs []Channel) error {
	b, err := json.Marshal(cs)
	if err != nil {
		return err
	}
	return m.st.SetSetting(keyChannels, string(b))
}

func (m *Manager) LoadSettings() Settings {
	s := DefaultSettings()
	raw := m.st.GetSetting(keySettings, "")
	if strings.TrimSpace(raw) == "" {
		return s
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return DefaultSettings()
	}
	if s.MaxPerHour <= 0 {
		s.MaxPerHour = 20
	}
	if s.DailyTime == "" {
		s.DailyTime = "09:00"
	}
	return s
}

func (m *Manager) SaveSettings(s Settings) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return m.st.SetSetting(keySettings, string(b))
}

// Test 发一条测试消息，用来在配置面板里点「测试」。
func (m *Manager) Test(ctx context.Context, ch Channel) error {
	if ch.Verbosity == "" {
		ch.Verbosity = "standard"
	}
	return Send(ctx, ch, Message{
		Event: EventDigest,
		Title: "任务通 · 测试通知",
		Brief: "如果你看到这条消息，说明这个渠道配好了。",
		Lines: []string{
			"渠道：" + ch.Name + "（" + ch.Type + "）",
			"时间：" + time.Now().Format("2006-01-02 15:04:05"),
		},
	})
}

// Event 一条待通知的事件（一个任务的一次结果）。
type Event struct {
	Kind     string // failed / notlogin / manual / cred / recovered
	TaskID   int64
	SiteName string
	TaskName string
	Message  string
	When     time.Time
}

// Dispatch 把一批事件合并成一条消息发给订阅的渠道。返回实际发出的渠道数。
//
// 去重与限流的账记在 settings 里（notifyRecent），这样重启后不会突然补发一堆旧告警。
func (m *Manager) Dispatch(ctx context.Context, evs []Event) int {
	if len(evs) == 0 {
		return 0
	}
	chans := m.LoadChannels()
	if len(chans) == 0 {
		return 0
	}
	cfg := m.LoadSettings()

	now := time.Now()
	// 按事件类型分组：一条消息里混着"失败"和"已恢复"会让人看不懂。
	byKind := map[string][]Event{}
	for _, e := range evs {
		byKind[e.Kind] = append(byKind[e.Kind], e)
	}

	sent := 0
	for kind, group := range byKind {
		if kind != EventDigest && InQuietHours(cfg.QuietStart, cfg.QuietEnd, now) {
			slog.Info("处于静默时段，跳过通知", "event", kind, "count", len(group))
			continue
		}
		if !m.allow(kind, group, cfg.MaxPerHour, now) {
			continue
		}
		targets := pickChannels(chans, kind)
		if len(targets) == 0 {
			continue
		}
		msg := buildMessage(kind, group)
		fails := SendAll(ctx, targets, msg)
		for id, e := range fails {
			slog.Warn("通知发送失败", "channel", id, "err", e)
		}
		sent += len(targets) - len(fails)
		m.record(kind, group, now)
	}
	return sent
}

// pickChannels 挑出「启用 + 订阅了该事件」的渠道。
func pickChannels(cs []Channel, kind string) []Channel {
	var out []Channel
	for _, c := range cs {
		if !c.Enabled {
			continue
		}
		for _, e := range c.Events {
			if e == kind {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// allow 做去重与限流：
//  1. 同一个任务 + 同一类事件，6 小时内只发一次；
//  2. 一小时内总条数不超过 MaxPerHour（按"事件条数"算，不按消息条数）。
func (m *Manager) allow(kind string, group []Event, maxPerHour int, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	recent := m.loadRecent()

	hourAgo := now.Add(-time.Hour).Unix()
	count := 0
	fresh := 0
	for k, ts := range recent {
		if ts >= hourAgo {
			count++
		}
		_ = k
	}
	for _, e := range group {
		key := dedupKey(e)
		if ts, ok := recent[key]; ok && now.Unix()-ts < 6*3600 {
			continue
		}
		fresh++
	}
	if count+len(group) > maxPerHour && fresh > 0 {
		slog.Info("通知触发每小时限流", "hourly", count, "incoming", len(group), "limit", maxPerHour)
		return false
	}
	return fresh > 0 || kind == EventDigest
}

func (m *Manager) record(kind string, group []Event, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	recent := m.loadRecent()
	for _, e := range group {
		recent[dedupKey(e)] = now.Unix()
	}
	// 只留最近 24 小时，避免 settings 无限膨胀
	cut := now.Add(-24 * time.Hour).Unix()
	for k, ts := range recent {
		if ts < cut {
			delete(recent, k)
		}
	}
	b, _ := json.Marshal(recent)
	_ = m.st.SetSetting(keyRecent, string(b))
}

func (m *Manager) loadRecent() map[string]int64 {
	out := map[string]int64{}
	raw := m.st.GetSetting(keyRecent, "")
	if strings.TrimSpace(raw) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

// DedupKey 生成去重键：同一任务的同类事件在窗口内只发一次。
func DedupKey(kind string, taskID int64) string {
	return kind + "|" + strconvI(taskID)
}

func dedupKey(e Event) string { return DedupKey(e.Kind, e.TaskID) }

func strconvI(v int64) string {
	if v == 0 {
		return "0"
	}
	buf := make([]byte, 0, 20)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		buf = append(buf, byte('0'+v%10))
		v /= 10
	}
	if neg {
		buf = append(buf, '-')
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	if len(buf) == 0 {
		return "0"
	}
	return string(buf)
}

// buildMessage 组装一条人类能读的消息。
func buildMessage(kind string, group []Event) Message {
	label := EventLabel[kind]
	if label == "" {
		label = kind
	}
	sort.SliceStable(group, func(i, j int) bool { return group[i].SiteName < group[j].SiteName })
	lines := make([]string, 0, len(group))
	for _, e := range group {
		line := "- " + e.SiteName
		if e.TaskName != "" && e.TaskName != e.SiteName {
			line += " · " + e.TaskName
		}
		if e.Message != "" {
			line += "：" + e.Message
		}
		lines = append(lines, line)
	}
	brief := ""
	if len(group) == 1 {
		brief = group[0].SiteName + " " + label
		if group[0].Message != "" {
			brief += "：" + group[0].Message
		}
	} else {
		brief = "有 " + strconvI(int64(len(group))) + " 个任务" + label
	}
	return Message{
		Event: kind,
		Title: "任务通 · " + label,
		Brief: brief,
		Lines: lines,
	}
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "ch_" + hex.EncodeToString(b)
}

// NewChannel 给新增渠道分配 id。
func NewChannel() string { return newID() }
