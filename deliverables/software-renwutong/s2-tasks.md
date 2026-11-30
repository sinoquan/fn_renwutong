# S2 任务分解（接入主程序）

> 配套：`sidecar-plan.md` §3（三条链路）、`s1-cli-contract.md`（CLI 契约）、`s1-script-api.md`、`s1-script-whitelist.md`。
> 粒度与 `browser-p0-tasks.md` 一致：**能直接照着做**，带文件锚点（行号为 2.0.103 基线，改动前请重读文件确认）与验收命令。
> 阶段一先建闸、不动业务；阶段二五环各一个 commit。

---

## 0. 边界（先读这段）

| 规则 | 说明 |
|---|---|
| **动 `internal/browser` 需 team-lead 批准** | P0 刚验收通过。S2 为了"统一"去动它，等于把已验证的东西重新变成未验证的。两条执行器**并存不合并**。 |
| **判定权不外移** | sidecar 只回答"页面发生了什么"。`html.combined` 当 `stepResp.Body` 进 `judgeAll`；sidecar 返回的任何字段都不构成"成功"。 |
| **`internal/sites` 不 import sidecar 依赖** | 与 P0 同一条：接口在 sites 侧，实现另起包。 |
| **不改 551 条纯 HTTP 规则** | `transport` 缺省 = http；sidecar 只认显式声明。 |
| **工程闸：`GOOS=linux go build ./...` 与 `go vet`** | 开发机是 Windows，`proc_unix.go` 在本地**根本不会被编译**（走的是 `proc_windows.go` 桩）。真实代码路径只在交叉编译时才被检查 —— **不跑这条闸，Linux 侧的编译错误要到 NAS 上才暴露**。 |

### 决策 0（✅ **已批准**，2026-11）：S2 用「每次 spawn CLI」而不是「常驻 HTTP 服务」

`sidecar-plan.md` §2.3 原定"HTTP 127.0.0.1 + token + SSE 的常驻进程"，但 **S1 实际交付的是 CLI**（`run-task.mjs --task -`，stdin 进 / NDJSON 出）。两者对本项目意味着：

| | 常驻 HTTP + SSE（原设计） | 每次 spawn CLI（**建议**） |
|---|---|---|
| 新增组件 | HTTP server、端口、token、探活、重启、并发闸 | **零**（S1 已验证：冷启动 1.8~2.0s，含浏览器启动） |
| 端口冲突/僵尸进程风险 | 有（需 S1 那套四层回收再写一遍） | 无（进程随 run 结束，`exit` 钩子已覆盖） |
| 单任务成本 | 复用浏览器可省 ~150ms | 每任务多 ~150–300ms |
| 40 任务/日 的影响 | — | 累计多 ~2 分钟后（调度窗口 30 分钟） |
| 契约的"可观测结构" | NDJSON 行结构 | **完全相同的 NDJSON 行结构** |

**建议：S2 用 stdio（spawn per run）**，把常驻 HTTP/SSE 推到"并发或吞吐成为瓶颈"时再做（触发条件写在此：单日浏览器任务 > 200 次，或平均排队 > 60s）。**理由不是我偏好简单，而是 S1 的实测数据表明它已经够用，而常驻方案要把进程组回收、端口、token、并发闸再实现一遍 —— 那是把已验证的东西重新变成未验证的。**

**批准时附的三条 stdio 特有约束（常驻方案不存在的，已并入 T02/T03 验收）**：

| # | 约束 | 不做会怎样 |
|---|---|---|
| 1 | **`maxConcurrentSidecar = 2`**，超出**排队**（不是拒绝） | 调度器同时放 10 个到点 = 10 个 Chromium ≈ 4 GB |
| 2 | **kill 子进程必须杀整个进程组**（`syscall.Kill(-pid, SIGKILL)`） | 主程序 `kill -9` 子进程时，子进程里的 `process.on('exit')` 不会执行 → Chromium 留下 |
| 3 | **回退触发条件**：单日浏览器任务 > 200 次 **或** 平均排队 > 60 s，才做常驻 | 没有量化条件，"要不要改"会变成偏好之争 |

`sidecar-plan.md` §2.3/§3.1 已按此修订（stdio 定稿、HTTP+SSE 标 S3+ 可选，并诚实记录了原设计三个优点为何不成立）。

---

## 1. 阶段一：先建闸（不动业务）——1.5 人日

### T01 · 跨语言 reason 差集脚本（1.0 人日）

**为什么先做**：跨语言新增错误码，Go 侧**不会编译报错，只会静默降级**（未知 reason → 重试三次 + 三天后自动停用）。这是这轮唯一"不报错但会伤人"的缺陷类型。

**做**：`sidecar/tools/reason-diff.mjs`

| 集合 | 来源 | 说明 |
|---|---|---|
| **A**（sidecar 真相） | `import { SCRIPT_FAIL_REASONS } from '../run-task.mjs'`、`import { FAILURE_KINDS } from '../src/page.mjs'` | **直接读枚举表，不扫字面量** —— 枚举表是代码里的真相 |
| **B**（Go 真相） | 解析 `internal/model/policy.go` 的 `reasonPolicies` + `plannedReasons`、`internal/sites/browser.go` 的 `EnvBlockedReason` | 解析失败要能被发现（见下） |
| **C**（字面量扫描） | 扫 `src/*.mjs` 与 `run-task.mjs` 的 `reason:` / `ctx.fail(` | 只用来抓"漏在枚举表外"的码 |

**判定与退出码**：

```
A − B 非空          → 致命（sidecar 产出、Go 不认识）      exit 1
C − B 非空          → 致命（有码没登记在两处任一）          exit 1
B − A 非空          → 提示（可能是预留/已废弃）            不退出
UNPARSED 非空       → 致命（值不是字符串字面量/空串/占位）  exit 1
任一集合解析出 0 项 → 致命（"解析失败"≠"确实没有"）        exit 1
```

**四条加固（每条都对应一次真实假绿/假红）**：

1. **`UNPARSED` 必须 exit 1**，不是 warn —— 差集脚本唯一价值是"能发现漏"；
2. **空串/占位（`''`、`'TODO'`、`SOME_VAR || ''`）也算 UNPARSED**（team-lead 补的：正则扫到了、结果为空，差集照样空）；
3. **集合解析出 0 项直接失败**（正则写错 ≠ 没有码）；
4. **故意造一个未知码，验证它会红**（不验证的闸等于没有闸）。

**挂两道闸**：`sidecar/package.json` 加 `"pretest": "node tools/reason-diff.mjs"`；Go 侧无改动。

**验收**：
```bash
cd sidecar && npm test                 # pretest 必然跑 reason-diff
# 手工验证闸有效：临时把某处 reason 改成 'browser_nonexistent' → 期望 exit 1 且打印 A-B
```

### T02 · sidecar 进程管理三约束（0.5 人日）

S1 已经在 sidecar 内部解决了，S2 只需在**拉起者**这一侧复制同样的严谨：

| 约束 | 实现要点 | 验证 |
|---|---|---|
| **进程组** | `Setpgid` 起；**主程序侧 kill 子进程时用 `syscall.Kill(-pid, SIGKILL)`（不能只 kill 直接子进程** —— `kill -9` 子进程时它内部的 `exit` 钩子不会跑）；再按 `--user-data-dir` 指纹扫 `/proc` 兜底 | 见下方「进程回收三步验收」 |
| **⚠️ 「Go 已经死了」这条路径必须单独覆盖** | `defer killGroup` 只覆盖**Go 还活着**的返回路径（成功/报错/ctx 超时/panic）。**Go 被 `SIGKILL` 时 defer 不执行**（SIGKILL 绕过 runtime），此时没有任何 Go 代码能杀 sidecar → 必须在 **sidecar 侧**做父进程看门狗（每秒检查 `ppid`，变成 1 即 `killNow()`） | 见下方三步验收的第 ③ 步 |
| **探活比端口更狠** | 若走常驻方案才需要；stdio 方案下改为"子进程退出码 + 首行 `start` 是否出现" | 首行不是 `start` → 判 `internal_error` 并 kill |
| **stderr 接进主程序日志** | `cmd.Stderr = logger`，且**脱敏**（cookie/token 键） | 故意让 sidecar 打 stderr → 主程序日志能看到 |

**进程回收三步验收（缺任一步，这条验收“能通过但什么都没证明”）**

| # | 动作 | 断言 |
|---|---|---|
| ① | 跑一次**会真的拉起浏览器**的任务，任务进行中 | `ps -eo comm= \| grep -c chromium` **高于基线**（**先证明它起过** —— 否则杀掉一个还没拉起浏览器的 sidecar 也会“回到基线”） |
| ② | 在浏览器活着时 `kill -9` 主程序 | — |
| ③ | 5 s 后 | 计数**回到基线**（不是“等于 0”：NAS 上用户自己的 Chrome 平时就在跑，“归 0”是永远不成立的断言） |

> **不要复用 P0 的 `Pdeathsig: syscall.SIGKILL`**，两处会错：
> ① SIGKILL 打给 node 不会触发它的 `SIGTERM` 处理器 → Chromium 照样留一堆；sidecar 必须收到 **SIGTERM** 才能走 `killNow()`；
> ② Go 的 `Pdeathsig` 绑的是**创建子进程的那个 OS 线程**，runtime 回收空闲线程时会误发信号 → **正在跑的签到被误杀**（sidecar 单次最长 45 s，误杀等于白丢一次签到）。P0 生命周期短 + 用 SIGKILL 掩盖了这个坑。
> **能复用的实现，不一定能复用的前提。**

**验收**：`go build ./... && go test ./internal/...` 绿；`GOOS=linux go build ./...` 绿（见 §0 工程闸）；手工跑一次任务后临时目录无残留。

---

## 2. 阶段二：五环接入（每环一个 commit）——6 人日

### T03 · 调度：规则声明 `transport: sidecar`（1.5 人日）

**改哪些文件**

| 文件 | 锚点 | 改什么 |
|---|---|---|
| `internal/sites/rule.go` | `StepSpec`（`:66`） | 加 `Script *SidecarSpec`（`yaml:"script"`）；`Transport` 已存在，新增合法值 `"sidecar"` |
| 同 | `RuleSite`（`:105`） | 加 `sc SidecarRunner` 字段 + `SetSidecarRunner`（**照抄 `SetBrowserRunner`（`:122`）的形状**） |
| 同 | `runSteps` 循环（`:503`） | 在 browser 分支之后加一个 `if step.Transport == "sidecar"` 分支，产出同样转成 `stepResp` 汇合 |
| 新 | `internal/sites/sidecar.go` | `SidecarSpec`/`SidecarResult`/`SidecarRunner` 接口 + `sidecarFail(reason,kind,msg)`（**复用 `browserFail` 四通道）** |
| 新 | `internal/sidecar/driver.go` | spawn CLI、读 NDJSON、转发进度、错误分类 |
| `cmd/main.go` | `:310`-`:315` 之后 | 注入 sidecar runner（沿用 `browserGate` 形状：读 `sidecarEnabled` 设置，默认关） |
| `internal/server/server.go` | `:377` 附近 | `/api/overview` 加 `sidecar{available,version,limit}`；`GET/PUT /api/settings` 加 `sidecarEnabled` |
| `web/src/views/Settings.vue` | 浏览器卡片之后 | 「Sidecar」卡片（开关 + 可用性 + 说明"规则库等同可执行代码"） |

**并发闸（决策 0 约束 1）**：`internal/sidecar` 内用 `sem := make(chan struct{}, 2)`；拿不到就**阻塞排队**（带 `ctx` 等待，任务总超时 120 s 自然兜底），**不要 return 拒绝** —— 每个 run 只有 ~2 s，排队比报错体验好。日志里要能看到"排队等待 xx ms"，否则用户会以为卡住。

`sidecar_busy` 因此只在**防御性硬上限**（如积压 > 8）时出现，处置是 **`{Retryable: true}`（重试、不计失败、不推送）** —— 按"会不会自愈"判据：容量类会自愈。**不要按历史上的"容量类不重试"实现**，那条已被 §3.3 的修订否掉。

**不要做**：不动 `internal/browser`；不动 `judgeAll`；不改 `netx`。

**验收**：一条 `transport: sidecar` 的规则能被解析（`go test ./internal/sites` 断言 551 条规则解析数不变、warning 数不变）；`sidecarEnabled=false` 时该步骤报 `failed` + `reason=sidecar_disabled` + `EnvBlocked=true`；**`GOOS=linux go build ./...` 通过**（见 §0 工程闸）。

**回退触发条件（写进代码注释，不只是文档）**：`internal/sidecar` 包注释里写明 —— *"当前是 stdio（每次 spawn）；若单日浏览器任务 > 200 次或平均排队 > 60 s，才考虑改常驻 HTTP+SSE（见 `sidecar-plan.md` §2.3）"*。理由：没有量化条件的"要不要改"会变成偏好之争。

### T04 · 凭据：解密后随请求传（0.5 人日）

- 复用 `scheduler.decryptFields`（`:550`）的产物 **只在内存**；
- 组 `task.json` 时写 `vars`（清单 `params` 声明的键），**其余丢弃**；
- 任务结束（成功/失败/超时）后**不保留**：不写 `runs.detail`、不进日志；
- sidecar 侧无数据库访问（S1 已保证）。

**验收**：跑一次任务后 `grep -r "<cookie 前 8 位>" data/` 命中 0；`ps aux | grep run-task` 在任务结束后无残留（凭据不进 argv —— S1 契约 §1 已强制 `--task -`）。

### T05 · 进度：NDJSON `step` 行 → `/api/live`（1.0 人日）

- `internal/sidecar/driver.go` 逐行读 stdout（`bufio.Scanner`，**放宽 buffer**：单行可能 >64KB，见契约 §2.2 的 512KB 上限）；
- 每读到 `type:"step"` → `sites.ReportProgress(ctx, name)`（**已导出，别自己造通道**）；
- `scheduler` 侧已有 `WithProgress` → `setStep` → `/api/live`，**前端零改动**；
- 读到终态行（`result`/`error`）后**停止读**并 `Wait`，防止管道阻塞。

**验收**：执行控制台能看到 sidecar 的分步进度（步骤名与脚本 `ctx.step()` 入参逐字一致）；`/api/live` 的 `running[].step` 能跟上。

### T06 · 判定 + 失败分类（1.5 人日）

- `result.html.combined` → `stepResp{Body, Code: status, URL: url, Data: data}`，**作为最后一个步骤**交给 `judgeAll`；
- `extractAll` 读 `stepResp.Data`（`s1-cli-contract.md` §2.3 已定"同名 key data 优先、body 兜底"）；
- `error` 行 → `sidecarFail(reason, kind, message)`：`reason` 直接落 `RunResult.Reason`；`kind` 落 `Data["kind"]`；
- **环境类判定**：`sites.EnvBlockedReason` 已含 `browser_home_unwritable`/`playwright_missing`；sidecar 自有 env 码若新增，**必须三处一起**（`EnvBlockedReason` + `reasonPolicies` + `producedReasons`）；
- **`EnvBlocked` 只给环境类**；`script_invalid` 不带（`s1-cli-contract.md` §4.0）。
- **资源类 reason 必须原样透传**（`sidecar_busy` / `browser_busy` / `browser_session_lost`）：它们靠 reason 行拿到"重试、不计失败"，**不要把它们改写成 `sidecar_unavailable` 或 `script_step_failed`** —— 那会把"会自愈"错判成"装东西/改脚本才能好"。
- **`captcha_required` → `model.StatusManual`**（不是 `StatusFailed`）。注意 `isFailure()` **包含 `StatusManual`**，所以"不计失败"必须靠 `reasonPolicies["captcha_required"] = RunPolicy{Notify: true}`（`CountFailure` 去掉）覆盖；**不要**为它改 `isFailure`/`countsAsTaskFailure`。

**验收**：
- 把 sidecar 返回的 html 改成"已签到"文案 → 任务状态变 `already`（证明判定没被篡权）；
- 三条失败：白名单拦 → `host_not_allowed`；选择器错 → `script_step_failed/selector_timeout`；sidecar 没起来 → `sidecar_unavailable` + `EnvBlocked=true`；
- 三条都**不触发三天自动停用**（查 `fail_days=0`、`enabled=true`）；
- **资源类专项**：人为把并发闸压到 1 并同时起 3 个任务 → 后两个产生 `sidecar_busy` → 断言 **`fail_days` 不增长**、且按策略会重试；
- **超时的 `kind` 要区分**：整次执行超时（sidecar 未在预算内结束）应报 `kind=unclassified`（或省略），**不要复用 `nav_timeout`** —— 那是"导航超时"的细分，混用会让"按 kind 统计失败原因"把所有整次超时都算到导航上。
- **captcha 专项**：`last_status=manual`、`fail_days` 不增长、**且进了通知队列**（"这个站要你去点一下"是该叫人的第三类）。

### T07 · 落库 + 通知（1.0 人日）

- `scheduler` 已有 `InsertRun`（`:167`）与 `notifyIfNeeded`（`:463`），**不改逻辑**；只需保证 `RunResult` 字段齐（`Detail`/`Data`/`Reason`/`EnvBlocked`）；
- reward 抽 extraction 不变（`rewardFrom` 吃 bodies）；
- 日报口径的已知限制沿用（`prd-browser.md` §4.4：环境失败会计入日报失败数）。

**验收**：`runs` 表能看到 sidecar 任务的 `status/message/detail`；环境失败不进通知队列。

---

## 3. 验收（team-lead 执行）

| # | 项 | 判据 |
|---|---|---|
| 1 | 端到端 | 一条真实站点任务：控制台有分步、判定与页面事实一致 |
| 2 | 失败三连 | 白名单拦 / 选择器错 / sidecar 没起来：状态正确，且 **`fail_days=0`、任务未被停用** |
| 3 | 闸有效 | `reason-diff` 在"故意加未知码"时 exit 1 |
| 4 | 零回归 | 551 条纯 HTTP 规则解析数、warning 数不变；抽样 20 条耗时 ±5% |
| 5 | 提交粒度 | `git log` 至少 5 个提交（每环一个） |

---

## 4. 明确不做

- 不做常驻 HTTP/SSE（除非 T0 决策被否决）；
- 不做多实例池、不做脚本热重载、不做下载/上传动作库（S3）；
- 不动 `internal/browser`、不动 `judgeAll`/`rewardFrom`/`looseOk`；
- 不做"sidecar 自己判成功"的任何通道。

---

## 5. 工时汇总

| 任务 | 人日 |
|---|---|
| T01 reason-diff（含加固与 pretest） | 1.0 |
| T02 进程管理三约束 | 0.5 |
| T03 调度 | 1.5 |
| T04 凭据 | 0.5 |
| T05 进度 | 1.0 |
| T06 判定 + 失败分类 | 1.5 |
| T07 落库 + 通知 | 1.0 |
| **合计** | **7.0** |

> 比 `sidecar-plan.md` 原估 6 人日多 1 人日，增量来自 **T01 的机械闸**（stdio 方案本身不加工时：它减掉了常驻方案要写的端口/token/探活/并发闸）：跨语言错误码是这轮唯一"不报错但会伤人"的缺陷类型，值得单独一个任务。

## 6. 契约锚点索引（改代码前对照）

| 要解决的问题 | 看哪一节 |
|---|---|
| NDJSON 行结构与字段 | `s1-cli-contract.md` §2.1 / §2.1.1（kind 8 项） |
| `html` 形状与截断 | 同 §2.2（含"补帧未实测"标注） |
| 退出码与 reason 的关系 | 同 §3 / §4（含**谁能产出**列） |
| 两条通道（声明 vs 分类） | 同 §4.1 |
| 三档 host 判据、三个易错点 | 同 §4.1 |
| launcher 三约束 | 同 §0.1 |
| 成功/失败真机样例 | 同 §7.1 |
| 脚本 API（`ctx.deadline`/`fail`/`tmpDir`） | `s1-script-api.md` |
| 白名单与 hash、沙箱边界 | `s1-script-whitelist.md` |
