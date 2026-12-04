package store

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"renwutong/internal/model"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

type Store struct {
	db *sql.DB
	// path 是库文件路径，只在升级前做一致性快照时用到。
	path string
}

// Migrate 把旧库安全复制成新库：VACUUM INTO 生成一致性快照
// （直接 rename 会把 WAL 里未 checkpoint 的事务一起丢掉，而且原文件没了就回不去）。
// 成功后校验新库能读出任务数，再由调用方决定是否把旧库改名留作回滚副本。
func Migrate(oldPath, newPath string) (int, error) {
	if _, err := os.Stat(newPath); err == nil {
		return 0, nil // 新库已存在，不用迁移
	}
	src, err := sql.Open("sqlite", oldPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO ?", newPath); err != nil {
		_ = os.Remove(newPath)
		return 0, err
	}

	dst, err := sql.Open("sqlite", newPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer dst.Close()
	var n int
	if err := dst.QueryRow("SELECT COUNT(*) FROM tasks").Scan(&n); err != nil {
		_ = os.Remove(newPath)
		return 0, err
	}
	return n, nil
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	// 骨架阶段单写连接，避免并发写锁；读少且快，够用。
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		return nil, err
	}
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// ExecRaw 供需要在 store 之外执行 DDL 的调用方使用（目前只有唯一索引的容错创建）。
func (s *Store) ExecRaw(query string) (sql.Result, error) { return s.db.Exec(query) }

// TaskBindingConflicts 列出会撞上 uq_task_site_acct_key 的重复组。
//
// 只用于「建唯一索引失败」时定位问题，不参与任何业务逻辑，也就没有行数以外的语义。
// 每项形如 site_id=hdhome task_key=keepalive count=2 —— 刻意不打印 account_fp：
// 它是派生出来的账号身份值，日志里没必要出现，site_id + task_key + 条数足够人工定位。
func (s *Store) TaskBindingConflicts(limit int) ([]string, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT site_id, task_key, COUNT(*) c FROM tasks
		WHERE task_key <> '' GROUP BY site_id, account_fp, task_key
		HAVING c > 1 ORDER BY c DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var siteID, taskKey string
		var c int
		if err := rows.Scan(&siteID, &taskKey, &c); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("site_id=%s task_key=%s count=%d", siteID, taskKey, c))
	}
	return out, rows.Err()
}

func (s *Store) migrate() error {
	if _, err := s.db.Exec(schemaSQL); err != nil {
		return fmt.Errorf("初始化表结构: %w", err)
	}
	// schema_version 单调自增，只增列不删列。
	var v int
	_ = s.db.QueryRow("PRAGMA user_version").Scan(&v)
	if v < 1 {
		if _, err := s.db.Exec("PRAGMA user_version = 1"); err != nil {
			return err
		}
	}
	// v2：多账号（任务名）、每日次数、模拟登录。ADD COLUMN 重复执行会报错，忽略即可。
	for _, ddl := range []string{
		"ALTER TABLE tasks ADD COLUMN name TEXT DEFAULT ''",
		"ALTER TABLE tasks ADD COLUMN runs_per_day INTEGER DEFAULT 1",
		"ALTER TABLE tasks ADD COLUMN simulate_login INTEGER DEFAULT 0",
	} {
		_, _ = s.db.Exec(ddl)
	}
	// 去掉"一个站点只能建一个任务"的唯一约束，改普通索引，支持同站点多账号
	_, _ = s.db.Exec("DROP INDEX IF EXISTS idx_task_site")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_task_site ON tasks(site_id)")
	if v < 2 {
		_, _ = s.db.Exec("PRAGMA user_version = 2")
	}

	// v4：连续失败计数。ADD COLUMN 重复执行会报错，忽略即可。
	for _, ddl := range []string{
		"ALTER TABLE tasks ADD COLUMN fail_days INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE tasks ADD COLUMN last_fail_day TEXT NOT NULL DEFAULT ''",
		// 执行记录上的奖励文案。老库补列后历史行一律是空串（"没抽到"），
		// 前端据此不显示奖励行 —— 绝不回填成 0，那会被看成"这次奖励是 0"。
		"ALTER TABLE runs ADD COLUMN reward TEXT NOT NULL DEFAULT ''",
	} {
		_, _ = s.db.Exec(ddl)
	}

	// v3：多任务。升级顺序必须是「先备份 → 再改结构 → 最后交给调用方回填」，
	// 因为 ALTER TABLE 加列不可回退，而 account_fp 的回填需要 master key，
	// store 层拿不到（keyring 在 cmd/main.go 才加载）。
	if v < 3 && v >= 1 && s.path != "" {
		bak := s.path + ".bak-v2"
		_ = os.Remove(bak)
		if _, err := s.db.Exec("VACUUM INTO ?", bak); err != nil {
			slog.Warn("升级前生成数据库快照失败，继续升级", "err", err)
		} else {
			slog.Info("升级前已生成数据库快照", "path", bak)
		}
	}
	for _, ddl := range []string{
		"ALTER TABLE tasks ADD COLUMN task_key TEXT NOT NULL DEFAULT 'default'",
		"ALTER TABLE tasks ADD COLUMN task_kind TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE tasks ADD COLUMN account_fp TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE tasks ADD COLUMN rule_state TEXT NOT NULL DEFAULT ''",
	} {
		_, _ = s.db.Exec(ddl)
	}
	// 唯一索引刻意不在这里建：要等 account_fp 回填完再建，否则同站多账号的
	// 老数据会在启动时撞索引。建索引放在 cmd/main.go 的回填之后，失败只 Warn。
	if v < 3 {
		_, _ = s.db.Exec("PRAGMA user_version = 3")
	}

	// v4：AI 生成任务（P0.1「对话式接入 + 真实入库」）。
	// source 标任务来源（''=历史/手动，user_ai=AI 会话确认入库）；
	// verified 标「已验证」（accept 试跑成功或首次定时执行成功时置真）。
	// ADD COLUMN 重复执行会报错，忽略即可 —— 与上面各段的模式一致。
	for _, ddl := range []string{
		"ALTER TABLE tasks ADD COLUMN source TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE tasks ADD COLUMN verified INTEGER NOT NULL DEFAULT 0",
	} {
		_, _ = s.db.Exec(ddl)
	}
	if v < 4 {
		_, _ = s.db.Exec("PRAGMA user_version = 4")
	}
	return nil
}

func now() int64 { return time.Now().Unix() }

func encodeFields(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func decodeFields(s string) map[string]string {
	out := map[string]string{}
	if s == "" {
		return out
	}
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// execer 让同一段 SQL 既能在 *sql.DB 上跑，也能在 *sql.Tx 上跑。
// 批量建任务必须整批在一个事务里（中途失败不能留下"有任务行没凭据"的半成品），
// 而 db 只开了 1 个写连接，事务里再走 s.db 会自锁，所以只能显式传 tx。
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// CreateTask 新建任务。taskKey/accountFP 是多任务与判重用的标识，
// 老调用方（导入）传 "default" 与空串即可。
func (s *Store) CreateTask(siteID, name, taskKey, taskKind, accountFP string,
	runsPerDay int, simulate bool, cronExpr, ws, we string,
	fields map[string]string, nextRunAt int64, scheduleDay string) (int64, error) {
	return createTask(s.db, siteID, name, taskKey, taskKind, accountFP,
		runsPerDay, simulate, cronExpr, ws, we, fields, nextRunAt, scheduleDay)
}

// CreateTaskTx 同 CreateTask，但在调用方给的事务里执行。
func (s *Store) CreateTaskTx(tx *sql.Tx, siteID, name, taskKey, taskKind, accountFP string,
	runsPerDay int, simulate bool, cronExpr, ws, we string,
	fields map[string]string, nextRunAt int64, scheduleDay string) (int64, error) {
	return createTask(tx, siteID, name, taskKey, taskKind, accountFP,
		runsPerDay, simulate, cronExpr, ws, we, fields, nextRunAt, scheduleDay)
}

func createTask(e execer, siteID, name, taskKey, taskKind, accountFP string,
	runsPerDay int, simulate bool, cronExpr, ws, we string,
	fields map[string]string, nextRunAt int64, scheduleDay string) (int64, error) {
	enc := encodeFields(fields)
	t := now()
	sim := 0
	if simulate {
		sim = 1
	}
	if runsPerDay <= 0 {
		runsPerDay = 1
	}
	if taskKey == "" {
		taskKey = "default"
	}
	res, err := e.Exec(`INSERT INTO tasks
		(site_id, name, runs_per_day, simulate_login, cron_expr, window_start, window_end, fields_enc,
		 enabled, state, next_run_at, schedule_day, created_at, updated_at, task_key, task_kind, account_fp)
		VALUES (?,?,?,?,?,?,?,?,1,'idle',?,?,?,?,?,?,?)`,
		siteID, name, runsPerDay, sim, cronExpr, ws, we, enc, nextRunAt, scheduleDay, t, t,
		taskKey, taskKind, accountFP)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

const taskCols = `id, site_id, name, runs_per_day, simulate_login, cron_expr, window_start, window_end,
	fields_enc, enabled, state, next_run_at, schedule_day, last_status, last_message, last_run_at,
	success_days, fail_days, last_fail_day, attempt, created_at, updated_at,
	task_key, task_kind, account_fp, rule_state, source, verified`

func scanTask(sc interface {
	Scan(dest ...any) error
}) (*model.Task, error) {
	var t model.Task
	var enabled, simulate, verified int
	var fieldsEnc string
	err := sc.Scan(&t.ID, &t.SiteID, &t.Name, &t.RunsPerDay, &simulate, &t.CronExpr,
		&t.WindowStart, &t.WindowEnd, &fieldsEnc,
		&enabled, &t.State, &t.NextRunAt, &t.ScheduleDay, &t.LastStatus, &t.LastMessage,
		&t.LastRunAt, &t.SuccessDays, &t.FailDays, &t.LastFailDay, &t.Attempt,
		&t.CreatedAt, &t.UpdatedAt,
		&t.TaskKey, &t.TaskKind, &t.AccountFP, &t.RuleState, &t.Source, &verified)
	if err != nil {
		return nil, err
	}
	t.Enabled = enabled == 1
	t.SimulateLogin = simulate == 1
	t.Verified = verified == 1
	if t.RunsPerDay <= 0 {
		t.RunsPerDay = 1
	}
	if t.TaskKey == "" {
		t.TaskKey = "default"
	}
	t.Fields = decodeFields(fieldsEnc)
	return &t, nil
}

func (s *Store) ListTasks() ([]*model.Task, error) {
	rows, err := s.db.Query("SELECT " + taskCols + " FROM tasks ORDER BY created_at DESC, id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

func (s *Store) GetTask(id int64) (*model.Task, error) {
	row := s.db.QueryRow("SELECT "+taskCols+" FROM tasks WHERE id = ?", id)
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

func (s *Store) UpdateTaskFields(id int64, fields map[string]string) error {
	return updateTaskFields(s.db, id, fields)
}

// UpdateTaskFieldsTx 同 UpdateTaskFields，但在调用方给的事务里执行。
func (s *Store) UpdateTaskFieldsTx(tx *sql.Tx, id int64, fields map[string]string) error {
	return updateTaskFields(tx, id, fields)
}

func updateTaskFields(e execer, id int64, fields map[string]string) error {
	_, err := e.Exec("UPDATE tasks SET fields_enc=?, updated_at=? WHERE id=?", encodeFields(fields), now(), id)
	return err
}

// SetTaskSource 写任务来源标记。仅 AI 会话 accept 入库建任务时调用（source=user_ai），
// 历史与手动创建的任务保持缺省空串（读方按 builtin 处理），不回填历史数据。
func (s *Store) SetTaskSource(id int64, source string) error {
	_, err := s.db.Exec("UPDATE tasks SET source=?, updated_at=? WHERE id=?", source, now(), id)
	return err
}

// SetTaskVerified 置/清「已验证」位。两个调用点：AI accept 入库试跑成功时、
// 调度器首次定时执行 success/already 时。失败只由调用方记日志（标记位不阻塞主流程）。
func (s *Store) SetTaskVerified(id int64, verified bool) error {
	v := 0
	if verified {
		v = 1
	}
	_, err := s.db.Exec("UPDATE tasks SET verified=?, updated_at=? WHERE id=?", v, now(), id)
	return err
}

// SetTaskIdentity 一次写入任务绑定与账号指纹。回填与改绑共用它。
func (s *Store) SetTaskIdentity(id int64, taskKey, taskKind, accountFP string) error {
	if taskKey == "" {
		taskKey = "default"
	}
	_, err := s.db.Exec(`UPDATE tasks SET task_key=?, task_kind=?, account_fp=?, updated_at=? WHERE id=?`,
		taskKey, taskKind, accountFP, now(), id)
	return err
}

// SetTaskBinding 只改"绑定"两列（task_key / task_kind），其余列一个字节都不碰。
// 专供站点规则从单任务升级成 tasks[] 时的运行时改绑用：用户设置
// （enabled / 时段 / 次数 / 凭据）必须原样保留，连 updated_at 也不动，
// 否则"用户没改过任何东西"这条验收就说不清了。
func (s *Store) SetTaskBinding(id int64, taskKey, taskKind string) error {
	if taskKey == "" {
		taskKey = "default"
	}
	_, err := s.db.Exec("UPDATE tasks SET task_key=?, task_kind=? WHERE id=?", taskKey, taskKind, id)
	return err
}

// SetTaskKind 只刷新 type 的冗余缓存（规则热加载后同步徽标）。
func (s *Store) SetTaskKind(id int64, kind string) error {
	_, err := s.db.Exec("UPDATE tasks SET task_kind=? WHERE id=?", kind, id)
	return err
}

// SetTaskAccountFP 只更新账号指纹（改凭据后重算）。
func (s *Store) SetTaskAccountFP(id int64, fp string) error {
	_, err := s.db.Exec("UPDATE tasks SET account_fp=?, updated_at=? WHERE id=?", fp, now(), id)
	return err
}

// SetTaskRuleState 记录"规则已下架"的冗余标记。运行时判定不依赖它，
// 保留接口是为了将来需要离线统计时不改表结构。
func (s *Store) SetTaskRuleState(id int64, state string) error {
	_, err := s.db.Exec("UPDATE tasks SET rule_state=? WHERE id=?", state, id)
	return err
}

// MergeKeepaliveTasks 把历史遗留的「保活」任务并进「模拟登录」。
//
// 从 v2.0.28 起规则里不再声明 keepalive 任务：两者动作完全一样（带 Cookie 访问一次
// 站点），差别只在判不判登录态，留两条会让同一个账号在列表里出现两行一样的结果。
//
// 两种情形分别处理：
//   - 同一账号（site_id + account_fp）两条都有 → 删 keepalive，保留 login；
//   - 只有 keepalive → 把它的 key 改成 login。
//
// 唯一索引 (site_id, account_fp, task_key) 保证改 key 不会撞车：
// 有 login 的那些行已经在第一步被删掉了。函数天然幂等，每次启动跑一遍也无副作用。
func (s *Store) MergeKeepaliveTasks() (int, error) {
	now := now()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	res1, err := tx.Exec(`DELETE FROM tasks WHERE task_key='keepalive' AND EXISTS (
		SELECT 1 FROM tasks t2 WHERE t2.site_id=tasks.site_id
		  AND t2.account_fp=tasks.account_fp AND t2.task_key='login')`)
	if err != nil {
		return 0, err
	}
	del, _ := res1.RowsAffected()

	res2, err := tx.Exec(`UPDATE tasks SET task_key='login', task_kind='login', updated_at=?
		WHERE task_key='keepalive'`, now)
	if err != nil {
		return 0, err
	}
	upd, _ := res2.RowsAffected()

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(del + upd), nil
}

// RecordFailDay 记录"这个任务今天失败了一次"，返回连续失败天数。
// 同一天失败多次（含重试）只算一天，否则一天就能把阈值刷满。
func (s *Store) RecordFailDay(taskID int64, day string) (int, error) {
	if _, err := s.db.Exec(`UPDATE tasks SET
		fail_days = CASE WHEN last_fail_day=? THEN fail_days ELSE fail_days+1 END,
		last_fail_day = ?, updated_at = ? WHERE id=?`, day, day, now(), taskID); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRow(`SELECT fail_days FROM tasks WHERE id=?`, taskID).Scan(&n)
	return n, err
}

// ResetFailDays 成功一次就把连续失败清零。
func (s *Store) ResetFailDays(taskID int64) error {
	_, err := s.db.Exec(`UPDATE tasks SET fail_days=0, last_fail_day='' WHERE id=? AND fail_days<>0`, taskID)
	return err
}

// RunsToday 返回某个任务今天已经执行过几次（本地时区 0 点起算）。
// 调度用它判断"今天的额度是不是已经用完"，避免窗口末尾反复触发。
func (s *Store) RunsToday(taskID int64) int {
	loc := time.Now().Location()
	y, m, d := time.Now().In(loc).Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, loc).Unix()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE task_id=? AND started_at>=?`,
		taskID, start).Scan(&n)
	return n
}

// LatestSuccessRewards 每个任务最近一次成功执行拿到的奖励。
// 列表行要显示「这条今天得了什么」，但任务表里没有这个字段——
// 用查询期聚合，不加列、不写回，避免又多一个"什么时候清"的状态。
func (s *Store) LatestSuccessRewards() map[int64]string {
	out := map[int64]string{}
	// 只看最近 24 小时：签到这类「本次获得」是当天的产出，
	// 不能拿上周的旧奖励一直显示。海胆今天签到接口报错、没抽到奖励，
	// 若不加时间窗，它会把历史某天的余额当成今天的收益挂在列表和首页上。
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	// 取「最近一次成功执行」的 reward，空也算 —— 不能跳过空值去捞历史：
	// 海胆今天签到接口报错、抽不到奖励，跳过空值就会把它某天抓到的余额一直挂着。
	rows, err := s.db.Query(`SELECT task_id, reward FROM runs
		WHERE status IN ('success','already') AND started_at >= ?
		ORDER BY started_at DESC`, cutoff)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var rw string
		if err := rows.Scan(&id, &rw); err != nil {
			continue
		}
		if _, ok := out[id]; !ok {
			out[id] = rw
		}
	}
	return out
}

// SuccessRunsToday 返回某任务今天成功的执行次数（含刚写进去的这一条）。
// 「连续成功天数」要按"天"算，不能按"次"算：同一个任务一天跑两次成功
// 不应该 +2。之前就是这么加的，加上窗口末尾重复调度，12 天里有一半是假的。
func (s *Store) SuccessRunsToday(taskID int64) int {
	loc := time.Now().Location()
	y, m, d := time.Now().In(loc).Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, loc).Unix()
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE task_id=? AND started_at>=?
		AND status IN ('success','already')`, taskID, start).Scan(&n)
	return n
}

// RecomputeSuccessDays 把 success_days 重算为"真正成功过的天数"。
// 用执行记录算，属于可重复的幂等操作；历史数据被重复调度污染过，只能用这个方式纠正。
func (s *Store) RecomputeSuccessDays() (int, error) {
	res, err := s.db.Exec(`UPDATE tasks SET success_days = (
		SELECT COUNT(DISTINCT date(started_at, 'unixepoch', 'localtime'))
		FROM runs WHERE runs.task_id = tasks.id AND runs.status IN ('success','already'))`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// CountTaskBinding 统计同站点同账号同任务类型的任务数（判重用）。
// excludeID>0 时排除该任务自身（改凭据场景）。
func (s *Store) CountTaskBinding(siteID, accountFP, taskKey string, excludeID int64) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks
		WHERE site_id=? AND account_fp=? AND task_key=? AND id<>?`,
		siteID, accountFP, taskKey, excludeID).Scan(&n)
	return n, err
}

// WithTx 把一组写操作包进一个事务。fn 返回错误即回滚。
func (s *Store) WithTx(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// UpdateTaskMeta 更新任务可配置项并重算下次执行时间。
func (s *Store) UpdateTaskMeta(id int64, name string, runs int, simulate bool, ws, we string, nextRunAt int64, day string) error {
	return updateTaskMeta(s.db, id, name, runs, simulate, ws, we, nextRunAt, day)
}

// UpdateTaskMetaTx 同 UpdateTaskMeta，但在调用方给的事务里执行。
func (s *Store) UpdateTaskMetaTx(tx *sql.Tx, id int64, name string, runs int, simulate bool, ws, we string, nextRunAt int64, day string) error {
	return updateTaskMeta(tx, id, name, runs, simulate, ws, we, nextRunAt, day)
}

func updateTaskMeta(e execer, id int64, name string, runs int, simulate bool, ws, we string, nextRunAt int64, day string) error {
	sim := 0
	if simulate {
		sim = 1
	}
	_, err := e.Exec(`UPDATE tasks SET name=?, runs_per_day=?, simulate_login=?, window_start=?,
		window_end=?, next_run_at=?, schedule_day=?, updated_at=? WHERE id=?`,
		name, runs, sim, ws, we, nextRunAt, day, now(), id)
	return err
}

// SetAttempt 记录自动重试次数，避免失败后无限重试。
func (s *Store) SetAttempt(id int64, n int) error {
	_, err := s.db.Exec("UPDATE tasks SET attempt=? WHERE id=?", n, id)
	return err
}

func (s *Store) SetTaskEnabled(id int64, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	_, err := s.db.Exec("UPDATE tasks SET enabled=?, state='idle', lease_expire_at=0, updated_at=? WHERE id=?", v, now(), id)
	return err
}

func (s *Store) DeleteTask(id int64) error {
	return deleteTask(s.db, id)
}

// DeleteTaskTx 同 DeleteTask，但在调用方给的事务里执行。
// 编辑弹层一次可能删掉多条任务（取消勾选），必须与新增/改规则同生共死。
func (s *Store) DeleteTaskTx(tx *sql.Tx, id int64) error {
	return deleteTask(tx, id)
}

func deleteTask(e execer, id int64) error {
	// 先删子表再删父表：run_results 没有外键约束，靠代码保证一致性。
	// 漏删会留下永远清不掉的孤儿行（C9 清理按 runs.started_at 反查）。
	if _, err := e.Exec("DELETE FROM run_results WHERE task_id=?", id); err != nil {
		return err
	}
	if _, err := e.Exec("DELETE FROM runs WHERE task_id=?", id); err != nil {
		return err
	}
	_, err := e.Exec("DELETE FROM tasks WHERE id=?", id)
	return err
}

// ClaimDue 抢占到期任务：租约式领取，避免双实例并发执行。
func (s *Store) ClaimDue(limit int) ([]*model.Task, error) {
	t := now()
	rows, err := s.db.Query(`SELECT `+taskCols+` FROM tasks
		WHERE enabled=1 AND next_run_at>0 AND next_run_at<=? AND lease_expire_at<=?
		ORDER BY next_run_at ASC LIMIT ?`, t, t, limit)
	if err != nil {
		return nil, err
	}
	var candidates []*model.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, task)
	}
	rows.Close()

	var claimed []*model.Task
	for _, task := range candidates {
		res, err := s.db.Exec(`UPDATE tasks SET lease_expire_at=?, state='running'
			WHERE id=? AND lease_expire_at<=?`, t+300, task.ID, t)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 1 {
			claimed = append(claimed, task)
		}
	}
	return claimed, nil
}

// FinishRun 落执行结果并推进下一次执行时间。
func (s *Store) FinishRun(taskID int64, status, message string, nextRunAt int64, scheduleDay string, successInc int) error {
	return finishRun(s.db, taskID, status, message, nextRunAt, scheduleDay, successInc)
}

// FinishRunTx 同 FinishRun，但在调用方给的事务里执行。
func (s *Store) FinishRunTx(tx *sql.Tx, taskID int64, status, message string, nextRunAt int64, scheduleDay string, successInc int) error {
	return finishRun(tx, taskID, status, message, nextRunAt, scheduleDay, successInc)
}

func finishRun(e execer, taskID int64, status, message string, nextRunAt int64, scheduleDay string, successInc int) error {
	_, err := e.Exec(`UPDATE tasks SET state='idle', lease_expire_at=0,
		last_status=?, last_message=?, last_run_at=?, next_run_at=?, schedule_day=?,
		success_days = success_days + ?, updated_at=?
		WHERE id=?`, status, message, now(), nextRunAt, scheduleDay, successInc, now(), taskID)
	return err
}

// InsertRun 写一条执行记录，并把自增 ID 回填到 r.ID（run_results 要用）。
func (s *Store) InsertRun(r *model.Run) error {
	res, err := s.db.Exec(`INSERT INTO runs (task_id, site_id, trigger, status, message, detail, started_at, duration_ms, reward)
		VALUES (?,?,?,?,?,?,?,?,?)`, r.TaskID, r.SiteID, r.Trigger, r.Status, r.Message, r.Detail, r.StartedAt, r.DurationMS, r.Reward)
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil {
		r.ID = id
	}
	return nil
}

// InsertRunResults 批量落一次执行的结果明细。
// 空值项直接跳过 —— 抽不到就"不写这个键"，绝不写 0 或空串，
// 否则趋势会显示成"掉了 12"，比不显示更糟。
func (s *Store) InsertRunResults(runID, taskID int64, siteID string, vals []model.ResultValue) error {
	if len(vals) == 0 {
		return nil
	}
	t := now()
	return s.WithTx(func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(`INSERT INTO run_results
			(run_id, task_id, site_id, key, value_num, value_text, raw, created_at)
			VALUES (?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, v := range vals {
			if v.Key == "" {
				continue
			}
			if !v.HasNum && v.Text == "" {
				continue
			}
			var num any
			if v.HasNum {
				num = v.Num
			}
			if _, err := stmt.Exec(runID, taskID, siteID, v.Key, num, v.Text, v.Raw, t); err != nil {
				return err
			}
		}
		return nil
	})
}

// LatestSuccessResults 取该任务最近一次"有结果的成功执行"。
// 返回 (runID, startedAt, values)；没有则 runID=0。
func (s *Store) LatestSuccessResults(taskID int64) (int64, int64, []model.ResultValue, error) {
	var runID, startedAt int64
	err := s.db.QueryRow(`SELECT rr.run_id, r.started_at
		FROM run_results rr JOIN runs r ON r.id = rr.run_id
		WHERE rr.task_id=?
		  AND rr.run_id = (
		    SELECT MAX(rr2.run_id) FROM run_results rr2 JOIN runs r2 ON r2.id = rr2.run_id
		    WHERE rr2.task_id=? AND r2.status IN ('success','already'))
		LIMIT 1`, taskID, taskID).Scan(&runID, &startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil, nil
	}
	if err != nil {
		return 0, 0, nil, err
	}
	vals, err := s.resultsOfRun(runID)
	return runID, startedAt, vals, err
}

func (s *Store) resultsOfRun(runID int64) ([]model.ResultValue, error) {
	rows, err := s.db.Query(`SELECT key, value_num, value_text, raw FROM run_results
		WHERE run_id=? ORDER BY id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.ResultValue, 0, 8)
	for rows.Next() {
		var v model.ResultValue
		var num sql.NullFloat64
		if err := rows.Scan(&v.Key, &num, &v.Text, &v.Raw); err != nil {
			return nil, err
		}
		if num.Valid {
			v.Num, v.HasNum = num.Float64, true
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// PrevSuccessResults 取"各字段最近一次成功执行"的值，且严格早于 excludeRunID。
// 用窗口函数一次扫完：每个 key 各取一行，天然排除本次。
func (s *Store) PrevSuccessResults(taskID, excludeRunID int64) (int64, int64, []model.ResultValue, error) {
	if excludeRunID <= 0 {
		return 0, 0, nil, nil
	}
	rows, err := s.db.Query(`WITH succ AS (
		SELECT rr.key, rr.value_num, rr.value_text, rr.raw, rr.run_id, r.started_at,
		       ROW_NUMBER() OVER (PARTITION BY rr.key ORDER BY rr.run_id DESC) AS rn
		FROM run_results rr JOIN runs r ON r.id = rr.run_id
		WHERE rr.task_id = ?1 AND r.status IN ('success','already') AND rr.run_id < ?2
	)
	SELECT key, value_num, value_text, raw, run_id, started_at FROM succ WHERE rn = 1`, taskID, excludeRunID)
	if err != nil {
		return 0, 0, nil, err
	}
	defer rows.Close()
	out := make([]model.ResultValue, 0, 8)
	var runID, startedAt int64
	for rows.Next() {
		var v model.ResultValue
		var num sql.NullFloat64
		var rid, at int64
		if err := rows.Scan(&v.Key, &num, &v.Text, &v.Raw, &rid, &at); err != nil {
			return 0, 0, nil, err
		}
		if num.Valid {
			v.Num, v.HasNum = num.Float64, true
		}
		if rid > runID {
			runID, startedAt = rid, at
		}
		out = append(out, v)
	}
	return runID, startedAt, out, rows.Err()
}

// PrimaryResults 一次批量取出每个任务主数值候选（最近一次有结果的成功执行）。
// /api/tasks 每条都要算 primary，逐条查会变成 N+1；41 条任务 15 秒轮询一次，
// 所以这里只做一次查询，由调用方按各任务的 primary key 挑一个。
func (s *Store) PrimaryResults() (map[int64]map[string]model.ResultValue, error) {
	rows, err := s.db.Query(`SELECT rr.task_id, rr.key, rr.value_num, rr.value_text, rr.raw
		FROM run_results rr
		JOIN (SELECT task_id, MAX(run_id) run_id FROM run_results GROUP BY task_id) m
		  ON m.run_id = rr.run_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[string]model.ResultValue{}
	for rows.Next() {
		var taskID int64
		var v model.ResultValue
		var num sql.NullFloat64
		if err := rows.Scan(&taskID, &v.Key, &num, &v.Text, &v.Raw); err != nil {
			return nil, err
		}
		if num.Valid {
			v.Num, v.HasNum = num.Float64, true
		}
		if out[taskID] == nil {
			out[taskID] = map[string]model.ResultValue{}
		}
		out[taskID][v.Key] = v
	}
	return out, rows.Err()
}

// TaskStats 返回每个任务的成功/失败累计次数，供任务列表直接展示。
func (s *Store) TaskStats() (map[int64][2]int, error) {
	rows, err := s.db.Query(`SELECT task_id,
		SUM(CASE WHEN status IN ('success','already') THEN 1 ELSE 0 END),
		SUM(CASE WHEN status IN ('failed','not_login','manual','cred_unreadable') THEN 1 ELSE 0 END)
		FROM runs GROUP BY task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][2]int{}
	for rows.Next() {
		var id int64
		var ok, bad sql.NullInt64
		if err := rows.Scan(&id, &ok, &bad); err == nil {
			out[id] = [2]int{int(ok.Int64), int(bad.Int64)}
		}
	}
	return out, nil
}

// Heatmap 按天汇总成功/失败次数，用于执行热力图。
func (s *Store) Heatmap(days int) ([]map[string]any, error) {
	if days <= 0 {
		days = 60
	}
	cutoff := time.Now().AddDate(0, 0, -days).Unix()
	rows, err := s.db.Query(`SELECT date(started_at,'unixepoch','localtime') d,
		SUM(CASE WHEN status IN ('success','already') THEN 1 ELSE 0 END),
		SUM(CASE WHEN status IN ('failed','not_login','manual','cred_unreadable') THEN 1 ELSE 0 END)
		FROM runs WHERE started_at >= ? GROUP BY d ORDER BY d`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var d string
		var ok, bad sql.NullInt64
		if err := rows.Scan(&d, &ok, &bad); err == nil {
			out = append(out, map[string]any{"date": d, "ok": ok.Int64, "bad": bad.Int64})
		}
	}
	return out, nil
}

// SiteLastRuns 返回每个站点最近一次执行的状态与消息。
// 用于升级到「验证状态」版本时回填，避免老用户看到“全部待验证”。
func (s *Store) SiteLastRuns() (map[string][2]string, error) {
	rows, err := s.db.Query(`SELECT r.site_id, r.status, IFNULL(r.message,'')
		FROM runs r
		JOIN (SELECT site_id, MAX(started_at) mx FROM runs GROUP BY site_id) m
		  ON m.site_id = r.site_id AND m.mx = r.started_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][2]string{}
	for rows.Next() {
		var id, st, msg string
		if err := rows.Scan(&id, &st, &msg); err == nil {
			out[id] = [2]string{st, msg}
		}
	}
	return out, nil
}

func (s *Store) ListRuns(limit int) ([]*model.Run, error) {
	rows, err := s.db.Query(`SELECT id, task_id, site_id, trigger, status, message, detail, started_at, duration_ms, reward
		FROM runs ORDER BY started_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Run
	for rows.Next() {
		var r model.Run
		if err := rows.Scan(&r.ID, &r.TaskID, &r.SiteID, &r.Trigger, &r.Status, &r.Message, &r.Detail, &r.StartedAt, &r.DurationMS, &r.Reward); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, nil
}

func (s *Store) ListRunsByTask(taskID int64, limit int) ([]*model.Run, error) {
	rows, err := s.db.Query(`SELECT id, task_id, site_id, trigger, status, message, detail, started_at, duration_ms, reward
		FROM runs WHERE task_id=? ORDER BY started_at DESC LIMIT ?`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Run
	for rows.Next() {
		var r model.Run
		if err := rows.Scan(&r.ID, &r.TaskID, &r.SiteID, &r.Trigger, &r.Status, &r.Message, &r.Detail, &r.StartedAt, &r.DurationMS, &r.Reward); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, nil
}

// DigestStats 取某个时间点之后的执行概况，供每日汇总通知使用。
// 只统计执行记录（runs），不掺任务表的当前状态：日报要说的是"昨天发生了什么"。
func (s *Store) DigestStats(since int64, topN int) (total, success, failed int, sites []string, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN status IN ('success','already') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status IN ('failed','not_login','manual','cred_unreadable') THEN 1 ELSE 0 END),0)
		FROM runs WHERE started_at >= ?`, since).Scan(&total, &success, &failed)
	if err != nil {
		return
	}
	rows, err2 := s.db.Query(`SELECT site_id, COUNT(*) c FROM runs
		WHERE started_at >= ? AND status IN ('failed','not_login','manual','cred_unreadable')
		GROUP BY site_id ORDER BY c DESC LIMIT ?`, since, topN)
	if err2 != nil {
		err = err2
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var c int
		if rows.Scan(&id, &c) == nil {
			sites = append(sites, fmt.Sprintf("%s（%d 次）", id, c))
		}
	}
	return
}

// TodayStats 今日统计。凭据不可解不计入失败，避免掩盖密钥问题。
func (s *Store) TodayStats() (total, success, failed, pending int, err error) {
	start := time.Now().Truncate(24 * time.Hour)
	loc := time.Now().Location()
	y, m, d := time.Now().In(loc).Date()
	start = time.Date(y, m, d, 0, 0, 0, 0, loc)
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM runs WHERE started_at>=? GROUP BY status`, start.Unix())
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var c int
		if err := rows.Scan(&st, &c); err != nil {
			return 0, 0, 0, 0, err
		}
		switch st {
		case model.StatusSuccess, model.StatusAlready:
			success += c
		case model.StatusFailed, model.StatusNotLogin, model.StatusManual:
			failed += c
		case model.StatusPendingConfirm, model.StatusMissed:
			pending += c
		}
		total += c
	}
	return
}

func (s *Store) GetSetting(key, def string) string {
	var v string
	if err := s.db.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&v); err != nil {
		return def
	}
	return v
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// PurgeOldRuns 删除超过保留天数的执行记录，避免日志把盘写满。
// 先删子表 run_results 再删父表 runs，否则孤儿行永远清不掉。
func (s *Store) PurgeOldRuns(days int) (int64, error) {
	if days <= 0 {
		days = 30
	}
	cutoff := time.Now().AddDate(0, 0, -days).Unix()
	if _, err := s.db.Exec(`DELETE FROM run_results WHERE run_id IN
		(SELECT id FROM runs WHERE started_at < ?)`, cutoff); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`DELETE FROM runs WHERE started_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// VacuumInto 生成在线一致性快照（不要用 cp，WAL 未 checkpoint 时会丢事务）。
func (s *Store) VacuumInto(path string) error {
	_ = os.Remove(path)
	_, err := s.db.Exec(`VACUUM INTO ?`, path)
	return err
}

// RewardRun 是收益趋势的原始行：只挑真正抽到奖励的成功执行。
type RewardRun struct {
	TaskID    int64
	SiteID    string
	Reward    string
	StartedAt int64
}

// RewardRunsSince 返回 since 之后所有「成功且有奖励」的执行。
// 只取这几列（不查 detail），30 天也就几千行，聚合放上层做（那里能拿到站点名）。
func (s *Store) RewardRunsSince(since int64) ([]RewardRun, error) {
	// 排除登录类任务：它们的 reward 是「账号余额」（cyanbug 四千多万），
	// 不是当日收益。tasks.task_kind 是落地在库里的任务类型，可以精确区分。
	rows, err := s.db.Query(`SELECT r.task_id, r.site_id, r.reward, r.started_at FROM runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE r.status IN ('success','already') AND r.reward <> ''
		  AND r.started_at >= ? AND COALESCE(t.task_kind, '') <> 'login'
		ORDER BY r.started_at`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RewardRun, 0, 1024)
	for rows.Next() {
		var r RewardRun
		if err := rows.Scan(&r.TaskID, &r.SiteID, &r.Reward, &r.StartedAt); err != nil {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
