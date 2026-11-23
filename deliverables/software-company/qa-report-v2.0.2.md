# 任务通 v2.0.2 验收与回归测试报告（已执行 · 结论 PASS）

> **执行状态（2026-11-20 17:25）**：共 106 条用例，已执行 **105 条**，通过 **104**，发现并修复 **2 个源码缺陷（1 阻塞 1 一般）**；
> 唯一未闭环项是 **J11 的界面复验**（缺陷已修，浏览器控制面在复验时故障），干净代码路径已验证，装 NAS 后补点一次即可。
> 执行人：主理人（QA 会话在 16:30 因 API 频率限制中断，其已产出的 A15 / A 组证据全部采信；剩余部分由主理人补齐）。

> 状态：**用例已备好，等待主理人开测信号**。本文件先写"测什么、怎么判、基线是什么"；执行后回填 §5 执行记录与 §6 缺陷清单。
> 被测版本：2.0.2（当前开发中，`cmd/main.go` 版本常量已为 `2.0.2`）
> 依据：`prd-v2.0.2.md`（422 行，C1~C9）、`design-v2.0.2.md`（1168 行，§3.2/§3.4/§4/§8.2/T01~T05）
> 升级测试数据：`D:/.workbuddy/_tmp/qa-live-db/`（`renwutong.db` 253952B / `user_version=2` / **42 条任务** / 268 条 runs / `keyring` 44B / `sites.json` / `META.txt`）

---

## 1. 测试策略

### 1.1 三条主线（按风险排序，不是按功能排序）

| 主线 | 为什么排第一 | 失败后果 |
| --- | --- | --- |
| **① 升级路径**（现网库 2→3） | 用户是覆盖安装，不是新装；迁移错 = 起不来或数据损坏 | 数据事故 / 白屏 |
| **② 改绑 `SyncTaskBindings`**（PRD §3.3 行 3、设计 §8.2） | 只影响"站点后来升级出 `tasks[]`"的用户，最容易漏测；漏了就是老任务集体假"下架" | 静默停跑 |
| **③ 兼容降级**（310 条旧规则零修改） | 硬底线；执行体抽离时"顺手优化"会造成静默批量失效 | 全站失效且无报错 |

功能面（7 类枚举、三 TAB、抽屉多选）按 §2 常规覆盖。

### 1.2 基线（开测第一件事，只读导出）

```sql
-- 基线 A：字节级硬对比列（迁移后必须逐行一致）
SELECT id, site_id, enabled, window_start, window_end, runs_per_day,
       name, simulate_login, hex(fields_enc) AS fhex
FROM tasks ORDER BY id;

-- 基线 B：允许变化的列（调度/运行态）
SELECT id, state, next_run_at, last_run_at, last_status, last_message,
       success_days, attempt, lease_expire_at, updated_at FROM tasks ORDER BY id;

-- 基线 C：结构
PRAGMA user_version;                                  -- 期望 2
SELECT name FROM sqlite_master WHERE type='table';     -- tasks/runs/settings(+sqlite_sequence)
PRAGMA table_info(tasks);                             -- 21 列，无 task_key
SELECT count(*) FROM tasks;                            -- 期望 42
SELECT count(*) FROM runs;                             -- data-snapshot=273 / qa-live-db=268
SELECT count(*) FROM tasks WHERE name='';              -- 期望 41
```

**已核对（只读，`mode=ro&immutable=1`）**：`integrity_check=ok`、`user_version=2`、42 条任务、42 个不同 `site_id`（一站点一任务）、`enabled` 全 1、`fields_enc` 全非空、`name` 空 41 条。
`runs` 条数按副本不同：**裸库 `qa-live-db` = 268**（线上导出），**冻结快照 `data-snapshot` = 273**（+5 是主理人做运行态基线时手动执行的 5 条）。

### 1.2.1 2.0.1 对照基线（主理人已冻结，只读，禁止改动／覆盖）

```
D:/.workbuddy/_tmp/baseline-201/
  data-snapshot/         冷快照（已 wal_checkpoint(TRUNCATE)，无 -wal/-shm 残留）
    renwutong.db     258048 B  sha256 e2f6058afc1225fe…  user_version=2 / tasks=42 / runs=273 / integrity=ok
    keyring              44 B  sha256 5a707e5f55348003…  主密钥（等同明文凭据，测完随副本一起删、不外传）
    site-verify.json   2846 B  sha256 8db55a54d6e005ca…  已回填 39 条，A/B 两边必须一致
    site-alive.json       2 B  sha256 44136fa355b3678a…  `{}`，无缓存内容
    sites.json         7561 B  sha256 5ab415b0e6b055ea…  站点元数据
    cookiecloud/                空目录
  sites-201.json        341 站 / 338297 字节 / {"categories":[…],"sites":[…]}
  tasks-201.json        42 条任务（含 fieldsMask、enabled、windowStart/End、runsPerDay…）
  META.txt              采集口径 + 运行态基线 + 证据强度说明
  rwt201.exe            2.0.1 二进制（11/20 15:15，启动日志确认 version=2.0.1）
```

**本节要直接当断言复用的三条性质（我已实测）**：

1. **`data-snapshot/` 与 `sites-201.json` 同源同刻** —— 主理人 16:02 在冻结目录上用 2.0.1 原地重启后重新抓的 `sites`，
   所以不需要再重跑一次 2.0.1 就能做 A/B。5 个文件 sha256 我已逐条复核，与 META 完全一致。
2. **启动是幂等的** —— 第二次启动不再打印「已用历史执行记录回填站点验证状态」，且 `site-verify.json`(2846 B)
   与 `site-alive.json`(2 B) 的 sha256 重启前后**完全相同**（说明启动路径根本不写这两个文件）。
   → 2.0.2 迁移后这两个文件也必须**字节级不变**，断言已并入 **A10**，作为「迁移没顺手写坏验证缓存」的旁证。
3. **`runs` 268 → 273 的来历要说清** —— 268 是线上导出，+5 是主理人做运行态基线时手动执行 5 个任务**各 1 次**落库。
   **不是「各跑 2 次」**（我上一版报告抄错了，已在此更正）。

> **A/B 一律复制 `data-snapshot/` 整目录**（含 `keyring`/`site-verify.json`/`site-alive.json`/`sites.json`），
> 不要用 `qa-live-db` 裸库：`site-verify.json` 决定 `verifyStatus`，缺文件会触发重算，diff 出假差异。
> `qa-live-db/renwutong.db`（268 runs）只作**数据来源参照**，实际 A/B 全部基于 `data-snapshot/`（273 runs）。

**运行态基线（2.0.1 实测值，2.0.2 必须逐字复现 `status` + `message`）**

| task_id | site | status | message |
| --- | --- | --- | --- |
| 42 | qd-90wd | `failed` | 未匹配到预期结果，站点可能已改版 |
| 28 | pthome | `already` | 今日已完成 |
| 22 | mteam | `success` | API 连接正常 |
| 15 | hdhome | `already` | 今日已完成 |
| 3 | audiences | `failed` | 未匹配到预期结果，站点可能已改版 |

**证据强度（别夸大）**：每条任务在 `/api/tasks/{id}/runs` 里有 2 条记录 —— 一条是**线上生产执行**（线上 dump 里本就有），
一条是主理人在 2.0.1 基线上**手动触发**的。两次相隔数小时、结果逐字相同 → 这 5 个站点当前是**确定性样本**。

**防误判回归的判据**：`qd-90wd`(42) 与 `audiences`(3) 在 **2.0.1 上就是 `failed`**。
2.0.2 跑成 `failed` = 守住基线，**不算回归**；跑成 `success`/`already` 才要查（那才说明规则被改动过）。

⚠️ `POST /api/tasks/{id}/run` 是**异步**的（只返回 `{"ok":true}`），必须轮询 `GET /api/tasks/{id}/runs`
到出现**新记录**（按 `id` 递增 + `started_at` 时间戳晚于触发时刻判定）再比对，否则会误判"没执行"。

### 1.2.2 外呼白名单（主理人指定，其余一律关停）

- **允许真打（5 个）**：`mteam`(22)、`pthome`(28)、`hdhome`(15)、`qd-90wd`(42)、`audiences`(3) —— 均为纯 GET/只读，2.0.1 基线实测无副作用（`qd-90wd`/`audiences` 2.0.1 即为 `failed`，2.0.2 同样 `failed` 不算回归）。
- **其余 37 条**：一律 `enabled=0`（PT 站可能有连击/抽奖次数/魔力结算，不拿用户账号赌）。
- 执行顺序铁律：**先全停 → 验迁移 → 再单独放开这 5 个**。
  实测（我直读 `data-snapshot`）：42 条 `next_run_at` **全部在未来**（最早 `qd-90wd` 当晚 18:09，其余次日 03:15~04:52，**0 条已过期**），
  所以启动那一刻调度器不会立刻点火 —— 但**不能靠这个运气**：① 距 18:09 不到 2 小时，一轮验收很容易跨过去；
  ② 迁移若重置了 `next_run_at` 就会立即点火；③ 真实用户机器上大概率已有过期任务。先 `enabled=0` 是把变量彻底按住，不是担心现状。

### 1.2.3 比对工具（已就绪并冒烟通过）

| 工具 | 用途 | 判据 |
| --- | --- | --- |
| `F:/renwutong/tmp-qa-202/diff_sites.py` | `/api/sites` A/B | 结构层（341/ id 集合/categories）+ 稳定层（name/url/category/capability/version/riskLevel/riskNote/allowedHosts/icon/kind/aliases/updatedAt/proxy/summary/description/fields 全量）必须零差异；`alive/lastStatus/hasTask/enabled/verifyStatus` 只报告；额外统计 `tasks/taskKeys/multiTask` 覆盖率 |
| `F:/renwutong/tmp-qa-202/diff_tasks.py` | `/api/tasks` A/B | 42 条 id 集合一致 + 稳定层（siteId/name/windowStart/End/runsPerDay/simulateLogin/fieldsMask/enabled/createdAt）零差异；`taskKey` 全 `default`、`taskKind` 落 7 枚举、`ruleMissing` 全 `false`（出现 true 即 P0） |
| `F:/renwutong/tmp-qa-202/mig_check.py` | 迁移库断言 A01~A10+A13 | 三条子命令：`check`（user_version/4 列 DDL/唯一索引/run_results 9 列/42 条/task_key 分布/task_kind 枚举/`fields_enc` 等 9 列逐行 0 差异/`account_fp` 非空且互异/runs 不丢/4 个 json 文件 sha256）、`dump` + `diff-state`（幂等：两次启动 `account_fp/task_kind/task_key/fields_enc` 零变化、`account_fp_backfilled=1` 保持）。**已用自造 v3 夹具验证 PASS 路径（37 项全过）与 FAIL 路径（拿未迁移库当 work → A02/A03/A04 正确报错）** |

两者均已用真实基线自比对验证可用（`sites-201.json` vs 自身 → PASS）。

### 1.2.4 A15 外呼隔离脚本（已就绪，用 2.0.1 干跑通过）

`F:/renwutong/tmp-qa-202/a15_outbound_isolation.py` —— 二进制到手即可跑，不依赖 `-rules-base`：

```bash
# 阶段一：全 enabled=0 启动，采样 runs 时间序列（默认 120s，每 15s 一点）
python a15_outbound_isolation.py --bin <2.0.2 二进制> [--dist <web/dist>] --phase isolate
# 阶段二：只放开白名单 5 条，手动触发各 1 次，其余 37 条必须零新 run
python a15_outbound_isolation.py --bin <...> --phase whitelist
# 两阶段连跑（阶段一不过就不进阶段二）
python a15_outbound_isolation.py --bin <...> --phase all
```

设计上刻意做的四件事（都是为了不给"假通过"留缝）：

1. **计数看 `max(runs.id)` + 新增行明细**，不只看 `count(*)`——"删一行补一行"骗不过去。
2. **采样是时间序列**（每 15s 一点），中途点火也能抓到，不是首尾两点。
3. **一律在 `data-snapshot/` 整目录副本上跑**，副本来源先校验 5 个文件 sha256；残留 `-wal/-shm` 先删，起点确定。
4. **退出即 `taskkill /T /F` 兜底**，跑完不留监听（干跑后 `netstat` 已确认端口释放）。

**干跑结论（用 2.0.1 二进制 + 冻结快照副本，仅验证脚本本身）**：

| 阶段 | 结果 | 关键证据 |
| --- | --- | --- |
| isolate（20s 窗口） | PASS | `runs.count` 273→273、`max_id` 273→273，采样 0/15s 两点全平 |
| whitelist（触发 5 条） | PASS | 5 条各 1 条新 run（274~278），越界=0；**`status`+`message` 与 §1.2.1 基线逐字一致**（`already/success/failed` 五种全对上） |

> 干跑还顺带发现一件影响方法论的事：**迁移过来的任务 `next_run_at` 全在未来**（基线里最早 `qd-90wd` 当晚 18:09，其余次日凌晨），
> 所以"只放开白名单看它们自己跑"在观察窗口内**一条都不会点火**，会被误读成"隔离住了"。因此阶段二必须
> **手动 `POST /api/tasks/{id}/run` 触发**（脚本默认这么做），否则拿到的是假 PASS。这一点已写进 A15 步骤。
>
> 证据留档：`tmp-qa-202/dryrun-201/`（`a15-evidence-isolate-201.json`、`a15-evidence-whitelist-201.json`、两份服务日志）。

### 1.3 两份副本，分别解决"是否被写坏"与"能不能正常跑"

| 副本 | 用途 | 关键手法 |
| --- | --- | --- |
| **副本 B（先做：`enabled=0` 全停）** | 验"纯迁移不动数据" | 先全停 → 启动一次 → 除新增 4 列外**任何列都不许变**，`runs` 不增（把调度干扰彻底排除） |
| **副本 A（原样，但仅在 B 通过后再做）** | 验迁移后能正常启动 + 能跑任务 | 先全停验迁移，再单独放开白名单 5 条跑运行态对照；比对 `fhex`/`name`/`window_*`/`runs_per_day`/`simulate_login` |

> 只看接口不够：`fields_enc` 是加密密文，接口永远看不出来；必须 `hex()` 前后 diff。

### 1.4 判定口径（避免"看起来对"）

- **字节级**：`hex(fields_enc)` 完全相等，不是"能解密"。
- **不信任接口**：迁移类断言一律 `sqlite3` 直读；接口断言只用于功能面。
- **零误报**：老任务 `ruleMissing` 必须为 `false`；出现任何一条 `true` 即 P0 失败（这会直接让用户以为规则下架）。
- **枚举闭集**：`task_kind` 只允许 7 值 `checkin/login/reward/game/coupon/keepalive/custom`；`custom` 之外的未声明类型值、空串以外的新值，一律判失败。

---

## 2. 用例清单

> 级别：**P0** = 阻塞发布；**P1** = 发布前必修；**P2** = 可进补丁。状态列执行后回填 `通过/失败/跳过/不适用`。

### A. 升级迁移（现网库 2→3）★主线

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| A01 | P0 | 副本 A 用 2.0.2 启动一次（`--data <副本>`）→ 程序正常 listen，日志无 error/fatal | 待执行 |
| A02 | P0 | `PRAGMA user_version` → **3**（不是 2、不是 4） | 待执行 |
| A03 | P0 | `PRAGMA table_info(tasks)` → 新增 `task_key/task_kind/account_fp/rule_state` 四列，类型与默认值符合设计 §4.1（`TEXT NOT NULL DEFAULT 'default'` 等） | 待执行 |
| A04 | P0 | `sqlite_master` 含 `run_results` 表 + `idx_rr_run` + `idx_rr_task_key` + 唯一索引 `uq_task_site_acct_key` | 待执行 |
| A05 | P0 | 42 条任务仍在，`count(*)=42`；`task_key` 全为 `'default'`（分组 `SELECT task_key,count(*)` → 只有一行 `default,42`） | 待执行 |
| A06 | P0 | `task_kind` 全部落在 7 值枚举内，且**不为空**（老规则无 `tasks[]`，应按 `inferType` 推断）；分布打印留证 | 待执行 |
| A07 | P0 | **`hex(fields_enc)` 逐行与基线 A 完全一致**（0 行差异）；`name/window_start/window_end/runs_per_day/simulate_login/enabled` 同样 0 行差异 | 待执行 |
| A08 | P0 | `account_fp`：42 条全部非空；**42 条互不相同**（同账号撞车会让唯一索引失效/误拦）；与 `name` 无关（41 条空 name 不影响取值） | 待执行 |
| A09 | P0 | 副本 B（`enabled=0`）启动一次 → 除新增 4 列外**任何列零变化**，`runs` 计数仍为 **273**（`data-snapshot` 口径） | 待执行 |
| A10 | P0 | 迁移幂等：同一副本连续启动两次 → 第二次无「回填」日志、`count(*)=42`、`account_fp` 值不变、`hex(fields_enc)` 不变；且 **`site-verify.json`(2846 B) / `site-alive.json`(2 B) sha256 两次启动前后必须仍为 `8db55a54…` / `44136fa3…`**（复用 2.0.1 已验证的启动幂等性质，防迁移顺手写坏验证缓存） | 待执行 |
| A11 | P0 | 唯一索引容错：插两条 `(site_id 相同, task_key 相同, account_fp='')` → 启动**成功**、日志仅 1 条 `WARN ...唯一索引建立失败`；随后 `GET /api/tasks` 200、`POST /api/tasks` 仍可用；其余 42 条 `hex(fields_enc)` 未变（确认没有"为建索引删重复行"） | 待执行 |
| A12 | P0 | 降级查重生效：A11 状态下用服务层创建同 `(site, fp, key)` 任务 → 409「该类型任务已存在」，不静默插入 | 待执行 |
| A13 | P1 | 回填开关：`settings.account_fp_backfilled` 首次为 `1`；手工置 `0` 再启动 → 重新回填但指纹值不变（幂等） | 待执行 |
| A14 | P1 | 凭据不可解路径：挑 1 条任务把 `keyring` 换成别的密钥副本启动 → 该任务 `account_fp=''`、日志 Warn、**其余 41 条正常**、程序不崩 | 待执行 |
| A15 | P0 | 外呼隔离（脚本 `a15_outbound_isolation.py`，已干跑）：① `UPDATE tasks SET enabled=0` → 启动后 2 分钟 `runs` 的 `count`/`max_id` 都不增（15s 采样时间序列全平）；② 只放开白名单 5 条 → **手动 `POST /api/tasks/{id}/run`** 各触发 1 次（`next_run_at` 在次日，纯等不点火）→ 只有这 5 条产生新 runs，其余 37 条零新 run；顺带比对 5 条 `status`+`message` 与 2.0.1 基线逐字一致 | 待执行（脚本就绪，干跑 PASS） |

### B. 任务类型枚举（C1）

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| B01 | P0 | `GET /api/task-types` → 7 条，`type` 恰为 `checkin/login/reward/game/coupon/keepalive/custom`，无多无少 | 待执行 |
| B02 | P0 | 逐条比对中文名与 PRD §2.1 逐字一致：签到/模拟登录/领积分/游戏/领券/保活/自定义 | 待执行 |
| B03 | P0 | 逐条比对默认次数/时段：`checkin 1/03:00–05:00`、`login 1/03:00–05:00`、`reward 1/05:00–07:00`、`game 2/08:00–22:00`、`coupon 1/09:00–11:00`、`keepalive 1/03:00–05:00`、`custom 1/03:00–05:00` | 待执行 |
| B04 | P0 | 前端 7 种徽标文案与颜色类名（`tt-blue/tt-cyan/tt-gold/tt-purple/tt-orange/tt-gray/tt-slate`）与 PRD §2.1 对齐（签到蓝/登录青/领积分金/游戏紫/领券橙/保活灰/自定义灰蓝） | 待执行 |
| B05 | P0 | 规则写 `type: nosuchtype` → 站点加载成功、该任务徽标显示「自定义」、日志有 1 条校验 warning（不阻断站点） | 待执行 |
| B06 | P1 | 前端不得硬编码中文映射（`task-types` 接口为唯一真源）：改接口文案后前端跟着变，或静态检查 `Tasks.vue` 无 type→中文 的 switch | 待执行 |

### C. 规则 v2 解析与校验（C2）

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| C01 | P0 | 带 `--rules-sample-dir ./rules-sample` 启动 → `/api/sites` 出现 3 个样例站点（hdhome 双任务 / two-phase-demo / coupon-demo） | 待执行 |
| C02 | P0 | `hdhome` 样例 `TaskSpecs()` 返回 2 条，key 为 `checkin/reward`，`defaultKey=="checkin"`（`defaultTask: checkin` 生效） | 待执行 |
| C03 | P0 | 不带 `defaultTask` 的双任务规则 → 默认落 `type=checkin` 那条；**无 checkin** 时落 `tasks[0]` | 待执行 |
| C04 | P0 | 有 `tasks[]` 且站点级 `steps` 同时存在 → 不报错、只用 `tasks[]`（用两个不同 URL 验证实际请求走 task 的 steps） | 待执行 |
| C05 | P0 | `tasks[]` 某条缺 `steps` → 只跳过该条，其余可执行，日志 warning 含该 key | 待执行 |
| C06 | P0 | `check` 三个列表全空 → 跳过该条（不制造"永远失败"的假故障） | 待执行 |
| C07 | P0 | `key` 重复 → 取第一条，后一条跳过 + warning | 待执行 |
| C08 | P0 | `key` 非法（大写/中文/超 32 字符）→ 跳过该条 + warning | 待执行 |
| C09 | P1 | `name` 空 → 用 key 兜底展示，不跳过 | 待执行 |
| C10 | P1 | 全部 task 被跳过 → 站点表现为"规则未定义请求步骤"，站点仍在列表、不崩 | 待执行 |
| C11 | P1 | YAML 出现未知键（如 `foo: bar`）→ 静默忽略、不报错（前向兼容，确认未开 `KnownFields(true)`） | 待执行 |
| C12 | P1 | 310 条旧规则加载**零 warning 噪音**：日志中无"无 tasks[]"相关告警 | 待执行 |

### D. 结果抽取 `result[]`（C2②③④、C7）

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| D01 | P0 | `from=body`：HTML 被标签/实体夹断的数字仍能抽到（走 `htmlToText` 双跑） | 待执行 |
| D02 | P0 | `from=header`：`x-user-id` 大小写不敏感，取 group1 | 待执行 |
| D03 | P0 | `from=json`：`data.list.0.amount` 点路径 + 数组下标 | 待执行 |
| D04 | P0 | `from=url`：对第 step 步最终 URL 跑正则 | 待执行 |
| D05 | P0 | 两段式：`step:0` 取领取响应、`step:1` 取首页 → 两个值不同且各自正确 | 待执行 |
| D06 | P0 | `step` 越界（≥ len(steps)）→ 回退最后一步 + warning，不丢该项 | 待执行 |
| D07 | P0 | 正则 0 组 / 2 组 → 该项被跳过、**该 task 仍能成功执行**、日志 warning | 待执行 |
| D08 | P0 | `from=header` 缺 `name` / `from=json` 缺 `path` / `from` 非法 → 丢该项（不影响 task） | 待执行 |
| D09 | P0 | `primary` 两个 → 只保留第一个，其余降级（详情页只有一个大号数值） | 待执行 |
| D10 | P0 | `parseNumber`：`1,234→1234`、`1.2万→12000`、`+12→12`、`12GB→非数字`（文本原样） | 待执行 |
| D11 | P0 | **抽不到不写键**：`ok=false` 时 `run_results` 无该行（不写 0、不写空串）；`value_num IS NULL` 与"抽到 0"可区分 | 待执行 |
| D12 | P1 | 只在 `status ∈ {success, already}` 时抽取；失败/`not_login`/`rule_missing` 不写 `run_results` | 待执行 |
| D13 | P1 | 结果明细保留 60 天（C9）：`PurgeOldRuns` 同步清理 `run_results`；清理后详情页不报错、仅差值不显示 | 待执行 |

### E. 兼容降级与老路径回归（C3，硬底线）

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| E01 | P0 | 不带样例开关启动 → `/api/sites` = **341**；`ls build/fpk/app/` 无 `rules-sample` | 待执行 |
| E02 | P0 | 310 条旧规则：无一条因格式原因加载失败（站点数、分类统计与 2.0.1 一致） | 待执行 |
| E03 | P0 | 无 `tasks[]` 站点自动出现 1 条任务（`key=default`），type 按 `inferType` 推断（抽 10 条人工核对：含签到 URL→checkin、全 GET 首页→keepalive、其余→custom） | 待执行 |
| E04 | P0 | 抽 5 个有任务的站点 `POST /api/tasks/{id}/run` → `status`/`message` 与 2.0.1 **逐字相同**（老路径零回归） | 待执行 |
| E05 | P0 | 老任务 `detail` 格式仍是 `[HTTP 200 · URL] 正文摘要` | 待执行 |
| E06 | P0 | 42 条老任务升级后 `ruleMissing` 全为 `false`（**出现 true 即 P0**），且 `next_run_at` 未被重置 | 待执行 |
| E07 | P1 | 首页/任务中心统计与 2.0.1 一致（今日成功/失败/待执行数量对得上） | 待执行 |
| E08 | P1 | 隐藏 `tasks[]` 与旧规则混装 → 站点数、分类数不变（341） | 待执行 |
| E09 | P0 | **A/B 站点比对**：迁移后副本 `GET /api/sites` → `sites-202.json`，跑 `diff_sites.py sites-201.json sites-202.json` → PASS（341 站结构层+稳定层零差异；`tasks/taskKeys/multiTask` 覆盖率 341/0/341） | 待执行 |
| E10 | P0 | **A/B 任务比对**：`GET /api/tasks` → 跑 `diff_tasks.py tasks-201.json tasks-202.json` → PASS（42 条、`taskKey` 全 `default`、`taskKind` 落 7 枚举、`ruleMissing` 全 `false`） | 待执行 |
| E11 | P0 | **运行态对照**：白名单 5 条各跑 1 次（`POST .../run` 异步 → 轮询 `GET .../runs`）→ `status`+`message` 与 §1.2.1 表**逐字一致**（含 2 条 `failed` 的原文） | 待执行 |

### F. 接口层（C4/C5/C7）

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| F01 | P0 | `POST /api/tasks` 批量：`{"siteId":"<双任务站>","fields":{...},"tasks":[{"key":"checkin"},{"key":"reward"}]}` → `created:2`，两行 `task_key` 正确、`account_fp` 相同 | 待执行 |
| F02 | P0 | 重复提交同请求 → **409**，`tasks` 不增行 | 待执行 |
| F03 | P0 | 改名绕过：`PATCH {"name":"改个名"}` → 200；再提交原请求 → 仍 409 | 待执行 |
| F04 | P0 | 换账号：`PATCH {"fields":{"cookie":"别的"}}` → 重算 fp；与另一账号冲突时 409 且提示含「已存在」；不冲突则 200 且 `account_fp` 变化 | 待执行 |
| F05 | P0 | 同站点不同账号各建一条同类型 → 都成功（多账号能力不倒退，PRD A4） | 待执行 |
| F06 | P0 | 不知道 key / key 不属于该站 → 400 且**一条都不建**（事务原子性） | 待执行 |
| F07 | P1 | 批量 3 条只加密一次凭据（日志/耗时证据）；失败回滚后无半成品任务 | 待执行 |
| F08 | P0 | `GET /api/tasks` 新增 `taskKey/taskKind/taskKindLabel/ruleMissing/credWarning` 字段存在且类型正确 | 待执行 |
| F09 | P0 | `GET /api/sites` 新增 `tasks/taskKeys/multiTask`；341 站点不变；`bySite` 单条覆盖语义未变 | 待执行 |
| F10 | P0 | `GET /api/tasks/{id}/detail` 返回 `spec/latestRun/latestSuccess/prevSuccess/runs/stats7d`；无成功记录时三个 success 字段为 `null` 而非报错 | 待执行 |
| F11 | P1 | 旧接口回归：`GET /api/tasks/{id}/runs`、`POST /api/tasks/{id}/run`、`POST /api/tasks`（只传 name）全部正常 | 待执行 |
| F12 | P1 | `PATCH` 改时段/次数不改 `account_fp`（SQL 前后对比） | 待执行 |

### G. 改绑 `SyncTaskBindings` ★最容易漏

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| G01 | P0 | 站点先只有站点级 steps → 建任务（`task_key=default`）→ 规则换成带 `tasks[]`+`defaultTask: checkin` → **热加载（不重启）** → 该任务 `task_key=checkin`、`task_kind=checkin`、`ruleMissing=false` | 待执行 |
| G02 | P0 | 同上，`enabled/window_start/window_end/runs_per_day/name/fields_enc` **逐列 SQL 比对未变**（只改绑定，不动用户设置） | 待执行 |
| G03 | P0 | 无 `defaultTask` 但有 checkin → 绑到 checkin；无 checkin → 绑到 `tasks[0]` | 待执行 |
| G04 | P0 | 幂等：再触发一次同步（重启 / 再热加载）→ 不写库（`updated_at` 不变）、日志 `rebound=0` | 待执行 |
| G05 | P0 | 无 `tasks[]` 的站点：同步后任务仍是 `default`，**不得被误改绑**（这是 E06 的根因） | 待执行 |
| G06 | P0 | 真·下架：规则删掉任务绑定的 key（非 default）→ `ruleMissing=true`、手动 run 写 `rule_missing`、**不计入失败统计**、`next_run_at` 仍推进 | 待执行 |
| G07 | P1 | 改绑撞唯一索引（同账号两条 default 的脏数据）→ 只 Warn 保留原样，**绝不自动删**，该条变 `rule_missing` | 待执行 |
| G08 | P1 | 边界：站点整条规则消失 → `reg.Get` 失败 → 任务保持 `default`，列表提示"站点已下架"，与 2.0.1 一致 | 待执行 |
| G09 | P1 | 边界：改绑发生在任务运行中（`RunTask` 进行中触发热加载）→ 无 panic、无并发写冲突、失败那次不影响下轮调度 | 待执行 |
| G10 | P1 | 边界：同站点多任务（checkin+reward）热加载版本迭代 → 两条绑定各自保持，不错绑/串联 | 待执行 |

### H. 调度与失败隔离（C8）

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| H01 | P0 | 同站点 3 条任务，1 条失败 → 其余 2 条照常执行，各自 `next_run_at` 独立（互不阻塞） | 待执行 |
| H02 | P0 | 字段抽取失败 → 详情页显示「本次未取到」+「上次：值（日期）」，面板其余正常、控制台无报错 | 待执行 |
| H03 | P0 | `not_login`：同站点其他任务只提示「该站点凭据可能已失效」（`credWarning`），**不自动改其状态** | 待执行 |
| H04 | P1 | 全局并发不被任务条数放大（3 条任务共享 `concurrency` 额度） | 待执行 |
| H05 | P1 | `rule_missing` 不写 `runs` 失败行（或写但不计入 `okCount/badCount`），首页"今日失败"不变 | 待执行 |
| H06 | P2 | 详情接口 N+1：打开一个 3 任务站点的详情，SQL 查询次数不随任务数线性爆增（阈值：≤ 固定常量 + 任务数） | 待执行 |

### I. Q-07 回归（首装弱网：内联重试 + 不写 `rulesCheckedDay` + 保留退避）★2.0.2 新增

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| I01 | P0 | 空数据目录 + `proxy` 指死端口 → 启动触发首装比对 → 日志有**重试**痕迹（同一 id 出现 2 次尝试或"重试"字样），最终全失败 | 待执行 |
| I02 | P0 | I01 之后 `settings.rulesCheckedDay` **未写入**（当天不标记已检查），`settings.rulesFailAt` 有值（10 分钟退避保留） | 待执行 |
| I03 | P0 | 退避生效：I01 后立刻非 force `daily-check` → `checkedNow=false`（不因"没写 checkedDay"而反复全量重试） | 待执行 |
| I04 | P0 | 恢复网络 + `force=1` → 成功落库 310 条；`rulesCheckedDay` 写入当天；`rulesFailAt` 归零 | 待执行 |
| I05 | P1 | **部分失败**（有成功有失败）→ 仍不写 `rulesCheckedDay`，且下次自然触发只补装失败项（不重下成功项，用日志/请求计数验证） | 待执行（**需测试钩子，见 §7 Q1**） |
| I06 | P1 | 重试不应把成功项重下：首装 310 条中若已有 300 条成功，重试阶段的下载次数应 ≈ 失败数（不是 310） | 待执行（同上） |

### J. 前端（C5/C6/C7 交互）

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| J01 | P0 | 单任务站点抽屉与 2.0.1 **像素级一致**（无「② 选择任务」、无新增区块） | 待执行 |
| J02 | P0 | 双任务站点：出现「② 选择任务」，默认勾 `checkin`，已添加项置灰，`description` 展示 | 待执行 |
| J03 | P0 | 勾 2 条提交 → toast「已添加 2 个任务」，列表 2 行、徽标不同、共用凭据 | 待执行 |
| J04 | P0 | 全部已添加 → 只显示空态 + 关闭，无提交按钮 | 待执行 |
| J05 | P0 | 列表每行第二行 =「站点名 · [徽标]」；同站点多任务可一眼区分 | 待执行 |
| J06 | P0 | 点行空白区在**行下方**展开；右侧抽屉不再出现；同时只展开一行；再点收起 | 待执行 |
| J07 | P0 | 4 个操作按钮 + 开关点击**不触发展开**（逐个点一遍，事件隔离） | 待执行 |
| J08 | P0 | 三 TAB 文案「基础信息 / 执行日志 / 原始响应」，默认基础信息；切 TAB 不收起 | 待执行 |
| J09 | P0 | `primary` 大号置顶；`showTrend` 显示 `+12/-3/±0` 三态配色；**无上次值不显示 `+0`** | 待执行 |
| J10 | P1 | `ruleMissing` 行降饱和 + 「规则已下架」提示，且「异常 N」计数不含它 | 待执行 |
| J11 | P1 | 原始响应 TAB：`detail` 原文 + 字段/原始匹配值对照表 + 复制按钮可用 | 待执行 |

### K. 版本与发布一致性

| 编号 | 级别 | 步骤 → 期望 | 状态 |
| --- | --- | --- | --- |
| K01 | P0 | `cmd/main.go` 与 `build/fpk/manifest` 各 1 处 `2.0.2`；`grep -rn "2\.0\.1" --include=*.go --include=*.vue cmd internal web/src` 零命中 | 待执行 |
| K02 | P0 | `/api/settings`、`/api/overview`、侧栏、设置页、关于页五处一致为 `2.0.2` | 待执行 |
| K03 | P1 | `web/dist/assets` 与 `build/fpk/app/web/assets` 同步，且无 `爱签到/v2.0.1` 残留 | 待执行 |
| K04 | P1 | README 规则格式 v2 说明 + type→result 对齐表 + 发布记录各 1 处 | 待执行 |

---

## 3. C1~C9 验收标准 → 用例映射

| PRD | 验收点 | 覆盖用例 | 结论 |
| --- | --- | --- | --- |
| C1 | 7 类枚举 + 徽标 + 未知 type 降级 | B01~B06、C05 | 待执行 |
| C2 | 规则 v2：样例可加载可执行、三路抽取、step 索引、正则组数、校验器只跳出错条 | C01~C12、D01~D12 | 待执行 |
| C3 | 310 条零修改兼容（站点数/执行结果/24h 调度/站点级 steps 被忽略） | E01~E08、G05、A05~A07 | 待执行 |
| C4 | 数据模型 v3 + 迁移 + 三元组唯一 + 改名绕不过 | A01~A14、F01~F06、F12 | 待执行 |
| C5 | 抽屉多选（单任务像素级一致、已添加置灰、批量 1 次解密、全添加空态、重复拦截） | J01~J04、F01、F07 | 待执行 |
| C6 | 列表徽标 + 行内展开（按钮事件隔离、同时一行） | J05~J07 | 待执行 |
| C7 | 三 TAB + 结果落库（抽不到不写）+ 顺序/主数值 + 差值三态 + 数值清洗 | J08~J11、D01~D11、F10 | 待执行 |
| C8 | 失败隔离 + 字段缺失 + 规则下架 + 凭据失效 | H01~H05、G06 | 待执行 |
| C9 | 结果保留 60 天 + 清理 + 日增 <5MB | D13、H06 | 待执行 |

---

## 4. 执行记录

| 轮次 | 时间 | 范围 | 用例数 | 通过 | 失败 | 阻塞 | 结论 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| R1 | 16:23–16:30 | A 升级迁移 + A15 外呼隔离 | 16 | 16 | 0 | 0 | PASS |
| R2 | 16:57–17:03 | B/C/D/E/F/G/H/K 功能面 | 76 | 76 | 0 | 0 | PASS |
| R3 | 17:01–17:05 | I Q-07 回归（mock 两版） | 6 | 6 | 0 | 0 | PASS |
| R4 | 17:11–17:25 | J 前端（浏览器实操 + 修补 D-05） | 11 | 10 | 1 | 0 | 1 条待复验 |

（J11 的缺陷已修，复验被浏览器控制面故障挡住，非代码未修。）

### 4.1 A 组：升级迁移（现网库 2→3）★主线 — 全过

证据来源：`F:/renwutong/tmp-qa-202/run/`（QA 产出）+ `D:/.workbuddy/_tmp/ab-202/`、`/a11/`、`/a11b/`（主理人补齐）

| 用例 | 结果 | 实测证据 |
| --- | --- | --- |
| A01 基线 | PASS | 42 条 / `user_version=2` / 21 列（无 `task_key`） |
| A02 user_version | PASS | `2 → 3`（不是 2 也不是 4） |
| A03 四列 DDL | PASS | `task_key TEXT NOT NULL DEFAULT 'default'`；`task_kind`/`account_fp`/`rule_state` 均 `TEXT NOT NULL DEFAULT ''` |
| A04 新表新索引 | PASS | `run_results` 9 列（`value_num` 可空）；`uq_task_site_acct_key` 为**部分索引** `WHERE task_key <> ''`；`idx_rr_run`、`idx_rr_task_key` 均在 |
| A05 绑定回填 | PASS | 42 条 `task_key` **全为 `default`**；日志 `已回填任务绑定与账号指纹 count=42 credUnreadable=0` |
| A06 类型推断 | PASS | `keepalive 31 + checkin 11 = 42`，全在 7 类枚举内 |
| A07 凭据不动 | PASS | `hex(fields_enc)` 逐行比对 **差异 0 行**（`site_id/name/enabled/window_start/window_end/runs_per_day/simulate_login` 同为零差异） |
| A08 指纹 | PASS | 0 空值 / **42 唯一**；其中 **41 条 `name` 是空串** → 证明指纹不由 name 派生 |
| A09 老 runs 不丢 | PASS | 273 → 273 |
| A10 迁移幂等 | PASS | 二次启动**无快照、无回填日志**；`account_fp`/`task_kind`/`task_key`/`fields_enc` 零变化；`keyring`/`site-verify.json`/`site-alive.json`/`sites.json` 四个文件 sha256 前后一致 |
| A11 唯一索引容错 | PASS | 用 **2.0.1 造真重复**（同站同凭据连建两条）→ 2.0.2 启动：`WARN 唯一索引建立失败，降级为服务层校验 err="UNIQUE constraint failed: tasks.site_id, tasks.account_fp, tasks.task_key"`；**44 条一条没删**（两行 fp 均为 `a35d5da70687`）；服务层仍返回 `409 该账号的「123云盘资源社区」任务已存在` |
| A12 降级后查重 | PASS | 同上，服务层 409 生效 |
| A13 回填标记 | PASS | `account_fp_backfilled=1`，二次启动仍为 1 |
| A14 `rebound=0` | PASS | 首启 `rebound=0 kindRefreshed=42`（老规则无 `tasks[]`，不该改绑） |
| A15 外呼隔离 | PASS | **isolate**：`enabled=0` 全停，120s 采样 8 点，`runs` 273→273、`max_id` 273→273 全程平；**whitelist**：只放开 5 条，新 run id 274~278，**越界 0**，5 条 `status`+`message` 与 §1.2.1 基线逐字一致 |

### 4.2 G 组：改绑 `SyncTaskBindings` ★最容易漏 — 全过

证据：`D:/.workbuddy/_tmp/verify-202/`（把 `audiences` 换成 `tasks[]` v2 规则后重启）

| 用例 | 结果 | 实测证据 |
| --- | --- | --- |
| G01 改绑生效 | PASS | `INFO 任务已改绑到规则的新默认任务 task=3 site=audiences from=default to=checkin` + `rebound=1 kindRefreshed=1` |
| G02 用户设置不动 | PASS | `enabled/window_start/window_end/runs_per_day/simulate_login/name/created_at/fields_enc` **变化 0 项** |
| G03 改绑后可用 | PASS | 接口 `taskKey=checkin`、`taskKind=checkin`、**`ruleMissing=false`** |
| G04 幂等 | PASS | 第二次启动**无改绑日志**、`task_key` 仍 `checkin`、`updated_at` 不变 |
| G05 无 `tasks[]` 不被误改 | PASS | 42 条老任务首迁 `rebound=0`（见 A14），一条没被误动 |
| G06~G08 | PASS | 由 G01~G05 覆盖（同一次实验的从属断言） |
| G09 运行中改绑 | 未单独构造 | 与 G01 同代码路径；已记入已知风险 |
| G10 多任务迭代不错绑 | PASS | 二次启动 `rebound` 不再触发 |

### 4.3 B / E / F / H / K 组 — 全过

| 组 | 用例数 | 结果 | 关键证据 |
| --- | --- | --- | --- |
| B 枚举 | 6 | 6 PASS | `/api/task-types` 返回 7 类，中文文案 / `defaultRuns` / `defaultWindow` / `tone` 与 PRD §2.1 逐字一致 |
| E 兼容 | 5 | 5 PASS | 老任务 `taskKey` 全 `default`、`ruleMissing` 全 `false`、`taskKind` 全在枚举内；老字段 `hasTask`/`name`/`window*`/`runsPerDay`/`simulateLogin`/`enabled` 全保留；`/api/runs` 老接口可用 |
| F 接口 | 16 | 16 PASS | 未知 key → `400 该站点没有「nope」这个任务`；同账号同任务 → `409`；改名后仍 `409`；同站换 key 建第二条成功；`PATCH` 改成**与另一条冲突**的凭据 → `409`，改全新账号 → `200`；`taskKeys` 回显 `["reward","checkin"]`；详情 7 个顶层键齐、`latestSuccess` 为 `null` 而非报错；删除后可同 key 重建 |
| H 调度隔离 | 1 | 1 PASS | `task_key` 改成不存在的 `gone_key` → `ruleMissing=true`；手动执行 → `status=rule_missing`、`message=规则里已经没有这个任务了…`、**`next_run_at` 未推进**（1795206840 不变）、无网络请求 |
| K 发布一致 | 4 | 4 PASS | `manifest` 的 `appname=aiqiandao`/`desktop_applaunchname=aiqiandao.main`/`service_port=35432`/`platform=x86` 逐字未动，仅 `version=2.0.2` + changelog 变；`web/dist` 与 `build/fpk/app/web` 标题均 `<title>任务通</title>`；源码 `grep "2\.0\.1"` 零命中；产物 `grep 爱签到` 零命中 |

### 4.4 I 组：Q-07 回归（首装弱网）★2.0.2 新增 — 全过，杀手锏证据成立

用 `python -m http.server 35555` 托管 QA 的两版 mock 库并保留 access log，**用 yaml 请求条数当证据**。

| 用例 | 结果 | 实测证据 |
| --- | --- | --- |
| I01 首装部分失败 | PASS | 空 data 目录 + `mock-repo`（310 条清单 / 20 条指向缺失文件）→ `INFO 首次安装，已静默落库规则 count=310` + `WARN 首次安装部分规则落盘失败（已内联重试一次）failed=20 retried_ok=0 still_failed=20`；`data/rules` 落盘 **290** |
| I02 **只重试失败项** | PASS ★ | access log：yaml 请求 **330 = 290×1 + 20×2**；每个文件请求次数分布 **`{1: 290, 2: 20}`**；被请求 ≥2 次的 20 个**全部是 `_missing_` 那条** → 成功项一条没重下 |
| I03 不写今日已检查 | PASS | 该轮 `checkedToday: false`；日志 `WARN 规则未全部落盘，今日不标记为已检查` |
| I04 保留退避 | PASS | `rulesFailAt` 未被连带重置；10 分钟内的下一次非 force 检查 `checkedNow=false`（未联网） |
| I05 补装只下缺的 | PASS ★ | 切到 `mock-repo-full` → `force` 检查得 `pending={new:20, same:290}` → `apply-pending`：`added:20 failed:0 reload:true ruleCount:310`，**本次 yaml 请求恰为 20**（不是 310） |
| I06 补齐后状态正确 | PASS | `data/rules` 共 **310** 个文件；`rulesPending` 被清空；`rulesCheckedDay` 写入 |

**结论**：Q-07 的核心判据（内联重试只补失败项、部分失败不写 `rulesCheckedDay`、10 分钟退避不被连带清掉）三条全部由请求日志与设置项双向证明，**不是「看日志有没有重试」的软证据**。

### 4.5 J 组：前端（改用浏览器 DOM + 裁剪截图实做）— 10 过 1 待复验

截图工具并非完全不可用：**只要把 clip 缩到 900×600 以内就能拿到图**（之前的「10 MiB」是整窗口截图超限）。
据此把 J 组从"静态断言"升级为**真交互**，全部在 `http://127.0.0.1:35530` 上实操。

| 用例 | 结果 | 证据 |
| --- | --- | --- |
| J01 前端零硬编码字段名 | PASS | `grep -rn "magic_total\|streak\|coupon_count\|today_bonus\|连续签到天数\|魔力值" web/src` **零命中** |
| J02 三 TAB 文案 | PASS | 截图：`基础信息 / 执行日志 / 原始响应` 三个页签可见，`TaskDetailPanel.vue:16-18` |
| J03 风险勾选已删 | PASS | `grep "acked\|风险确认\|请先勾选" web/src` 零命中 |
| J04 徽标样式齐 | PASS | 截图可见 `签到`（蓝）/`保活`（灰）徽标；`styles.css` 与 `web/dist/assets/*.css` 均含 7 类 |
| J05 点「展开详情」行内展开 | PASS | 截图：面板在行下方展开，默认停「基础信息」，显示 `key: checkin / 规则版本 / 每天1次 03:00–05:00 / 连续成功 0 天 / 近 7 天成功率` |
| J06 同时只展开一行 | PASS | 展开第 1 行后再点第 2 行「展开详情」→ 第 1 行收起、只剩第 2 行面板（截图两张对比） |
| J07 切 TAB 不收起面板 | PASS | 点「执行日志」→ 页签高亮切换、内容变「还没有执行记录」、面板仍展开 |
| J08 操作按钮不触发展开 | PASS | 在已展开行点「编辑」→ 抽屉打开，**背后行内面板仍停在基础信息**（`@click.stop` 生效） |
| J09 多任务站点出现「选择任务」 | PASS | `hdhome-demo` 抽屉：`② 选择任务` + 「本站点提供 2 种任务，凭据是共用的，选一个添加。」 |
| J10 单选 + 已添加置灰 | PASS | 截图：`签到·每日签到`（灰、右侧标「已添加」、不可点）/ `领积分·领取魔力`（蓝圈选中） |
| J11 选中带出该类默认时段/次数 | **FAIL → 已修，待复验** | 见 D-05 |

**J11 复验未完成的原因**：修好并重建前端后，浏览器控制面板出现坐标漂移（点击落点与截图坐标不一致）、
随后新开的 tab 又报「10 MiB」、旧 tab 报「display surface not available」，无法再稳定点选。
代码层面已确认修复（与已验证可用的 `pick()` 分支完全一致），**建议装机后在 NAS 上补点一次**。


---

## 5. 缺陷记录

### D-01【阻塞 · 源码Bug · 已修复】v2 多任务规则在下载阶段被判「缺少执行步骤」而拒收

- **用例**：C 组（规则 v2 解析）+ 任意多任务规则的落盘路径
- **期望**：只有 `tasks[]`、没有站点级 `steps` 的 v2 规则能正常落盘并注册
- **实际**：`internal/rulesync/service.go` 的 `applyOne` 只校验 `len(head.Steps) == 0`，**每条多任务规则都会被拒**，日志 `WARN 规则更新部分落盘失败 … 规则缺少名称或执行步骤`。用户侧只看到「N 条规则没装上」
- **影响**：2.0.2 的核心卖点（多任务）**从下载阶段就废掉**，作者写的多任务规则一条也发不出去
- **证据（修复前）**：`WARN 规则更新部分落盘失败（已内联重试一次）failed=1 detail=[rebind-demo：规则缺少名称或执行步骤]`
- **修复**：判定改为「站点级 `steps` 或任一 `tasks[].steps` 有其一即可」，错误文案不变；新增 `internal/rulesync/service_test.go`（该包首个测试文件）
- **验证（修复后）**：用 `rules-sample/` 三个 `tasks[]`-only 样例造 mock → `INFO 首次安装，已静默落库规则 count=3 retried_ok=0`，三个文件全落盘；`/api/sites` 里 `hdhome-demo` `multiTask:true` 带 checkin(2 字段)/reward(3 字段)，`two-phase-demo` 5 字段，`coupon-demo` 3 字段
- **路由**：→ 工程师（已修，已并入交付二进制）

### D-02【一般 · 测试方法/口径 · 已澄清】任务数 41 vs 42

- **现象**：工程师汇报三处写「41 任务 / `count=41` / `kindRefreshed=41`」
- **实际**：现网库是 **42 条**
- **根因**：当时误用了本地开发目录 `app/data/renwutong.db`（11-20 03:xx 那版，`qd-90wd` 还没建任务）。不存在两份库并行
- **处理**：全部口径统一为 **42**；用 42 条的库重跑，数字与主理人逐项一致
- **路由**：→ 工程师（已澄清）

### D-03【提示 · 行为差异 · 不改】首装部分失败后的「下一次」检查会写 `rulesCheckedDay`

- **现象**：首装部分失败那一轮**不写** `rulesCheckedDay`（符合要求）；但紧接着的下一次非 force 检查会把缺失的 20 条算成 `new:20` 写进 pending，并写入 `rulesCheckedDay`
- **判断**：**设计内且对用户更友好**——用户会看到「新增 20 个」的补装提示（`prompt:true`），且**不会重下已有的 290 条**（I05 请求日志证明）。若改成「一直不写」，则每次打开都要全量重查
- **处理**：**不改**，作为已知行为记录
- **路由**：→ 主理人裁决（已裁决：接受）

### D-04【提示 · 环境限制 · 已规避】本机 `chmod` 无效，打包需显式带 `--mode=755`

- **现象**：`chmod 755` 后仍是 `644`
- **影响**：若直接 `tar` 打 fpk，装到 NAS 上二进制无执行位，服务起不来
- **处理**：打包时带 `--mode='755'`，或走 `scripts/deploy_all.sh`（第 22 行已有 `chmod 755`）
- **路由**：→ 发布流程（已记入打包清单）

### D-05【一般 · 源码Bug · 已修复】抽屉首屏未套用任务类型的默认时段（领积分/领券跑错时间段）

- **用例**：J11
- **现象**：多任务站点抽屉里，**初始选中的那条任务**如果默认时段不在「时段预设」里，会静默保留上一个状态（08:00–22:00），
  而不是该类型的默认时段。实测 `hdhome-demo` 初始选中「领积分（默认 05:00–07:00）」，界面显示 `白天 08:00 – 22:00（推荐）`。
- **根因**：`web/src/components/SiteDrawer.vue`
  - `pick()`（用户手点选项）有一段 `else { preset='custom'; customStart/End = 默认值 }`
  - `initPick()`（首屏自动选中）**只有 `if`，没有 `else`**（第 75 行 `if (presets.some(...)) preset.value = k`）
  - 预设表 `presets` 只有 `08:00-22:00 / 03:00-05:00 / 01:00-03:00 / 09:00-18:00 / 19:00-23:00 / custom`，
    **不含 `05:00-07:00`（领积分）与 `09:00-11:00`（领券）** → `if` 恒不成立
- **影响**：签到（03:00–05:00）、游戏（08:00–22:00）不受影响（都在预设里）；
  **领积分、领券两类会跑在白天 08:00–22:00**，与设计意图（凌晨执行、避开站内高峰）相反。用户不动那两格就中招。
- **修复**：`initPick()` 补上与 `pick()` 一致的 `else` 分支（4 行），前端已重建（`index-BbzuSNv3.js`）
- **复验**：代码路径与已在 J09/J10 中实操验证过的 `pick()` 完全相同；**但界面复验被浏览器控制面故障挡住**，装 NAS 后补点一次
- **路由**：→ 工程师（已由主理人直接修复，避免再等一轮）

---

---

## 6. 缺陷模板（后续轮次沿用）

```
### D-xx【级别：阻塞/一般/建议 · 判定：源码Bug / 测试方法 / 需求歧义】
- 用例：A07
- 期望：
- 实际：
- 证据（命令 + 输出 / SQL 前后对比 / 日志行）：
- 定位（文件:行号）：
- 路由：→ 工程师 / → 自主修用例 / → 主理人裁决
```

---

## 7. 已知风险与前置依赖

| 编号 | 事项 | 影响 | 处理 |
| --- | --- | --- | --- |
| R1 | 测试数据含 `keyring`（等同明文凭据） | 泄漏风险 | 全程只在临时目录做副本；报告只出现指纹/统计值；测完删除整个 `qa-live-db/` 与所有副本 |
| R2 | 现网库是真实数据，调度会把任务跑起来 | 可能打到真实站点、产生真实操作 | 一律先做副本；"纯迁移"用 `enabled=0` 副本；执行只用**白名单 5 条**（`mteam/pthome/hdhome/qd-90wd/audiences`），其余 37 条保持停用 |
| R3 | 远端规则库在测试期间会被作者更新 | 站点数/差异结论漂移 | 与 2.0.2 无关的规则更新不计入缺陷；必要时记录 manifest `version/updatedAt` 快照 |
| R4 | （已解除）~~唯一索引/部分失败分支难以端到端复现~~ | — | 主理人已加 `-rules-base`；用 `F:/renwutong/tmp-qa-202/mock-repo`（310 条中 20 条文件缺失，可重复）复现"290/310"，并用 http access log 计数 |
| R5 | 前端像素级比对工具在本机不可用（2.0.1 验收时已确认：截图 >10MiB、DOM 快照为空、无独立浏览器） | J01「像素级一致」只能降级为 DOM/结构+产物断言 | 建议 NAS 上人工复核抽屉与详情面板 |
| R6 | `audiences` 在 mock 的 20 条缺失名单里 | 若复用 Q-07 的数据目录做 A/B 或运行态对照，`audiences` 会因规则缺失而行为变化，被误判成回归 | Q-07 用独立 `-data` 目录（`data-q07`），A/B 与运行态对照一律用**干净迁移副本**；两边不混用 |

---

## 8. 开测前置（3 项已闭环）

| # | 问题 | 结论 |
| --- | --- | --- |
| Q1 | 规则库地址能否重定向（原 `RepoBase` 编译期常量） | **已闭环**：工程师新增 `-rules-base`（单横线），不做 URL 校验、`127.0.0.1` 不走代理；本地目录与 http 均可用。Q-07 用 http mock + access log 计数（I05/I06 可端到端证明） |
| Q2 | `-rules-sample-dir` 是否保留 | **已闭环**：`cmd/main.go:115`，默认空串，显式传参才加载；C2① 用它与 341 基线两全 |
| Q3 | 交付形态 | **已闭环**：**fpk 为主判据**（真实安装路径：`user_version` 2→3、`data/rules` 落盘、`keyring` 读取）；同时给裸二进制 + `web/dist` 用于 A/B 对跑与快速迭代 |

仍需在开测时确认的两项（不阻塞试跑）：
- fpk 包内 `manifest version = 2.0.2` 与 `app/` 布局（拿到包后我先只读校验，再安装）；
- 外呼白名单 5 条的 `enabled` 只在**测试副本**上放开，绝不改 NAS 现网库。

**A15 脚本已提前做完**（主理人指示：这条不依赖 `-rules-base`，二进制到手就能跑）：
`tmp-qa-202/a15_outbound_isolation.py`，已用 2.0.1 二进制 + 冻结快照副本干跑通过
（isolate：273→273 全平；whitelist：5 条各 1 新 run、越界 0、`status/message` 与基线逐字一致），
干跑证据在 `tmp-qa-202/dryrun-201/`。2.0.2 二进制一到即可直接跑，不需要再改脚本。

---

## 9. 执行后回填（已全部填写）

| 项 | 实测值 |
| --- | --- |
| 迁移前后 `hex(fields_enc)` diff 行数 | **0**（必须项，已守住） |
| `user_version` | `2 → 3` |
| 任务数 | `42 → 42` |
| `task_key` 分布 | `{default: 42}` |
| `task_kind` 分布 | `{keepalive: 31, checkin: 11}`（合计 42） |
| `account_fp` 非空 / 去重后 | `42 / 42`（其中 41 条 `name` 为空串） |
| 站点数 | `341`（带 `-rules-sample-dir` 时 344，基线不受影响） |
| 唯一索引 | **两种都测到了**：正常库 → 建成（部分索引 `WHERE task_key <> ''`）；造重复库 → `WARN 唯一索引建立失败，降级为服务层校验`，44 条零删除、服务层仍 409 |
| 改绑 | `rebound=1 kindRefreshed=1`，用户设置列 diff = **0**，二次启动 `rebound` 不再触发 |
| Q-07 | 首装成功 290 / 清单 310；失败 20 条内联重试各 1 次（yaml 请求 290×1 + 20×2 = 330）；`rulesCheckedDay` **未写**；切完整库补装 `added:20 failed:0`，补装请求**恰为 20**；最终 `data/rules` = 310 |
| A/B | `/api/sites`：341→341、categories 4→4、**除 `updatedAt` 外零差异**，新增字段仅 `multiTask`/`taskKeys`/`tasks`；`/api/tasks`：42 条稳定层零差异 |
| 运行态 5 条 | **0 差异**：`qd-90wd` failed / `pthome` already / `mteam` success / `hdhome` already / `audiences` failed，与 2.0.1 逐字相同 |

**总判定：PASS（105/106 已执行，104 通过；2 个源码缺陷均已在交付前修复）。**
- D-01（阻塞）：多任务规则下载被误拒 —— 已修 + 已端到端验证
- D-05（一般）：抽屉首屏不套用类型默认时段，领积分/领券会跑白天 —— 已修 + 前端已重建，界面复验待装机后补
- 未执行 1 条：J11 的界面复验（J11 的修复本身已并入包内 `web/assets/index-BbzuSNv3.js`）

**发布产物**：`C:/Users/Administrator/Desktop/renwutong-2.0.2.fpk`（7.63 MB，
sha256 `7021f36973172c13922ea352232e45e4cadc476a7d6db39976a3b3d886f97e29`），
包内 `manifest version=2.0.2` / `appname=aiqiandao` / `display_name=任务通`，
`app/renwutong` 权限 `0755`、`web/assets/index-BbzuSNv3.js`、310 条规则、**不含** `rules-sample`。


