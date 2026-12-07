package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/notify"
	"renwutong/internal/store"
)

// 环境未就绪（没装浏览器等）不是任务失败：不重试、不计失败天数、不推送。
// 这三条判据散在不同代码路径，测试集中钉一遍，防止某一处被改回去。
func TestEnvBlockedIsNotTaskFailure(t *testing.T) {
	blocked := model.RunResult{
		Status: model.StatusFailed, Message: "没有找到 Chromium",
		Detail: "reason=browser_missing", EnvBlocked: true,
	}
	real := model.RunResult{Status: model.StatusFailed, Message: "站点返回 500"}

	// 1) 不重试
	if retryable(blocked) {
		t.Fatal("环境未就绪不该重试：重试只会再起一次注定失败的浏览器")
	}
	if !retryable(real) {
		t.Fatal("普通失败必须保留原有重试行为")
	}

	// 2) 不计入连续失败天数（否则 3 天后任务被自动暂停）
	if countsAsTaskFailure(blocked) {
		t.Fatal("环境未就绪不该计入失败天数，否则任务会被自动暂停")
	}
	if !countsAsTaskFailure(real) {
		t.Fatal("普通失败必须照旧计失败天数")
	}
	if countsAsTaskFailure(model.RunResult{Status: model.StatusSuccess}) {
		t.Fatal("成功不该计入失败天数")
	}
}

// 3) 不推送：既不进待发队列，也不起"20 秒后发送"的延迟协程。
// 用零值 Scheduler（只给 map）即可 —— notifyIfNeeded 这条路径只碰锁和内存。
func TestEnvBlockedDoesNotNotify(t *testing.T) {
	s := &Scheduler{pendingNotify: map[string]notify.Event{}}
	s.notifyIfNeeded("browser-site", &model.Task{ID: 7, Name: "主号"}, model.RunResult{
		Status: model.StatusFailed, Message: "没有找到 Chromium",
		Detail: "reason=browser_missing", EnvBlocked: true,
	})
	if len(s.pendingNotify) != 0 {
		t.Fatalf("环境未就绪不该进待发队列，实际 %v", s.pendingNotify)
	}
	s.mu.Lock()
	flushing := s.flushPending
	s.mu.Unlock()
	if flushing {
		t.Fatal("环境未就绪不该起延迟发送协程")
	}
}

// retryable 的其它分支不能被改坏：非 failed 一律不重试。
func TestRetryableOnlyForFailed(t *testing.T) {
	for _, st := range []string{
		model.StatusSuccess, model.StatusAlready, model.StatusNotLogin,
		model.StatusManual, model.StatusCredUnreadable, model.StatusRuleMissing,
	} {
		if retryable(model.RunResult{Status: st}) {
			t.Fatalf("状态 %q 不该重试", st)
		}
	}
	// 「未匹配到预期结果」= 站点可能改版，重试无意义（原行为）
	if retryable(model.RunResult{Status: model.StatusFailed, Message: "未匹配到预期结果，站点可能已改版"}) {
		t.Fatal("「未匹配到预期结果」不该占用重试名额")
	}
}

// 端到端：环境未就绪跑完一次 schedule 执行后，任务既不该被记失败日，也不该被自动暂停；
// 普通失败必须照旧记一天 —— 两侧都测，才证明这道闸门是"有条件的"，不是把暂停逻辑关掉了。
type fixedResultSite struct {
	id  string
	res model.RunResult
}

func (s *fixedResultSite) Info() model.SiteInfo {
	return model.SiteInfo{ID: s.id, Name: "固定结果站", Category: model.CatOther,
		Kind: "rule", AllowedHosts: []string{s.id}}
}

func (s *fixedResultSite) Fields() []model.FormField { return nil }

func (s *fixedResultSite) Run(_ context.Context, _ map[string]string) (model.RunResult, error) {
	return s.res, nil
}

func TestEnvBlockedDoesNotPauseTask(t *testing.T) {
	sched, st := newTestScheduler(t, &fixedResultSite{id: "nobrowser", res: model.RunResult{
		Status: model.StatusFailed, Message: "没有找到 Chromium",
		Detail: "reason=browser_missing", EnvBlocked: true,
	}})
	task := mustTask(t, st, "nobrowser")
	sched.runTask(context.Background(), task, "schedule")

	got, err := st.GetTask(task.ID)
	if err != nil || got == nil {
		t.Fatalf("读回任务失败: %v", err)
	}
	if got.FailDays != 0 {
		t.Fatalf("环境未就绪不该记失败日，实际 fail_days=%d", got.FailDays)
	}
	if !got.Enabled {
		t.Fatal("环境未就绪不该把任务自动暂停（装完浏览器还得手动启用，用户会以为任务丢了）")
	}
	if got.LastStatus != model.StatusFailed {
		t.Fatalf("状态仍应是 failed（用户要能在列表里看到并处理），实际 %q", got.LastStatus)
	}
}

func TestPlainFailureStillCountsFailDay(t *testing.T) {
	sched, st := newTestScheduler(t, &fixedResultSite{id: "broken", res: model.RunResult{
		Status: model.StatusFailed, Message: "站点返回 500",
	}})
	task := mustTask(t, st, "broken")
	// 把重试名额用光：失败日的口径是"当天重试都失败之后才记一天"，
	// 首次失败只会安排重试、不记失败日。这里测的是"记失败日"那段闸门，
	// 所以要构造"不再重试"的现场（attempt 达到上限）。
	if err := st.SetAttempt(task.ID, retryLimit(task.TaskKind)); err != nil {
		t.Fatalf("设置 attempt 失败: %v", err)
	}
	task, _ = st.GetTask(task.ID)
	sched.runTask(context.Background(), task, "schedule")

	got, err := st.GetTask(task.ID)
	if err != nil || got == nil {
		t.Fatalf("读回任务失败: %v", err)
	}
	if got.FailDays != 1 {
		t.Fatalf("普通失败必须照旧记一天，实际 fail_days=%d", got.FailDays)
	}
}

// 脚本类失败：不重试、不计失败日（一次脚本 bug 不该把走脚本的任务全部自动停用），
// 但**必须**进通知队列 —— 那是我们该修的，没人知道就会一直坏着。
func TestScriptFailureDoesNotPauseButNotifies(t *testing.T) {
	res := model.RunResult{
		Status: model.StatusFailed, Message: "选择器等待超时",
		Detail: "reason=script_step_failed", Reason: "script_step_failed",
	}

	if retryable(res) {
		t.Fatal("脚本类失败不该重试：重放同一个错误没有意义，正确动作是改脚本发版")
	}
	if countsAsTaskFailure(res) {
		t.Fatal("脚本类失败不该记失败日，否则一次脚本 bug 会停掉所有脚本任务")
	}

	// 通知闸门单独验：预置 flushPending=true 让 flushLater 直接返回，
	// 不起 20 秒延迟协程（否则协程会在测试结束、库已关闭后才跑）。
	sched, _ := newTestScheduler(t, &fixedResultSite{id: "x"})
	sched.mu.Lock()
	sched.pendingNotify = map[string]notify.Event{}
	sched.flushPending = true
	sched.mu.Unlock()

	sched.notifyIfNeeded("某站点", &model.Task{ID: 1, Name: "主号"}, res)
	sched.mu.Lock()
	n := len(sched.pendingNotify)
	sched.mu.Unlock()
	if n != 1 {
		t.Fatalf("脚本类失败必须进通知队列（我们该修），实际队列长度 %d", n)
	}
}

// 重试上限：基准按任务类型算（签到 3、其它 1），策略表只能往下压、不能抬。
func TestRetryLimitForPolicyOverride(t *testing.T) {
	timeout := model.RunResult{Status: model.StatusFailed, Reason: "sidecar_timeout"}
	if got := retryLimitFor(model.TypeCheckin, timeout); got != 1 {
		t.Fatalf("sidecar_timeout 应把签到的 3 次压到 1 次，实际 %d", got)
	}
	if got := retryLimitFor(model.TypeKeepalive, timeout); got != 1 {
		t.Fatalf("保活本来就 1 次，压完仍是 1，实际 %d", got)
	}
	plain := model.RunResult{Status: model.StatusFailed}
	if got := retryLimitFor(model.TypeCheckin, plain); got != 3 {
		t.Fatalf("未分类失败应保持签到 3 次，实际 %d", got)
	}
	if got := retryLimitFor(model.TypeKeepalive, plain); got != 1 {
		t.Fatalf("未分类失败保活仍是 1 次，实际 %d", got)
	}
}

// TestMaybeSyncSkipsWhenNotConfigured：CookieCloud 开关/周期都在，但地址或 KEY 为空时，
// maybeSync 跳过同步、不写 lastSync（否则会被当成已同步），且提醒每天最多一次。
func TestMaybeSyncSkipsWhenNotConfigured(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_ = st.SetSetting("cookiecloudCron", "daily")
	_ = st.SetSetting("cookiecloudEnabled", "true")
	_ = st.SetSetting("cookiecloudServer", "http://127.0.0.1:1/cc")
	// key 为空：fetch 一定不会发生，lastSync 不会被写
	s := &Scheduler{st: st, pendingNotify: map[string]notify.Event{}}
	s.maybeSync()
	if got := st.GetSetting("cookiecloudLastSync", ""); got != "" {
		t.Fatalf("配置不完整不应写 lastSync，got %q", got)
	}
	first := s.cloudWarnAt
	if first.IsZero() {
		t.Fatal("首次应记录提醒时间")
	}
	s.maybeSync()
	if !s.cloudWarnAt.Equal(first) {
		t.Fatal("24 小时内不应重复提醒")
	}
	s.cloudWarnAt = first.Add(-25 * time.Hour)
	s.maybeSync()
	// 不拿"新时间 ≠ 旧时间"判断：Windows 时钟粒度粗，两次 Now() 可能完全相同。
	if time.Since(s.cloudWarnAt) > time.Hour {
		t.Fatalf("超过 24 小时应再次刷新提醒时间，got %v", s.cloudWarnAt)
	}
}
