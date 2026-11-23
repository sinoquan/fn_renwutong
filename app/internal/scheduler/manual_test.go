package scheduler

import (
	"context"
	"testing"

	"renwutong/internal/model"
	"renwutong/internal/notify"
)

// 线上真实问题：命中「人机验证 / Cloudflare」的老规则返回 StatusManual 但没带 reason
// → 走 defaultRunPolicy（CountFailure=true）→ fail_days 每天 +1 → 第三天自动停用。
// 修法：sites.RunTask 边界统一补 `manual_required`，策略表显式声明"不计失败、要推送"。
//
// 这条测试钉住三件事：fail_days 不涨、任务仍启用、通知进队列。
func TestManualRequiredDoesNotCountFailure(t *testing.T) {
	site := &fixedResultSite{id: "manual-site", res: model.RunResult{
		Status:  model.StatusManual,
		Message: "任务页要求人机验证（滑块或验证码），纯请求过不去",
	}}
	sched, st := newTestScheduler(t, site)
	task := mustTask(t, st, site.id)

	// 预置 flushPending，避免 20 秒延迟协程在库关闭后触发假错误
	sched.mu.Lock()
	sched.pendingNotify = map[string]notify.Event{}
	sched.flushPending = true
	sched.mu.Unlock()

	sched.runTask(context.Background(), task, "schedule")

	got, err := st.GetTask(task.ID)
	if err != nil || got == nil {
		t.Fatalf("读回任务失败: %v", err)
	}
	if got.FailDays != 0 {
		t.Fatalf("manual 不该计入失败天数（否则三天后自动停用），实际 fail_days=%d", got.FailDays)
	}
	if !got.Enabled {
		t.Fatal("manual 不该把任务停用")
	}
	if got.LastStatus != model.StatusManual {
		t.Fatalf("状态应保持 manual，实际 %q", got.LastStatus)
	}

	sched.mu.Lock()
	defer sched.mu.Unlock()
	var manualEvents int
	for _, e := range sched.pendingNotify {
		if e.Kind == notify.EventManual {
			manualEvents++
		}
	}
	if manualEvents != 1 {
		t.Fatalf("应进 1 条「需要人工处理」通知（不推用户就永远不知道要去点一下），实际 %d 条：%+v",
			manualEvents, sched.pendingNotify)
	}
}
