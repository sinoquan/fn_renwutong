# Sidecar 立项方案（通用执行器）

> 结论先行：**sidecar 是对的方向，但"对"的是"把浏览器自动化从 Go 里拿出去"这件事，不是"再造一个平台"。**
> 运行时选 **Node 22 + Playwright**；浏览器**复用 NAS 已装的 Chromium**；通信走 **HTTP(127.0.0.1) + token + SSE 流式回传进度**；脚本**只来自规则库**；凭据**每次随请求传、不落盘**。
> P0（`internal/browser`）**到此为止，不再往里加点击/填表/多步**。它保留的价值是"极少数只需打开页面就能判定的站"，作为过渡而非主干。
> 文档不含实现代码；S1–S4 合计 **19 人日**（不含 S4 可选部分）。
>
> 🔒 **契约冻结**：S1 开工后，**§2（五个决策）与 §3（三条链路）冻结**，只允许修改 §4 的进度与验收。要改架构，先停下来对齐，不要在实现过程中顺手改契约 —— 否则实现方与文档会各走一条路，最后对不上。

---

## 1. 定位（先验证 team-lead 的判断）

### 1.1 我确认三条，但要把第三条说得更锋利

| team-lead 判断 | 我的结论 | 补充理由 |
|---|---|---|
| **P0 到此为止**，不要在 Go 里加 P1 | ✅ 同意，且建议**明确写进代码注释**，防止下一轮"顺手加个点击" | P0 的 `BrowserRunner` 接口只有 `RunStep`（打开页面→交回 HTML）。加"点击/填表"必然要给接口加参数化动作列表，那就等于**在 Go 里重造 Playwright 的动作层** —— 而 Playwright 的动作层包含自动等待、可操作性检查、滚动、重试、影子 DOM、iframe 穿透，这些我们一条都写不对。**宿主选错，越努力越远。** |
| **sidecar = 通用执行器**，主程序只管任务/调度/凭据/落库/通知 | ✅ 同意 | 补充：主程序还必须保留**判定权**（见 §3.1）。sidecar 只回答"页面发生了什么"，不回答"这次算不算成功"。 |
| **规则 DSL 不要强行统一** | ✅ 同意，而且这是本次立项最该被写死的一条 | 现有 YAML 的 `steps` 是"一串请求"，缺变量运算、循环、条件等待、错误分支。往 YAML 里加 `if/when/loop` 会立刻变成"用 YAML 写程序"——**DSL 一旦长了判断能力，写它的成本和调试成本都会超过直接写 JS**。而 JS 已经有调试器、堆栈、包管理。 |

### 1.2 两套执行器"并存不合并"的具体形态

```
                    ┌─────────────────────────────┐
   规则库(551 条) ─→│  Go 主程序（唯一产品）        │
                    │  调度 / 凭据(AES-GCM) / 判定 │
                    │  /api/live 进度 / 落库 / 通知 │
                    └──────┬───────────────┬──────┘
                           │ 进程内         │ HTTP+token+SSE
                    ┌──────▼──────┐  ┌─────▼──────────────┐
                    │ 纯 HTTP 引擎 │  │ sidecar（Node 22） │
                    │ 551 条规则   │  │ Playwright 脚本     │
                    │ 一行不改     │  │ 只执行、不判定      │
                    └─────────────┘  └────────────────────┘
```

**关键约束（两条执行器之间的缝合线）**：

1. **规则层用两个不同字段区分**，而不是同一个 DSL 加分支：纯 HTTP 规则继续用 `steps:`；需要浏览器的站点用 `scripts:`（见 §2.4）。两者互不识别对方的字段，YAML 未知键本来就被忽略 → **551 条规则零回归**。
2. **两条路径汇合在 `model.RunResult`**：sidecar 回来的是"渲染后的 HTML/状态码/截图路径/结构化数据"，仍然交给现有 `judgeAll(…check…)` 判定。**这样"判定逻辑"只有一份**，P0 建立的这条边界要继续守。

### 1.3 我不建议做的事（写下来防复发）

- ❌ 在 Go 里实现 Playwright 的动作语义（哪怕只加 click/fill）。
- ❌ 让 sidecar 自己判"成功"、自己写库、自己发通知。
- ❌ 给 YAML 增加 `if/loop/retry` 语法糖。
- ❌ 把 551 条纯 HTTP 规则迁到 sidecar（运行时从 13 MB 变成 13 MB + 300 MB 起，收益为零）。

---

## 2. 五个决策（每个都给推荐值 + 理由 + 反方意见）

### 2.1 运行时：**Node 22 + Playwright**（推荐）

**理由（决定性的一条）**：**Python 版 Playwright 内部就是 Node。** `pip install playwright` 装出来的包里带一份它自己的 Node driver，Python 只是发指令的壳。选 Python = **在系统上同时存在 Python 运行时 + 一份捆绑 Node**，我们既多背一个运行时，又没绕开 Node。

| 维度 | Node 22 | Python 3.11 |
|---|---|---|
| 实际运行时数量 | **1** | **2**（Python + Playwright 自带 node driver） |
| 与上游同步 | Playwright 是 Node 项目，新特性先到 | 包装层，通常同步但偶有滞后 |
| NAS 安装成本 | 官方 tarball 解压即用（**推荐**），或 fnOS 包管理器 | 需 python3 + venv + pip，且 venv 路径要进 systemd/启动脚本 |
| 依赖体积 | node 二进制 ~48 MB + node_modules ~35 MB | python 运行时（系统已有）+ site-packages ~90 MB + 捆绑 driver |
| 与 Go 的 IPC 成本 | 无差别（都是 HTTP） | 无差别 |
| 调试 | `node --inspect` + Playwright Trace Viewer | 同上但多一层 |
| 团队熟悉度 | 前端已有一份 JS 心智（fe-dev） | 未知 |

**推荐：Node 22 LTS**。反方意见（Python 更好）只有在"团队只熟 Python"时成立 —— 本项目 Vue 前端在场，JS 不是陌生人。

### 2.2 浏览器来源：**复用系统 Chromium + 保留自带后路**（推荐）

**推荐做法**：
```js
chromium.launch({
  executablePath: '/usr/bin/chromium',       // 系统那份
  headless: true,
  args: ['--no-sandbox', '--disable-dev-shm-usage', '--disable-breakpad'],
  env: { HOME: tmpHome, XDG_CONFIG_HOME: tmpHome, XDG_CACHE_HOME: tmpHome },
})
```
安装时 `PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1`，**默认不下载自带浏览器**。

**理由**：
- 包体积：自带一份 Chromium 解包 ≈ **300 MB+**，而我们已经有 155 版本实测可用；
- P0 已经踩平了 `HOME/XDG` 那个坑（不给就静默退出、退出码 0），**这条经验对 sidecar 同样成立**，必须照抄；
- NAS 磁盘不是无限的，且 fnpack 打包体积直接影响升级下载。

**验证结论（已在用户 NAS 上真机完成，2026-11）：通过，且不需要自带浏览器。**

```
Node 22.23.5              官方 tarball 解到 /opt/renwutong-sidecar/node   7s
playwright-core 1.65.1    只装 1 个包（未下载任何浏览器）                 4s
驱动系统 Chromium 155     启动 145ms，browser.version() = 155.0.8059.79
example.com               836ms 加载完成
PSS 峰值                  409MB（比 P0 的 461MB 还低）
磁盘占用                  217MB（Node 运行时为主 + 依赖 14MB）
```

**一条比预期更好的结果**：用 Playwright + 系统 Chromium 打开 52pojie，`https://www.52pojie.cn/` 与 `/index.php` 都是 **200、完整 72 KB 页面、无验证码**；而**同一台机器、同一个 IP**，HTTP 引擎拿到的是 403 + 验证码页。说明该站 WAF 拦的是"不像浏览器的请求"，不拦真浏览器。
→ 这改变了 P2 的预期：**"过 JS 挑战"这类站现在有解**，不必等人工在环；人工在环只留给"按 IP 弹图片验证码"那一类。

> 唯一未验完：`home.php?mod=task` 返回 200 但 `innerText` 为空（可能是登录态或 frameset），不影响兼容性结论，S1 期间确认。

**后路（若驱动不了 155）**：**不要动系统那份 `/usr/bin/chromium`** —— 它可能被别的应用用着，替换它等于给整机埋雷。正确做法是只往 sidecar 目录装 Playwright 配套的 Chromium：

- （**当前不启用后路**：验证已通过，sidecar 自身磁盘占用 ≈ **217 MB**，主要是 Node 运行时 + 14 MB 依赖；下排数字仅在未来必须自带浏览器时才适用）
- 下载体积 ≈ **+170 MB**；解包后磁盘 ≈ **300~400 MB**（默认还带一份 `headless_shell`，若当前 Playwright 版本支持 `playwright install chromium --no-shell`，可跳过它、磁盘省近一半 —— **按版本实测再定**）；
- `PLAYWRIGHT_BROWSERS_PATH` 指到 sidecar 目录（不进 `~/.cache`），卸载/回滚就是删目录；
- 此时 `executablePath` 不再需要，但 **`HOME`/`XDG` 那条硬约束仍然要保留**（实测与"哪份二进制"无关）。

**判定门槛**：S1 若在系统 Chromium 上连续 3 次跑通且无 API 报错 → 定稿复用；否则切自带。

### 2.3 通信协议：**stdio（每次 spawn CLI）——S2 定稿；HTTP+SSE 退为 S3+ 可选**

> 🔓 **本节经 team-lead 批准解冻并修订（S1 结束后）**。原设计是"常驻 HTTP + Bearer token + SSE"，但 S1 实际交付的是 CLI（`run-task.mjs --task -`，stdin 进 / NDJSON 出）。**S2 定稿为 stdio**，理由与"不要把已验证的东西重新变成未验证的"一致：常驻方案要在主程序里再实现一遍进程组回收、端口、token、并发闸 —— 那三样恰好是 S1 花两轮才验干净的（`kill(-pgid)` 打不到 renderer、HOME 不可写、CLI 退出不清理）。改用 stdio 后，**"进程随 run 结束"本身就是最可靠的回收**。

**S2 的传输契约（定稿）**：`spawn(node, run-task.mjs, --task -)` → 请求体从 **stdin** 传 → 结果走 **stdout 的 NDJSON** → 日志走 stderr。节点结构与 `s1-cli-contract.md` §2 **完全相同**（`start`/`step`/`log`/`result`/`error`），所以将来换成常驻方案时，行结构不用改。

**stdio 特有的三条约束（常驻方案没有的，必须显式写死）**：

| # | 约束 | 不做的后果 |
|---|---|---|
| 1 | **并发上限 `maxConcurrentSidecar = 2`，**超出**排队**（不是拒绝） | 调度器同时放 10 个到点 = 10 个 Chromium ≈ 4 GB。每个 run 只有 ~2 s，排队比报错体验好；排队由任务总超时（120 s）自然兜底 |
| 2 | **kill 子进程必须杀整个进程组**（`syscall.Kill(-pid, SIGKILL)`），不能只 kill 直接子进程 | 主程序 `kill -9` 子进程时，子进程里的 `process.on('exit')` **不会执行** → Chromium 留下来 |
| 3 | **回退触发条件（与 S4 同构）**：单日浏览器任务 > 200 次，或平均排队 > 60 s，才做常驻 | 没有量化触发条件，"要不要改常驻"会变成偏好之争 |

**为什么原设计列出的三个优点不成立（诚实记录）**：
- "省一次进程启动"→ 实测冷启动 1.8–2.0 s（含浏览器），40 任务/日累计多 ~2 分钟，调度窗口 30 分钟；
- "复用浏览器 context"→ 省 ~150 ms，对 2 s 的任务是 7%，不值得为它重建回收逻辑；
- "curl 可调试"→ `echo '{…}' | node run-task.mjs --task -` 同样可手打。



| 方案 | 评价 |
|---|---|
| **HTTP + token + SSE**（推荐） | ① 只绑 `127.0.0.1`，不对外；② token 每次启动随机生成、由主程序写进 sidecar 的 env（不经命令行，避免 `ps` 泄露）；③ 进度用 SSE 流式回传，主程序边读边喂给现有 `sites.WithProgress`，`/api/live` 的 `step` **零改动**就能看到 sidecar 的步骤；④ 排查时可 `curl` 手打，运维友好。 |
| Unix socket | 更"内网"，但 Go 侧要自定义 `DialContext`、要处理权限位；调试要 `socat`。**收益是"不占端口"，而我们只绑回环，这个收益等于零。** |
| **stdin/stdout（子进程管道）** | **S2 定稿**（见上方）。原先担心"崩溃/日志混流/背压要自己处理"，但 S1 的 CLI 已经把这三点都解决了：崩溃 = 非零退出码 + 无终态行；日志本就分流（stderr）；背压 = 单行 512 KB 上限 + 逐行读。 |

**S3+ 可选方案的协议草案**（当前 S2 **不实现**，留档以免将来重设计）：

```
POST /run
Authorization: Bearer <token>
{ "runId":"t67-1763000000", "script":"52pojie/login", "scriptVersion":"1.2.0",
  "allowedHosts":["www.52pojie.cn"], "timeoutMs":45000,
  "vars":{ "cookie":"<解密后的明文>" }, "options":{"screenshot":"on-failure"} }

→ 200 text/event-stream
  event: step   data: {"name":"打开首页","index":0,"total":3}
  event: log    data: {"level":"warn","msg":"selector retry 1"}
  event: step   data: {"name":"确认登录态","index":1,"total":3}
  event: result data: {"status":200,"url":"…","html":"<…>","cookies":[{"name":"…","value":"…"}],
                       "data":{"uid":"12345"}, "durationMs":3400,"screenshot":"/tmp/…png"}

GET  /health  → {"ok":true,"playwright":"1.5x","chromium":"155.0.8059.79","runs":0,"limit":2}
POST /cancel  { "runId":"…" }        # 主程序超时/用户停止时调用
```

**并发与超时（stdio 版）**：并发由**主程序**用信号量限（`maxConcurrentSidecar=2`，见上表约束 1）；超时由主程序 `context.WithTimeout` 控，到点 `kill(-pid)`。**进度**来自 stdout 的 `step` 行（不是轮询）—— 逐行读天然"逐步出现"，执行控制台的体验不变。

### 2.4 脚本来源：**只允许规则库来源**（强烈推荐，且要加机制）

同意 team-lead 的倾向，并且要把"只允许"落成**机制**而不是**约定**：

1. **sidecar 不提供"执行任意代码"的接口**：`POST /run` 的 `script` 是**仓库内的相对路径 + 版本号**，sidecar 只认 `scripts/<name>@<version>.mjs` 这种白名单文件；**没有 `code` 字段**。这从接口形状上就堵死了任意代码执行。
2. **脚本随规则库一起下发、带 sha256**：主程序记录期望 hash，sidecar 启动时校验自身脚本目录，不匹配的脚本拒绝加载。
3. **脚本运行在受限环境**：不继承主程序环境变量、不挂载数据目录、`allowedHosts` 由 Playwright 的 `page.route()` 强制拦截（非白名单域名直接 `abort()`），文件系统只给一个临时目录。
4. **权限模型**：规则库写权限 = 代码执行权限。这一条要写进运维说明 —— 谁能往规则库推脚本，谁就能在这台 NAS 上跑代码。**别把规则库登录口令共享给不相关的人。**

> 用户自己贴 JS 的方案我明确反对：那不是"灵活"，是把 NAS 变成一个可远程执行代码的入口，而收益只是"省一次发版"。

### 2.5 凭据怎么过去：**每次请求体传入、不落盘、sidecar 无数据库权限**（推荐）

| 方案 | 评价 |
|---|---|
| **主程序解密 → 随请求体传 → sidecar 只存内存**（推荐） | ① 密钥只在主程序；② sidecar 崩了/被读内存，最多泄露"这一次"的凭据；③ sidecar 不需要访问 `renwutong.db`，也就拿不到别人的凭据。 |
| sidecar 自己读库解密 | ❌ 等于把 master key 或数据库权限复制给第二个进程。P0 的 `crypto.Keyring` 是 AAD 绑 `taskID+field` 的，让 sidecar 解密还要复制整套密钥管理 —— 收益为零，风险翻倍。 |

**追加三条硬约束**：
1. sidecar **不落盘**任何 `vars`（含 cookie）：内存字典随请求生命周期释放；
2. 日志与 trace **默认脱敏**：`vars` 的键名命中 `cookie|token|pass|secret|session` 一律替换为 `***`；Playwright trace 默认关闭，开启时也走同一脱敏层；
3. sidecar 的临时目录（截图、下载）**由主程序指定、每次运行独立**，结束后由主程序清理（sidecar 不自作主张删别人的目录）。

---

## 3. 三条链路

### 3.1 一次执行的完整时序（判定权留在主程序）

```mermaid
sequenceDiagram
    participant Sch as Go 调度器
    participant Key as Keyring
    participant Eng as sites.RuleSite
    participant SC as sidecar(Node)
    participant Br as Chromium
    participant DB as store

    Sch->>DB: 取任务/站点/规则
    Sch->>Key: Decrypt(taskID, field) → 明文 vars
    Sch->>Eng: RunTask(ctx, taskKey, vars)
    Eng->>Eng: 规则声明 scripts: → 走 sidecar 分支
    Eng->>SC: spawn(node, run-task.mjs, --task -)  +  stdin 写 task.json
    SC->>SC: 校验 script 在白名单内 + hash 匹配
    SC->>Br: launch(executablePath=/usr/bin/chromium, env=HOME…)
    loop 脚本每一步
        Br-->>SC: 页面状态
        SC-->>Eng: stdout NDJSON: {"type":"step","name":…}
        Eng-->>Sch: ReportProgress(ctx, name) → /api/live 的 step
    end
    SC-->>Eng: stdout NDJSON: {"type":"result",status,url,html,cookies,data}
    Eng->>Eng: 用现有 check 判定（judgeAll）
    Eng-->>Sch: RunResult{status,message,detail,data,envBlocked}
    Sch->>DB: InsertRun / InsertRunResults
    Sch->>Sch: 通知 / 重试 / 自动暂停（沿用现有策略）
```

> 传输已定稿为 **stdio**（见 §2.3）：`resps` 从 stdout 的 NDJSON 逐行读出来，`step` 行喂 `ReportProgress`，终态行转成 `RunResult`。**行结构与将来 SSE 版本完全一致**，所以这不是"临时方案"。

**"判定必须复用现有 check 语义"的落地方式**：sidecar 返回的 `html` 直接当 `stepResp.Body` 参与 `judgeAll`（和 P0 的浏览器步骤完全同一条路径）；`cookies` 回灌本次 `cookiejar`；`data` **只作为 `result[]` 抽取的补充来源，不参与成功判定**。也就是说：**sidecar 返回任何字段都不构成"成功"**，只有 `check.success/already/notLogin` 命中才算。

**`data` 的具体入参形状（定死，避免改 `extractAll` 签名）**：

- `sites.stepResp` 增加 `Data map[string]string` 字段；
- sidecar 的结构化结果包成一个 `stepResp{Body: html, Code: status, URL: url, Data: data}`，作为**本次执行的最后一个步骤**；
- `extractAll` 抽某个字段时：**同名 key 在 `Data` 里存在 → 用 `Data` 的值；否则回落到 body 正则**。理由：`Data` 是脚本显式给出的精确值（如 `uid`），body 正则永远是猜测，显式值应当胜出。
- **限制**：`Data` 只挂在最后一步上，所以 `result[].step` 想引用 `data` 时，必须指向最后一步（脚本类规则通常只有一个逻辑步骤，实际不受影响；这条要写进规则编写说明）。

> 这一条要写进 sidecar 的 README：**你永远不要返回 `success: true` 这种字段。**

### 3.2 失败分类（全部映射到现有状态，不新增状态值）

| 类别 | 例子 | 状态 | `Reason` | 重试 | 计失败日/暂停 | 推送 |
|---|---|---|---|---|---|---|
| **环境类** | 没装 node / sidecar 没启动 / Chromium 缺失 / 内存不足 | `failed`（`EnvBlocked=true`） | `sidecar_unavailable` / `node_missing` / `browser_missing` / `low_memory` | **不重试** | **不计** | **不推送** |
| **脚本类（可修）** | 选择器失效、页面改版导致 `waitFor` 超时 | `failed` | `script_step_failed` | **不重试**（确定性失败，重放三次只是把同一个错跑三遍） | **不计** | 推送（我们该修；沿用 6 小时同任务同类型去重） |
| **脚本类（写错）** | 语法错、脚本版本不存在、hash 不匹配 | `failed`（可标 `EnvBlocked=true`，但**通知必须靠 reason 表**） | `script_invalid` | 不重试 | 不计 | **推送**（我们部署错了，不能静默） |
| **站点类** | 图片验证码、风控挑战、403 | `manual`（沿用现有语义） | `captcha_required` / `waf_blocked` | 不重试 | **不计**（**由 reason 行显式声明 `CountFailure=false`** —— 注意：`manual` **本身是计入失败的**，见 `isFailure()`，所以这一格必须靠 reason 表覆盖，不能指望状态本身） | **推送**（"这个站要你去点一下"正是该叫人的第三类） |
| **容量 / 排队（会自愈）** | 浏览器队列满、积压超硬上限 | `failed` | `browser_busy` / `sidecar_busy` | **重试** | **不计**（否则忙时排队会把正常任务停掉） | **不推送**（瞬时，列表里当场看得见） |
| **会话 / 进程重建（会自愈）** | 会话重建后仍然死 —— 我们的 infra 有问题 | `failed` | `browser_session_lost` | **重试** | **不计**（是 infra 问题，不该停用户任务） | **推送**（得叫我们查） |
| **超时** | 脚本整体超 `timeoutMs` | `failed` | `sidecar_timeout` | **重试 1 次** | **计**（真失败） | 推送 |
| **凭据类** | 页面出现登录表单 / 被踢 | `not_login` | `login_redirect` | 沿用现有 | 沿用现有 | 推送 |

**与 P0 的一致性**：环境类失败**复用** P0 已建立的 `EnvBlocked` 与调度器三处豁免，不新造一套。

### 3.2.0 实现契约：加 `RunResult.Reason`，**不要**在调度器里解析字符串

`EnvBlocked` 只能表达"环境未就绪"一个维度，而 `script_step_failed` 需要的是**另一个维度**：不重试、不暂停、但仍要推送。用 `EnvBlocked=true` 去表达它会让"环境未就绪"这个语义被污染（以后谁按它提示"请装浏览器"就会显示荒谬建议），而在调度器里 `strings.HasPrefix(reason, "script_")` 又正是本项目已经否掉两次的"把格式化字符串当协议"。

**定案（S1 结束前必须落，因为它改 `model` 与 `scheduler` 的既有判据）**：

1. `model.RunResult` 增加 `Reason string \`json:"reason,omitempty"\`` —— 机器可读的错误码；`Detail` 保留给人看，`EnvBlocked` 保留作为"环境类"的便捷标志。
2. 在 `model` 里放一张**策略表**（纯数据 + 纯函数，无依赖），形如：
   ```go
   type RunPolicy struct {
       Retryable    bool // 是否安排重试
       CountFailure bool // 是否计入连续失败日（进而可能自动暂停）
       Notify       bool // 是否推送
       MaxAttempt   int  // >0 时覆盖按任务类型算出的重试上限
   }
   func PolicyOf(reason string, envBlocked bool) RunPolicy
   ```
3. `scheduler` 只调用 `PolicyOf`，**不出现任何 reason 字符串字面量**；旧的 `retryable()` / `countsAsTaskFailure()` 改成读策略。
4. 未识别的 `Reason`（含空串）→ 保持现有行为（可重试、计失败、推送），**默认必须保守**，否则一个新错误码会悄悄关掉告警。
5. `sites.browserFail` 与未来的 `sidecarFail` 走**同一个构造函数**，同时填 `Reason` / `Detail` / `Data["reason"]` / `EnvBlocked`。

> 这张表是"惩罚口径"的唯一真相。规则作者、脚本作者、调度器三方都不要再各自判断"这次算不算失败"。

**判定顺序（契约；实现需按此顺序）**：`PolicyOf` 必须**先查 reason 表、再退回 `envBlocked`、最后走保守默认**：

```go
if p, ok := reasonPolicies[reason]; ok { return p }  // 具体码 > 粗分类
if envBlocked { return envPolicy }                   // 未知码的兜底
return defaultRunPolicy
```

**一句话原则（写进代码注释）**：*reason 表是主判据，`envBlocked` 只兜未登记的码；任何"要不要叫人"的语义一律在表里表达，不得依赖 `envBlocked`。*

反过来写（`envBlocked` 优先）会让**所有带 `EnvBlocked` 的码一律静默**：`script_invalid` 是本该推送的（我们部署错了），却会和 `browser_missing`（不该推送）同待遇。**reason 是具体、`envBlocked` 是粗分，具体必须胜出**；而"环境码忘了进表"的场景仍然由第二行的兜底覆盖，冗余不丢。

**`MaxAttempt` 的语义是"只压不抬"**：`retryLimitFor(kind, result) = min(retryLimit(kind), MaxAttempt)`（`MaxAttempt>0` 时）。策略表只该用来"少折腾"，不该让某类错误比任务类型本身更激进（否则给 timeout 设 5 次会让保活任务也变得激进）。

**sidecar 侧的错误码要各自进表**（`sidecar_unavailable` / `sidecar_not_running` / `node_missing` / `low_memory` 已属环境类；`sidecar_timeout` 属超时）。新增码若忘了进表会落到保守默认（重试 + 计失败 + 推送）—— **这是刻意的安全默认，但意味着"忘了加"不会被静默原谅，会表现为"任务被重试三次然后自动停用"**，S2 每个新码都要配一行测试。

**策略表的三条示例（照这个写，别自由发挥）**：

| Reason | Retryable | CountFailure | Notify | MaxAttempt |
|---|---|---|---|---|
| `sidecar_unavailable` / `browser_missing` / `low_memory` | false | false | false | 0 |
| `script_step_failed` / `script_invalid` | false | false | **true** | 0 |
| `sidecar_timeout` | **true** | **true** | true | **1** |
| 其它 / 空 | true | true | true | 0（沿用按任务类型算的上限） |

### 3.2.1 "脚本类不重试"是个需要说明的选择

现有策略对 `failed` 默认重试 3 次（10/25/40 分钟）。但脚本失败（选择器失效）**重试只是把同一个错误重放三次**，还占 30 分钟窗口。建议：`reason=script_*` 时**不重试**，直接推送 —— 因为它的正确修复动作是"改脚本并发版"，不是"再跑一次"。

配套：`EnvBlocked` 与 `script_*` 都**不计入连续失败日**，因此**不触发连续 3 天自动停用**（否则一次脚本 bug 会把 40 个任务全停掉）。

> ⚠️ 注意：这个效果**不是**靠"不重试"自动获得的 —— 按现行调度器（`countsAsTaskFailure = isFailure(status) && !EnvBlocked`），`EnvBlocked=false` 的 `failed` **一定会记失败日，三天后自动暂停**。所以 `script_*` 必须走 §3.2.0 的 `PolicyOf` 表显式声明 `CountFailure=false`，**不能只写"不重试"就以为它不会被暂停**。这一处如果漏了，正是"一次脚本 bug 停掉所有脚本任务"的成因。

### 3.3 并发与资源（6 核 / 32 GB 的保守值）

**单实例实测基线**（P0 已验证）：浏览器 PSS ≈ **461 MB**，一次 login 任务 ≈ **3.4 s**。

| 并发浏览器数 | 内存增量 | 40 个浏览器任务的总耗时（假设每个 4 s） | 结论 |
|---|---|---|---|
| **1** | ~0.5 GB | ~160 s（串行） | 最保守；**S1/S2 用这个** |
| **2** | ~1.0 GB | ~80 s | **推荐上限**（6 核下留足给 Go + SQLite + 系统） |
| 3 | ~1.5 GB | ~55 s | 可配但默认不开；CPU 争抢会让单任务从 4 s 涨到 5~6 s |
| 8+ | 4 GB+ | 更快但抖动 | ❌ 收益递减，且触发风控（同 IP 多实例并发打同一站更像爬虫） |

**进程模型（stdio 定稿，与常驻方案不同，别照旧抄）**：

- **每次 run 一个进程，跑完即退出** —— 没有"常驻 Chromium + 复用 `BrowserContext`"这一层（那是常驻方案的收益，已随 §2.3 的修订退为 S3+ 可选）；
- 代价是每个任务多 **~1.8–2.0 s** 冷启动（S1 实测，含浏览器启动）；换来的是"进程随 run 结束"这个最可靠的回收；
- **不做**"每 N 次重建""空闲 60 s 关闭浏览器"—— 这些在 stdio 下没有对象可管。

**队列策略（stdio 定稿）**：
- 主程序侧加**独立信号量 `maxConcurrentSidecar = 2`**（sidecar 任务与纯 HTTP 任务分池，避免浏览器任务把 40 个任务全堵住）；
- **拿不到就排队，不拒绝** —— 每个 run 只有 ~2 s，排队比报错体验好；等待由任务总超时（120 s）兜底；
- **`sidecar_busy` 因此只在"防御性硬上限"被触发时才出现**（例如积压超过 8 个的极端情况）。它的处置按下面的判据表：**重试、不计失败、不推送**。

> **"稀少"是预期的，不是失效的**：真机上几乎见不到 `sidecar_busy` 属于正常。为了不让人把"罕见的正确"当成"没生效"，`s2-tasks.md` 的 T06 有一条**刻意触发**的验收：把并发闸压到 1 并同时起 3 个任务，断言后两个确实产出 `sidecar_busy` 且 `fail_days` 不增长。

> ⚠️ **不要把它改回"不重试"**。历史上这里写过"容量类不重试"，理由是"当时没有反驳证据"；现在有了（S1 实测 2 s/次 + 排队 80 s 内消化完），而且按"会不会自愈"这条判据，**容量类显然会自愈**。文档冻结的是"当时没有反驳证据"，不是"永远不许改"。

**40 个任务同时到点的实际表现**：主程序排队，前 2 个 4 s 完成，之后每 4 s 消化 2 个 → 全部完成约 80 s。若用户的调度窗口是 30 分钟（现有默认），完全够用；**不要为"更快"提高并发**，收益不抵风控与稳定性风险。

---

## 4. 分阶段（人日）

### S1 · 打通（**5 人日**）

| 项 | 内容 |
|---|---|
| **目标** | 一条真实脚本在 NAS 上跑通，且**只跑通、不接入产品**（独立 CLI 触发） |
| **做** | sidecar 骨架（`/health`、`/run` + SSE、`/cancel`）；Node 22 安装说明；**系统 Chromium + HOME/XDG 硬约束**（照抄 P0）；一个真实脚本：52pojie `login`（无验证码、有 JS 挑战）；`allowedHosts` 用 `page.route()` 强制；脚本白名单 + hash 校验；日志脱敏 |
| **不做** | 不接主程序、不改规则、不做点击/填表以外的动作库、不做截图 UI |
| **验收** | ① 连续 3 次 `login` 成功拿到真实 DOM（判定人工核对）；② 单次 **≤6 s**（实测基线：启动 145ms + 页面 836ms，余量充足）；③ PSS **≤700 MB**（实测基线 409MB）；④ 跑完 60 s 后 `pgrep chromium` 为 0；⑤ 故意把脚本里的选择器写错 → 明确报"选择器超时"而不是笼统失败；⑥ 请求体里塞非白名单域名 → 被 `abort()` 且脚本报错可读 |
| **⚠️ 边界（S1 最容易越界的一条）** | **S1 不接产品**：独立目录、独立 CLI 触发、**不改 `internal/scheduler` / `internal/server` / `internal/sites` 的任何既有判据**。出口就是"CLI 能跑一条真实任务并打印结构化结果"。接产品是 S2 的事 —— 在 S1 顺手做会导致"UI 半通、调度半通、回滚困难"三重问题。 |
| **风险** | 系统 Chromium 与 Playwright 版本耦合 —— **已验证通过**（§2.2：1.65.1 驱动 155、145ms 启动、PSS 409MB），不再是风险项。剩余风险只有 52pojie `home.php?mod=task` 的 `innerText` 为空（登录态 or frameset），S1 期间确认。 |

### S2 · 接入主程序（**6 人日**）

| 项 | 内容 |
|---|---|
| **目标** | 从"能跑"变成"产品里能跑"：调度、凭据、进度、判定、落库、通知全通 |
| **做** | 规则层新增 `scripts:`（与 `steps:` 互斥）；`RuleSite` 加 sidecar 分支（**复用 `RunResult` 与 `judgeAll`**）；凭据解密后随请求传；SSE 进度接进 `ReportProgress` → `/api/live`；失败分类映射（§3.2，复用 `EnvBlocked`）；sidecar 进程管理（主程序拉起/健康检查/崩溃重启/退出清理）；`/api/overview` 增加 `sidecar{available,version,limit}`；设置页开关（默认关）；`rules` 同步时校验脚本 hash |
| **不做** | 不做 S3 的动作库扩充、不做多站点脚本、不做用户脚本上传 |
| **验收** | ① 一条 `scripts:` 规则从"我的任务→立即执行"跑通，控制台能看到 sidecar 的分步进度；② 判定仍由现有 `check` 决定（把脚本返回的 html 改成"已签到"文案 → 状态变 `already`，证明判定没被 sidecar 篡权）；③ 杀掉 sidecar 进程 → 任务 `failed` + `EnvBlocked=true` + **不重试、不自动停用、不推送**；④ **551 条纯 HTTP 规则零回归**（解析数、warning 数、耗时±5%）；⑤ 40 条 task 同时到点：全部在 120 s 内消化完，无 OOM；⑥ **`reason-diff` 为空且 `UNPARSED` 计数为 0**（跨语言错误码不会编译报错，只能靠机械比对；`A-B` 非空意味着 sidecar 产出的码 Go 不认识 → 静默降级成重试 + 三天停用） |
| **进程管理验收（三条，别只写"由主程序拉起"）** | ① **必须给进程组**：sidecar 以 `Setpgid` 启动，退出时 `kill(-pgid)`；验证：`kill -9` 主程序 → 5 s 内 `pgrep -f sidecar` 为 0（P0 踩过这个坑）；② **启动先探再起**：主程序启动时先查 sidecar 是否已在跑（上次异常退出留下的），在跑就复用、不在才拉起。**探活不能只看端口通不通** —— 端口可能被别的进程占着，会误判成"已就绪"；必须打 `GET /health` 并校验返回里的 `pid`/`startedAt`。验证：连续重启主程序 3 次，sidecar 进程数始终为 1、不出现端口冲突；③ **stdout/stderr 接进主程序日志**：验证：故意让 sidecar 打印到 stderr → 主程序日志里能看到（P0 教训是"Chromium 的错误全在 stderr，不接就等于瞎"，sidecar 同理）。 |
| **工时拆** | 协议对接 2 + 规则层与判定接入 1.5 + 进程管理 1.5 + 失败分类/状态映射 1 + 设置页与 overview 0.5 |

### S3 · 能力扩展（**8 人日**）

| 项 | 内容 |
|---|---|
| **目标** | 把"能跑一条脚本"扩成"能写常见任务" |
| **做** | 脚本库约定（目录/版本/元数据/参数 schema）；动作封装：填表、点击、上传、下载、条件等待、iframe/shadow DOM 辅助；失败截图 + Playwright trace（默认关）；超时/重试策略细化 |
| **可选（不阻塞 S3 结项）** | **人工在环**：脚本 `pause()` → 主程序推截图到 Web UI → 用户点坐标 → 回灌。**范围已下调**：实测证明真浏览器能过 WAF 的 JS 挑战，因此这块只剩"按 IP 弹图片验证码"一类，属可选增强 |
| **不做** | 不做自动打码、不做批量注册、不做录制回放 |
| **验收** | ① 一个需要"填表+点击+等结果"的真实站（无验证码）跑通；② 下载类任务能把文件落到指定目录并被主程序认到；③ 验证码站点：脚本暂停 → UI 弹图 → 用户 3 分钟内完成 → 任务转 `success`；④ 失败时截图能定位到出错步骤 |
| **工时拆** | 动作库 3 + 脚本库与参数 schema 1.5 + 人工在环 2.5 + 截图/trace 1 |

### S4 · 平台化（**可选，15 人日，建议现在不做**）

录制回放 / 脚本调试 UI / 脚本市场 / 多实例池 / 可视化编排。

**触发条件（写死，防止"顺便做"）**：出现**至少 10 个**必须靠浏览器的站点规则，且其中 ≥3 个的脚本无法用现成动作库在 2 小时内写完。达不到就永远不做。

**理由**：录制回放的正确形态是 Playwright Codegen（它自带），我们再做一层只能是劣化版；脚本调试的正确形态是 Trace Viewer（也自带）。**平台化的边界应该是"我们只做调度与凭据，其余用上游工具"**。

---

## 5. 能力边界（产品立场，不是技术限制）

### 5.1 "批量注册"：**不做**，并且要在文档里说清为什么

- **技术上**：sidecar 当然能跑注册流程（填邮箱、收验证码、提交）。
- **但不做**：批量注册是各站点用户协议明令禁止的行为，也是反滥用系统的首要打击对象。做了等于**把用户的 IP、邮箱、手机号往枪口上送**（封 IP、封邮箱域、连坐已有账号）。这不是"风险偏好"，是"必然结果"。
- **不做多站点批量建号**：同一套脚本刷 N 个站，等于替用户批量制造违约证据。

### 5.2 我们**做**的是什么

| 场景 | 做不做 | 形态 |
|---|---|---|
| 单站点、**人工在环**的注册辅助 | ✅ 做 | 用户自己过验证码/收邮件，脚本只负责填表与提交；不自动生成身份、不自动过验证 |
| 注册**之后**的善后 | ✅ 做 | 拿到会话后自动配置任务（写凭据、绑任务、设时段），这是本项目的主场 |
| 单账号的日常任务（签到/保活/领积分） | ✅ 做 | S1–S3 的主线 |
| 批量注册 / 批量建号 / 自动过验证码 | ❌ 不做 | 违反站点协议，且后果由用户承担 |
| 绕过风控（指纹伪装、代理池轮换） | ❌ 不做 | 同上；且会让所有用户一起被加严 |

**一句话立场**：**我们做"让一个人管好他自己的几十个账号"，不做"让一个人假装成几百个人"。**

---

### 5.3 必须给用户看的一句话（S2 落地，**P0 的开关今天不能挂这句**）

开这个开关 = 授权"执行规则库里的脚本"，而**规则库写权限等价于代码执行权限**。这句话要出现在**用户会看到的地方**（设置页里那个开关的说明），不能只留在方案文档里。

建议文案（可改，意思不能弱）：

> 启用后，任务通会在本机执行**规则库中的脚本**（用于需要浏览器的站点）。规则库等同于可执行代码，请只使用可信来源的规则。

**但要注意时机**：现在设置页那个「浏览器」开关启用的是 P0 的**内置浏览器步骤**，它只执行 YAML 声明的请求，**不执行任何脚本**。今天把上面这句挂上去是**不准确的**（会让用户以为已经能跑脚本）。正确做法是：这句话随 **S2 的 sidecar 开关**一起上线；S2 之前若要提示，只能写"会在本机启动浏览器访问站点"。

---

## 6. 结论

### 6.1 sidecar 是不是对的形态？—— **是，但只在这个前提下**

以"跑各种网站任务 + 偶尔辅助注册"为目标，**sidecar 是正确形态**，理由不是"Playwright 好用"，而是：

1. **能力边界只能由语言承载**：需要循环、条件、错误分支、重试、并发时，YAML 会崩，JS 不会；
2. **宿主必须选对**：Go 里做浏览器动作层等于重造 Playwright 的自动等待与可操作性检查，永远追不上；
3. **主程序必须保持小**：13 MB 单二进制 + 无外部运行时，是这套东西能在 NAS 上活下来的原因。把 Node 拉进主进程，或把主程序拉进 Node，都会破坏这一点；
4. **失败隔离**：sidecar 崩了不该带走调度器；S2 的进程管理就是为这件事。

**反过来说，如果目标只是"多覆盖几个被 WAF 挡住的签到站"，sidecar 不值得** —— 那点收益用 P0 已经够了。这个决定之所以成立，取决于"以后要跑各种任务"这个前提成立。

### 6.2 Node vs Python：**Node，且差距是结构性的**

不是"Node 略好"，是：**Python 版 Playwright 内部就带一份 Node driver**。选 Python 的净效果是"多一个运行时、多一层包装、多一处版本对不齐的地方"，而收益（如果团队更熟 Python）在本项目不成立 —— 前端已经是 JS 生态。

**给 NAS 运维的具体建议**：Node 用官方 Linux x64 tarball 解压到 `/opt/renwutong-sidecar/node`（不依赖系统包管理器、升级只换目录），`node_modules` 随 sidecar 目录一起发版；sidecar 由主程序拉起（不是 systemd 服务），这样"主程序退出 → sidecar 退出"天然一致，不留下孤儿进程。

### 6.3 一句话结论

> **做 sidecar（Node 22 + Playwright，复用系统 Chromium，HTTP+token+SSE，脚本只来自规则库，凭据只随请求传）；P0 到此为止、不再往 Go 里加动作；判定权永远留在主程序；不做批量注册。**
> S1 5 人日 + S2 6 人日 = **11 人日**可上线一条真实浏览器任务；S3 再 8 人日扩能力；S4 设触发条件，不预设。

---

## 附录 A：需要 team-lead 拍板的三件事

1. **S1 是否先做"系统 Chromium 兼容性验证"再正式立项投入**（半天）。若 Playwright 与 155 版本不兼容，方案要改成自带浏览器，包体积 +300 MB —— 这是唯一会改变结论的前置。
2. **sidecar 由主程序拉起还是独立 systemd 服务**。我推荐主程序拉起（生命周期一致、无孤儿），代价是"主程序崩了 sidecar 也停"，可接受。
3. **规则库写权限 = 代码执行权限**这条要不要写进对外文档。我建议写 —— 掩饰它只会让人在不知情的情况下共享权限。

## 附录 B：与本项目已有设计的衔接点

| 已有 | sidecar 怎么用 |
|---|---|
| `sites.BrowserRunner`（P0） | 不扩展。sidecar 走新的 `scripts:` 分支，接口另开；P0 保留给"打开页面即可判定"的少数站 |
| `model.RunResult` + `EnvBlocked` | 直接复用，环境类失败沿用同一套豁免（不重试/不暂停/不推送） |
| `sites.ReportProgress` / `/api/live` | SSE 事件直接喂给它，控制台零改动 |
| `crypto.Keyring` | 只留主程序；sidecar 全程不接触密钥与数据库 |
| `judgeAll` / `check` 语义 | sidecar 的 html 当 `stepResp.Body` 参与判定，**判定权不外移** |
| 规则同步（rulesync） | 脚本随规则库下发，带 sha256；主程序校验后再允许 sidecar 加载 |
