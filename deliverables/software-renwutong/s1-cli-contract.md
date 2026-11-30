# S1 CLI 输出契约（规格，不含实现）

> 目的：S1 的出口是"CLI 跑一条真实任务并给出结构化结果"。这份文件把**入参、出参、退出码、stdout/stderr 分工**定死，让三种人同时不需要猜：实现的人、验收的人、S2 接 SSE 的人。
> 这里所有字段名与取值都是契约。**改这里必须同步改 `sidecar-plan.md` §3**（§2/§3 已冻结）。

---

## 0. 一句话

```
node run-task.mjs --task task.json      # stdout = NDJSON（纯数据），stderr = 日志，退出码只表示粗分类
```

---

## 0.1 launcher 的三条硬约束（**继承自 P0，规格原来漏了 —— 这是 T1/T2 在 NAS 上翻车的根因**）

CLI 每次执行都要拉起 Chromium。以下三条**不是建议，是验收项**：

| # | 约束 | 不做的后果（真机已验证） |
|---|---|---|
| 1 | **自建 HOME/XDG 并"替换"而不是"追加"环境变量**（`HOME`、`XDG_CONFIG_HOME`、`XDG_CACHE_HOME` 全指向本次临时目录） | 继承到**不可写**的 `HOME` 时，crashpad 报 `--database is required` 后 **SIGTRAP 退出**；而报错文案指向 `--no-sandbox`，把排查带偏。`sudo -u renwutong` 就会复现（sudo 不改 `HOME`） |
| 2 | **回收要四层，光有进程组不够**：① `Setpgid` + 同步 `kill(-pgid)`（先 TERM）→ ② 断开 CDP → ③ 宽限未退则整树 SIGKILL → ④ **按本次 `--user-data-dir=<profile>` 指纹扫 `/proc` 兜底**；外加 `exit`/`SIGINT`/`SIGTERM` 的同步 `killNow()` | CLI 退出后 **10 个 chromium 进程 70 秒还在**。根因有两层：`unref()` 的 idle 定时器在进程退出后不触发；**更关键的是 `kill(-pgid)` 打不到 renderer/zygote —— Chromium 会把它们放进新的进程组**，组信号之后仍剩一堆 `/usr/lib/chromium/chromium`。**唯一可靠的"这棵树"指纹是本次唯一的 `--user-data-dir` 路径** |
| 3 | **可用性判据 = 真打开一页并取回 DOM**（不是"进程起来了/退出码 0"） | 缺 `HOME` 时 Chromium 静默退出、退出码 0、stdout 空 —— 只查进程会得到"全绿但什么都没抓到" |

> **为什么"按 profile 扫 /proc"是必需的、不是过度设计**：`kill(-pgid)` 的前提是"子进程还在这个组里"，而 Chromium 的 renderer/zygote 会 `setsid`/改 pgid —— **进程组是"启动时"的约定，不是"运行时"的事实**。要杀一棵已经分叉的树，只能靠一个**在整棵树里唯一**的标识，而 `--user-data-dir`（每次 run 一个 mkdtemp 路径）正好是它。

> 这三条在 P0 已经踩过一遍并写进 `prd-browser.md` §2.4.1。它们属于"实现细节"还是"契约"？——**只要换一种语言/换一个进程就要重踩，就必须进契约。** S1 的验收里请直接照这张表打勾。

---

## 1. 入参：**只接受文件或 stdin，绝不走命令行参数**

```bash
node run-task.mjs --task ./task.json     # 推荐
node run-task.mjs --task -               # 从 stdin 读（S2 用管道时走这条）
node run-task.mjs --verify               # 只校验白名单与 hash，不起浏览器
```

**为什么禁止把凭据放 argv**：`ps` 与 `/proc/<pid>/cmdline` 会把它原样暴露给同机任何用户。P0 里 sidecar token 走 env 而不是命令行，是同一条理由。

### 1.1 `task.json` schema

```json
{
  "runId": "t67-1763000000",
  "script": { "id": "52pojie/login", "version": "1.0.0" },
  "vars": { "cookie": "xxx=yyy; zzz=www" },
  "allowedHosts": ["www.52pojie.cn"],
  "timeoutMs": 45000,
  "screenshot": "off",
  "headless": true
}
```

| 字段 | 必填 | 说明 |
|---|---|---|
| `runId` | ✅ | 调用方生成，原样回显在每一行，便于并发时区分 |
| `script.id` / `script.version` | ✅ | 必须命中 `scripts/manifest.json`（见 `s1-script-whitelist.md`） |
| `vars` | ✅（可为 `{}`） | 脚本入参，**含凭据明文**；只在内存保留，不落盘、不进日志 |
| `allowedHosts` | ⬜ | 不填取清单值；**填了只能收窄，不能扩大**（防止调用方放大脚本权限） |
| `timeoutMs` | ⬜ | 缺省 45000；到点必须写 `error{reason:"sidecar_timeout"}` 再退出 |
| `screenshot` | ⬜ | `off`（缺省）/ `on-failure`；路径随终态行返回 |
| `headless` | ⬜ | 缺省 `true`；**S1 只允许 true**（有头模式留给 S3 的人工在环） |

校验失败（缺必填、类型不对、试图扩大 `allowedHosts`、`headless=false`）→ 立刻 `error{reason:"task_invalid"}` + **exit 2**，**不启动浏览器**。

---

## 2. 出参：stdout 上是 NDJSON，一行一个 JSON 对象

- **严格一对象一行**（`\n` 结尾、无缩进、无 BOM），文件顺序即时间顺序；
- `seq` 从 **1** 开始单调递增，不跳号；
- **首行必须是 `type:"start"`**；**有且只有一行终态**（`result` 或 `error`），其后不再有任何行；
- **stdout 上不允许出现任何非 JSON 文本**（欢迎语、调试 print、Node 警告都不行）。

> 违反这条就是 bug，不是风格问题：S2 按行 `JSON.parse`，一行脏数据会让整个 run 的进度与终态全丢。

### 2.1 各类行的字段

公共字段：`type`、`seq`、`ts`（epoch ms）、`runId`。

| `type` | 额外字段 | 说明 |
|---|---|---|
| `start` | `script{id,version}`、`node`、`playwright`、`chromium`、`timeoutMs` | 必须首行。**它是验收时的环境指纹**：出问题先看这行，能立刻判断是不是换了机器/版本。**环境不可用时（如 `playwright-core` 未安装）`playwright`/`chromium` 允许为空串**，但 `node` 必须有值；此时仍须先写 `start`、再写 `error`，stdout 依然是合法 NDJSON |
| `step` | `name`、`index`(0-based)、`total`(可空)、`url`(可空)、`elapsedMs` | 脚本用 `step("打开首页")` 主动上报；**引擎不替脚本编名字**（同"不拼前缀"那条原则） |
| `log` | `level`(`info`\|`warn`\|`error`)、`msg` | 脚本调试输出，已脱敏；不参与判定 |
| `result` | `ok:true`、`status`(HTTP 码或 null)、`url`、`html{}`、`cookies[]`、`data{}`、`elapsedMs`、`screenshot?` | 终态（成功）。`ok` 只表示**脚本跑完了**，不表示任务成功 —— 判定权在主程序 |
| `error` | `ok:false`、`reason`、**`kind?`**、`message`、`step?`、`url?`、`elapsedMs`、`screenshot?` | 终态（失败）。`reason` 决定**策略**（见 §4），`kind` 只用于**排障细分**（见 §2.1.1） |

### 2.1.1 `reason` 与 `kind` 的分工（两者职责不重叠）

- **`reason` 是策略键**：`model.PolicyOf` 只读它，决定"重试 / 计失败 / 推送"。
- **`kind` 是排障细分**：**不参与任何策略判断**，只回答"具体是哪种失败"，供日志、S3 的失败原因统计、以及人看。

因此：**新增一个 `kind` 不需要改主程序**（`app/` 零改动），新增一个 `reason` 才需要。这是治理规则，不是风格偏好 —— 否则 `kind` 会慢慢长成第二个 `reason`。

**`kind` 也是封闭枚举**（与 `reason` 一样，脚本只能选不能造）——否则半年后会出现十几种拼写，没人能按它筛：

| 实际失败 | `reason`（决定策略） | `kind`（细分，封闭） | 策略后果 |
|---|---|---|---|
| 导航到点（整体/单步超时） | `sidecar_timeout` | `nav_timeout` | 重试 1 次、计失败、推送 |
| 等待元素超时 | `script_step_failed` | `selector_timeout` | 不重试、不计失败、推送 |
| 证书错误 | `script_step_failed` | `cert_error` | 同上 |
| 连接被拒 | `script_step_failed` | `connection_refused` | 同上 |
| DNS 解析失败 | `script_step_failed` | `dns_error` | 同上 |
| 其它 `net::ERR_*` | `script_step_failed` | `nav_failed` | 同上 |
| 请求被白名单拦下 | `host_not_allowed` | `host_blocked` | 不重试、不计失败、推送 |
| 引擎兜底（未分类的 throw） | `script_step_failed` | `unclassified` | 同上 |

**枚举全集（8 个，不得自造）**：`nav_timeout` / `selector_timeout` / `cert_error` / `connection_refused` / `dns_error` / `nav_failed` / `host_blocked` / `unclassified`。

> 加一个 `kind` 的成本 = **改 sidecar 的常量表 + 一条测试**；加一个 `reason` 的成本 = 改 `model.PolicyOf` + 清单测试。这就是为什么两者都要封闭：**开放的那个会失控，封闭的那个才有人负责**。

> 两条说明：
> ① **导航超时借用 `sidecar_timeout` 的处置**（重试 1 次）——"站点慢/网络抖"确实可能偶发；它与"脚本整体超时"的区别靠 `kind` 表达，不要指望 `reason` 区分。
> ② **不给这 4 类各开一个 `reason`**：其中 4 类策略与 `script_step_failed` 完全相同，单独开码会造成"两个码同策略"的冗余，且每加一个码都要改 `model.PolicyOf` 与它的清单测试。

### 2.2 `html` 的形状（这条决定 `judgeAll` 能不能命中关键词）

```json
"html": {
  "main": "<主 frame 的 document.documentElement.outerHTML>",
  "frames": [ { "url": "https://…", "text": "…" } ],
  "combined": "<main + frames[].text 的拼接结果>",
  "bytes": 72919,
  "truncated": false
}
```

**决定与理由：**

1. **只在终态行给 `html`，不在每个 `step` 行给。**
   ① 52pojie 首页 72 KB，N 步就是 N×72 KB，S1 的 NDJSON 会变成噪声；② S2 的 `judgeAll` 只吃"最后一步的 body"（与 P0 的浏览器步骤完全一致）；③ 每步看 DOM/截图属于 trace（S3），不该塞进 NDJSON。
2. **`main` 主 frame 优先；满足条件才补 `frames[]`。**
   触发条件（任一）：主 frame 含 `<frameset>`，**或** 主 frame 的 `body.innerText` 去空白后为空。这正是 52pojie `home.php?mod=task` 那个"200 但文本为空"的形态（老论坛 frameset 页）。

   > 📌 **字段扩展的规矩（与 S4 触发条件同源）**：不要为"想象中的排障需求"先加字段。例如"把被拦子资源的 status 也报上来"（`html.errorStatuses` 之类）看起来有用，但**没有真实样本证明用户需要它**；字段一旦进契约就要对 S2 负责。**触发条件**：S2 联调时出现"主文档 200 但页面渲染异常"的站，再回来加，届时字段长什么样也就清楚了。

> ⚠️ **补帧分支至今没有真实样本**（截至 2026-11 实测）：唯一的候选站 52pojie 已被打到出滑块页（普通单页，`frames=0`），frameset 版本没机会验证。**S2 不要假定它验过** —— 它目前只有单测（构造 frameset DOM）。补测条件：等滑块窗口过去，或找一个真的是 frameset 的老论坛站。
3. **`combined` 由 CLI 算好**，规则只有一条：
   `combined = main + "\n" + frames[].map(f => f.text).join("\n")`
   让"主 frame 取不到再遍历 frames"这条只实现一次；S2 直接拿 `combined` 当 `stepResp.Body`，不必知道 frameset 存在。
4. **截断与计数口径（三条都要精确，否则判定方会误判）**：
   - `bytes` = **主 frame 的原始字节数**（未截断前的长度）——它是"页面到底多大"的锚点；`combined` 的长度只是拼接结果，不单列字段；
   - `main` 与 `combined` 各自最多 **512 KB**（与 P0 `maxBodyBytes` 一致），按**字节**截断且不切断多字节字符/代理对；
   - `truncated:true` 表示 **`main` 或 `combined` 任一被截断** —— 所以 `truncated:true` 时 `bytes` 仍可能是完整长度（主 frame 没截、只有 combined 被截），**不能把 `bytes` 当"实际拿到的长度"**；
   - **不许静默截断**：判定方要知道"关键词可能被截在尾巴上"。
5. **`frames[]` 只在触发补帧条件时才有内容**；文本为空的 frame 会被丢弃（避免 NDJSON 里塞整站 iframe）。

### 2.3 `cookies` 与 `data`

- `cookies`: `[{"name":"…","value":"…"}]` —— 当前上下文的全部 cookie；S2 用它回灌 `cookiejar`（与 P0 的 `fromCDP` 同语义）。
- `data`: `{}` —— 脚本显式产出的结构化值（如 `{"uid":"12345"}`）。**只作 `result[]` 抽取的补充来源，绝不参与成功判定。**

---

## 3. 退出码：粗分类，**病因一律读 `reason`**

| exit | 含义 | 对应 `error.reason` |
|---|---|---|
| **0** | 成功（有 `result` 行且 `ok:true`） | — |
| **1** | 任务失败（脚本跑了但失败） | `script_step_failed` / `script_invalid` / `host_not_allowed` / `captcha_required` / `sidecar_timeout` |
| **2** | 用法/配置错误 | `task_invalid` / `script_not_whitelisted` / `script_hash_mismatch` |
| **3** | 环境不可用 | `browser_missing` / `browser_launch_failed` / `low_memory` / `node_unsupported` |
| **4** | 内部错误（**仍必须先写一行 `error`**） | `internal_error` |

两条约定：

1. **退出码只用于"要不要当环境问题"这一层分支**；具体病因读 `reason`。exit 只有 5 个值，往里塞新语义就会变成第二个真相来源，而 `reason` 已在 `model.PolicyOf` 里有唯一映射。
2. **退出码与 `reason` 必须自洽**：`reason=browser_missing` 却 exit 1 视为 bug —— 那会让主程序把它当"任务失败"重试三次，正是我们花了几轮才修掉的坑。

---

## 4. `reason` 取值（与 `model.PolicyOf` 对齐）

| reason | 属于 | 处置（主程序读策略表，CLI 不判） | 谁能产出（**跨语言，编译器不校验**） |
|---|---|---|---|
| `browser_missing` / `browser_launch_failed` / `browser_home_unwritable` / `low_memory` / `node_unsupported` | 环境 | 不重试、不计失败、不推送 | 引擎 |
| `script_not_whitelisted` / `script_hash_mismatch` / `task_invalid` | 配置 | 不重试、不计失败、**推送** | 引擎（**launch 之前**） |
| `script_step_failed` / `script_invalid` | 脚本 | 不重试、不计失败、**推送** | 脚本 / 引擎 |
| `host_not_allowed` | 安全 | 不重试、不计失败、**推送**（配置写错，不是站点问题） | 脚本 / 引擎 |
| `captcha_required` | 站点 | 不重试、不推送（对应 `manual` 状态） | 脚本 |
| `sidecar_timeout` | 超时 | **重试 1 次**、计失败、推送 | 引擎（到点） |
| `internal_error` | 程序 | 不重试、计失败、推送 | 引擎 |

### 4.0 `script_invalid` **不带** `EnvBlocked`（一次明确的边界划定）

`script_invalid`（脚本语法错 / 版本不存在 / hash 不匹配）虽然也"不是站点的问题"，但它**不属于环境未就绪**，因此：

- **`EnvBlocked` 保持 false**；
- 它的处置由 reason 表给出：**不重试、不计失败（不自动暂停）、推送**；
- 理由：`EnvBlocked` 的语义应当是"**这台机器缺东西，用户装/开就能好**"（缺 Chromium、缺依赖、HOME 不可写）。而 `script_invalid` 是"**我们发布了坏脚本**"，用户改不了，只能等我们发版 —— 把它塞进 `EnvBlocked` 会让这个标志同时表示"用户可自救"和"用户不可自救"两件事，等于把标志废掉。

> 另注：即使将来有人给它带上 `EnvBlocked=true`，`PolicyOf` 的判定顺序（**reason 表 → plannedReasons → envBlocked → 默认**）也保证通知不会丢。`TestPolicyReasonWinsOverEnvBlocked` 是**防御性**测试，不代表现状 —— 现状是"不带"。

### 4.1 两条通道：脚本"只能声明三种"，引擎"仍能分类出更多"

这两件事不冲突，必须同时存在：

| 通道 | 谁产出 | 作用 | 约束 |
|---|---|---|---|
| **声明通道** | 脚本（`ctx.fail`） | 脚本对"这一步为什么没成"的**断言** | 只许三个：`script_step_failed` / `host_not_allowed` / `captcha_required`。防脚本替用户背锅、防它自授"重试 1 次" |
| **分类通道** | 引擎（`classifyError`） | 引擎对**原始错误对象**的分类 | 可以产出 `sidecar_timeout`（如 `goto` 超时 → 重试 1 次）、以及各种 `kind` |

**为什么分类通道不能砍**：砍掉之后，`page.goto` 的网络抖动永远拿不到"重试 1 次"——而偶发超时恰恰是最该重试的一类。**限制脚本的声明权，不等于限制引擎的判断力。**

#### `host_not_allowed` 的覆盖判据（**三档，别一律覆盖**）

真实 bug 已出现一次：`page.route` abort 主文档时，Playwright 抛的是 `net::ERR_FAILED`，引擎原来归成 `nav_failed`（"页面加载失败"）——病因错了。修复方向对，但**"只要本次有请求被拦就一律覆盖"会引入新误报**：

> 页面主文档正常加载，某个被拦的子资源（广告/统计/CDN）abort，随后脚本因"选择器没找到"失败 → 会被误报成 `host_not_allowed`。两者处置相同（不重试/不计失败/推送），但**排障方向相反**：一个让你查 `allowedHosts`，一个让你改脚本。

**定稿三档**：

| # | 条件 | 结论 |
|---|---|---|
| 1 | **主文档**被拦 —— 精确定义：**主 frame 的导航请求**（`route.request().isNavigationRequest() && request.frame() === page.mainFrame()`） | `host_not_allowed` + `kind=host_blocked`（url 取被拦那条，message 带主机） |
| 2 | **失败动作的 URL 命中**某条被拦记录（脚本显式 goto 到非白名单域） | 同上。**"命中"须归一化比较**，但**不能把 query 整个丢掉**：<br>· scheme+host 小写、去尾斜杠；<br>· **query 保留但规范化**：参数按 key 排序；**跟踪参数用白名单去掉**（`utm_*` / `_t` / `spm` / `from` / `ref` / `fbclid` / `gclid` / `share_source`），**不得用"含 utm 就删"这类启发式** —— 而**其余参数一律保留**（它们往往就是页面身份，如 `do=apply` 与 `do=draw`）；<br>· 忽略 hash。<br>理由见下：Discuz 这类站点的"哪一页"完全由 query 决定 |
| 3 | 其它失败（典型：只有**子资源/iframe** 被拦，而失败是选择器或超时） | **保持原 reason/kind**，把被拦主机列表放进附加信息或 `log('warn')` 一行 |

> ⚠️ **第三个容易写错的地方：把 query 当成"不影响身份"**。`home.php?mod=task&do=apply&id=2` 与 `home.php?mod=task&do=draw&id=2` **pathname 完全相同、却是不同的动作**（我们自己 52pojie 脚本里就是这两个 URL）。若归一化时丢掉 query，第 2 档会把"另一个未被拦的同路径动作"误判成命中 → 又是误报。**正确做法是"规范化 query"（排序 + 去跟踪参数），不是"丢掉 query"。**

> ⚠️ **两个容易写错的点，都会把第 1 档变成误报源**：
> ① `isNavigationRequest()` **不等于"主文档"** —— iframe 的文档请求也算导航请求，广告 iframe 被拦会被误判成主文档被拦。必须再判 `request.frame() === page.mainFrame()`。
> ② 第 2 档不能写 `blockedUrl === errorUrl` —— Playwright 报的 URL 与拦截时记录的 URL 常在尾斜杠、query 顺序、host 大小写上不一致，精确相等会静默漏判（表现为"该报 `host_not_allowed` 却报了 `script_step_failed`"）。

理由：`reason` 是策略键，必须描述"**为什么没成**"；"有东西被拦过"是**环境事实**，不是失败原因。把事实当原因，等于把排障线索写成错误结论。

> ⚠️ **这条限制不是安全边界，是协作规范**：分类通道的输入是 Playwright 的错误对象（`TimeoutError` / `net::ERR_*` 等），脚本理论上可以伪造一个文案相近的 `Error` 让自己被分类成 `nav_timeout` 从而获得重试。我们**不为此加防护**，因为信任边界本来就是"规则库只有我们能写、脚本经审查"。若哪天开放第三方脚本，这条必须重做（与 `s1-script-whitelist.md` §5.3 的结论一致）。

**为什么这一列必须逐个标**：错误码是**跨语言的字符串契约** —— Node 侧新增一个码、Go 侧写错一个字母，**两边都不会编译报错**，只会在运行时静默降级成保守默认（重试三次 + 三天后自动停用）。编译器帮不了忙，所以只能靠这一列 + 测试清单当真相。

**"谁能产出"是硬约束，尤其是 `task_invalid`**：它的语义是"调用方入参不合法"，而这件事**引擎在 launch 之前就能判**（`required` 缺失、schema 错、`headless=false`）。脚本一旦在 launch 之后抛它，就会出现"退出码 2 表示没跑、其实浏览器已经起了"的自相矛盾。→ **脚本可用 reason 只有三个：`script_step_failed`、`host_not_allowed`、`captcha_required`**；其余一律由引擎产出，脚本传了会被降级成 `script_step_failed` + `log('warn')`。

**同理，脚本不要判"凭据好坏"**：cookie 失效的表现是"页面跳去了登录页"，那是 `check.notLogin` 的活（判定权在主程序）；脚本只负责把页面拿到、把事实报回来。

> 📌 **有些码不是 CLI 产的**（Go 侧独有，S2 在 `runs.detail` 里看到它们不要以为来自 sidecar）：
>
> | 码 | 出处 | 处置 | 判据 |
> |---|---|---|---|
> | `manual_required` | `sites.RunTask` 边界收口 | 不重试、**不计失败**、推送 | 该叫人，任务没做错 |
> | `browser_busy` | `internal/browser` 队列满 | **重试**、**不计失败**、不推送 | 资源争用：换个时间就好，不是任务坏了 |
> | `browser_session_lost` | `internal/browser` 会话死亡（重建后仍失败） | **重试**、**不计失败**、推送 | 我们的 infra 问题；要人查，但不该停用户的任务 |
> | `browser_timeout` / `browser_step_failed` / `browser_crashed` | `internal/browser` | 计失败、推送（默认策略） | 换个时间仍连续 3 天失败 ⇒ 这个任务/站点真的跑不通，停用是逃生阀 |
>
> **判据一句话**：*"计失败"是自动停用的唯一依据，问的是"换个时间/换台机器会不会自愈"—— 会，就不计；不会，才计。*

> 权威版本在代码里（`internal/model/policy.go`）。本表让写脚本的人知道"我抛哪种错会被怎么对待"。**新增码必须两边同步**；sidecar 侧新增的环境类码（如 `browser_home_unwritable`）必须同时进 `sites.EnvBlockedReason` 与 `reasonPolicies`，否则 S2 会把它当任务失败（重试 + 计失败日 + 三天自动停用）。

---

## 5. stdout / stderr 分工（硬性）

| 流 | 内容 | 违反后果 |
|---|---|---|
| **stdout** | **只有 NDJSON 数据行** | 一行非 JSON → S2 解析中断，进度与终态全丢 |
| **stderr** | 日志、Node 警告、Chromium 的 stderr、栈追踪 | 允许自由文本，但**必须脱敏**（见 §6） |

实现建议：所有日志走 `console.error`；**禁止 `console.log`**（用 lint 的 `no-console` 规则钉住，只放行 `error`）。

---

## 6. 脱敏（与 P0 同一口径）

- 键名命中 `/cookie|token|pass|secret|session|authorization/i` 的值 → `"***"`；
- URL 的 query 参数名命中同一正则 → 值替换为 `***`（**保留参数名**，便于排查）；
- `Cookie` 请求头整体替换为 `"***"`；
- 环境变量不随行输出（`start` 只给版本串）。

**判定标准（含一条明确例外）**：

- **除 `result.cookies` 之外的任何位置**，贴到公开 issue 都不应泄露可用凭据 —— 这是脱敏自查的范围。
- **`result.cookies` 是交付物，不脱敏**（S2 要用它回灌 `cookiejar`），因此它**不得**出现在 stderr、日志、截图、issue、测试夹具里。也就是说，"整份 NDJSON 可公开"要理解成"**除 `cookies` 外可公开**"，否则会有人按旧口径把 `cookies` 判成漏洞。
- S2 侧对应义务：拿到 `cookies` 后只能**进内存 + Keyring 重新加密落库**，不得原样写入 `runs.detail`。
- **落盘/提交层面**：`*.ndjson` 必须被版本控制排除（例：`.gitignore`）。硬理由不是"防误提交"，而是 —— **`result` 行里带 `result.cookies` 原文，而 cookies 按设计不脱敏**；文件一进库，上面那条"不得原样写入"就自动失效。**脱敏规则必须同时落在"输出"和"留存"两处，只写前者等于没写。**

---

## 7. S1 验收怎么用这份契约

```bash
node run-task.mjs --task ./fixtures/52pojie-login.json 1>out.ndjson 2>err.log
echo $?                                                  # 期望 0
jq -c 'select(.type=="start")'  out.ndjson               # 首行含 node/playwright/chromium 三个版本串
jq -c 'select(.type=="step")'   out.ndjson | wc -l       # 步骤数 ≥1，名字来自脚本
jq -c 'select(.type=="result")' out.ndjson | jq '.html.bytes, .html.truncated'
grep -c '"cookie"' err.log                               # 期望 0（脱敏后不应出现明文值）
```

> ⚠️ **进程断言必须用对命令**（真机踩过）：`pgrep -f /usr/lib/chromium/chromium` 会**匹配到执行 pgrep 的那个 shell 自己**，所以它永远不可能为 0，会让人误判"没回收"。正确写法：
> ```bash
> ps -eo comm= | grep -c chromium      # 或
> pgrep -f '[c]hromium'                # 方括号让模式不匹配自身命令行
> ```
> 验收脚本里凡是"进程数应为 0"的断言，一律用上面两条之一 —— 否则下一轮的人会照着验、然后得出"没修好"的错误结论。

### 7.1 实测样例（NAS 真机，2026-11）

T3/T4 在 NAS 上真跑通的一次（`sudo -u renwutong node run-task.mjs --task fixtures/52pojie-login.json`）：

```
exit = 0
stdout = 4 行 NDJSON，types = [start, step, step, result]
start : node=22.x  playwright=1.65.1  chromium=155.0.8059.79
step  : "打开首页"（脚本第一条 ctx.step）
step  : 脚本里的第二步
result: status=200  url=https://www.52pojie.cn/waf_slider_verify.html
        bytes=66157  frames=0  truncated=false
退出后 ps -eo comm= | grep -c chromium → 0
```

**T5 三连跑基线（NAS，team-lead 实测）**：

```
#1 exit=0 1973ms PSS≈428MB lines=4 status=200 bytes=66157 chromiumAfter=0
#2 exit=0 1788ms PSS≈426MB lines=4 status=200 bytes=66157 chromiumAfter=0
#3 exit=0 1985ms PSS≈426MB lines=4 status=200 bytes=66157 chromiumAfter=0
```
三次都远在验收线内（**≤6s / ≤700MB / 退出后进程 0**），且三次 `lines=4`、`bytes` 一致 —— **可重复性有了数据**，不再是单次偶然。跑的都是滑块页，按"事实如实上报"计为通过。

**这次实测确认了四件事**（不是设计推断）：
1. 首行 `start`、恰好一行终态、`seq` 连续 —— NDJSON 结构成立；
2. **分步进度是通的**：`step` 行有两条，S2 接 SSE 时数据结构不用改；
3. 退出码与 `reason` 的映射成立（这次是成功路径，`exit=0`）；
4. **进程回收干净**（用 `ps -eo comm=` 数的，不是 `pgrep -f`）。

**失败路径真机样例（NAS，2026-11，三档判据第 1 档）**：

```json
{"type":"error","ok":false,"reason":"host_not_allowed","kind":"host_blocked",
 "message":"被网络白名单拦截 1 个请求，首个：www.52pojie.cn","step":"打开首页",
 "url":"https://www.52pojie.cn/index.php","elapsedMs":900,"seq":3}
```
字段齐全：`reason` / `kind` / `message` / `step` / `url` / `elapsedMs` / `seq` 都在；`seq=3` 说明 `start`→`step`→`error` 顺序正确、`error` 是终态。

**第二条失败样例（NAS，2026-11，脚本类）**：

```json
{"type":"error","reason":"script_step_failed","kind":"selector_timeout",
 "message":"page.waitForSelector: Timeout 2000ms exceeded. waiting for locator('#this-selector-does-not-exist') to be visible",
 "step":"故意等一个不存在的元素","url":"https://www.52pojie.cn/waf_slider_verify.html","elapsedMs":3754,"seq":3}
```
两条失败样例合起来确认了三件事：① `error` 行**不含 `status` 字段**（那是 `result` 行专有）；② `kind` 能把"白名单拦"与"选择器超时"分开；③ 两条都是 `seq=3`、`error` 为终态的同一形状 —— **失败路径的结构与成功路径一致，S2 的解析器不需要分支**。

**仍未确认的一件事**：补帧分支（见 §2.2 的未实测标注）。

---

**六条硬验收**（对应 `sidecar-plan.md` 的 S1）：

1. `exit=0`，且 `result.html.combined` 能 grep 到判定关键词；
2. 首行 `start` 的三个版本串都非空；
3. 至少一行 `step`，`name` 与脚本里 `step()` 的入参逐字一致；
4. 人为把选择器写错 → `exit=1` + `reason="script_step_failed"` + `error.step` 指向出错那步；
5. 人为改坏 `manifest.json` 的 sha256 → `exit=2` + `reason="script_hash_mismatch"`，**且不开浏览器**；
6. 把 `allowedHosts` 改成不含目标域 → `exit=1` + `reason="host_not_allowed"` + `url` 是被拦的那条。

---

## 8. 明确不做（S1 期间）

- 不做 `/run` HTTP 接口与 SSE（S2 的事）；**但 NDJSON 的行结构与将来 SSE 事件字段同名**，所以这份契约先于 S2 定死；
- 不做多任务并发（一次一个 `runId`）；
- 不做有头模式、人工在环、截图查看 UI；
- 不做重试（重试是主程序的事，CLI 只负责报告）。
