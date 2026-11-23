PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;
PRAGMA busy_timeout = 5000;
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS tasks (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  site_id         TEXT    NOT NULL,
  name            TEXT    NOT NULL DEFAULT '',
  runs_per_day    INTEGER NOT NULL DEFAULT 1,
  simulate_login  INTEGER NOT NULL DEFAULT 0,
  cron_expr       TEXT    NOT NULL DEFAULT '',
  window_start    TEXT    NOT NULL DEFAULT '03:00',
  window_end      TEXT    NOT NULL DEFAULT '05:00',
  fields_enc      TEXT    NOT NULL DEFAULT '',
  enabled         INTEGER NOT NULL DEFAULT 1,
  state           TEXT    NOT NULL DEFAULT 'idle',
  next_run_at     INTEGER NOT NULL DEFAULT 0,
  schedule_day    TEXT    NOT NULL DEFAULT '',
  lease_expire_at INTEGER NOT NULL DEFAULT 0,
  attempt         INTEGER NOT NULL DEFAULT 0,
  last_status     TEXT    NOT NULL DEFAULT '',
  last_message    TEXT    NOT NULL DEFAULT '',
  last_run_at     INTEGER NOT NULL DEFAULT 0,
  success_days    INTEGER NOT NULL DEFAULT 0,
  created_at      INTEGER NOT NULL DEFAULT 0,
  updated_at      INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_task_site ON tasks(site_id);
CREATE INDEX IF NOT EXISTS idx_task_due ON tasks(enabled, next_run_at);

CREATE TABLE IF NOT EXISTS runs (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id     INTEGER NOT NULL,
  site_id     TEXT    NOT NULL,
  trigger     TEXT    NOT NULL DEFAULT 'schedule',
  status      TEXT    NOT NULL DEFAULT '',
  message     TEXT    NOT NULL DEFAULT '',
  detail      TEXT    NOT NULL DEFAULT '',
  started_at  INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  -- 这次执行拿到的奖励文案（「九零币 21」）。抽不到就是空串，不写 0。
  reward      TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_runs_started ON runs(started_at DESC);
CREATE INDEX IF NOT EXISTS idx_runs_task ON runs(task_id, started_at DESC);

-- v3：一次执行里抽取到的结果明细。刻意不塞进 runs 的 JSON 列：
-- 差值查询要"同任务同字段最近两次成功值"，索引一条 SQL 就能出，
-- JSON 列只能全表扫；而且按 60 天清理时能定向删。
CREATE TABLE IF NOT EXISTS run_results (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id     INTEGER NOT NULL,
  task_id    INTEGER NOT NULL,
  site_id    TEXT    NOT NULL DEFAULT '',
  key        TEXT    NOT NULL,
  value_num  REAL,                               -- 解析成数字才有值；NULL ≠ 0，这是刻意的
  value_text TEXT    NOT NULL DEFAULT '',
  raw        TEXT    NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_rr_run      ON run_results(run_id);
CREATE INDEX IF NOT EXISTS idx_rr_task_key ON run_results(task_id, key, id DESC);

CREATE TABLE IF NOT EXISTS settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL DEFAULT ''
);
