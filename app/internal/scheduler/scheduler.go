package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"

	"renwutong/internal/cookiecloud"
	"renwutong/internal/crypto"
	"renwutong/internal/model"
	"renwutong/internal/notify"
	"renwutong/internal/sites"
	"renwutong/internal/store"
)

type Scheduler struct {
	st      *store.Store
	dataDir string
	reg     *sites.Registry
	key     *crypto.Keyring
	sem     chan struct{}
	mu      sync.Mutex
	busy    map[int64]bool
	// running 是"这个任务当前有几条执行在跑"，**定时与手动都算**。
	// 与 busy 的区别：busy 只用于 RunNow 的"别重复点"判定（语义是"用户手动在跑"），
	// running 只用于"让运行中的任务可见"（/api/live）。刻意分开：
	// 混成一个会让定时任务顺带改变 RunNow 的拒绝行为，那是另一件事。
	running map[int64]int
	// steps 记住每个任务"现在跑到哪一步"（taskID → 步骤名），给执行控制台轮询用。
	// 与 busy 同一把锁：两者都在 runTask 的生命周期里改，合并到一把锁既省一次
	// 加锁也避免"看到 running 但读不到 step"这种半状态。只放内存，不落库。
	steps map[int64]string
	// pendingNotify 累积这 20 秒内产生的事件，一次合并成一条消息发出去。
	// 逐条推送会让用户关掉通知，之后连真正重要的告警也一起丢。
	pendingNotify map[string]notify.Event
	flushPending  bool
	notifier      *notify.Manager
	// accountLocks 是**按账号 keyed 的互斥锁**：同一个账号的「签到」和「保活」任务
	// 并发跑时，都可能在 refresh 后写回 token。不加锁会变成双写者竞态 ——
	// 两个任务各 refresh 拿到各自的新 token，后写的覆盖先写的，最终 keyring 里的 token
	// 与上游最后一次 refresh 对不上。key 用"解密后的 token 里的 uid"（或 token 串本身），
	// 让"同账号"的并发在 refresh+写回这段串行化。
	accountLocks   map[string]*sync.Mutex
	accountLocksMu sync.Mutex
	// cloudWarnAt 是上次「CookieCloud 配置不完整」提醒的时间，用来把提醒压到每天一次。
	cloudWarnAt time.Time
}

func New(st *store.Store, reg *sites.Registry, key *crypto.Keyring, dataDir string) *Scheduler {
	return &Scheduler{st: st, reg: reg, key: key, dataDir: dataDir, sem: make(chan struct{}, 2),
		busy: map[int64]bool{}, running: map[int64]int{}, steps: map[int64]string{},
		pendingNotify: map[string]notify.Event{},
		notifier:      notify.NewManager(st),
		accountLocks:  map[string]*sync.Mutex{}}
}

// lockAccount 取某个账号的专属锁（keyed mutex）。
//
// key 应是「站点 + 账号」的稳定标识（如 workbuddy 的 uid）。同一 key 的并发调用会串行；
// 不同 key 互不影响。锁对象懒创建，map 永不缩容（账号数量级是 10~几十，无内存问题）。
func (s *Scheduler) lockAccount(key string) *sync.Mutex {
	s.accountLocksMu.Lock()
	defer s.accountLocksMu.Unlock()
	m, ok := s.accountLocks[key]
	if !ok {
		m = &sync.Mutex{}
		s.accountLocks[key] = m
	}
	return m
}

// accountLockKey 从解密后的 fields 里取「账号」标识，供 keyed mutex 用。
//
// 只认 workbuddy 的 token 字段（当前唯一有 UpdatedFields 写回通道的站点）。
// 解不出 uid 时退回整个 token 串（仍然唯一，只是锁粒度粗一点）。
func accountLockKey(siteID string, fields map[string]string) string {
	if siteID != "workbuddy" {
		return ""
	}
	raw := fields["token"]
	if raw == "" {
		return ""
	}
	var t struct {
		UID string `json:"uid"`
	}
	if json.Unmarshal([]byte(raw), &t) == nil && t.UID != "" {
		return "workbuddy:" + t.UID
	}
	return "workbuddy:" + raw
}

func (s *Scheduler) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		s.tick(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.tick(ctx)
			}
		}
	}()
}

func (s *Scheduler) tick(ctx context.Context) {
	tasks, err := s.st.ClaimDue(10)
	if err != nil {
		slog.Error("抢占任务失败", "err", err)
		return
	}
	for _, t := range tasks {
		task := t
		go s.runTask(ctx, task, "schedule")
	}
}

func (s *Scheduler) RunNow(taskID int64) error {
	task, err := s.st.GetTask(taskID)
	if err != nil {
		return err
	}
	if task == nil {
		return fmt.Errorf("任务不存在")
	}
	s.mu.Lock()
	if s.busy[taskID] {
		s.mu.Unlock()
		return fmt.Errorf("任务正在执行")
	}
	s.busy[taskID] = true
	s.mu.Unlock()
	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.busy, taskID)
			s.mu.Unlock()
		}()
		s.runTask(context.Background(), task, "manual")
	}()
	return nil
}

func (s *Scheduler) runTask(ctx context.Context, task *model.Task, trigger string) {
	s.sem <- struct{}{}
	defer func() { <-s.sem }()

	// 执行进度：把"现在跑到哪一步"记在内存里，给 /api/live 轮询读。
	// 必须 defer 清：正常结束、提前 return、panic 展开三种情况都要擦掉，
	// 否则界面上会永远挂着一个不动的步骤名（看起来像卡死）。
	//
	// 登记也放在这里（而不是 tick 里）：手动执行与定时执行走的是同一个 runTask，
	// 登记点也应该是同一个 —— 只在一处登记，两个入口才不会出现"一个可见一个不可见"。
	s.markRunning(task.ID)
	defer s.unmarkRunning(task.ID)
	ctx = sites.WithProgress(ctx, func(step string) { s.setStep(task.ID, step) })
	defer s.clearStep(task.ID)

	started := time.Now()
	site, ok := s.reg.Get(task.SiteID)
	result := model.RunResult{}
	if !ok {
		result = model.RunResult{Status: model.StatusFailed, Message: "站点已下架"}
	} else {
		fields, err := s.decryptFields(task)
		if err != nil {
			result = model.RunResult{Status: model.StatusCredUnreadable, Message: "凭据不可解，请恢复密钥文件或重新填写"}
		} else {
			// 凭据留空时，尝试从 CookieCloud 同步过来的数据里取
			if strings.TrimSpace(fields["cookie"]) == "" {
				if ck := s.cookieFromCloud(site); ck != "" {
					fields["cookie"] = ck
				}
			}
			cctx, cancel := context.WithTimeout(ctx, 120*time.Second)
			// 模拟登录：先像真人一样打开首页建立会话，停顿一下再去执行，
			// 直接打任务接口在部分站点上会被判成脚本。
			// 「模拟登录」任务本身就是这件事，所以它对类型强制预热；
			// 「保活」任务刻意不预热 —— 它要的就是一次轻量访问，多一次首页请求反而更可疑。
			needWarm := task.SimulateLogin || task.TaskKind == model.TypeLogin
			if needWarm {
				if w, ok := site.(sites.Warmer); ok {
					_ = w.Warmup(cctx)
					time.Sleep(time.Duration(800+rand.Intn(1500)) * time.Millisecond)
				}
			}
			// 多任务站点按 taskKey 分派；不支持分派的站点自动退回单任务 Run，
			// 行为与 上一版 完全一致（判断只在 sites.RunTask 里做一次）。
			//
			// 按账号 keyed mutex：同账号的「签到」与「保活」并发跑时都可能在 refresh
			// 后写回 token（UpdatedFields）。不加锁 = 双写者竞态 —— 两个任务各 refresh
			// 拿到各自的新 token，后写覆盖先写，最终 keyring 与上游对不上。
			// 锁包住整个 RunTask（refresh 在站点内部、写回在下面），所以这里加锁、defer 解锁。
			if lk := accountLockKey(task.SiteID, fields); lk != "" {
				s.lockAccount(lk).Lock()
				defer s.lockAccount(lk).Unlock()
			}
			result, err = sites.RunTask(cctx, site, task.TaskKey, fields)
			cancel()
			if err != nil {
				result = model.RunResult{Status: model.StatusFailed, Message: "执行异常：" + err.Error()}
			}
			// 无条件写回：即使 result 是 failed，只要 UpdatedFields 非空就写。
			// refresh 是副作用，新 token 一旦产生就必须落盘 —— 否则这次 refresh 白做了，
			// 下次签到又拿旧 token 去 refresh，token 永远"新"不起来。
			s.persistUpdatedFields(task, result.UpdatedFields)
		}
	}

	run := &model.Run{
		TaskID: task.ID, SiteID: task.SiteID, SiteName: siteName(task.SiteID, site),
		Trigger: trigger, Status: result.Status, Message: result.Message, Detail: result.Detail,
		StartedAt: started.Unix(), DurationMS: time.Since(started).Milliseconds(),
		// 奖励文案随执行记录一起落库：列表/详情/实时日志三处都读同一条记录，
		// 不另开一张表也不做二次抽取（抽不到就是空串）。
		Reward: result.Reward,
	}
	if err := s.st.InsertRun(run); err != nil {
		slog.Error("写执行记录失败", "err", err)
	}
	// 结果明细只在成功/已完成时才有；抽不到的字段根本不会出现在这里，
	// 所以这里的 len 判断就是"这次到底抽到没抽到"。
	if len(result.Results) > 0 && run.ID > 0 {
		if err := s.st.InsertRunResults(run.ID, task.ID, task.SiteID, result.Results); err != nil {
			slog.Warn("写执行结果明细失败", "site", task.SiteID, "err", err)
		}
	}
	// 规则已下架不是故障，是规则库那边的问题：不推送、不计失败，
	// next_run_at 由下面的 FinishRun 照常推进（用户可自行删除或等规则更新）。
	if result.Status != model.StatusRuleMissing {
		s.notifyIfNeeded(siteName(task.SiteID, site), task, result)
	}

	if trigger == "schedule" {
		// 只有"今天第一次成功"才给连续天数 +1；同一天跑两次不该 +2
		inc := 0
		if result.Status == model.StatusSuccess || result.Status == model.StatusAlready {
			if s.st.SuccessRunsToday(task.ID) <= 1 {
				inc = 1
			}
		}
		// 还能重试吗：签到类最多 3 次（10/25/40 分钟），其它任务 1 次。
		// 只在窗口内重试——窗口外补试会把任务排到半夜，用户第二天看到的就是"莫名多跑了一次"。
		retried := false
		if retryable(result) && task.Attempt < retryLimitFor(task.TaskKind, result) {
			d := retryDelay(task.Attempt)
			at := time.Now().Add(d)
			if inWindow(task.WindowStart, task.WindowEnd, at) {
				msg := fmt.Sprintf("%s，%d 分钟后重试（第 %d 次）",
					shortReason(result.Message), int(d.Minutes()), task.Attempt+1)
				if err := s.st.FinishRun(task.ID, result.Status, msg, at.Unix(), task.ScheduleDay, 0); err != nil {
					slog.Error("更新任务状态失败", "err", err)
				}
				_ = s.st.SetAttempt(task.ID, task.Attempt+1)
				slog.Info("任务失败，安排重试", "site", task.SiteID,
					"after_min", int(d.Minutes()), "attempt", task.Attempt+1)
				retried = true
			}
		}

		if !retried {
			// 当天到此为止仍然失败 → 记一天；连续 N 天就自动暂停，
			// 免得对着一个已经改版的站点天天发请求、天天失败。
			// 记在 FinishRun 之前，这样 paused 的说明能一起写进 last_message。
			// 环境未就绪不算任务失败（见 countsAsTaskFailure）：那种失败修好环境就好了，
			// 把它算进去会让用户装完浏览器回来发现任务已被系统停掉。
			msg := result.Message
			if countsAsTaskFailure(result) {
				if days, err := s.st.RecordFailDay(task.ID, time.Now().Format("2006-01-02")); err == nil &&
					days >= autoPauseAfterDays {
					_ = s.st.SetTaskEnabled(task.ID, false)
					msg = fmt.Sprintf("连续 %d 天失败，已自动暂停；修好后重新启用", days)
					slog.Warn("连续失败达到上限，已自动暂停任务", "site", task.SiteID, "days", days)
					// Force：任务被系统停掉这件事不受静默时段限制，半夜发生也立刻送到。
					s.notifier.Dispatch(context.Background(), []notify.Event{{
						Kind: notify.EventFailed, TaskID: task.ID, Force: true,
						SiteName: siteName(task.SiteID, site), TaskName: task.Name,
						Message: msg,
					}})
				}
			}
			next, day := NextRunAt(task.WindowStart, task.WindowEnd, time.Now(), task.RunsPerDay,
				s.st.RunsToday(task.ID))
			if err := s.st.FinishRun(task.ID, result.Status, msg, next, day, inc); err != nil {
				slog.Error("更新任务状态失败", "err", err)
			}
			if task.Attempt > 0 {
				_ = s.st.SetAttempt(task.ID, 0)
			}
			// 「已验证」位：任务首次定时执行 success/already 即置真。
			// AI 生成的任务靠它从「试跑通过」升级成「真跑通过」；内置/在线规则的
			// 任务同样适用（用用户自己的账号跑通 = 对用户而言已验证）。置失败只记日志。
			if result.Status == model.StatusSuccess || result.Status == model.StatusAlready {
				if !task.Verified {
					if err := s.st.SetTaskVerified(task.ID, true); err != nil {
						slog.Warn("标记任务已验证失败", "task", task.ID, "err", err)
					}
				}
			}
		}
	} else {
		// 手动执行不推进计划、不写幂等键、不计入成功率。
		_ = s.st.FinishRun(task.ID, result.Status, result.Message, task.NextRunAt, task.ScheduleDay, 0)
	}
	// 执行结果顺带把站点验证状态标出来：用自己的账号跑通一次，
	// 这个站对用户来说就是“已验证”，不必再单独做一遍验证。
	switch result.Status {
	case model.StatusSuccess, model.StatusAlready:
		_ = sites.SetVerify(task.SiteID, sites.VerifyVerified, "")
	case model.StatusManual:
		_ = sites.SetVerify(task.SiteID, sites.VerifyBlocked, result.Message)
	}
	slog.Info("任务执行完成", "site", task.SiteID, "trigger", trigger, "status", result.Status)
}

// RunningIDs 返回当前正在执行的任务 ID，供"实时日志/执行控制台"展示。
//
// 取 running（定时 + 手动）与 busy（手动，刚点下还没进 runTask 的那几百微秒）的并集：
// busy 单独存在是因为 RunNow 先置位再起 goroutine，中间有个窗口 runTask 还没登记。
func (s *Scheduler) RunningIDs() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make(map[int64]bool, len(s.running)+len(s.busy))
	out := make([]int64, 0, len(s.running)+len(s.busy))
	for id := range s.running {
		seen[id] = true
		out = append(out, id)
	}
	for id := range s.busy {
		if !seen[id] {
			out = append(out, id)
		}
	}
	return out
}

// markRunning 登记"这个任务开始跑了"。用计数而不是布尔：
// 同一条任务理论上可能被手动+定时同时跑（RunNow 只挡手动对手动），
// 先结束的那条不能把仍在跑的那条的可见性一起抹掉。
func (s *Scheduler) markRunning(taskID int64) {
	s.mu.Lock()
	if s.running == nil {
		s.running = make(map[int64]int, 4)
	}
	s.running[taskID]++
	s.mu.Unlock()
}

// unmarkRunning 注销一条执行记录。
func (s *Scheduler) unmarkRunning(taskID int64) {
	s.mu.Lock()
	if s.running[taskID] > 1 {
		s.running[taskID]--
	} else {
		delete(s.running, taskID)
	}
	s.mu.Unlock()
}

// setStep 记下某任务当前步骤。由执行引擎在"发请求之前"回调，跑在热路径上：
// 只做一次加锁写，不做 IO、不打日志。
func (s *Scheduler) setStep(taskID int64, step string) {
	if step == "" {
		return
	}
	s.mu.Lock()
	if s.steps == nil {
		s.steps = make(map[int64]string, 4)
	}
	s.steps[taskID] = step
	s.mu.Unlock()
}

// clearStep 任务结束时擦掉进度记录。留下会变成"永远停在最后一步"的假象。
func (s *Scheduler) clearStep(taskID int64) {
	s.mu.Lock()
	delete(s.steps, taskID)
	s.mu.Unlock()
}

// CurrentSteps 返回 任务ID → 当前步骤名 的快照（每次调用都是副本）。
//
// 返回副本而不是直接给内部 map：调用方是 HTTP 处理器，持锁遍历会把所有
// 执行中的任务卡在写进度那一步。取不到的 id 就是"还没开始第一步"，调用方按空串处理。
func (s *Scheduler) CurrentSteps() map[int64]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int64]string, len(s.steps))
	for id, step := range s.steps {
		out[id] = step
	}
	return out
}

// SyncFromCloud 从 CookieCloud 拉一次数据，把匹配到的 Cookie 写回各任务。
// 返回更新了多少个任务。这是「同步」页手动按钮和定时任务共用的入口。
func (s *Scheduler) SyncFromCloud() (int, error) {
	server := s.st.GetSetting("cookiecloudServer", "")
	key := s.st.GetSetting("cookiecloudKey", "")
	pw := s.st.GetSetting("cookiecloudPassword", "")
	bl := s.st.GetSetting("cookiecloudBlacklist", "")

	cookies, err := cookiecloud.FetchAll(server, key, pw)
	if err != nil {
		return 0, err
	}
	tasks, err := s.st.ListTasks()
	if err != nil {
		return 0, err
	}
	updated := 0
	for _, t := range tasks {
		site, ok := s.reg.Get(t.SiteID)
		if !ok {
			continue
		}
		hosts := site.Info().AllowedHosts
		if len(hosts) == 0 {
			continue
		}
		host := hosts[0]
		if cookiecloud.InBlacklist(bl, host) {
			continue
		}
		ck := cookiecloud.Match(cookies, host)
		if ck == "" {
			continue
		}
		if t.Fields["cookie"] == ck {
			continue
		}
		enc := map[string]string{}
		for k, v := range t.Fields {
			enc[k] = v
		}
		enc["cookie"] = ck
		// 重新加密后写回
		stored := map[string]string{}
		for k, v := range enc {
			if e, err := s.key.Encrypt(t.ID, k, v); err == nil {
				stored[k] = e
			}
		}
		if err := s.st.UpdateTaskFields(t.ID, stored); err == nil {
			updated++
		}
	}
	_ = s.st.SetSetting("cookiecloudLastSync", fmt.Sprintf("%d", time.Now().Unix()))
	return updated, nil
}

// StartCloudSync 按设置里的周期自动同步。每小时检查一次是否到点。
func (s *Scheduler) StartCloudSync(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		time.Sleep(30 * time.Second)
		for {
			s.maybeSync()
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func (s *Scheduler) maybeSync() {
	cron := s.st.GetSetting("cookiecloudCron", "off")
	if cron == "off" || cron == "" {
		return
	}
	// 配置不完整（开关开着但地址/KEY 没填）：跳过同步且不写 lastSync，
	// 否则每小时失败一次、日志里刷屏。提醒每天最多一次 —— 这是用户要去设置页处理的事。
	if !cookiecloud.Configured(s.st.GetSetting("cookiecloudServer", ""), s.st.GetSetting("cookiecloudKey", "")) {
		if time.Since(s.cloudWarnAt) >= 24*time.Hour {
			s.cloudWarnAt = time.Now()
			slog.Warn(cookiecloud.ErrNotConfigured.Error())
		}
		return
	}
	var interval time.Duration
	switch cron {
	case "daily":
		interval = 24 * time.Hour
	case "weekly":
		interval = 7 * 24 * time.Hour
	default:
		return
	}
	last := int64(0)
	fmt.Sscanf(s.st.GetSetting("cookiecloudLastSync", "0"), "%d", &last)
	if time.Now().Unix()-last < int64(interval.Seconds()) {
		return
	}
	n, err := s.SyncFromCloud()
	if err != nil {
		slog.Warn("CookieCloud 自动同步失败", "err", err)
		return
	}
	slog.Info("CookieCloud 自动同步完成", "updated", n)
}

// cookieFromCloud 从 CookieCloud 取该站点域名的 Cookie。
// 取不到就返回空，任务会按原逻辑报"凭据为空"。
func (s *Scheduler) cookieFromCloud(site sites.Site) string {
	if s.st.GetSetting("cookiecloudEnabled", "false") != "true" {
		return ""
	}
	uuid := strings.TrimSpace(s.st.GetSetting("cookiecloudUuid", ""))
	pw := s.st.GetSetting("cookiecloudPassword", "")
	if uuid == "" || pw == "" {
		return ""
	}
	hosts := site.Info().AllowedHosts
	if len(hosts) == 0 {
		return ""
	}
	return cookiecloud.CookieFor(s.dataDir, uuid, pw, hosts[0])
}

func siteName(id string, site sites.Site) string {
	if site == nil {
		return id
	}
	return site.Info().Name
}

// notifyIfNeeded 把一个任务的结果记进待通知队列，20 秒后合并成一条消息发出去。
//
// 为什么是 20 秒：站点批量改版时一次会挂十几个任务，逐条推送既刷屏又容易被关掉；
// 合并成"有 N 个任务执行失败"反而更有用。去重与限流在 notify.Manager 里做。
func (s *Scheduler) notifyIfNeeded(name string, task *model.Task, res model.RunResult) {
	// 该不该推送由策略表决定：环境类（没装浏览器）不推 —— 每天一条"浏览器执行失败"
	// 既没信息量，又会让真正要处理的通知（凭据失效、需要人工）被淹掉；
	// 脚本类要推 —— 那是我们该修的，没人知道就会一直坏着。状态都仍是 failed，
	// 用户打开列表能看见。
	if !model.PolicyOf(res.Reason, res.EnvBlocked).Notify {
		return
	}
	kind := ""
	switch res.Status {
	case model.StatusFailed:
		kind = notify.EventFailed
	case model.StatusNotLogin:
		kind = notify.EventNotLogin
	case model.StatusManual:
		kind = notify.EventManual
	case model.StatusCredUnreadable:
		kind = notify.EventCred
	}

	s.mu.Lock()
	if s.pendingNotify == nil {
		s.pendingNotify = map[string]notify.Event{}
	}
	key := ""
	if task != nil {
		key = notify.DedupKey(kind, task.ID)
	}
	if kind == "" {
		// 成功了：如果这条任务刚才在队列里挂着"失败"，改发一条"已恢复"。
		for k, e := range s.pendingNotify {
			if task != nil && e.TaskID == task.ID {
				delete(s.pendingNotify, k)
				s.pendingNotify[notify.DedupKey(notify.EventRecovered, task.ID)] = notify.Event{
					Kind: notify.EventRecovered, TaskID: task.ID, SiteName: name,
					TaskName: task.Name, Message: "已恢复正常",
				}
			}
		}
		s.mu.Unlock()
		return
	}
	taskName := name
	if task != nil && strings.TrimSpace(task.Name) != "" {
		taskName = task.Name
	}
	var tid int64
	if task != nil {
		tid = task.ID
	}
	s.pendingNotify[key] = notify.Event{
		Kind: kind, TaskID: tid, SiteName: name, TaskName: taskName, Message: res.Message,
	}
	s.mu.Unlock()

	s.flushLater()
}

// flushLater 保证同一批事件只起一个延迟协程。
func (s *Scheduler) flushLater() {
	s.mu.Lock()
	if s.flushPending {
		s.mu.Unlock()
		return
	}
	s.flushPending = true
	s.mu.Unlock()

	go func() {
		time.Sleep(20 * time.Second)
		s.mu.Lock()
		evs := make([]notify.Event, 0, len(s.pendingNotify))
		for _, e := range s.pendingNotify {
			evs = append(evs, e)
		}
		s.pendingNotify = map[string]notify.Event{}
		s.flushPending = false
		s.mu.Unlock()
		if len(evs) == 0 {
			return
		}
		if n := s.notifier.Dispatch(context.Background(), evs); n > 0 {
			slog.Info("已发送通知", "events", len(evs), "channels", n)
		}
	}()
}

func (s *Scheduler) decryptFields(task *model.Task) (map[string]string, error) {
	out := make(map[string]string, len(task.Fields))
	for k, v := range task.Fields {
		plain, err := s.key.Decrypt(task.ID, k, v)
		if err != nil {
			return nil, err
		}
		out[k] = plain
	}
	return out, nil
}

// persistUpdatedFields 把站点回传的新凭据写回 keyring。
//
// 语义（两条硬规则）：
//  1. **无条件写回**：即使 result 是 failed，只要 UpdatedFields 非空就写 ——
//     refresh 是副作用，新 token 一旦产生就必须落盘，否则下次还拿旧 token。
//  2. **只写回回传的 key**：把 UpdatedFields 逐个 Encrypt 后合并进 task.Fields（密文），
//     再整体 UpdateTaskFields。绝不覆盖站点没回传的其它字段。
func (s *Scheduler) persistUpdatedFields(task *model.Task, updated map[string]string) {
	if len(updated) == 0 {
		return
	}
	// task.Fields 是密文；合并前先复制，避免改到共享 map。
	merged := make(map[string]string, len(task.Fields)+len(updated))
	for k, v := range task.Fields {
		merged[k] = v
	}
	for k, plain := range updated {
		enc, err := s.key.Encrypt(task.ID, k, plain)
		if err != nil {
			slog.Error("凭据回写加密失败", "task", task.ID, "field", k, "err", err)
			continue
		}
		merged[k] = enc
	}
	if err := s.st.UpdateTaskFields(task.ID, merged); err != nil {
		slog.Error("凭据回写失败", "task", task.ID, "err", err)
	}
	// 同步内存里的 task.Fields，避免后续同一次调度循环里又用旧密文
	task.Fields = merged
}

// NextRunAt 计算下一次执行时刻：窗口起点 + 窗口内随机偏移。
// 锚点是“日期”而非“上次执行时刻”，所以不会像 last_run+N 那样累积漂移。
// 连续失败多少天就自动暂停任务。3 天足够区分"偶发故障"和"这条已经废了"。
const autoPauseAfterDays = 3

// countsAsTaskFailure 判断这次失败要不要计入"连续失败天数"（进而可能自动暂停任务）。
//
// 判据 = 真的失败了 && 不是"本机环境没准备好"。
// 环境类失败（没装浏览器、能力没开、内存不足、启动失败）是**用户环境**的问题，
// 不是这条任务或这个站点的问题：修好环境它自然就成了。算成失败的话，
// 三个晚上之后任务会被自动停用，用户装完浏览器回来还得手动重新启用 ——
// 而这条任务从头到尾没做错任何事。
//
// 抽成函数而不是在调用点写两个条件：这条口径散在"重试/暂停/推送"三处，
// 写成一处才不会有哪一处漏掉（三处的判据必须完全一致）。
func countsAsTaskFailure(r model.RunResult) bool {
	return isFailure(r.Status) && model.PolicyOf(r.Reason, r.EnvBlocked).CountFailure
}

// isFailure 判断这次结果是否算一次失败（用于连续失败计数）。
func isFailure(s string) bool {
	switch s {
	case model.StatusFailed, model.StatusNotLogin, model.StatusManual, model.StatusCredUnreadable:
		return true
	}
	return false
}

// retryDelay 第 N 次重试等多久：10 / 25 / 40 分钟。
// 递增是刻意的——站点临时故障往往几分钟就好，越往后越可能是真的坏了。
func retryDelay(attempt int) time.Duration {
	mins := []int{10, 25, 40}
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(mins) {
		attempt = len(mins) - 1
	}
	return time.Duration(mins[attempt]) * time.Minute
}

// retryLimit 每类任务一天最多重试几次。
// 签到类给 3 次：一次临时 502 就断掉连签，代价太大；其它任务 1 次足矣。
func retryLimit(kind string) int {
	if kind == model.TypeCheckin {
		return 3
	}
	return 1
}

// retryable 判断这次失败值不值得重试。
// 「未匹配到预期结果」= 页面能打开但没看到成功字样，基本是站点改版，
// 重试一万次也一样，所以不占用重试名额，直接进入"等明天/等规则更新"。
func retryable(r model.RunResult) bool {
	if r.Status != model.StatusFailed {
		return false
	}
	// 该不该重试由 model.PolicyOf 按错误码决定（环境类/脚本类不重试，超时只重试一次）。
	// 调度器里不写任何 reason 字面量：新增一类错误只改 model 的策略表。
	if !model.PolicyOf(r.Reason, r.EnvBlocked).Retryable {
		return false
	}
	if strings.Contains(r.Message, "未匹配到预期结果") {
		return false
	}
	return true
}

// retryLimitFor 取这次失败实际允许的重试次数：
// 任务类型给出基准（签到 3 次、其它 1 次），策略表可以往下压（MaxAttempt>0 时）。
// 只压不抬是刻意的 —— 策略表是用来"少折腾"的，不该让某类错误比任务类型本身更激进。
func retryLimitFor(kind string, r model.RunResult) int {
	limit := retryLimit(kind)
	if p := model.PolicyOf(r.Reason, r.EnvBlocked); p.MaxAttempt > 0 && p.MaxAttempt < limit {
		limit = p.MaxAttempt
	}
	return limit
}

// shortReason 给重试提示留一个短原因，太长的原文会撑破状态列。
func shortReason(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return "失败"
	}
	if i := strings.IndexAny(msg, "：:"); i > 0 && i < 30 {
		return msg[:i]
	}
	r := []rune(msg)
	if len(r) > 14 {
		return string(r[:14]) + "…"
	}
	return msg
}

// inWindow 判断某个时刻是否落在任务的执行时段内（支持跨零点）。
func inWindow(ws, we string, at time.Time) bool {
	sH, sM := parseHM(ws, 3, 0)
	eH, eM := parseHM(we, 5, 0)
	s, e := sH*60+sM, eH*60+eM
	cur := at.Hour()*60 + at.Minute()
	if s == e {
		return true
	}
	if s < e {
		return cur >= s && cur < e
	}
	return cur >= s || cur < e
}

// NextRunAt 算出下一次该跑的时间。
//
// ranToday 是"这个任务今天已经跑过几次"。必须传进来：否则窗口内的任务
// 会在当天最后一次运行后继续被安排到窗口末尾（实测某个一天一次的任务在
// 21:55–22:00 之间连跑了 5 次），签到类任务因此重复请求站点、把连续成功天数也刷虚高。
func NextRunAt(ws, we string, from time.Time, runsPerDay int, ranToday int) (int64, string) {
	loc := from.Location()
	sH, sM := parseHM(ws, 3, 0)
	eH, eM := parseHM(we, 5, 0)
	startMin := sH*60 + sM
	endMin := eH*60 + eM
	if endMin <= startMin {
		endMin = startMin + 120
	}
	base := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	nowMin := from.Hour()*60 + from.Minute()

	day := base
	alreadyDone := runsPerDay > 0 && ranToday >= runsPerDay
	switch {
	case alreadyDone:
		// 今天的次数已经跑完：直接排到明天的完整窗口，不再在今天反复触发
		startMin = sH*60 + sM
		day = base.AddDate(0, 0, 1)
	case nowMin < startMin:
		// 今天窗口还没到
	case nowMin < endMin:
		// 还在窗口内：从当前时刻起算剩余窗口
		startMin = nowMin
	default:
		day = base.AddDate(0, 0, 1)
	}
	span := endMin - startMin
	if span <= 0 {
		span = 1
	}
	if runsPerDay <= 1 {
		offset := rand.Intn(span)
		at := day.Add(time.Duration(startMin+offset) * time.Minute)
		return at.Unix(), at.Format("2006-01-02")
	}
	// 一天 N 次：把窗口切成 N 段，在每段里各随机取一个时刻，取下一个未来点。
	seg := span / runsPerDay
	if seg < 1 {
		seg = 1
	}
	for i := 0; i < runsPerDay; i++ {
		lo := startMin + i*seg
		hi := lo + seg
		if i == runsPerDay-1 {
			hi = endMin
		}
		if hi <= lo {
			hi = lo + 1
		}
		m := lo + rand.Intn(hi-lo)
		if day.Equal(base) && m <= nowMin {
			continue
		}
		at := day.Add(time.Duration(m) * time.Minute)
		return at.Unix(), at.Format("2006-01-02")
	}
	// 今天的点都过了，安排到明天第一段
	tomorrow := base.AddDate(0, 0, 1)
	m := startMin + rand.Intn(seg)
	at := tomorrow.Add(time.Duration(m) * time.Minute)
	return at.Unix(), at.Format("2006-01-02")
}

func parseHM(s string, dh, dm int) (int, int) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return dh, dm
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return dh, dm
	}
	return h, m
}
