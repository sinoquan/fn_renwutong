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
	// deferred 是静默时段里攒下的事件，静默期结束后合并补发。
	// 只在内存里：进程重启丢掉的只是"半夜没发出去的提醒"，不值得为它落盘。
	deferred  []Event
	flushStop *time.Timer
	// now / send 是测试注入点，生产环境分别用 time.Now 与 SendAll。
	now  func() time.Time
	send func(ctx context.Context, chs []Channel, msg Message) map[string]string
}

func NewManager(st Store) *Manager {
	return &Manager{st: st, now: time.Now, send: SendAll}
}

// DefaultChannelEvents 是新建渠道的默认订阅事件。
//
// manual 必须在默认里：UBits/Link.AI 这类"只能人工"的站点，用户加渠道就是为了
// 收到「今天该手动点一下」的提醒；旧默认（failed,notlogin,digest）把它们全漏掉了。
var DefaultChannelEvents = []string{EventFailed, EventNotLogin, EventManual, EventDigest}

// legacyChannelEvents 是加 manual 之前的旧默认值，用来识别"从没改过订阅"的老渠道。
var legacyChannelEvents = []string{EventFailed, EventNotLogin, EventDigest}

// MigrateChannelEvents 把老渠道的默认订阅补上 manual。
//
// 只在渠道的 events **恰好**等于旧默认值时补：用户手动勾过的列表保持原样，
// 哪怕里面没有 manual —— 那是他自己的选择。
func MigrateChannelEvents(events []string) []string {
	if !sameEvents(events, legacyChannelEvents) {
		return events
	}
	out := make([]string, 0, len(DefaultChannelEvents))
	return append(out, DefaultChannelEvents...)
}

func sameEvents(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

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
		out[i].Events = MigrateChannelEvents(out[i].Events)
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
	// Force 为 true 时不受静默时段限制，立刻发送。给"系统替用户做了决定"的事件用
	//（自动暂停任务）：这种事如果半夜发生又压到早上，用户早上看到的只是一个莫名被停掉的任务。
	Force bool `json:"-"`
	// Deferred 为 true 表示这条事件曾在静默时段里攒过，补发时消息里会说明。
	Deferred bool `json:"-"`
}

// autoPauseKeyword 是调度器自动暂停任务时的文案关键字。
//
// 调度器直接调 Dispatch 而没打 Force 标记，这里按文案兜底识别，
// 保证"任务被系统停掉"这件事无论几点都能立刻送到。
const autoPauseKeyword = "自动暂停"

func (e Event) forced() bool {
	return e.Force || strings.Contains(e.Message, autoPauseKeyword)
}

// Dispatch 把一批事件合并成一条消息发给订阅的渠道。返回实际发出的渠道数。
//
// 去重与限流的账记在 settings 里（notifyRecent），这样重启后不会突然补发一堆旧告警。
//
// 静默时段里的普通事件不会丢：先攒在内存里，静默期一到（定时器）或下一次
// 非静默期的 Dispatch 到来时合并补发，消息标明「静默期间有 N 条 …」。
func (m *Manager) Dispatch(ctx context.Context, evs []Event) int {
	chans := m.LoadChannels()
	if len(chans) == 0 {
		return 0
	}
	cfg := m.LoadSettings()
	now := m.now()

	// 已经不在静默期：把之前攒下的事件并进这一批一起发。
	if !InQuietHours(cfg.QuietStart, cfg.QuietEnd, now) {
		evs = append(m.takeDeferred(), evs...)
	}
	if len(evs) == 0 {
		return 0
	}

	// 按事件类型分组：一条消息里混着"失败"和"已恢复"会让人看不懂。
	byKind := map[string][]Event{}
	for _, e := range evs {
		byKind[e.Kind] = append(byKind[e.Kind], e)
	}

	sent := 0
	for kind, group := range byKind {
		if kind != EventDigest && InQuietHours(cfg.QuietStart, cfg.QuietEnd, now) {
			// 静默期：强制事件（自动暂停）照发，其余攒到静默期结束。
			var immediate, later []Event
			for _, e := range group {
				if e.forced() {
					immediate = append(immediate, e)
				} else {
					e.Deferred = true
					later = append(later, e)
				}
			}
			if len(later) > 0 {
				m.deferEvents(later, cfg, now)
			}
			if len(immediate) == 0 {
				continue
			}
			group = immediate
		}
		if !m.allow(kind, group, cfg.MaxPerHour, now) {
			continue
		}
		targets := pickChannels(chans, kind)
		if len(targets) == 0 {
			continue
		}
		msg := buildMessage(kind, group)
		fails := m.send(ctx, targets, msg)
		for id, e := range fails {
			slog.Warn("通知发送失败", "channel", id, "err", e)
		}
		sent += len(targets) - len(fails)
		m.record(kind, group, now)
	}
	return sent
}

// FlushDeferred 立刻补发静默时段攒下的事件（忽略当前是否仍在静默期）。
// 定时器与手动触发都用它；返回实际发出的渠道数。
func (m *Manager) FlushDeferred(ctx context.Context) int {
	evs := m.takeDeferred()
	if len(evs) == 0 {
		return 0
	}
	// 直接走发送路径，不再经过静默判断：此时此刻就是要发。
	chans := m.LoadChannels()
	if len(chans) == 0 {
		return 0
	}
	cfg := m.LoadSettings()
	now := m.now()
	byKind := map[string][]Event{}
	for _, e := range evs {
		byKind[e.Kind] = append(byKind[e.Kind], e)
	}
	sent := 0
	for kind, group := range byKind {
		if !m.allow(kind, group, cfg.MaxPerHour, now) {
			continue
		}
		targets := pickChannels(chans, kind)
		if len(targets) == 0 {
			continue
		}
		fails := m.send(ctx, targets, buildMessage(kind, group))
		for id, e := range fails {
			slog.Warn("通知发送失败", "channel", id, "err", e)
		}
		sent += len(targets) - len(fails)
		m.record(kind, group, now)
	}
	slog.Info("静默期间积压的通知已补发", "events", len(evs), "channels", sent)
	return sent
}

// DeferredCount 返回当前攒着待补发的事件数（测试与诊断用）。
func (m *Manager) DeferredCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.deferred)
}

func (m *Manager) deferEvents(evs []Event, cfg Settings, now time.Time) {
	m.mu.Lock()
	before := len(m.deferred)
	m.deferred = append(m.deferred, evs...)
	// 静默期一到就补发；期间多次入队只保留一个定时器。
	if m.flushStop == nil {
		if d := untilQuietEnd(cfg.QuietStart, cfg.QuietEnd, now); d > 0 {
			m.flushStop = time.AfterFunc(d+quietFlushGrace, func() {
				m.mu.Lock()
				m.flushStop = nil
				m.mu.Unlock()
				m.FlushDeferred(context.Background())
			})
		}
	}
	m.mu.Unlock()
	if before == 0 {
		slog.Info("处于静默时段，通知已暂存，静默期结束后补发", "count", len(evs))
	}
}

func (m *Manager) takeDeferred() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.deferred) == 0 {
		return nil
	}
	out := m.deferred
	m.deferred = nil
	return out
}

// quietFlushGrace 是静默期结束后再多等的一小段，避免定时器与整点判据打架。
const quietFlushGrace = 15 * time.Second

// untilQuietEnd 计算从 now 到静默期结束还有多久；now 不在静默期返回 0。
func untilQuietEnd(start, end string, now time.Time) time.Duration {
	if !InQuietHours(start, end, now) {
		return 0
	}
	s, e := parseHM(start), parseHM(end)
	cur := now.Hour()*60 + now.Minute()
	var mins int
	switch {
	case s < e:
		mins = e - cur
	case cur >= s:
		mins = (24*60 - cur) + e
	default:
		mins = e - cur
	}
	return time.Duration(mins)*time.Minute - time.Duration(now.Second())*time.Second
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
	deferred := 0
	for _, e := range group {
		if e.Deferred {
			deferred++
		}
	}
	brief := ""
	switch {
	case deferred > 0:
		// 静默期攒下来的：一句话说清"这些是什么时候的事"，明细仍在 lines 里。
		names := make([]string, 0, len(group))
		for _, e := range group {
			names = append(names, e.SiteName)
		}
		brief = "静默期间有 " + strconvI(int64(deferred)) + " 条" + label + "：" + strings.Join(names, "、")
	case len(group) == 1:
		brief = group[0].SiteName + " " + label
		if group[0].Message != "" {
			brief += "：" + group[0].Message
		}
	default:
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
