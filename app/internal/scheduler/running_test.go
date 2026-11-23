package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"renwutong/internal/crypto"
	"renwutong/internal/model"
	"renwutong/internal/sites"
	"renwutong/internal/store"
)

// fakeSite 是一个"会卡住"的站点：进入 Run 后先上报一步进度，然后等测试放行。
// 用它把"执行中"这个瞬间拉长到可以被断言。
type fakeSite struct {
	id      string
	step    string
	started chan struct{}
	release chan struct{}
}

func (f *fakeSite) Info() model.SiteInfo {
	return model.SiteInfo{ID: f.id, Name: "假站点", Category: model.CatOther,
		Kind: "rule", AllowedHosts: []string{f.id}}
}

func (f *fakeSite) Fields() []model.FormField { return nil }

func (f *fakeSite) Run(ctx context.Context, _ map[string]string) (model.RunResult, error) {
	// 规则引擎在发请求前就是这么上报的，假站点走同一个入口
	sites.ReportProgress(ctx, f.step)
	f.started <- struct{}{}
	<-f.release
	return model.RunResult{Status: model.StatusSuccess, Message: "执行成功"}, nil
}

func newTestScheduler(t *testing.T, site sites.Site) (*Scheduler, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	key, err := crypto.LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("加载密钥失败: %v", err)
	}
	reg := sites.NewRegistry()
	reg.Register(site)
	return New(st, reg, key, dir), st
}

func mustTask(t *testing.T, st *store.Store, siteID string) *model.Task {
	t.Helper()
	id, err := st.CreateTask(siteID, "", "default", model.TypeCheckin, "",
		1, false, "daily", "00:00", "23:59", map[string]string{}, 0, "")
	if err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	task, err := st.GetTask(id)
	if err != nil || task == nil {
		t.Fatalf("读任务失败: %v", err)
	}
	return task
}

// makeDue 把任务排到"已到点"。新建任务 next_run_at=0，而 ClaimDue 只捞
// next_run_at>0 的行（0 表示"还没排过"），所以 tick 测试必须显式排一次。
func makeDue(t *testing.T, st *store.Store, taskID int64) {
	t.Helper()
	if err := st.FinishRun(taskID, "", "", time.Now().Add(-time.Minute).Unix(), "", 0); err != nil {
		t.Fatalf("设置下次执行时间失败: %v", err)
	}
}

// waitFor 轮询直到条件成立或超时，避免用固定 sleep 造成假绿/假红。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func containsID(ids []int64, id int64) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

// 手动执行：执行中 RunningIDs 有它、CurrentSteps 有步骤；结束后两者都清空。
func TestRunNowVisibleWhileRunning(t *testing.T) {
	fs := &fakeSite{id: "fake", step: "打开签到页", started: make(chan struct{}, 1), release: make(chan struct{})}
	sched, st := newTestScheduler(t, fs)
	task := mustTask(t, st, fs.id)

	if err := sched.RunNow(task.ID); err != nil {
		t.Fatalf("RunNow 失败: %v", err)
	}
	<-fs.started

	if !containsID(sched.RunningIDs(), task.ID) {
		t.Fatalf("执行中 RunningIDs 应包含任务 %d，实际 %v", task.ID, sched.RunningIDs())
	}
	if got := sched.CurrentSteps()[task.ID]; got != "打开签到页" {
		t.Fatalf("执行中 CurrentSteps 应为「打开签到页」，实际 %q", got)
	}

	close(fs.release)
	waitFor(t, "手动执行结束后 RunningIDs 清空", func() bool { return len(sched.RunningIDs()) == 0 })
	if steps := sched.CurrentSteps(); len(steps) != 0 {
		t.Fatalf("结束后 CurrentSteps 应清空，实际 %v", steps)
	}
}

// 定时执行（tick 调度）：以前 busy 只在 RunNow 里置位，凌晨自动跑时 /api/live 看不到；
// 现在走同一个 runTask 登记点，因此同样可见、同样会被清干净。
func TestTickRunVisibleWhileRunning(t *testing.T) {
	fs := &fakeSite{id: "fake", step: "提交签到", started: make(chan struct{}, 1), release: make(chan struct{})}
	sched, st := newTestScheduler(t, fs)
	task := mustTask(t, st, fs.id)
	makeDue(t, st, task.ID)

	sched.tick(context.Background())
	select {
	case <-fs.started:
	case <-time.After(3 * time.Second):
		t.Fatal("tick 没有把任务跑起来（可能是 next_run_at 没到点）")
	}

	if !containsID(sched.RunningIDs(), task.ID) {
		t.Fatalf("定时执行中 RunningIDs 应包含任务 %d，实际 %v", task.ID, sched.RunningIDs())
	}
	if got := sched.CurrentSteps()[task.ID]; got != "提交签到" {
		t.Fatalf("定时执行中 CurrentSteps 应为「提交签到」，实际 %q", got)
	}

	close(fs.release)
	waitFor(t, "定时执行结束后 RunningIDs 清空", func() bool { return len(sched.RunningIDs()) == 0 })
	if steps := sched.CurrentSteps(); len(steps) != 0 {
		t.Fatalf("结束后 CurrentSteps 应清空，实际 %v", steps)
	}
}

// 定时任务的可见性不能改变 RunNow 的"别重复点"语义：
// busy 仍只由 RunNow 自己维护，tick 起的任务不会让 RunNow 被拒。
func TestTickDoesNotTouchBusy(t *testing.T) {
	fs := &fakeSite{id: "fake", step: "打开签到页", started: make(chan struct{}, 1), release: make(chan struct{})}
	sched, st := newTestScheduler(t, fs)
	task := mustTask(t, st, fs.id)
	makeDue(t, st, task.ID)

	sched.tick(context.Background())
	<-fs.started

	sched.mu.Lock()
	busy := sched.busy[task.ID]
	sched.mu.Unlock()
	visible := containsID(sched.RunningIDs(), task.ID)

	// 先放行并等它彻底结束，再断言：否则测试退出时 t.Cleanup 关库，
	// 还在写的 goroutine 会刷出 "database is closed" 的假错误日志。
	close(fs.release)
	waitFor(t, "执行结束", func() bool { return len(sched.RunningIDs()) == 0 })

	if busy {
		t.Fatal("tick 不应写 busy：那是 RunNow 的排队语义，混用会改变手动执行的拒绝行为")
	}
	if !visible {
		t.Fatal("但必须出现在 RunningIDs 里（可见性）")
	}
}
