package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"renwutong/internal/model"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestMigrateFreshToV3(t *testing.T) {
	s := newTestStore(t)
	var v int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	// v4（AI 任务 source/verified 列）随 v3 一起执行；新库永远升到最新版本。
	if v != 4 {
		t.Fatalf("新库的 user_version 应为 4，实际 %d", v)
	}
	// 四个新列必须真实存在（ALTER 在 schema 之后执行）
	for _, col := range []string{"task_key", "task_kind", "account_fp", "rule_state"} {
		if !columnExists(t, s, col) {
			t.Fatalf("tasks 缺少列 %s", col)
		}
	}
	// v4 的两个新列同样必须存在。
	for _, col := range []string{"source", "verified"} {
		if !columnExists(t, s, col) {
			t.Fatalf("tasks 缺少列 %s", col)
		}
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='run_results'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("run_results 表没建出来")
	}
}

func columnExists(t *testing.T, s *Store, name string) bool {
	t.Helper()
	rows, err := s.db.Query("PRAGMA table_info(tasks)")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var cn, ct string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &cn, &ct, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if cn == name {
			return true
		}
	}
	return false
}

func TestTaskMultiColumnRoundTrip(t *testing.T) {
	s := newTestStore(t)
	id, err := s.CreateTask("demo", "主号", "reward", model.TypeReward, "abcdef0123456789",
		2, false, "daily", "05:00", "07:00", map[string]string{}, 0, "")
	if err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	got, err := s.GetTask(id)
	if err != nil || got == nil {
		t.Fatalf("读任务失败: %v", err)
	}
	if got.TaskKey != "reward" || got.TaskKind != model.TypeReward || got.AccountFP != "abcdef0123456789" {
		t.Fatalf("新列没读回来: %+v", got)
	}
	// ListTasks 与 ClaimDue 走同一个 scanTask，列顺序错了这里会直接报错
	if list, err := s.ListTasks(); err != nil || len(list) != 1 {
		t.Fatalf("ListTasks 失败: %v / %d", err, len(list))
	}
}

func TestRunResultsLifecycle(t *testing.T) {
	s := newTestStore(t)
	id, err := s.CreateTask("demo", "主号", "checkin", model.TypeCheckin, "fp1",
		1, false, "daily", "03:00", "05:00", map[string]string{}, 0, "")
	if err != nil {
		t.Fatal(err)
	}

	// 第一次成功：streak=9，points 抽不到（ok=false，不写行）
	r1 := &model.Run{TaskID: id, SiteID: "demo", Trigger: "schedule", Status: model.StatusSuccess, StartedAt: 1000}
	if err := s.InsertRun(r1); err != nil {
		t.Fatal(err)
	}
	if r1.ID == 0 {
		t.Fatal("InsertRun 应回填自增 ID")
	}
	vals := []model.ResultValue{
		{Key: "streak", Num: 9, HasNum: true, Text: "9", Raw: "9"},
		{Key: "points", Text: "", HasNum: false}, // 空值项必须被跳过
	}
	if err := s.InsertRunResults(r1.ID, id, "demo", vals); err != nil {
		t.Fatal(err)
	}
	var cnt int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM run_results WHERE run_id=?", r1.ID).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatalf("空值项应被跳过，实际写入 %d 行", cnt)
	}

	// 第二次成功：streak=12，另加一个有数值 0 的字段（0 必须能落库且与"没抽到"区分开）
	r2 := &model.Run{TaskID: id, SiteID: "demo", Trigger: "schedule", Status: model.StatusSuccess, StartedAt: 2000}
	if err := s.InsertRun(r2); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertRunResults(r2.ID, id, "demo", []model.ResultValue{
		{Key: "streak", Num: 12, HasNum: true, Text: "12", Raw: "12"},
		{Key: "bonus", Num: 0, HasNum: true, Text: "0", Raw: "0"},
	}); err != nil {
		t.Fatal(err)
	}

	// 一次失败执行：不能影响"最近一次成功"
	r3 := &model.Run{TaskID: id, SiteID: "demo", Trigger: "schedule", Status: model.StatusFailed, StartedAt: 3000}
	if err := s.InsertRun(r3); err != nil {
		t.Fatal(err)
	}

	runID, at, latest, err := s.LatestSuccessResults(id)
	if err != nil {
		t.Fatal(err)
	}
	if runID != r2.ID || at != 2000 {
		t.Fatalf("最近一次成功应是 run %d，实际 %d/%d", r2.ID, runID, at)
	}
	got := map[string]model.ResultValue{}
	for _, v := range latest {
		got[v.Key] = v
	}
	if got["streak"].Num != 12 || !got["streak"].HasNum {
		t.Fatalf("streak 期望 12，实际 %+v", got["streak"])
	}
	if v, ok := got["bonus"]; !ok || !v.HasNum || v.Num != 0 {
		t.Fatalf("抽到的 0 必须落库且 hasNum=true，实际 %+v", v)
	}

	prevRunID, _, prev, err := s.PrevSuccessResults(id, runID)
	if err != nil {
		t.Fatal(err)
	}
	if prevRunID != r1.ID {
		t.Fatalf("上一次成功应是 run %d，实际 %d", r1.ID, prevRunID)
	}
	prevMap := map[string]model.ResultValue{}
	for _, v := range prev {
		prevMap[v.Key] = v
	}
	if prevMap["streak"].Num != 9 {
		t.Fatalf("上次 streak 期望 9，实际 %+v", prevMap["streak"])
	}
	if _, ok := prevMap["points"]; ok {
		t.Fatal("没抽到的字段不该留下任何行")
	}

	pri, err := s.PrimaryResults()
	if err != nil {
		t.Fatal(err)
	}
	if pri[id]["streak"].Num != 12 {
		t.Fatalf("主数值候选应取最近一次成功，实际 %+v", pri[id])
	}

	// 删任务必须把结果明细一起删掉，否则孤儿行永远清不掉
	if err := s.DeleteTask(id); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("SELECT COUNT(*) FROM run_results WHERE task_id=?", id).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("删任务后 run_results 应清空，实际 %d 行", cnt)
	}
}

func TestPurgeOldRunsCleansResults(t *testing.T) {
	s := newTestStore(t)
	id, err := s.CreateTask("demo", "主号", "default", "", "", 1, false, "daily", "03:00", "05:00",
		map[string]string{}, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	old := &model.Run{TaskID: id, SiteID: "demo", Status: model.StatusSuccess, StartedAt: 1}
	if err := s.InsertRun(old); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertRunResults(old.ID, id, "demo", []model.ResultValue{
		{Key: "streak", Num: 1, HasNum: true, Text: "1", Raw: "1"},
	}); err != nil {
		t.Fatal(err)
	}
	n, err := s.PurgeOldRuns(1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("应清掉 1 条旧记录，实际 %d", n)
	}
	var cnt int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM run_results WHERE task_id=?", id).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("清理日志时子表应同步缩减，实际 %d 行", cnt)
	}
}

// 老数据里可能有"同站点两条任务、指纹都为空"，唯一索引建不上不能把程序搞挂。
func TestUniqueIndexCanFailSafely(t *testing.T) {
	s := newTestStore(t)
	for i := 0; i < 2; i++ {
		if _, err := s.CreateTask("nocred", "账号", "default", "", "",
			1, false, "daily", "03:00", "05:00", map[string]string{}, 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	// 有了重复数据，建唯一索引必然失败 —— 这里只要求"失败不 panic、不中断"
	if _, err := s.ExecRaw(`CREATE UNIQUE INDEX IF NOT EXISTS uq_task_site_acct_key
		ON tasks(site_id, account_fp, task_key) WHERE task_key <> ''`); err == nil {
		t.Fatal("重复的 (site_id, account_fp, task_key) 应导致建索引失败")
	}
	// 服务层查重仍然生效
	n, err := s.CountTaskBinding("nocred", "", "default", 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("服务层查重应数到 2 条，实际 %d", n)
	}
}

func TestWithTxRollsBack(t *testing.T) {
	s := newTestStore(t)
	boom := errors.New("boom")
	err := s.WithTx(func(tx *sql.Tx) error {
		if _, e := s.CreateTaskTx(tx, "demo", "x", "default", "", "", 1, false, "daily",
			"03:00", "05:00", map[string]string{}, 0, ""); e != nil {
			return e
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("fn 返回错误时 WithTx 应原样返回，实际 %v", err)
	}
	list, _ := s.ListTasks()
	if len(list) != 0 {
		t.Fatalf("回滚后不该留下数据，实际 %d 条", len(list))
	}
}

// 奖励文案要能原样往返（含空串）。这条 SQL 的列/参数有 9 个，
// 顺序写错不会编译报错，只会在运行时把 detail 写到 reward 上 —— 所以必须测往返。
func TestRunRewardRoundTrip(t *testing.T) {
	s := newTestStore(t)
	id, err := s.CreateTask("demo", "主号", "checkin", model.TypeCheckin, "fp1",
		1, false, "daily", "03:00", "05:00", map[string]string{}, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	got := &model.Run{TaskID: id, SiteID: "demo", Trigger: "schedule", Status: model.StatusSuccess,
		Message: "执行成功", Detail: "细节", StartedAt: 1000, Reward: "九零币 21"}
	if err := s.InsertRun(got); err != nil {
		t.Fatal(err)
	}
	// 没抽到奖励时落空串，读回来也必须是空串（不是 "0"、不是 "null"）
	empty := &model.Run{TaskID: id, SiteID: "demo", Trigger: "schedule", Status: model.StatusAlready,
		Message: "今日已完成", StartedAt: 2000}
	if err := s.InsertRun(empty); err != nil {
		t.Fatal(err)
	}

	assertReward := func(r *model.Run, wantReward, wantDetail string) {
		if r.Reward != wantReward {
			t.Fatalf("reward 往返错误：得到 %q，期望 %q", r.Reward, wantReward)
		}
		if r.Detail != wantDetail {
			t.Fatalf("detail 被串列：得到 %q，期望 %q", r.Detail, wantDetail)
		}
	}

	all, err := s.ListRuns(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("应有 2 条执行记录，实际 %d", len(all))
	}
	assertReward(all[0], "", "")         // 最新的那条：already，无奖励
	assertReward(all[1], "九零币 21", "细节") // 较早的那条

	byTask, err := s.ListRunsByTask(id, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(byTask) != 2 {
		t.Fatalf("按任务查应有 2 条，实际 %d", len(byTask))
	}
	assertReward(byTask[1], "九零币 21", "细节")
}
