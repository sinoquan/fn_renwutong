package scheduler

import (
	"encoding/json"
	"sync"
	"testing"

	"renwutong/internal/model"
)

// accountLockKey：workbuddy 用 token 里的 uid 做锁 key；非 workbuddy 返回空（不加锁）。
func TestAccountLockKey(t *testing.T) {
	tok, _ := json.Marshal(map[string]string{"uid": "u123"})
	if got := accountLockKey("workbuddy", map[string]string{"token": string(tok)}); got != "workbuddy:u123" {
		t.Fatalf("workbuddy 应返回 workbuddy:u123，实际 %q", got)
	}
	if got := accountLockKey("other-site", map[string]string{"token": string(tok)}); got != "" {
		t.Fatalf("非 workbuddy 应返回空，实际 %q", got)
	}
	// token 缺 uid → 退回整个 token 串
	if got := accountLockKey("workbuddy", map[string]string{"token": `{"no_uid":true}`}); got != "workbuddy:{\"no_uid\":true}" {
		t.Fatalf("缺 uid 应退回 token 串，实际 %q", got)
	}
	if got := accountLockKey("workbuddy", map[string]string{}); got != "" {
		t.Fatalf("无 token 应返回空，实际 %q", got)
	}
}

// lockAccount 幂等：同一 key 返回同一把锁。
func TestLockAccountIdempotent(t *testing.T) {
	s := &Scheduler{accountLocks: map[string]*sync.Mutex{}}
	a := s.lockAccount("k1")
	b := s.lockAccount("k1")
	c := s.lockAccount("k2")
	if a != b {
		t.Fatal("同一 key 应返回同一把锁")
	}
	if a == c {
		t.Fatal("不同 key 应是不同锁")
	}
}

// persistUpdatedFields：无条件写回 + 只写回回传的 key。
func TestPersistUpdatedFields(t *testing.T) {
	sched, st := newTestScheduler(t, &fixedResultSite{id: "workbuddy"})
	task := mustTask(t, st, "workbuddy")
	// 先给任务塞一个加密字段
	enc, _ := sched.key.Encrypt(task.ID, "token", `{"accessToken":"old"}`)
	_ = st.UpdateTaskFields(task.ID, map[string]string{"token": enc})
	task.Fields = map[string]string{"token": enc}

	sched.persistUpdatedFields(task, map[string]string{"token": `{"accessToken":"new"}`})

	// 读回，解密确认已更新
	got, _ := st.GetTask(task.ID)
	plain, err := sched.key.Decrypt(task.ID, "token", got.Fields["token"])
	if err != nil || plain != `{"accessToken":"new"}` {
		t.Fatalf("写回后 token 应更新，实际 %q err=%v", plain, err)
	}
}

// persistUpdatedFields：空 UpdatedFields 不写。
func TestPersistUpdatedFieldsNoop(t *testing.T) {
	sched, st := newTestScheduler(t, &fixedResultSite{id: "workbuddy"})
	task := mustTask(t, st, "workbuddy")
	sched.persistUpdatedFields(task, nil)
	sched.persistUpdatedFields(task, map[string]string{})
	// 不应 panic，不应改任何东西
	if task.Fields == nil {
		t.Fatal("task.Fields 不应被清空")
	}
}

var _ = model.RunResult{}
