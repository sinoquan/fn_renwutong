# sidecar（S1）

任务通的**独立执行器**：用 Playwright 驱动**系统 Chromium**跑白名单脚本，输出结构化结果（NDJSON）。

**S1 硬边界**：不接调度、不接数据库、不接 UI，不改 `app/internal/**` 任何一行。出口是「CLI 跑一条真实任务并给出结构化结果」。

规格来源（改动前先读）：
- `deliverables/software-renwutong/s1-cli-contract.md` —— 入参/出参/退出码
- `deliverables/software-renwutong/s1-script-whitelist.md` —— 白名单/hash/静态检查/沙箱边界
- `deliverables/software-renwutong/sidecar-plan.md` §2/§3 —— 已冻结的契约

---

## 1. 目录

```
sidecar/
  run-task.mjs                 ★ 正式入口（--task 文件|stdin，--verify）
  scripts/
    manifest.json              唯一清单（只读；由规则库打包流程生成）
    52pojie/login@1.0.0.mjs    S1 验证脚本
  src/
    launcher.mjs              Chromium 进程生命周期（起/探/闲关/杀进程组）
    page.mjs                  页面执行与提取（main + frames 兜底、512KB 截断、失败分类）
    hosts.mjs                 主机白名单（规格 §4：默认精确匹配，子域要显式 *.）
    whitelist.mjs             清单加载/schema/路径安全/sha256 校验
    staticcheck.mjs           动态加载的静态拦截（ESLint 的零依赖替代）
    ndjson.mjs                NDJSON 写出 + 脱敏
    probe.mjs                 T1/T2 期入口（保留：验环境与抓单页 HTML 很方便）
  test/                       纯函数单测（33 条，不需要浏览器）
```

---

## 2. 用法

```bash
# 发版闸门：清单 + 每个 entry/shared 的 hash + 静态检查
node run-task.mjs --verify
node run-task.mjs --verify --id 52pojie/login --version 1.0.0

# 跑一条任务（推荐文件；S2 走 stdin 管道）
node run-task.mjs --task ./fixtures/52pojie-login.json
node run-task.mjs --task - < task.json

# 环境自检 / 单页抓取（T1/T2 期入口，仍在）
node src/probe.mjs --available
node src/probe.mjs --url https://www.52pojie.cn/index.php --step 打开首页
```

**stdout 只有 NDJSON**（`start` / `step` / `log` / `result` / `error`，一行一个对象）；日志与 Chromium 的 stderr 全走 stderr。

### 2.1 `reason` 与 `kind` 的分工（契约 §2.1.1）

| 字段 | 角色 | 谁读 | 变更成本 |
|---|---|---|---|
| `reason` | **策略键**：决定重试 / 计失败 / 推送 / 重试上限 | 主程序 `model.PolicyOf` | 新增要改 `app/`（策略表 + 清单测试） |
| `kind` | **排障细分**，不参与任何策略 | 日志、S3 统计、人 | **新增不需要碰 `app/`** |

- `kind` 为空表示"没有更细划分"，**调用方不得据空值推断**；本实现六类都填。
- 映射写在 `src/page.mjs` 的 `FAILURE_KINDS` **一张常量表**里，不在 catch 分支散写字面量（S3 统计失败原因要靠它）。
- **环境不可用时仍先输出 `start` 再输出 `error`**：`node` 必有值，`playwright` / `chromium` 允许空串 —— 这样"没装依赖"（playwright 空）与"装了但起不来"（chromium 空）在验收时能区分。

退出码（契约 §3）：

| exit | 含义 | 典型 reason |
|---|---|---|
| 0 | 拿到结果 | — |
| 1 | 任务失败 | `script_step_failed` / `sidecar_timeout` / `host_not_allowed` / `script_invalid` |
| 2 | 用法/配置错 | `task_invalid` / `script_not_whitelisted` / `script_hash_mismatch` |
| 3 | 环境不可用 | `browser_missing` / `playwright_missing` / `browser_launch_failed` / `browser_home_unwritable` / `node_unsupported` |
| 4 | 内部错 | `internal_error` |

---

## 3. 已实现

### T1 launcher
- `spawn(detached: true)` → setsid 自成进程组；退出 `kill(-pid)` 整组回收（SIGTERM → 3s → SIGKILL）
- CDP 接入：`--remote-debugging-port=0` 打印的 ws 端点 + `connectOverCDP`（与 P0 的 startProc+CDP 同构）
- **绝不继承 `HOME`**：默认自己 `mkdtemp` 一个可写的临时 HOME（`--home` 才能覆盖，且会做真实写入探测）。
  为什么不信任继承值：`sudo -u renwutong` 不改变 HOME，会拿到别的用户的家目录 → crashpad 建不了 database → **SIGTRAP**，
  而报错文案会指向 `--no-sandbox`，排查绕远路。HOME 存在但不可写 → `browser_home_unwritable`（不是 `browser_launch_failed`）
- **`playwright_missing` 与 `browser_missing` 分开**：前者是"node_modules 没装/路径不对"，后者是"没有 Chromium"。
  合成一个码会让运维查错地方（装浏览器 vs 装依赖），两者都是环境类（三免）
- **退出即回收**（三重保险，缺一不可）：
  1. `close()` **先同步发 SIGTERM** 再 `browser.close()` —— `browser.close()` 只断 CDP 连接，且可能很久才返回，先 await 它会把 kill 拖到进程退出之后；
  2. 宽限（CLI 800ms）内没退出 → 整棵树 SIGKILL；
  3. 最后按 `--user-data-dir=<本次 profile>` **扫 `/proc`** 兜底 —— Chromium 会把 renderer/zygote 放进**新进程组**，`kill(-pgid)` 打不到它们（NAS 实测：组信号之后仍剩 10 个进程）；
  4. `process.on('exit')` / `SIGINT` / `SIGTERM` 里再同步 `killNow()` 一次。
  空闲 60s 回收（`--idle`）只适用于**常驻模式** —— `unref()` 的定时器在进程退出后不会触发，短命 CLI 必须靠 exit 钩子
- `connectOverCDP` 失败时立刻回收进程组 + 清 profile，不留"活着但没人管"的 Chromium
- `playwright-core` **延迟加载**：依赖没装/装坏 → `browser_launch_failed`(exit 3)，stdout 仍有一行合法 NDJSON

### T2 页面执行
- 导航 `waitUntil:'load'`；返回最终 URL、HTTP 状态、耗时
- HTML：**主 frame 优先**；`<frameset>` 或 `body.innerText` 为空才补 `frames[]`；`combined` 只拼一次
- 单段 ≤ 512 KB，按**字节**截断（不切多字节字符/代理对），超限 `truncated:true` 并报原始字节数
- 失败分类：`nav_timeout` / `selector_timeout` / `cert_error` / `connection_refused` / `dns_error` / `nav_failed`

### T3 CLI（按契约）
- 入参**只接受文件或 stdin**（凭据绝不走 argv）
- `task.json` schema 校验：`runId` / `script{id,version}` / `vars` / `allowedHosts` / `timeoutMs` / `headless`（**S1 只允许 true**）/ `screenshot`（**只允许 off**）
- NDJSON：`seq` 从 1 单调、首行 `start`（含 node/playwright/chromium 三个版本串）、有且只有一行终态
- 整轮超时 → `sidecar_timeout`；`allowedHosts` 只能收窄（放大即 `task_invalid`）

### T4 白名单 + hash
- 校验顺序固定：命中清单 → `entry` 路径合法 → 文件可读 → `entry` 与**全部 shared** 的 sha256 → `allowedHosts ⊆ 清单` → **然后才 launch**
- 路径规则：相对路径、禁 `..`、禁绝对路径、必须 `.mjs`
- hash 不匹配 → `script_hash_mismatch`，只报前 12 位（`expect=… actual=…`），**不"警告后继续"**
- 网络白名单：`context.route('**')` 拦**一切**请求（主文档 + 子资源 + XHR + 重定向），非白名单 `abort`，产出 `host_not_allowed` 并带被拦 URL
- `--verify` 全量校验（发版闸门），失败行含 `reason` 与期望/实际 hash

---

## 4. 规格未覆盖、由实现先定的三处

1. **脚本 API**：已按 `s1-script-api.md` 实现（该规格由架构师后补）。
   ```js
   export default async function run(ctx) { … ; return { data?, status? } }
   // ctx = { page, vars, step(name), log(level,msg), allowedHosts,
   //         timeoutMs, deadline, fail(reason, kind?, message?), tmpDir }
   ```
   - 剩余时间一律用 `ctx.deadline - Date.now()`（`timeoutMs` 只供展示，引擎已花掉的时间脚本不知道）；
   - **失败必须走 `ctx.fail(reason, kind?)`**：`reason` 限于契约 §4 封闭集合、`kind` 限于 §2.1.1 封闭枚举，越界一律降级并 `log('warn')`；自由 `throw` 会兜底成 `script_step_failed/unclassified`；
   - 返回值只认 `data`/`status`，出现 `ok`/`success`/`code` 会被忽略并 warn；
   - `vars` 只传清单 `params` 声明过的键（多余键丢弃 + warn，缺必填 → `task_invalid` 且不 launch）；
   - 脚本**不做成功判定**（判定权在 `judgeAll`）。
2. **ESLint 的替代**：规格把 `no-eval` / `no-new-func` / 禁 `ImportExpression` 定为"进清单的前置条件"，但 sidecar 运行时依赖只有 `playwright-core`，装 ESLint 需要额外 devDependency 与 CI。当前用零依赖的 `src/staticcheck.mjs` 在 `--verify` 里做同一目标的前置拦截。**它是静态的，不做运行时拦截**（规格 §5.3 的已知缺口照旧）。CI 里有 ESLint 后本文件退化成快速预检，别删。
3. **静态检查放在 `--verify` 而不是 `/run`**：`/run` 每次都会重算 entry+shared 的 sha256，而 hash 已经是"审过的字节"的证明；再加一层运行期扫描属于同一件事做第二遍，挡不住新东西（文件一改 hash 就不符）。`--verify` 结束时会向 stderr 打一行"本次只做了零依赖静态扫描，完整 AST 检查在发版流程"，避免被当成已过 ESLint。

另外两处**对契约的加法**（已报给架构师）：

- `error.kind`：`reason` 守契约（封闭集合），`kind` 给细分（六类）。T2 要求四类失败各自可辨，而契约 reason 装不下；
- `html.bytes` 定义为**主 frame 的原始字节数**（不是 combined 的长度）。

---

## 4.1 脱敏范围（契约 §6 修订后）

- **除 `result.cookies` 外**：任何位置（日志 / `step.url` 的敏感 query / `data` 里名字带 token 的键）都不应泄露凭据；
- **`result.cookies` 是交付物、不脱敏**（S2 用它回灌 `cookiejar`），因此它**不得**出现在 stderr / 日志 / 截图 / issue / **测试夹具**里（本仓 `fixtures/` 用显式占位符，不写像真的值）；
- 单测里有两条成对的断言：①`result.cookies` 原样交付；②除 result 行外任何一行序列化后都不含明文。

## 5. 沙箱边界（照规格写，别在文档里说成"有沙箱"）

| 层 | 今天 | 说明 |
|---|---|---|
| 白名单 + sha256 | ✅ 主防线 | 决定"能跑哪些文件" |
| 独立运行用户（`renwutong`，非 root） | ✅ 既有事实 | 决定破坏上限 |
| 静态检查 | ✅ | **唯一**能防动态加载的手段（**不是运行时拦截，也不是沙箱**） |
| `--permission` | ❌ 已撤 | Playwright 必须 spawn 子进程 → 权限模型失效 |
| bwrap | ⬜ S2 | `--ro-bind / / --dev /dev --tmpfs /tmp --die-with-parent` |

已知缺口：hash 覆盖不了运行时 `import()`。信任模型是"规则库只有我们能写"；开放给第三方前必须重新设计（签名 + bwrap + 独立用户 + 网络白名单四件一起）。

---

## 6. NAS 验收清单

```bash
NODE=/opt/renwutong-sidecar/node/bin/node
cd <sidecar 目录>

# ① 环境
$NODE src/probe.mjs --available                     # ok:true, 155.0.8059.79
# ② 抓 52pojie 真实 HTML（T2 方向验证）
$NODE src/probe.mjs --url https://www.52pojie.cn/index.php --step 打开首页 1>out.ndjson 2>err.log
# ③ 白名单
$NODE run-task.mjs --verify                          # OK 52pojie/login@1.0.0，exit 0
# ④ 真跑一条
$NODE run-task.mjs --task ./fixtures/52pojie-login.json 1>run.ndjson 2>run.log; echo $?
jq -c 'select(.type=="start")|{node,playwright,chromium}' run.ndjson
jq -c 'select(.type=="result")|{status,url,bytes:.html.bytes,frames:(.html.frames|length)}' run.ndjson
# ⑤ 篡改一个字节 → 必须 script_hash_mismatch，且 pgrep chromium 前后都是 0
# ⑥ **退出后立即**：ps -eo comm= | grep -c chromium → 0（不等 60s；60s 只给常驻模式）
#    ⚠️ 不要用 `pgrep -f /usr/lib/chromium/chromium` —— 它会匹配到执行它的 shell 自己，永远不为 0
#    一条命令自查这条：node tools/exit-cleanup.mjs（= npm run cleanup-check，要真浏览器，故不进 npm test）
#    用应用真实用户验一次：sudo -u renwutong node src/probe.mjs --available → ok:true（HOME 自建，不再依赖 sudo 传的 HOME）
# ⑦ env -u HOME -u XDG_CONFIG_HOME $NODE src/probe.mjs --available → exit 3
```

---

## 6.1 T5 实测基线

一条命令产出（NAS，真浏览器）：

```bash
node tools/t5-bench.mjs --task ./fixtures/t5-run.json --runs 3 --selector-check
```

它会打印一张可直接粘贴的表（耗时 / PSS 峰值 / exit / NDJSON 行数 / 判定 / html.bytes / combined 长度 / 跑后 chromium 数），
并在 `--selector-check` 里用**临时副本**造一个"选择器写错"的脚本验证 `script_step_failed / selector_timeout`。

| 项 | 目标 | 实测（NAS / renwutong 身份） |
|---|---|---|
| 单次耗时 | ≤ 6 s | **1.79 / 1.97 / 1.99 s**（三次） |
| PSS 峰值 | ≤ 700 MB | **426 / 428 / 426 MB** |
| 退出后 chromium（按 `comm` 数） | 0 | **0 / 0 / 0** |
| NDJSON 行数 | start + step… + 唯一终态 | **4 行**（start/step/step/result） |
| 主文档状态 | 如实上报 | **200**，`html.bytes=66157`（滑块页也算过） |
| 选择器写错 | `script_step_failed` + `selector_timeout` | 待补（验收台 selector 段曾 TDZ 崩溃，已修） |
| 白名单收窄 | `host_not_allowed` + `host_blocked` | 待补（同上，跑 `--host-blocked`） |

> 参考：P0（Go 内置浏览器）实测 PSS 峰值 461 MB、单页 836 ms；sidecar（独立进程 + 系统 Chromium）与之同量级。
> 三次跑的都是 52pojie 滑块页（`waf_slider_verify.html`），按新验收口径"事实如实上报"即通过；论坛页样本等滑块窗口过去再补。
> 三次 `lines=4` 且 `bytes` 完全一致 —— **这比"三次都 exit=0"更有说服力**：它说明产出是确定的，不是碰巧成功。

## 7. 本地开发

本机（Windows）没有 chromium，只能跑纯函数与白名单逻辑的单测：

```bash
cd sidecar && npm test        # node --test，35 条
```

覆盖：字节截断边界（多字节/代理对）、补帧判据、`combined` 拼接、主机白名单（精确/通配/后缀伪装/收窄校验）、清单 schema 与路径穿越、hash 篡改、静态检查（`import()`/`eval`/`new Function`）、失败分类常量表完整性、NDJSON 行结构与 seq、脱敏（含"result 之外不得出现明文"的反向断言）。
