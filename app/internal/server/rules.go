package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"renwutong/internal/rulesync"
	"renwutong/internal/sites"
)

// 本文件是 上一版 规则体系的全部后端逻辑，围绕「一个状态函数 + 一组 handler」组织：
//
//   ensureDailyRulesCheck 是唯一入口，内部用 rulesMu 串行化 + settings 里的日界守卫去重，
//   保证「同一天对远端的拉取合计只有 1 次」，不管触发源是前端打开页面还是后端定时器。
//
//   ensureDailyRulesCheck 查到差异只写「待应用」快照（pending + manifest 原文）到 settings，
//   绝不落盘；只有用户点「立即更新」（apply-pending）才真正 Apply 并把 changed 回给前端置顶。

// rulesBaseOverride 是规则库地址的运行时覆盖，只给开发/测试用。
// 生产启动路径永远不设置它，rulesBase() 的默认返回值因此与内嵌常量逐字相同。
var rulesBaseOverride string

// SetRulesBaseOverride 把规则库地址指向本地 mock（QA 要用它稳定复现"首装部分失败"）。
// 传空串即恢复内置地址。
func SetRulesBaseOverride(u string) {
	rulesBaseOverride = strings.TrimRight(strings.TrimSpace(u), "/")
}

// rulesBase 返回规则库拉取地址。全后端唯一入口：
// 拉 manifest（ensureDailyRulesCheck）与下载规则文件（applyPendingLocked）都从这里取，
// 所以覆盖一处就等于两处都覆盖。
func rulesBase() string {
	if rulesBaseOverride != "" {
		return rulesBaseOverride
	}
	return rulesync.RepoBase
}

// today 返回本地时区的自然日，作为「今日已比对」「今日已拒绝」的日界。
func today() string { return time.Now().Format("2006-01-02") }

// errNoPendingRules 表示当前没有待应用的差异（apply-pending 的空转分支）。
var errNoPendingRules = errors.New("no pending rules")

// errPendingRulesCorrupt 表示待应用快照损坏，需要重新检查一次。
// 响应文案固定，不把 json 细节抛给用户。
var errPendingRulesCorrupt = errors.New("待应用的规则清单已损坏，请稍后重新检查")

// pendingRules 是存在 settings 里的「待应用」快照。
// 只存 new/outdated 的条目，不存 310 条 same，避免把一整行 setting 塞满。
type pendingRules struct {
	New             int             `json:"new"`
	Outdated        int             `json:"outdated"`
	Same            int             `json:"same"`
	Total           int             `json:"total"` // new + outdated
	ManifestVersion string          `json:"manifestVersion"`
	ManifestAt      string          `json:"manifestAt"`
	CheckedAt       int64           `json:"checkedAt"`
	Items           []rulesync.Item `json:"items"`
}

// rulesSnapshot 是给前端的统一快照，四个接口（pending / daily-check / dismiss / 兼容接口）共用。
type rulesSnapshot struct {
	Version        string        `json:"version"` // 顺带给侧栏/设置页版本号，省一次请求
	Day            string        `json:"day"`
	CheckedToday   bool          `json:"checkedToday"`
	CheckedAt      int64         `json:"checkedAt"`
	CheckedNow     bool          `json:"checkedNow"` // 本次请求是否真的联网
	Base           string        `json:"base"`
	RuleCount      int           `json:"ruleCount"`
	LastUpdate     int64         `json:"lastUpdate"`
	LastError      string        `json:"lastError"`
	Pending        *pendingRules `json:"pending"`
	Prompt         bool          `json:"prompt"`
	DismissedToday bool          `json:"dismissedToday"`
}

// intSetting 读一个整数型 setting，读不到或格式错都当 0。
func (s *Server) intSetting(key string) int64 {
	v, err := strconv.ParseInt(s.st.GetSetting(key, "0"), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// reloadRules 把数据目录里的规则全量重新注册一遍（覆盖式注册，幂等）。
// 选全量而不是只注册 changed：三百多条纯内存操作毫秒级，改动面最小。
//
// 注册完必须立刻同步任务绑定：站点从"只有站点级 steps"升级成 tasks[] 时，
// 老任务的 task_key='default' 在新规格里并不存在，不改绑就会被判 rule_missing，
// 用户什么都没改就静默停跑（设计 §8.2 / 风险⑭）。
// 放在这里而不是各调用点 —— reloadRules 是唯一的热加载出口，
// 首装静默落库与用户点「立即更新」两条路径都会经过它，漏不掉。
func (s *Server) reloadRules() {
	for _, site := range sites.LoadRuleDir(s.rules.LocalRulesDir(), s.client) {
		// 重新注册出来的是**新实例**：必须重新贴上执行器与开关，
		// 否则热更新后 transport: browser / sidecar 的规则会退化报"本机不支持"。
		if rs, ok := site.(*sites.RuleSite); ok && s.ruleSetup != nil {
			s.ruleSetup(rs)
		}
		s.reg.Register(site)
	}
	// 用户 AI 生成规则（user_rules/）最后注册：优先级最高，
	// 覆盖同名内置/在线规则（与 cmd/main.go 的启动加载顺序逐字一致）。
	s.registerUserRules()
	if rebound, refreshed := s.SyncTaskBindings(); rebound > 0 || refreshed > 0 {
		slog.Info("任务绑定同步完成", "rebound", rebound, "refreshed", refreshed)
	}
}

// registerUserRules 把数据目录 user_rules/ 下的规则注册进注册表。
// 用户 AI 生成规则优先级最高：在所有内置/在线规则之后注册（后注册覆盖先注册），
// 同 id 冲突时覆盖既有规则并打警告 —— 那是用户亲自确认过的草稿。
// 目录不存在/为空时零开销返回（LoadRuleDir 对缺失目录返回空切片）。
func (s *Server) registerUserRules() {
	for _, site := range sites.LoadRuleDir(s.userRulesDir(), s.client) {
		if rs, ok := site.(*sites.RuleSite); ok {
			rs.SetSource("user_ai")
			if s.ruleSetup != nil {
				s.ruleSetup(rs)
			}
		}
		if old, exists := s.reg.Get(site.Info().ID); exists {
			if prev := old.Info(); prev.Source != "user_ai" {
				slog.Warn("user_rules 规则覆盖既有规则", "rule", site.Info().ID, "prevSource", prev.Source)
			}
		}
		s.reg.Register(site)
	}
}

// loadPendingLocked 从 settings 读出待应用快照；没有或损坏都返回 nil（当成无差异）。
func (s *Server) loadPendingLocked() *pendingRules {
	raw := s.st.GetSetting("rulesPending", "")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var p pendingRules
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return nil
	}
	if p.Total <= 0 {
		p.Total = p.New + p.Outdated
	}
	return &p
}

// buildSnapshotLocked 组装对外快照。调用方必须已持有 rulesMu 或本身是只读 handler。
//
// prompt 的计算刻意不含 checkedToday：后端昨天（或几天前）在无人访问时查到的差异，
// 用户今天才打开页面，这时依然必须弹窗，否则「结果保留到下次打开」就落空了。
func (s *Server) buildSnapshotLocked(checkedNow bool, manual bool) *rulesSnapshot {
	day := today()
	checkedDay := s.st.GetSetting("rulesCheckedDay", "")
	dismissedDay := s.st.GetSetting("rulesDismissedDay", "")
	p := s.loadPendingLocked()

	snap := &rulesSnapshot{
		Version:        s.version,
		Day:            day,
		CheckedToday:   checkedDay == day,
		CheckedAt:      s.intSetting("rulesCheckedAt"),
		CheckedNow:     checkedNow,
		Base:           rulesBase(),
		RuleCount:      len(s.reg.All()),
		LastUpdate:     s.intSetting("rulesLastUpdate"),
		LastError:      s.st.GetSetting("rulesFailMsg", ""),
		Pending:        p,
		DismissedToday: dismissedDay == day,
	}
	// manual=true 是用户**主动**点了「任务/规则更新」：
	// 这时「今天点过暂不更新」那个标记不该拦人，否则会出现「有差异、不弹窗、也没提示」，
	// 用户看到的就是按钮点了没反应（这个坑真实发生过）。
	snap.Prompt = p != nil && p.Total > 0 && (manual || !snap.DismissedToday)
	return snap
}

// ensureDailyRulesCheck 是全后端唯一的规则检查入口，两个触发源都走它：
//   - 前端打开页面（open / Refresh）→ force=false，命中日界守卫就零网络返回
//   - 手动点「任务/规则更新」→ force=true，跳过日界守卫
//   - 后端定时器每 20 分钟 → force=false，几乎零成本
//
// 判定顺序不能调换：先拿锁再判守卫，才能让并发进来的第二个调用者等锁后直接命中守卫，
// 不会发出第二次网络请求。
func (s *Server) ensureDailyRulesCheck(force bool) *rulesSnapshot {
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()

	day := today()
	if !force {
		// ① 今天已经比对过 → 直接用后端结论，不发任何网络请求。
		if s.st.GetSetting("rulesCheckedDay", "") == day {
			return s.buildSnapshotLocked(false, force)
		}
		// ② 失败退避：10 分钟内不再重试，避免用户刷新页面就把失败重打一遍。
		if at := s.intSetting("rulesFailAt"); at > 0 && time.Now().Unix()-at < 600 {
			return s.buildSnapshotLocked(false, force)
		}
	}

	base := rulesBase()
	res, manifest, err := s.rules.Check(base)
	if err != nil {
		now := time.Now().Unix()
		_ = s.st.SetSetting("rulesFailAt", strconv.FormatInt(now, 10))
		_ = s.st.SetSetting("rulesFailMsg", err.Error())
		// 失败只记日志：自动路径不能弹错，手动路径由前端自己看 lastError 去 toast。
		slog.Warn("规则比对失败", "err", err)
		return s.buildSnapshotLocked(false, force)
	}

	// markDay 决定这次要不要把"今天已检查"钉死。
	// 部分规则没落盘时必须不钉：否则用户当天再也不会被提示，
	// 只能手动点「任务/任务更新」或等第二天，等于带着残缺的规则库在跑。
	markDay := true

	switch {
	case res.Same+res.Outdated == 0 && res.New > 0:
		// 首次安装 / 本地规则全部不可解析：静默全量落库，不写 pending、不弹窗。
		// 判据必须是「一条本地都识别不出」而不是「data/rules 目录为空」——
		// 目录存在但内容解析失败时，覆盖式重下正是修复手段。
		if ar, aerr := s.rules.Apply(base, manifest); aerr != nil {
			slog.Warn("首次安装静默落库失败", "err", aerr)
			markDay = false
		} else {
			if ar.Reload {
				s.reloadRules()
			}
			_ = s.st.SetSetting("rulesLastUpdate", strconv.FormatInt(time.Now().Unix(), 10))
			slog.Info("首次安装，已静默落库规则", "count", res.New, "retried_ok", ar.RetriedOK)
			// 单条下载/校验失败在静默路径里同样不打扰用户，但必须留日志：
			// 否则「首装 310 条只落盘 309」这种缺一条的情况完全无从查起，只能等次日补。
			if len(ar.Failed) > 0 {
				markDay = false
				slog.Warn("首次安装部分规则落盘失败（已内联重试一次）",
					"failed", ar.RetriedOK+len(ar.Failed),
					"retried_ok", ar.RetriedOK, "still_failed", len(ar.Failed),
					"detail", ar.Failed)
			}
		}
		_ = s.st.SetSetting("rulesPending", "")
		_ = s.st.SetSetting("rulesPendingManifest", "")

	case res.New+res.Outdated == 0:
		// 无差异（或上游回滚/差异已被应用）：清掉旧快照。
		_ = s.st.SetSetting("rulesPending", "")
		_ = s.st.SetSetting("rulesPendingManifest", "")

	default:
		// 有差异：只记「待应用」，绝不 Apply。无人访问时结果就静静躺在库里。
		p := &pendingRules{
			New:             res.New,
			Outdated:        res.Outdated,
			Same:            res.Same,
			Total:           res.New + res.Outdated,
			ManifestVersion: res.ManifestVersion,
			ManifestAt:      res.ManifestAt,
			CheckedAt:       time.Now().Unix(),
			Items:           changedItems(res.Items),
		}
		if b, e := json.Marshal(p); e == nil {
			_ = s.st.SetSetting("rulesPending", string(b))
		}
		// manifest 原文一起存下来：用户点「立即更新」时不再二次联网，
		// 保证「看到的清单」与「实际应用的内容」严格一致。
		if b, e := json.Marshal(manifest); e == nil {
			_ = s.st.SetSetting("rulesPendingManifest", string(b))
		}
		slog.Info("规则有更新，已记入待应用", "new", res.New, "outdated", res.Outdated)
	}

	now := time.Now().Unix()
	if markDay {
		_ = s.st.SetSetting("rulesCheckedDay", day)
		// 本轮全部落盘成功，退避字段可以安全归零。
		_ = s.st.SetSetting("rulesFailAt", "0")
	} else {
		// 故意不写 rulesCheckedDay：让下次启动/下次打开继续尝试补装，
		// 而不是等到明天。
		// 同时刻意不动 rulesFailAt：如果上一轮是网络失败留下的时间戳，
		// 保留它才能继续挡住 10 分钟内的刷新，避免「刷新页面 = 重下一整轮」。
		slog.Warn("规则未全部落盘，今日不标记为已检查")
	}
	_ = s.st.SetSetting("rulesCheckedAt", strconv.FormatInt(now, 10))
	_ = s.st.SetSetting("rulesFailMsg", "")
	return s.buildSnapshotLocked(true, force)
}

// changedItems 只保留 new / outdated 的条目（same 不进 pending）。
func changedItems(items []rulesync.Item) []rulesync.Item {
	out := make([]rulesync.Item, 0, len(items))
	for _, it := range items {
		if it.State == "new" || it.State == "outdated" {
			out = append(out, it)
		}
	}
	return out
}

// RunDailyRulesCheck 供 main.go 的定时 goroutine 调用：非强制检查，结果不外传。
func (s *Server) RunDailyRulesCheck() {
	snap := s.ensureDailyRulesCheck(false)
	if snap == nil {
		return
	}
	logRulesCheck(snap)
}

// logRulesCheck 记录一轮规则比对的结果。
//
// 每 20 分钟醒一次但每自然日只联网一次：没联网、也没待应用条目的那一轮
// 什么都不值得记 —— 它占了日志的近四成。有变化（联网了 / 有待应用）才 Info；
// lastError 是落库的粘性值，出错那一轮（checkedNow=true）已经记过，这里不重复。
func logRulesCheck(snap *rulesSnapshot) {
	pending := pendingTotal(snap.Pending)
	if !snap.CheckedNow && pending == 0 {
		slog.Debug("规则每日比对：本日已比对，无待应用条目")
		return
	}
	slog.Info("规则每日比对完成", "checkedNow", snap.CheckedNow,
		"pending", pending, "lastError", snap.LastError)
}

// pendingTotal 安全读待应用条数，nil 视为 0。
func pendingTotal(p *pendingRules) int {
	if p == nil {
		return 0
	}
	return p.Total
}

// applyPendingLocked 用存下来的 manifest 落盘，把「待应用」变成「已应用」。
// 调用方必须已持有 rulesMu。语义：
//   - 无 manifest → errNoPendingRules（handler 转成 noop:true）
//   - manifest 损坏 → errPendingRulesCorrupt（handler 转 400）
//   - 写盘失败 → 原样返回 err（handler 转 500，细节只进日志）
//
// 只要 Apply 返回了（含部分 failed）就清空 pending 并把 rulesDismissedDay 设为今天，
// 避免「部分失败 → 立刻重新弹窗」的死循环；失败项会在明天的检查里重新进 pending。
func (s *Server) applyPendingLocked() (*rulesync.ApplyResult, error) {
	raw := s.st.GetSetting("rulesPendingManifest", "")
	if strings.TrimSpace(raw) == "" {
		return nil, errNoPendingRules
	}
	var manifest rulesync.Manifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		return nil, errPendingRulesCorrupt
	}
	res, err := s.rules.Apply(rulesBase(), &manifest)
	if err != nil {
		return nil, err
	}
	if res.Changed == nil {
		res.Changed = []string{}
	}
	if res.Failed == nil {
		res.Failed = []string{}
	}
	if res.Reload {
		s.reloadRules()
	}
	now := time.Now().Unix()
	_ = s.st.SetSetting("rulesLastUpdate", strconv.FormatInt(now, 10))
	_ = s.st.SetSetting("rulesPending", "")
	_ = s.st.SetSetting("rulesPendingManifest", "")
	_ = s.st.SetSetting("rulesDismissedDay", today())
	// 日常路径的部分失败处理与首装一致：不钉「今天已检查」，
	// 让下一次打开/下次启动继续把缺的补齐（失败项在那时会重新进 pending）。
	// 同样不动 rulesFailAt，避免连带清掉 10 分钟退避。
	if len(res.Failed) > 0 {
		_ = s.st.SetSetting("rulesCheckedDay", "")
		slog.Warn("规则更新部分落盘失败（已内联重试一次）",
			"failed", res.RetriedOK+len(res.Failed), "retried_ok", res.RetriedOK,
			"still_failed", len(res.Failed), "detail", res.Failed)
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// 上一版 新增的四个接口
// ---------------------------------------------------------------------------

// handleRulesPending 只读、绝不联网。前端可随时调，用于判断要不要弹窗。
func (s *Server) handleRulesPending(w http.ResponseWriter, r *http.Request) {
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()
	writeJSON(w, 200, s.buildSnapshotLocked(false, false))
}

// handleRulesDailyCheck 打开页面 / 手动触发的检查入口。
// force=1 跳过日界守卫；失败也返回 200 + lastError，让前端自己决定要不要提示。
func (s *Server) handleRulesDailyCheck(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	writeJSON(w, 200, s.ensureDailyRulesCheck(force))
}

// handleRulesDismiss 用户点「暂不更新」：只记「今天别再问」，pending 保留不丢弃。
func (s *Server) handleRulesDismiss(w http.ResponseWriter, r *http.Request) {
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()
	_ = s.st.SetSetting("rulesDismissedDay", today())
	writeJSON(w, 200, s.buildSnapshotLocked(false, false))
}

// handleRulesApplyProgress 只读上报「立即更新」的下载进度，供前端轮询。
//
// **刻意不加 rulesMu**：前端每 300ms 打一次，跟正在下载的更新线程抢锁会把更新本身拖慢。
// 进度是 Service 里的 atomic 计数，读它无锁、无副作用。
func (s *Server) handleRulesApplyProgress(w http.ResponseWriter, r *http.Request) {
	done, total := s.rules.ApplyProgress()
	writeJSON(w, 200, map[string]any{
		"ok": true, "running": total > 0,
		"done": done, "total": total,
	})
}

// handleRulesApplyPending 用户点「立即更新」：用存下来的 manifest 落盘并热加载。
// 注意：不再二次联网（网络抖动不该让用户的确认动作失败）。
func (s *Server) handleRulesApplyPending(w http.ResponseWriter, r *http.Request) {
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()

	res, err := s.applyPendingLocked()
	switch {
	case errors.Is(err, errNoPendingRules):
		writeJSON(w, 200, map[string]any{
			"ok": true, "noop": true,
			"updated": 0, "added": 0, "removed": 0,
			"failed": []string{}, "changed": []string{},
			"reload": false, "ruleCount": len(s.reg.All()),
			"lastUpdate": s.intSetting("rulesLastUpdate"),
		})
		return
	case errors.Is(err, errPendingRulesCorrupt):
		fail(w, 400, errPendingRulesCorrupt.Error())
		return
	case err != nil:
		// PRD §3.5：不把 HTTP 细节暴露给用户，原因只进日志。
		slog.Error("规则更新失败", "err", err)
		fail(w, 500, "规则更新失败")
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok": true, "noop": false,
		"updated": res.Updated, "added": res.Added, "removed": res.Removed,
		"failed": res.Failed, "changed": res.Changed,
		"reload": res.Reload, "ruleCount": len(s.reg.All()),
		"lastUpdate": s.intSetting("rulesLastUpdate"),
	})
}

// ---------------------------------------------------------------------------
// 兼容保留的三个老接口
//
// 用户浏览器可能缓存着上一版的 assets/index-*.js，它会打这三个接口。
// 保留它们是唯一目的：不让未更新的 dist / 旧缓存白屏。字段按 上一版 的语义给出。
// ---------------------------------------------------------------------------

// handleRulesStatus 返回规则库当前状态（旧设置页只读 ruleCount/lastUpdate/lastError）。
// 已去掉 autoUpdate / cron —— 两者 上一版 起固定，不再可配。
func (s *Server) handleRulesStatus(w http.ResponseWriter, r *http.Request) {
	s.rulesMu.Lock()
	snap := s.buildSnapshotLocked(false, false)
	s.rulesMu.Unlock()

	writeJSON(w, 200, map[string]any{
		"version":      snap.Version,
		"repo":         snap.Base,
		"base":         snap.Base,
		"lastUpdate":   snap.LastUpdate,
		"ruleCount":    snap.RuleCount,
		"lastError":    snap.LastError,
		"checkedToday": snap.CheckedToday,
		"day":          snap.Day,
	})
}

// handleRulesCheck 等价 daily-check?force=1，并额外平铺 new/outdated/same/items/
// manifestVersion/manifestAt（旧 bundle 的 Settings.syncRules 依赖这几个字段）。
func (s *Server) handleRulesCheck(w http.ResponseWriter, r *http.Request) {
	snap := s.ensureDailyRulesCheck(true)

	newCnt, outdated, same := 0, 0, 0
	items := []rulesync.Item{}
	manifestVersion, manifestAt := "", ""
	if p := snap.Pending; p != nil {
		newCnt, outdated, same = p.New, p.Outdated, p.Same
		items = p.Items
		manifestVersion, manifestAt = p.ManifestVersion, p.ManifestAt
	}
	if items == nil {
		items = []rulesync.Item{}
	}
	writeJSON(w, 200, map[string]any{
		"version":         snap.Version,
		"new":             newCnt,
		"outdated":        outdated,
		"same":            same,
		"items":           items,
		"manifestVersion": manifestVersion,
		"manifestAt":      manifestAt,
		"base":            snap.Base,
		"ruleCount":       snap.RuleCount,
		"lastUpdate":      snap.LastUpdate,
		"lastError":       snap.LastError,
		"checkedToday":    snap.CheckedToday,
		"checkedAt":       snap.CheckedAt,
		"day":             snap.Day,
		"prompt":          snap.Prompt,
		"pending":         snap.Pending,
	})
}

// handleRulesApply 等价「force 检查 + apply-pending」合并，返回 ApplyResult（含 changed）。
func (s *Server) handleRulesApply(w http.ResponseWriter, r *http.Request) {
	// 先做一次强制检查把 pending 刷新到最新（内部自己拿锁，这里不能先加锁）。
	s.ensureDailyRulesCheck(true)

	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()
	res, err := s.applyPendingLocked()
	switch {
	case errors.Is(err, errNoPendingRules):
		writeJSON(w, 200, &rulesync.ApplyResult{
			Failed: []string{}, Changed: []string{},
		})
		return
	case errors.Is(err, errPendingRulesCorrupt):
		fail(w, 400, errPendingRulesCorrupt.Error())
		return
	case err != nil:
		slog.Error("规则更新失败", "err", err)
		fail(w, 500, "规则更新失败")
		return
	}
	writeJSON(w, 200, res)
}

// normalizeRepoURL 把用户粘贴的 GitHub 网页地址转成可直读的 raw 地址。
// 上一版 起地址已内嵌固定、界面上没有输入框，这里留着零成本：
// 万一旧缓存 JS 的 PUT 漏过忽略名单，还能兜住一次。
func normalizeRepoURL(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimSuffix(v, "/")
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "https://github.com/") {
		rest := strings.TrimPrefix(v, "https://github.com/")
		parts := strings.Split(rest, "/")
		if len(parts) >= 2 {
			owner, repo := parts[0], parts[1]
			branch := "main"
			if len(parts) >= 4 && parts[2] == "tree" {
				branch = parts[3]
			}
			return "https://raw.githubusercontent.com/" + owner + "/" + repo + "/" + branch
		}
	}
	return v
}
