package server

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"renwutong/internal/agent"
	"renwutong/internal/cookiecloud"
	"renwutong/internal/crypto"
	"renwutong/internal/model"
	"renwutong/internal/netx"
	"renwutong/internal/rulesync"
	"renwutong/internal/scheduler"
	"renwutong/internal/sites"
	"renwutong/internal/store"
	"renwutong/internal/updater"
)

type Server struct {
	st      *store.Store
	reg     *sites.Registry
	sch     *scheduler.Scheduler
	key     *crypto.Keyring
	upd     *updater.Updater
	client  *netx.Client
	dataDir string
	distDir string
	version string
	mu      sync.Mutex
	iconSem chan struct{}
	rules   *rulesync.Service
	// browserCaps 由 cmd 层注入：报告本机浏览器能力。
	// 判据必须"真起一次浏览器"，不能只看文件存在 —— --headless=new 起不来时
	// Chromium 会静默退出且退出码 0（见 prd-browser.md §2.4.1）。
	browserCaps func(ctx context.Context) (capable bool, path, version, reason string)
	// sidecarCaps 由 cmd 层注入：报告 sidecar 能力（只做便宜检查，不真起进程）。
	sidecarCaps func(ctx context.Context) (available bool, reason string)
	// sidecarProbe 由 cmd 层注入：真跑一次自检（约 1.8–2.0 s），只给 ?probe=1 用。
	sidecarProbe func(ctx context.Context) (available bool, reason, version string)
	// browserProbe 由 cmd 层注入：丢弃缓存的探测结果，下一次 browserCaps 重新真起一次浏览器。
	// 设置页「重新检测」用它 —— 装完浏览器不用重启进程。
	//
	// 并发约定：**写一次、之后只读**（main.go 在 ListenAndServe 之前注入），所以不加锁。
	// 如果将来支持"运行中热切换 driver"（例如设置页改 chromium 路径并重建 driver），
	// 这个字段就变成并发写，必须改成 atomic.Value / mutex —— 别直接赋值。
	browserProbe func()
	// wbStates 是 WorkBuddy OAuth 登录的 state 内存暂存（并发安全、带 TTL）。
	// 懒初始化：首次 login/start 时才建。
	wbStates *wbLoginStateStore
	// rulesMu 串行化规则检查/应用。刻意与 mu 分开：备份、图标抓取与规则比对
	// 互不相关，共用一个锁会让规则比对（要联网，秒级）卡住图标请求。
	rulesMu sync.Mutex
	// 程序自升级是一个长任务（下载可能几分钟），状态放这里供前端轮询。
	updState updateState
	// ruleSetup 由 cmd 层注入：给每个（重新）注册的规则站点贴上浏览器/sidecar
	// 执行器与失败自愈开关。
	//
	// 为什么需要它：reloadRules 会**重建** RuleSite 实例，若不重新注入，
	// 热更新之后 browser/sidecar 步骤会退化成"本机不支持"（历史缺陷），
	// 失败自愈的开关也会失效。放在这里让"注册"和"配好"始终成对发生。
	ruleSetup func(*sites.RuleSite)
	// aiProv 读取 AI 接入设置（baseUrl/model 明文；apiKey 走 keyring，永不回传明文）。
	aiProv aiSettingsProvider
	// agentSvc 是 AI 探索任务管理器：单并发、状态落盘、重启恢复。
	agentSvc *agent.Service
}

// SetRuleSetup 注入规则站点配置函数（执行器 + 开关）。cmd 层在启动时调用一次。
func (s *Server) SetRuleSetup(fn func(*sites.RuleSite)) { s.ruleSetup = fn }

func New(st *store.Store, reg *sites.Registry, sch *scheduler.Scheduler, key *crypto.Keyring,
	upd *updater.Updater, client *netx.Client, dataDir, distDir, version string,
	rules *rulesync.Service) *Server {
	s := &Server{st: st, reg: reg, sch: sch, key: key, upd: upd, client: client,
		dataDir: dataDir, distDir: distDir, version: version, rules: rules,
		iconSem: make(chan struct{}, 3)}
	// AI 探索服务：状态落在数据目录 agent_runs/ 下；进程重启后 running 一律改判 failed。
	s.aiProv = aiSettingsProvider{st: st, key: key}
	s.agentSvc = agent.NewService(dataDir, s.aiProv, client)
	return s
}

// SetSidecarCaps 注入 sidecar 能力探测。nil = 未接入（overview 里如实报 sidecar_disabled）。
func (s *Server) SetSidecarCaps(fn func(ctx context.Context) (bool, string)) { s.sidecarCaps = fn }

// SetSidecarProbe 注入 sidecar 的真实自检（真起一次进程）。nil = 不支持显式重探。
func (s *Server) SetSidecarProbe(fn func(ctx context.Context) (bool, string, string)) {
	s.sidecarProbe = fn
}

// SetBrowserCaps 注入浏览器能力探测。nil = 不支持（overview 里如实报 browser_disabled）。
func (s *Server) SetBrowserCaps(fn func(ctx context.Context) (bool, string, string, string)) {
	s.browserCaps = fn
}

// SetBrowserProbe 注入"清缓存并重新探测"的动作。
func (s *Server) SetBrowserProbe(fn func()) { s.browserProbe = fn }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/sites", s.handleSites)
	mux.HandleFunc("GET /api/sites/{id}", s.handleSiteDetail)
	mux.HandleFunc("PATCH /api/sites/{id}", s.handlePatchSite)

	mux.HandleFunc("GET /api/tasks", s.handleListTasks)
	mux.HandleFunc("GET /api/task-types", s.handleTaskTypes)
	mux.HandleFunc("POST /api/tasks", s.handleCreateTask)
	mux.HandleFunc("GET /api/tasks/{id}/detail", s.handleTaskDetail)
	// 编辑弹层：一次给齐站点信息 + 该站全部任务规格 + 同账号已绑定的任务。
	// 与 /detail 分开是因为两者语义不同：/detail 是"看这次跑成什么样"，
	// /edit 是"改这个账号要跑哪几件事"，合并会让两个页面都拿到一堆无用字段。
	mux.HandleFunc("GET /api/tasks/{id}/edit", s.handleTaskEdit)
	// 编辑弹层里勾选/取消任务后的落库入口（增删改一次提交）。
	mux.HandleFunc("POST /api/tasks/{id}/task-bindings", s.handleTaskBindings)
	mux.HandleFunc("PATCH /api/tasks/{id}", s.handlePatchTask)
	mux.HandleFunc("DELETE /api/tasks/{id}", s.handleDeleteTask)
	mux.HandleFunc("POST /api/tasks/{id}/run", s.handleRunNow)
	// 规则作者专用：用已存凭据试跑任意任务类型，不落库、不产生执行记录。
	mux.HandleFunc("POST /api/tasks/{id}/probe", s.handleProbeTask)
	mux.HandleFunc("GET /api/tasks/{id}/runs", s.handleTaskRuns)
	mux.HandleFunc("GET /api/runs", s.handleRuns)
	mux.HandleFunc("GET /api/live", s.handleLive)
	// 实时日志页（P0.2）：读数据目录 app.log 的尾部（fnOS 把 stdout 重定向到这里）。
	mux.HandleFunc("GET /api/logs/tail", s.handleLogsTail)
	mux.HandleFunc("GET /api/heatmap", s.handleHeatmap)
	mux.HandleFunc("GET /api/alerts", s.handleAlerts)
	mux.HandleFunc("POST /api/cc/sync", s.handleCloudSync)
	mux.HandleFunc("GET /api/rules/status", s.handleRulesStatus)
	mux.HandleFunc("POST /api/rules/check", s.handleRulesCheck)
	mux.HandleFunc("POST /api/rules/apply", s.handleRulesApply)
	mux.HandleFunc("GET /api/notify", s.handleNotifyGet)
	mux.HandleFunc("PUT /api/notify", s.handleNotifyPut)
	mux.HandleFunc("POST /api/notify/test", s.handleNotifyTest)
	// 上一版：每日比对 + 确认式更新。老的三个接口保留只为兼容旧缓存 bundle。
	mux.HandleFunc("GET /api/rules/pending", s.handleRulesPending)
	mux.HandleFunc("POST /api/rules/daily-check", s.handleRulesDailyCheck)
	mux.HandleFunc("POST /api/rules/daily-dismiss", s.handleRulesDismiss)
	mux.HandleFunc("POST /api/rules/apply-pending", s.handleRulesApplyPending)
	// 进度轮询：前端每 300ms 打一次，只读 atomic，不抢 rulesMu。
	mux.HandleFunc("GET /api/rules/apply-progress", s.handleRulesApplyProgress)
	mux.HandleFunc("GET /api/verify/list", s.handleVerifyList)
	mux.HandleFunc("POST /api/verify/run", s.handleVerifyRun)
	mux.HandleFunc("POST /api/tasks/retry-failed", s.handleRetryFailed)

	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/settings", s.handlePutSettings)
	// AI 接入设置（OpenAI 兼容）与站点探索任务
	mux.HandleFunc("GET /api/settings/ai", s.handleGetAISettings)
	mux.HandleFunc("PUT /api/settings/ai", s.handlePutAISettings)
	mux.HandleFunc("POST /api/settings/ai/test", s.handleAITest)
	mux.HandleFunc("POST /api/settings/ai/models", s.handleAIModels)
	// 清除已保存的 AI API Key（只删 key，不动 baseUrl/model）。
	mux.HandleFunc("DELETE /api/settings/ai/key", s.handleDeleteAIKey)
	mux.HandleFunc("POST /api/agent/explore", s.handleAgentExplore)
	mux.HandleFunc("GET /api/agent/explore/{id}", s.handleAgentExploreStatus)
	mux.HandleFunc("POST /api/agent/explore/{id}/accept", s.handleAgentAccept)
	// P0.1 对话式接入：chat 会话（explore 接口保留，前端切换后自然退役）
	mux.HandleFunc("POST /api/agent/chat", s.handleChatStart)
	mux.HandleFunc("GET /api/agent/chat/{id}", s.handleChatStatus)
	mux.HandleFunc("POST /api/agent/chat/{id}/reply", s.handleChatReply)
	mux.HandleFunc("POST /api/agent/chat/{id}/accept", s.handleChatAccept)
	mux.HandleFunc("POST /api/agent/chat/{id}/contribute", s.handleChatContribute)
	// P0.2 多会话：会话列表（字面段 list 优先于 {id} 匹配，两条路由互不干扰）。
	mux.HandleFunc("GET /api/agent/chat/list", s.handleChatList)
	// 删除一个会话（历史记录）；running 中的拒绝。
	mux.HandleFunc("DELETE /api/agent/chat/{id}", s.handleChatDelete)
	mux.HandleFunc("POST /api/proxy/test", s.handleProxyTest)
	mux.HandleFunc("GET /api/update/check", s.handleUpdateCheck)
	mux.HandleFunc("POST /api/update/apply", s.handleUpdateApply)
	mux.HandleFunc("GET /api/update/status", s.handleUpdateStatus)
	mux.HandleFunc("GET /api/backup", s.handleBackup)
	// WorkBuddy OAuth 扫码登录：start 拿 state+authUrl，poll 轮询拿 token。
	mux.HandleFunc("POST /api/workbuddy/login/start", s.handleWorkBuddyLoginStart)
	mux.HandleFunc("POST /api/workbuddy/login/poll", s.handleWorkBuddyLoginPoll)
	mux.HandleFunc("GET /api/icon/{id}", s.handleIcon)
	mux.HandleFunc("GET /donate/{file}", s.handleDonate)
	// CookieCloud 兼容端点：扩展把服务器地址填成 http://NAS:端口/cc
	// 常驻挂载、每次请求判断开关，这样设置页打开后立即生效，不用重启。
	cc := cookiecloud.New(filepath.Join(s.dataDir, "cookiecloud"))
	ccGate := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.st.GetSetting("cookiecloudEnabled", "false") != "true" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":"CookieCloud 未在设置中启用"}`))
			return
		}
		cc.ServeHTTP(w, r)
	})
	mux.Handle("/cc/", ccGate)
	mux.Handle("/cc", ccGate)

	mux.HandleFunc("/api/stats/rewards", s.handleStatsRewards)
	mux.HandleFunc("/", s.handleStatic)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// ---- WorkBuddy OAuth 扫码登录 ----

// wbLoginStateStore 是登录流程中 state 的服务端内存暂存。
//
// state 是「这次扫码登录」的会话标识，登录完成后即删。并发安全（mutex），
// 且有 TTL（10 分钟不扫码就作废），防止 state 无限堆积。
type wbLoginStateStore struct {
	mu    sync.Mutex
	items map[string]time.Time // state -> 创建时间
}

func newWBLoginStateStore() *wbLoginStateStore {
	return &wbLoginStateStore{items: map[string]time.Time{}}
}

func (m *wbLoginStateStore) put(state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[state] = time.Now()
	// 顺手清过期：避免 map 无限增长
	for s, ts := range m.items {
		if time.Since(ts) > 10*time.Minute {
			delete(m.items, s)
		}
	}
}

func (m *wbLoginStateStore) exists(state string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	ts, ok := m.items[state]
	if !ok {
		return false
	}
	if time.Since(ts) > 10*time.Minute {
		delete(m.items, state)
		return false
	}
	return true
}

func (m *wbLoginStateStore) remove(state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, state)
}

// wbLoginSite 是 server 能拿到的 workbuddy 站点能力（OAuth 登录）。
type wbLoginSite interface {
	StartLogin(ctx context.Context) (state, authURL string, err error)
	PollLogin(ctx context.Context, state string) (sites.WbToken, bool, error)
}

// handleWorkBuddyLoginStart 调 auth/state，返回 state + authUrl，state 存内存。
func (s *Server) handleWorkBuddyLoginStart(w http.ResponseWriter, r *http.Request) {
	site, ok := s.reg.Get("workbuddy")
	if !ok {
		fail(w, 404, "站点不存在")
		return
	}
	login, ok := site.(wbLoginSite)
	if !ok {
		fail(w, 500, "站点不支持登录")
		return
	}
	state, authURL, err := login.StartLogin(r.Context())
	if err != nil {
		fail(w, 500, "生成登录失败："+err.Error())
		return
	}
	if s.wbStates == nil {
		s.wbStates = newWBLoginStateStore()
	}
	s.wbStates.put(state)
	writeJSON(w, 200, map[string]string{"state": state, "authUrl": authURL})
}

// handleWorkBuddyLoginPoll 轮询登录结果。未完成返回 {pending:true}，完成返回 token。
func (s *Server) handleWorkBuddyLoginPoll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		State string `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.State == "" {
		fail(w, 400, "缺少 state")
		return
	}
	if s.wbStates == nil || !s.wbStates.exists(req.State) {
		fail(w, 400, "state 不存在或已过期，请重新发起登录")
		return
	}
	site, ok := s.reg.Get("workbuddy")
	if !ok {
		fail(w, 404, "站点不存在")
		return
	}
	login, ok := site.(wbLoginSite)
	if !ok {
		fail(w, 500, "站点不支持登录")
		return
	}
	tok, pending, err := login.PollLogin(r.Context(), req.State)
	if err != nil {
		fail(w, 500, "轮询登录失败："+err.Error())
		return
	}
	if pending {
		writeJSON(w, 200, map[string]bool{"pending": true})
		return
	}
	// 登录完成：删 state，返回 token（含 uid/nickname/enterpriseId，供前端建任务回填）
	s.wbStates.remove(req.State)
	writeJSON(w, 200, map[string]any{
		"accessToken":  tok.AccessToken,
		"refreshToken": tok.RefreshToken,
		"expiresAt":    tok.ExpiresAt,
		"uid":          tok.UID,
		"nickname":     tok.Nickname,
		"enterpriseId": tok.EnterpriseID,
	})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	// ?probe=1：用户点「重新检测」时丢弃缓存的浏览器探测结果。
	// 探测本身会真起一次浏览器（1.5~2.5s），所以只允许显式触发，绝不跟着轮询走。
	probe := r.URL.Query().Get("probe") == "1"
	if probe && s.browserProbe != nil {
		s.browserProbe()
	}
	total, success, failed, pending, err := s.st.TodayStats()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	tasks, _ := s.st.ListTasks()
	var next int64
	for _, t := range tasks {
		if t.Enabled && t.NextRunAt > 0 && (next == 0 || t.NextRunAt < next) {
			next = t.NextRunAt
		}
	}
	runs, _ := s.st.ListRuns(10)

	// 「待处理」按**任务条数**算，不按今天的失败次数算。
	// 口径必须和「我的任务 → 异常」一致，否则首页显示 7 点过去只有 5 条，
	// 用户会以为丢了两条。今天失败了几次是另一个指标，在「今日进度」里。
	badTasks := 0
	for _, t := range tasks {
		if isBadTask(t) {
			badTasks++
		}
	}

	// 站点维度的进度：用户最想知道「有多少站已经能真正用起来」。
	siteStat := map[string]int{"total": 0, "verified": 0, "pending": 0, "blocked": 0,
		"checkin": 0, "keepalive": 0}
	for _, site := range s.reg.All() {
		info := site.Info()
		siteStat["total"]++
		if info.Capability == sites.CapCheckin {
			siteStat["checkin"]++
		} else {
			siteStat["keepalive"]++
		}
		countVerifyStatus(siteStat, verifyStatusOf(info))
	}

	writeJSON(w, 200, map[string]any{
		"stats": map[string]int{
			"total": total, "success": success, "failed": failed, "pending": pending,
			"enabledTasks": countEnabled(tasks), "badTasks": badTasks,
		},
		"sites":       siteStat,
		"browser":     s.browserCapView(r.Context()),
		"sidecar":     s.sidecarCapView(r.Context(), probe),
		"nextRunAt":   next,
		"recent":      s.decorateRuns(runs),
		"version":     s.version,
		"ruleVersion": time.Now().Format("2006-01-02"),
	})
}

// browserCapView 是 /api/overview 里的浏览器能力块。
//
// 只做"查询"，探测本身由 driver 缓存（真起一次浏览器约 1.5~2.5 s，
// 不能挂在 15 秒轮询的首页接口上重复做）。
func (s *Server) browserCapView(ctx context.Context) map[string]any {
	if s.browserCaps == nil {
		return map[string]any{"capable": false, "path": "", "version": "", "reason": "browser_disabled"}
	}
	capable, path, version, reason := s.browserCaps(ctx)
	return map[string]any{"capable": capable, "path": path, "version": version, "reason": reason}
}

// sidecarCapView 是 /api/overview 里的 sidecar 能力块。
//
// 与 browser 块的区别：这里**故意不真跑一次**（一次 spawn 要 1.8–2.0 s），
// 只报"设置开没开 + node/清单在不在"。真正的环境问题（依赖没装、HOME 不可写）
// 会在执行时以 playwright_missing / browser_home_unwritable 报出来，都是环境类。
func (s *Server) sidecarCapView(ctx context.Context, probe bool) map[string]any {
	enabled := s.st.GetSetting("sidecarEnabled", "false") == "true"
	view := map[string]any{"enabled": enabled, "available": false, "reason": "sidecar_disabled", "limit": 2}
	// ?probe=1：用户点「重新检测」时真跑一次（约 1.8–2.0 s）。
	// 轮询路径绝不带这个参数 —— 否则首页每 15 秒起一次 Chromium。
	if probe && s.sidecarProbe != nil && enabled {
		ok, reason, version := s.sidecarProbe(ctx)
		view["available"], view["reason"], view["version"] = ok, reason, version
		return view
	}
	if s.sidecarCaps == nil {
		return view
	}
	ok, reason := s.sidecarCaps(ctx)
	view["available"] = ok
	view["reason"] = reason
	if !enabled && reason == "" {
		view["reason"] = "sidecar_disabled"
	}
	return view
}

// isBadTask 是"需要人处理"的唯一判据。
//
// 三个地方都用它：首页的待处理数字、/api/alerts 的清单、前端「异常」标签。
// 三者口径一旦有半点不同，用户就会看到"首页 7、点进去 6"这种对不上的数字。
//
// 两条规则：
//   - 停用的任务不算 —— 用户主动关掉的，不该再叫他处理；
//   - 规则下架算 —— 它跑不了，也需要用户清理。
func isBadTask(t *model.Task) bool {
	if t == nil || !t.Enabled {
		return false
	}
	switch t.LastStatus {
	case model.StatusFailed, model.StatusNotLogin, model.StatusManual,
		model.StatusCredUnreadable, model.StatusRuleMissing:
		return true
	}
	return false
}

func countEnabled(ts []*model.Task) int {
	n := 0
	for _, t := range ts {
		if t.Enabled {
			n++
		}
	}
	return n
}

func trimRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func (s *Server) handleSites(w http.ResponseWriter, r *http.Request) {
	type item struct {
		model.SiteInfo
		Fields      []model.FormField `json:"fields"`
		CategoryTxt string            `json:"categoryText"`
		HasTask     bool              `json:"hasTask"`
		Enabled     bool              `json:"enabled"`
		LastStatus  string            `json:"lastStatus"`
		LastMessage string            `json:"lastMessage"`
		LastRunAt   int64             `json:"lastRunAt"`
		Proxy       string            `json:"proxy"`
		// Alive 三态：true 活着 / false 已失效 / null 还没巡检过。
		// 以前未巡检的站点一律回 false，与"真死"分不开；前端按 aliveKnown 或 null 判断。
		Alive      *bool `json:"alive"`
		AliveKnown bool  `json:"aliveKnown"`
		// v2.0.2：只增字段，老字段语义逐字不变（旧 dist 仍能读）
		Tasks     []model.TaskSpec `json:"tasks"`
		TaskKeys  []string         `json:"taskKeys"`
		MultiTask bool             `json:"multiTask"`
	}
	tasks, _ := s.st.ListTasks()
	// 站点卡片的状态列必须与 上一版 完全一致：保持 ListTasks() 的
	// created_at DESC 遍历 + 直接覆盖，最终留下的是"最早创建"那条。
	// 改成"最近执行的那条"会让老用户看到卡片状态变化（C3）。
	bySite := map[string]*model.Task{}
	for _, t := range tasks {
		bySite[t.SiteID] = t
	}
	taskKeys := siteTaskKeys(tasks)
	seeds, _ := sites.LoadSeeds(filepath.Join(s.dataDir, "sites.json"))
	proxyOf := map[string]string{}
	for _, sd := range seeds {
		proxyOf[sd.ID] = sd.Proxy
	}

	all := s.reg.All()
	out := make([]item, 0, len(all))
	for _, site := range all {
		info := site.Info()
		// 来源缺省 builtin：Go 内核站点与老规则都没标，前端不用判空。
		if info.Source == "" {
			info.Source = "builtin"
		}
		// 验证状态与 /api/verify/list、首页统计同一口径：go 内核站点 = na，空串 = pending。
		// 以前这里直接回空串，站点抽屉的验证条会把内置代码站点说成"未接入"。
		info.VerifyStatus = verifyStatusOf(info)
		it := item{SiteInfo: info, Fields: site.Fields(), CategoryTxt: sites.CategoryLabel(info.Category)}
		specs := specsFor(site)
		if specs == nil {
			specs = []model.TaskSpec{}
		}
		it.Tasks = specs
		it.MultiTask = len(specs) > 1
		if ks := taskKeys[info.ID]; len(ks) > 0 {
			it.TaskKeys = ks
		} else {
			it.TaskKeys = []string{}
		}
		it.Proxy = proxyOf[info.ID]
		if v, known := AliveOf(info.ID); known {
			it.Alive, it.AliveKnown = &v, true
		}
		// 用抓取到的站点画像补全分类与简介：模板本身不知道"这是个什么站"
		if m, ok := sites.LookupMeta(info.ID); ok {
			if m.Category != "" {
				it.Category = model.Category(m.Category)
				it.CategoryTxt = sites.CategoryLabel(it.Category)
			}
			if m.Title != "" {
				it.Summary = trimRunes(m.Title, 34)
			}
			if m.Desc != "" && it.Summary == "" {
				it.Summary = trimRunes(m.Desc, 40)
			}
		}
		if t, ok := bySite[info.ID]; ok {
			it.HasTask = true
			it.Enabled = t.Enabled
			it.LastStatus = t.LastStatus
			it.LastMessage = t.LastMessage
			it.LastRunAt = t.LastRunAt
		}
		out = append(out, it)
	}
	cats := []map[string]string{{"key": "all", "label": "全部"}}
	seen := map[string]bool{}
	for _, it := range out {
		seen[string(it.Category)] = true
	}
	// 固定顺序，避免每次加载顺序变化导致标签乱跳
	for _, c := range []model.Category{model.CatPT, model.CatCommunity, "forum", "media", "cloud", "game", model.CatAI, "tool", model.CatAirport, "other"} {
		if seen[string(c)] {
			cats = append(cats, map[string]string{"key": string(c), "label": sites.CategoryLabel(c)})
		}
	}
	writeJSON(w, 200, map[string]any{"sites": out, "categories": cats})
}

func (s *Server) handleSiteDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	site, ok := s.reg.Get(id)
	if !ok {
		fail(w, 404, "站点不存在")
		return
	}
	// tasks 是该站点声明的全部任务规格（与 /api/sites 里的 tasks[] 同结构）。
	// 「新增」要靠它渲染任务勾选，「编辑」也用它判断还能加哪些任务。
	info := site.Info()
	if info.Source == "" {
		info.Source = "builtin"
	}
	info.VerifyStatus = verifyStatusOf(info)
	writeJSON(w, 200, map[string]any{
		"site":         info,
		"fields":       site.Fields(),
		"categoryText": sites.CategoryLabel(info.Category),
		"tasks":        specsFor(site),
	})
}

// handlePatchSite 目前只支持改单站点代理：有些站被 Cloudflare 拦，
// 只让它们走代理，其他站保持直连，避免整个网络都被代理 IP 连累。
func (s *Server) handlePatchSite(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Proxy string `json:"proxy"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	path := filepath.Join(s.dataDir, "sites.json")
	seeds, err := sites.LoadSeeds(path)
	if err != nil {
		fail(w, 500, "读取站点定义失败")
		return
	}
	found := false
	for i := range seeds {
		if seeds[i].ID != id {
			continue
		}
		found = true
		seeds[i].Proxy = strings.TrimSpace(req.Proxy)
		// 规则包站点由 rules/ 提供实现，用种子重建会把它降级成通用保号，
		// 所以这里只落盘代理设置，不动注册表。
		if cur, ok := s.reg.Get(id); ok {
			if _, isRule := cur.(*sites.RuleSite); isRule {
				continue
			}
		}
		if seeds[i].Kind == "api" {
			s.reg.Register(sites.NewAPISite(seeds[i], s.client))
		} else {
			s.reg.Register(sites.NewNexusSite(seeds[i], s.client))
		}
	}
	if !found {
		fail(w, 404, "该站点来自规则包，统一使用全局代理")
		return
	}
	if err := sites.SaveSeeds(path, seeds); err != nil {
		fail(w, 500, "保存失败")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.st.ListTasks()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	out := s.buildTaskViews(tasks)
	for _, t := range out {
		t.LastMessage = softenOldWording(t.LastMessage)
	}
	writeJSON(w, 200, map[string]any{"tasks": out})
}

// taskPick 是 POST /api/tasks 里"要建哪几条任务"的一项。
type taskPick struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	// 每条任务可以带自己的执行规则（v2.0.3「一站点多任务各自调度」）。
	// 留空则回落到批次级字段，再回落到该任务类型的默认值 —— 老前端不带这三个字段。
	WindowStart string `json:"windowStart"`
	WindowEnd   string `json:"windowEnd"`
	RunsPerDay  int    `json:"runsPerDay"`
}

// createPlan 是逐条任务落库前的最终参数，算完再进事务。
type createPlan struct {
	Key         string
	Name        string
	Kind        string
	WindowStart string
	WindowEnd   string
	RunsPerDay  int
	NextAt      int64
	Day         string
	// Sim 逐条的「模拟登录」开关，**已经过类型过滤的最终值**。
	// 过滤规则（与抽取前的 handleCreateTask 逐字一致）：
	//   Sim = 请求里的值 && Kind ∉ {login, keepalive}
	// 由构造 plan 的调用方算好；createTaskRowsTx 内部不再重复计算，
	// 否则两个入口各写一遍过滤条件，早晚会分叉。
	Sim bool
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SiteID        string            `json:"siteId"`
		Name          string            `json:"name"`
		Fields        map[string]string `json:"fields"`
		WindowStart   string            `json:"windowStart"`
		WindowEnd     string            `json:"windowEnd"`
		RunsPerDay    int               `json:"runsPerDay"`
		SimulateLogin bool              `json:"simulateLogin"`
		// Tasks 不传等价于 [{key: defaultKey}] —— 上一版 的前端不带这个字段，必须能跑。
		Tasks []taskPick `json:"tasks"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	site, ok := s.reg.Get(req.SiteID)
	if !ok {
		fail(w, 400, "站点不存在")
		return
	}
	for _, f := range site.Fields() {
		if f.Required && strings.TrimSpace(req.Fields[f.Key]) == "" {
			fail(w, 400, "请填写「"+f.Label+"」")
			return
		}
	}

	specs := specsFor(site)
	byKey := make(map[string]model.TaskSpec, len(specs))
	for _, sp := range specs {
		byKey[sp.Key] = sp
	}

	picks := req.Tasks
	if len(picks) == 0 {
		picks = []taskPick{{Key: defaultKeyOf(site)}}
	}
	// 批次级账号名的占位值归一（等于站点名/摘要/任务名 → 空串）。
	// 以前这里会把站点名写成默认账号名，列表里就出现"账号名和站点名一字不差"。
	batchName := normalizeAccountName(req.Name, site, req.SiteID, siteDisplayName(site, true, req.SiteID))
	// 去重 + 校验：未知 key 直接 400，一件事都不做。
	// 同时把每条任务的执行规则算成 createPlan —— v2.0.3 起「一个任务一套时段/次数」，
	// 不再整批共用一套（保活要一天多次、签到一天一次，共用一个值必然错一头）。
	seenKey := make(map[string]bool, len(picks))
	plans := make([]createPlan, 0, len(picks))
	for _, p := range picks {
		k := strings.TrimSpace(p.Key)
		if k == "" {
			k = defaultKeyOf(site)
		}
		spec, exists := byKey[k]
		if !exists {
			fail(w, 400, "该站点没有「"+k+"」这个任务")
			return
		}
		if seenKey[k] {
			continue
		}
		seenKey[k] = true

		ws, we := strings.TrimSpace(p.WindowStart), strings.TrimSpace(p.WindowEnd)
		if ws == "" || we == "" {
			if req.WindowStart != "" && req.WindowEnd != "" {
				ws, we = req.WindowStart, req.WindowEnd // 老前端只传批次级
			} else {
				ws, we = sites.TaskTypeDefaultWindow(spec.Type)[0], sites.TaskTypeDefaultWindow(spec.Type)[1]
			}
		}
		runs := p.RunsPerDay
		if runs <= 0 {
			runs = req.RunsPerDay
		}
		if runs <= 0 {
			runs = sites.TaskTypeDefaultRuns(spec.Type)
		}
		nm := strings.TrimSpace(p.Name)
		if nm == "" {
			nm = batchName
		}
		// 逐条再判一次：前端可能按 spec 名预填了账号名
		nm = normalizeAccountName(nm, site, req.SiteID, siteDisplayName(site, true, req.SiteID))
		plans = append(plans, createPlan{
			Key: k, Name: nm, Kind: spec.Type,
			WindowStart: ws, WindowEnd: we, RunsPerDay: runs,
			// 模拟登录开关只对「签到类」任务有意义：模拟登录任务本身就是登录，
			// 不再叠加预热；保活要的就是一次轻量访问，多一次首页预热反而更可疑。
			// 抽取前这句在 createTaskRowsTx 内部，移到这里是为了让"逐条覆盖"
			// 和"批次共用"共用同一处过滤（PRD §7 B4-d）。
			Sim: req.SimulateLogin && spec.Type != model.TypeLogin && spec.Type != model.TypeKeepalive,
		})
	}

	// 账号指纹只算一次：整批共用同一份凭据，解密/校验开销只有 1 次（C5③）。
	// 走 siteFingerprint 而不是裸 AccountFingerprint：旧字段残留会让同账号
	// 在建任务/改凭据两条路径上算出不同指纹（见 account.go 的说明）。
	fp := siteFingerprint(site, req.Fields)
	for _, pl := range plans {
		n, err := s.st.CountTaskBinding(req.SiteID, fp, pl.Key, 0)
		if err != nil {
			fail(w, 500, "校验任务是否重复失败："+err.Error())
			return
		}
		if n > 0 {
			// 任一条冲突则整批拒绝：部分成功比直接说清楚更难理解（PRD C5⑤）
			fail(w, 409, "该账号的「"+byKey[pl.Key].Name+"」任务已存在")
			return
		}
	}

	// 每条任务按自己的时段算下一次执行时间；响应里的 nextRunAt 给最早的那条。
	now := time.Now()
	var earliest int64
	for i := range plans {
		next, day := scheduler.NextRunAt(plans[i].WindowStart, plans[i].WindowEnd, now, plans[i].RunsPerDay, 0)
		plans[i].NextAt, plans[i].Day = next, day
		if earliest == 0 || next < earliest {
			earliest = next
		}
	}
	ids := make([]int64, 0, len(plans))
	// 整批一个事务：任一条加密失败就全部回滚，绝不留下"有任务行没凭据"的半成品。
	err := s.st.WithTx(func(tx *sql.Tx) error {
		var err error
		ids, err = s.createTaskRowsTx(tx, req.SiteID, plans, req.Fields, fp)
		return err
	})
	if err != nil {
		fail(w, 500, "创建任务失败："+err.Error())
		return
	}
	resp := map[string]any{"ids": ids, "created": len(ids), "nextRunAt": earliest}
	if len(ids) == 1 {
		// 老前端只读 id，保留它
		resp["id"] = ids[0]
	}
	writeJSON(w, 200, resp)
}

// createTaskRowsTx 在一个事务里把一批任务连同各自的凭据落库。
//
// 抽出来是因为"建任务"有两个入口：POST /api/tasks（清单页新增、批量建、站点抽屉）
// 和 POST /api/tasks/{id}/task-bindings（编辑弹层里勾选新任务）。
// 两者必须逐字一致 —— 尤其是"AAD 绑 taskId，同一份凭据也要逐条重新加密"这一条，
// 任何一处漏掉都会造出"有任务行但凭据解不开"的半成品。所以只留这一份实现。
//
// 调用方负责：算好每条 plan 的 NextAt/Day/Sim、算好 fp、做完冲突校验。
// 本函数只管写，返回新任务 ID（按 plans 顺序）。
// 任一条失败即返回 error，由 WithTx 整体回滚。
func (s *Server) createTaskRowsTx(tx *sql.Tx, siteID string, plans []createPlan,
	plain map[string]string, fp string) ([]int64, error) {
	ids := make([]int64, 0, len(plans))
	for _, pl := range plans {
		id, err := s.st.CreateTaskTx(tx, siteID, pl.Name, pl.Key, pl.Kind, fp,
			pl.RunsPerDay, pl.Sim, "daily", pl.WindowStart, pl.WindowEnd,
			map[string]string{}, 0, "")
		if err != nil {
			return nil, err
		}
		enc := map[string]string{}
		for fk, fv := range plain {
			if strings.TrimSpace(fv) == "" {
				continue
			}
			// AAD 是 taskId，所以即使同一份凭据也必须逐条加密
			e, err := s.key.Encrypt(id, fk, fv)
			if err != nil {
				return nil, fmt.Errorf("凭据加密失败: %w", err)
			}
			enc[fk] = e
		}
		if err := s.st.UpdateTaskFieldsTx(tx, id, enc); err != nil {
			return nil, err
		}
		if err := s.st.FinishRunTx(tx, id, "", "", pl.NextAt, pl.Day, 0); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (s *Server) handlePatchTask(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var req struct {
		Enabled       *bool             `json:"enabled"`
		Fields        map[string]string `json:"fields"`
		Name          *string           `json:"name"`
		RunsPerDay    *int              `json:"runsPerDay"`
		SimulateLogin *bool             `json:"simulateLogin"`
		WindowStart   *string           `json:"windowStart"`
		WindowEnd     *string           `json:"windowEnd"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	if req.Enabled != nil {
		if err := s.st.SetTaskEnabled(id, *req.Enabled); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	// 名称、每日次数、模拟登录、时间窗：任意一项变化都重算下次执行时间
	if req.Name != nil || req.RunsPerDay != nil || req.SimulateLogin != nil ||
		req.WindowStart != nil || req.WindowEnd != nil {
		t, err := s.st.GetTask(id)
		if err != nil {
			fail(w, 404, "任务不存在")
			return
		}
		name := t.Name
		runs := t.RunsPerDay
		sim := t.SimulateLogin
		ws, we := t.WindowStart, t.WindowEnd
		if req.Name != nil {
			name = strings.TrimSpace(*req.Name)
		}
		if req.RunsPerDay != nil && *req.RunsPerDay > 0 {
			runs = *req.RunsPerDay
		}
		if req.SimulateLogin != nil {
			sim = *req.SimulateLogin
		}
		if req.WindowStart != nil && strings.TrimSpace(*req.WindowStart) != "" {
			ws = *req.WindowStart
		}
		if req.WindowEnd != nil && strings.TrimSpace(*req.WindowEnd) != "" {
			we = *req.WindowEnd
		}
		next, day := scheduler.NextRunAt(ws, we, time.Now(), runs, 0)
		if err := s.st.UpdateTaskMeta(id, name, runs, sim, ws, we, next, day); err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	// 敏感字段“留空 = 不改”，只有显式传入非空值才覆盖。
	if len(req.Fields) > 0 {
		existing, _ := s.st.GetTask(id)
		if existing == nil {
			fail(w, 404, "任务不存在")
			return
		}
		enc := map[string]string{}
		plain := map[string]string{}
		for k, v := range existing.Fields {
			enc[k] = v
			// 解不开的旧字段算不出指纹，也不能因此把它从库里抹掉，保持原密文
			if p, err := s.key.Decrypt(id, k, v); err == nil {
				plain[k] = p
			}
		}
		for k, v := range req.Fields {
			if strings.TrimSpace(v) == "" {
				continue
			}
			e, err := s.key.Encrypt(id, k, v)
			if err != nil {
				fail(w, 500, "凭据加密失败")
				return
			}
			enc[k] = e
			plain[k] = v
		}
		// 改凭据必须重算指纹并重走查重，否则换个 Cookie 就能对同一账号
		// 重复建同类型任务（C4②）。改名不触发重算 —— 否则改名就绕过了（C4⑤）。
		// 收窄到规则声明的字段：库里可能残留规则已不再声明的老字段密文，
		// 若把它算进指纹，会与「建任务」路径算出的指纹不一致 → 查重漏判。
		site, _ := s.reg.Get(existing.SiteID)
		fp := siteFingerprint(site, plain)
		if n, err := s.st.CountTaskBinding(existing.SiteID, fp, existing.TaskKey, id); err != nil {
			fail(w, 500, "校验任务是否重复失败："+err.Error())
			return
		} else if n > 0 {
			name := existing.TaskKey
			if site, ok := s.reg.Get(existing.SiteID); ok {
				if sp := specOf(site, existing.TaskKey); sp != nil {
					name = sp.Name
				}
			}
			fail(w, 409, "该账号的「"+name+"」任务已存在")
			return
		}
		if len(enc) > 0 {
			if err := s.st.UpdateTaskFields(id, enc); err != nil {
				fail(w, 500, err.Error())
				return
			}
		}
		if fp != existing.AccountFP {
			if err := s.st.SetTaskAccountFP(id, fp); err != nil {
				fail(w, 500, err.Error())
				return
			}
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.st.DeleteTask(id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleRunNow(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.sch.RunNow(id); err != nil {
		fail(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleTaskRuns(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	runs, err := s.st.ListRunsByTask(id, 30)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"runs": s.decorateRuns(runs)})
}

// handleLive 给"实时日志"页用：正在跑的任务 + 最近执行流。
// handleCloudSync 手动触发一次 CookieCloud 同步。
func (s *Server) handleCloudSync(w http.ResponseWriter, r *http.Request) {
	// 配置不完整时给一句能照着做的话，而不是「服务器地址或用户 KEY 为空」。
	if !cookiecloud.Configured(s.st.GetSetting("cookiecloudServer", ""), s.st.GetSetting("cookiecloudKey", "")) {
		fail(w, 400, cookiecloud.ErrNotConfigured.Error())
		return
	}
	n, err := s.sch.SyncFromCloud()
	if err != nil {
		fail(w, 400, "同步失败："+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"updated": n})
}

func (s *Server) handleHeatmap(w http.ResponseWriter, r *http.Request) {
	days := 60
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 365 {
			days = n
		}
	}
	data, err := s.st.Heatmap(days)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"days": data})
}

// handleAlerts 汇总"需要你处理"的任务：凭据失效、需人工介入。
func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.st.ListTasks()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	out := []map[string]any{}
	for _, t := range tasks {
		// 与首页「待处理」、前端「异常」共用同一个判据，避免三处数字对不上
		if !isBadTask(t) {
			continue
		}
		name := t.Name
		if name == "" && t.SiteID != "" {
			if st, ok := s.reg.Get(t.SiteID); ok {
				name = st.Info().Name
			}
		}
		out = append(out, map[string]any{
			"taskId": t.ID, "siteId": t.SiteID, "name": name,
			"status": t.LastStatus, "message": t.LastMessage, "lastRunAt": t.LastRunAt,
		})
	}
	writeJSON(w, 200, map[string]any{"alerts": out})
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	// 一次取快照，别在循环里逐条问调度器（每条都要加锁，执行中的任务会被卡）。
	steps := s.sch.CurrentSteps()
	running := []map[string]any{}
	for _, id := range s.sch.RunningIDs() {
		t, err := s.st.GetTask(id)
		if err != nil || t == nil {
			continue
		}
		running = append(running, map[string]any{
			"taskId": t.ID, "name": t.Name, "siteId": t.SiteID, "siteName": t.SiteName,
			"startedAt": t.LastRunAt, "trigger": "running",
			// step 是规则里 step.name 的原文（如「打开签到页」）；
			// 还没开始第一步 / 非规则类站点时是空串，前端按"准备中"处理。
			"step": steps[id],
		})
	}
	runs, err := s.st.ListRuns(40)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"running": running, "runs": s.decorateRuns(runs)})
}

func (s *Server) handleRuns(w http.ResponseWriter, r *http.Request) {
	limit := 30
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	runs, err := s.st.ListRuns(limit)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"runs": s.decorateRuns(runs)})
}

// softenOldWording 把历史记录里的旧措辞同步到新叫法。
// 数据库里存的是当时写下的原文，没必要为文案改动去批量改历史数据。
func softenOldWording(msg string) string {
	if msg == "" {
		return msg
	}
	r := strings.NewReplacer(
		"签到成功", "执行成功",
		"今日已签到", "今日已完成",
		"签到页要求人机验证", "任务页要求人机验证",
	)
	return r.Replace(msg)
}

func (s *Server) decorateRuns(runs []*model.Run) []map[string]any {
	out := make([]map[string]any, 0, len(runs))
	for _, r := range runs {
		name := r.SiteName
		if name == "" {
			if site, ok := s.reg.Get(r.SiteID); ok {
				name = site.Info().Name
			} else {
				name = r.SiteID
			}
		}
		out = append(out, map[string]any{
			"id": r.ID, "taskId": r.TaskID, "siteId": r.SiteID, "siteName": name,
			"trigger": r.Trigger, "status": r.Status, "statusText": model.StatusLabels[r.Status],
			"message": sanitizeRunText(softenOldWording(r.Message), 0),
			// detail 里常带整段页面标题（最长 900+ 字）和 URL 里的 formhash，输出前收敛。
			"detail":    sanitizeRunText(r.Detail, detailLimit),
			"startedAt": r.StartedAt, "durationMs": r.DurationMS,
			// 奖励文案：抽不到时是空串（前端据此不渲染奖励行），不是 "0"
			"reward": r.Reward,
		})
	}
	return out
}

func (s *Server) handleRetryFailed(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.st.ListTasks()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	n := 0
	for _, t := range tasks {
		// 停用的任务不重试：用户主动关掉的东西，不该被一键操作带上
		if t.Enabled && t.LastStatus == model.StatusFailed {
			if err := s.sch.RunNow(t.ID); err == nil {
				n++
			}
		}
	}
	writeJSON(w, 200, map[string]any{"count": n})
}

func (s *Server) handleProxyTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Proxy string `json:"proxy"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	res, err := netx.TestProxy(strings.TrimSpace(req.Proxy))
	if err != nil {
		fail(w, 400, "代理不可用："+err.Error())
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	ts := time.Now().Format("20060102T150405")
	tmpDir := os.TempDir()
	dbSnap := filepath.Join(tmpDir, "renwutong-"+ts+".db")
	if err := s.st.VacuumInto(dbSnap); err != nil {
		fail(w, 500, "生成数据库快照失败："+err.Error())
		return
	}
	defer os.Remove(dbSnap)

	zipPath := filepath.Join(tmpDir, "renwutong-backup-"+ts+".zip")
	f, err := os.Create(zipPath)
	if err != nil {
		fail(w, 500, "创建备份包失败")
		return
	}
	zw := zip.NewWriter(f)
	addFile := func(name, src string) {
		if src == "" {
			return
		}
		in, err := os.Open(src)
		if err != nil {
			return
		}
		defer in.Close()
		wr, err := zw.Create(name)
		if err != nil {
			return
		}
		_, _ = io.Copy(wr, in)
	}
	addFile("renwutong.db", dbSnap)
	addFile("sites.json", filepath.Join(s.dataDir, "sites.json"))

	meta, _ := zw.Create("META.txt")
	fmt.Fprintf(meta, "任务通备份\n生成时间：%s\n程序版本：%s\n密钥指纹：%s\n\n"+
		"重要：本备份只含数据库与站点定义，不含密钥文件。\n"+
		"要在一台新机器上还原，必须同时提供 data/keyring（密钥文件），\n"+
		"否则所有凭据不可解，任务会报「凭据不可解」。\n"+
		"keyring 等同明文凭据，请勿与备份包放在同一个地方。\n",
		time.Now().Format("2006-01-02 15:04:05"), s.version, s.key.Fingerprint())
	zw.Close()
	f.Close()

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="renwutong-backup-`+ts+`.zip"`)
	http.ServeFile(w, r, zipPath)
}

// handleDonate 提供 data/donate/ 下的收款码图片。
// 放在数据目录而不是打进包，用户换图不用重新安装。
func (s *Server) handleDonate(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.PathValue("file"))
	if name == "" || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	p := filepath.Join(s.dataDir, "donate", name)
	b, err := os.ReadFile(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(b))
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(b)
}

func (s *Server) handleIcon(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	iconDir := filepath.Join(s.dataDir, "icons")
	cached := filepath.Join(iconDir, id+".img")
	if b, err := os.ReadFile(cached); err == nil && len(b) > 0 {
		w.Header().Set("Content-Type", http.DetectContentType(b))
		w.Header().Set("Cache-Control", "public, max-age=604800")
		_, _ = w.Write(b)
		return
	}

	site, ok := s.reg.Get(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	info := site.Info()
	base := strings.TrimRight(info.AllowedHosts[0], "/")
	if base == "" {
		http.NotFound(w, r)
		return
	}
	// 图标抓取限并发，避免一次打开页面就向 40 多个站点同时发请求。
	select {
	case s.iconSem <- struct{}{}:
		defer func() { <-s.iconSem }()
	default:
		http.NotFound(w, r)
		return
	}

	target := "https://" + base + "/favicon.ico"
	req, err := http.NewRequestWithContext(r.Context(), "GET", target, nil)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	req.Header.Set("User-Agent", netx.PickUA())
	resp, err := s.client.Do(req, info.AllowedHosts, "")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		http.NotFound(w, r)
		return
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil || len(b) < 64 {
		http.NotFound(w, r)
		return
	}
	ct := http.DetectContentType(b)
	if !strings.HasPrefix(ct, "image/") {
		http.NotFound(w, r)
		return
	}
	_ = os.MkdirAll(iconDir, 0o700)
	_ = os.WriteFile(cached, b, 0o600)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=604800")
	_, _ = w.Write(b)
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.upd.Check(r.Context()))
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"autoUpdate":           s.st.GetSetting("autoUpdate", "false") == "true",
		"updateTime":           s.st.GetSetting("updateTime", "03:00"),
		"concurrency":          s.st.GetSetting("concurrency", "2"),
		"notifyFailed":         s.st.GetSetting("notifyFailed", "true") == "true",
		"notifyWebhook":        s.st.GetSetting("notifyWebhook", ""),
		"proxy":                s.st.GetSetting("proxy", ""),
		"cookiecloudEnabled":   s.st.GetSetting("cookiecloudEnabled", "false") == "true",
		"cookiecloudServer":    s.st.GetSetting("cookiecloudServer", ""),
		"cookiecloudKey":       s.st.GetSetting("cookiecloudKey", ""),
		"cookiecloudPassword":  s.st.GetSetting("cookiecloudPassword", ""),
		"cookiecloudCron":      s.st.GetSetting("cookiecloudCron", "daily"),
		"cookiecloudBlacklist": s.st.GetSetting("cookiecloudBlacklist", ""),
		"cookiecloudHeader":    s.st.GetSetting("cookiecloudHeader", ""),
		"logRetention":         s.st.GetSetting("logRetention", "30"),
		"browserEnabled":       s.st.GetSetting("browserEnabled", "false") == "true",
		// 失败后自动降级到浏览器重试一次（默认开）。纯 GET 的 http 规则失败后
		// 用浏览器再跑一遍，把"站点改版/需要 JS 渲染"这类任务救回来。
		"autoFallbackBrowser": s.st.GetSetting("autoFallbackBrowser", "true") != "false",
		"sidecarEnabled":      s.st.GetSetting("sidecarEnabled", "false") == "true",
		"version":             s.version,
		"updateSource":        s.st.GetSetting("updateSource", ""),
	})
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	for k, v := range req {
		// 上一版 起规则库地址内嵌、日更固定：这三个 key 一律忽略写入，
		// 防浏览器里缓存的旧 bundle 把旧值回写。老库里的残留行不删。
		switch k {
		case "rulesRepo", "autoUpdateRules", "rulesCron":
			continue
		}
		_ = s.st.SetSetting(k, toStr(v))
	}
	// 代理变更立刻生效，不用重启。
	if _, ok := req["proxy"]; ok {
		s.client.SetProxy(s.st.GetSetting("proxy", ""))
	}
	if _, ok := req["logRetention"]; ok {
		days, _ := strconv.Atoi(s.st.GetSetting("logRetention", "30"))
		if n, err := s.st.PurgeOldRuns(days); err == nil && n > 0 {
			writeJSON(w, 200, map[string]any{"ok": true, "purged": n})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func toStr(v any) string {
	switch t := v.(type) {
	case bool:
		if t {
			return "true"
		}
		return "false"
	case string:
		return t
	case float64:
		return strconv.Itoa(int(t))
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	// 记录"页面入口"与"主 JS"的请求：用于确认客户端到底加载了哪一版前端。
	// 前端被缓存住时，服务端看不到任何请求，只能靠这行日志区分
	// "用户没刷新" 和 "刷新了但仍是旧包"，不用每次都让用户报版本号。
	// 只记页面入口；/assets/ 下的 js/css/图片每次刷新都是十几条，占日志三成却没有信息量。
	if path == "/" {
		slog.Info("前端页面请求", "path", path, "query", r.URL.RawQuery)
	}
	if strings.HasPrefix(path, "/api/") {
		fail(w, 404, "接口不存在")
		return
	}
	clean := filepath.Clean("/" + path)
	file := filepath.Join(s.distDir, clean)
	if st, err := os.Stat(file); err == nil && !st.IsDir() {
		setStaticCache(w, clean)
		http.ServeFile(w, r, file)
		return
	}
	idx := filepath.Join(s.distDir, "index.html")
	if _, err := os.Stat(idx); err != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<html><body style="font-family:system-ui;padding:40px">
		<h2>前端尚未构建</h2><p>请在 web 目录执行 <code>npm install && npm run build</code>，然后重启服务。</p>
		</body></html>`)
		return
	}
	// 入口 HTML 永远不缓存：它里面写的是带 hash 的静态资源名，
	// 一旦被客户端缓存，升级后浏览器还在加载旧的 JS/CSS —— 表现就是
	// "明明部署了新版，界面上什么都没变"，而且刷新也不一定管用。
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	http.ServeFile(w, r, idx)
}

// setStaticCache 给静态资源分两类缓存策略：
//   - 带内容 hash 的资源（assets/index-xxxx.js）可以长缓存；
//   - 其它（favicon 之类）短缓存，避免换图不生效。
func setStaticCache(w http.ResponseWriter, clean string) {
	if strings.HasPrefix(clean, "/assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
}
