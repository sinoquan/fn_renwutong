package scheduler

import (
	"sync"
	"testing"
)

// 进度记录要能读、要能被擦干净、返回的必须是副本（改副本不能影响内部状态）。
func TestCurrentStepsSnapshot(t *testing.T) {
	s := &Scheduler{}

	if got := s.CurrentSteps(); len(got) != 0 {
		t.Fatalf("初始应为空，实际 %v", got)
	}

	s.setStep(7, "打开签到页")
	s.setStep(8, "提交签到")
	// 空步骤名不上报也不落库（规则里 step.name 可以省略）
	s.setStep(9, "")

	got := s.CurrentSteps()
	if len(got) != 2 || got[7] != "打开签到页" || got[8] != "提交签到" {
		t.Fatalf("快照内容不对：%v", got)
	}
	if _, has := got[9]; has {
		t.Fatalf("空步骤名不该产生记录，实际 %v", got)
	}

	// 返回的是副本：改它不能影响调度器内部状态
	got[7] = "被外部改掉了"
	delete(got, 8)
	if now := s.CurrentSteps(); now[7] != "打开签到页" || now[8] != "提交签到" {
		t.Fatalf("CurrentSteps 必须返回副本，实际 %v", now)
	}

	// 任务结束要擦干净：留着会让界面永远停在最后一步
	s.clearStep(7)
	if now := s.CurrentSteps(); len(now) != 1 || now[8] != "提交签到" {
		t.Fatalf("清理后应只剩任务 8，实际 %v", now)
	}
	s.clearStep(8)
	if now := s.CurrentSteps(); len(now) != 0 {
		t.Fatalf("全部清理后应为空，实际 %v", now)
	}
	// 清理不存在的 id 不能 panic
	s.clearStep(12345)
}

// 并发跑多个任务时，写进度和读快照不能有数据竞争（配合 go test -race 跑）。
func TestCurrentStepsConcurrent(t *testing.T) {
	s := &Scheduler{}
	var wg sync.WaitGroup
	for i := int64(1); i <= 8; i++ {
		id := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < 200; n++ {
				s.setStep(id, "打开签到页")
				s.setStep(id, "提交签到")
				s.clearStep(id)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := 0; n < 500; n++ {
			for _, step := range s.CurrentSteps() {
				if step == "" {
					t.Error("快照里出现了空步骤名")
					return
				}
			}
		}
	}()
	wg.Wait()
	if got := s.CurrentSteps(); len(got) != 0 {
		t.Fatalf("全部结束后应为空，实际 %v", got)
	}
}
