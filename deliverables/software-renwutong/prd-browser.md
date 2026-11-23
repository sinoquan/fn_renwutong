# 内置浏览器技术方案（技术预研 / 不含实现）

> 目标：让规则引擎能执行"必须跑 JS、必须点一下"的站点任务。
> 边界：本文只做设计与估算，**不改任何代码**；所有"已实测"都标注来源，"未验证"都在第 4 节列明。
> 现有事实基线：Go + Vue 单二进制（本地构建实测 **15.9 MB**）、fnOS、x86_64 / 6 核 / 32 GB、`/usr/bin/chromium` 155（Debian 包）headless 可用、52pojie 首页 2.8 s、Chromium 合计 RSS ≈ 500 MB、**只监听 `127.0.0.1:9222`**（`--remote-debugging-address=0.0.0.0` 在该版本无效）。

---

## 0. 一句话结论

**做 B 形态（调用系统已装 Chromium + CDP），不做 A（打进安装包），不做 C 的 GUI 引导**；架构上的关键决策是——**浏览器不是"第二条执行路径"，而是"这一步的传输层"**，因此 `capture` / `check` / 51x 判定 / reward 抽取全部原样复用，551 条现有规则零回归。先做 P0+P1（13 人日），把后端接口定成可替换（`local-cdp | remote-playwright`），把"要不要长成通用网页自动化平台"这个决定推迟，而不是现在赌。

---

## 1. 三种形态的成本对比

| 维度 | **A 内置 Chromium** | **B 调系统浏览器（推荐）** | **C 外部桥（用户电脑上的 Chrome）** |
|---|---|---|---|
| 安装包增量 | **+80~150 MB**（Debian chromium 包压缩后约 70~90 MB；若只塞 `headless_shell` 可压到 40~60 MB）；解包后 ~250 MB 落盘 | **0** | **0** |
| 内存峰值 | 400~600 MB（常驻，用户无法选择关闭） | 400~600 MB，**按需起、空闲 90 s 自动退出** | 0（吃用户 PC 的内存） |
| 启动耗时 | 冷启 1.5~2.5 s | 冷启 1.5~2.5 s；复用期内 ≈0 | 首连 ~1 s + 每步 50~200 ms 往返 |
| 架构适配 | **x86_64 与 arm64 必须各打一份**；fnpack 需双架构或多包，ARM 上 Chromium 依赖更脆 | x86_64 已有 Debian 包（**已实测 155 可用**）；**ARM 机型大概率没有 → 能力缺失，需降级** | 与 NAS 架构无关（跑在用户 PC 上） |
| 维护成本 | **高**：跟随上游版本、`.so` 依赖、沙箱参数、包体审核、每次升级都要重打双架构 | **中**：路径探测（chromium / chromium-browser / google-chrome / chrome）、版本差异、启动参数兼容 | **高**：用户要自己开调试端口；而 Chrome 只绑 `127.0.0.1`，跨机必须 SSH 隧道 / socat，**几乎不可能让普通用户完成** |
| 能覆盖的站点类型 | 最广（含依赖前沿特性的站） | 广——JS 挑战、点击式登录、SPA 渲染都够 | 同上，但受网络拓扑限制 |
| 交付风险 | 包体翻 5~10 倍、双架构、升级链 | 目标机没浏览器 → 功能不可用（有明确降级，不影响其它站） | 用户环境完全不可控，支持成本最高 |

**判读：**

- **B 是唯一与"单二进制 15.9 MB"匹配的方案**：体积零增量，能力按目标机实际情况取舍，缺失时降级而不是整包失效。
- **A 只在一种情况下才值得**：要保证"任何机器 100% 有浏览器"。代价是包体、双架构、长期跟随上游，而且它并不解决 ARM（ARM 上一样要解决依赖）。**不建议现在做**。
- **C 不做 GUI 引导**。它的价值只在"高级用户自己愿意开隧道"这一个窄场景，把它做成产品功能会把支持成本转嫁给团队。留一个**手动填 CDP 地址**的隐藏配置即可（`browser.cdpURL`），不写进引导流程。

---

## 2. 推荐架构

### 2.1 总原则：浏览器是"传输层"，不是"第二条执行路径"

现在 `internal/sites/rule.go` 的 `runSteps()` 对每个 step 只做三件事：

```
发出去（DoJar，带 cookiejar）→ 得到 stepResp{status, body, url} → 交给 capture / check / reward
```

**把第一步换成"用浏览器发"，后面全都原样复用**——这是"551 条规则零回归"的唯一可靠保证。反面做法（另写一个 `runStepsWithBrowser`）会在三个月内变成两份判定逻辑，届时 `capture` 的正则兼容性、`403+JS 挑战重试一次`、`looseOK`（保活/模拟登录放宽）三处会开始漂移。

所以规则层新增的不是"一种新任务类型"，而是**一个 step 的传输方式**：

```yaml
steps:
  - name: 打开签到页
    transport: browser          # 缺省 = http，551 条老规则一个字都不用改
    url: "{{__base}}/plugin.php?id=dsu_paulsign:sign"
    browser:
      wait: "selector:#sign .btns"      # selector:<css> | networkidle | load | 15s
      actions:
        - {type: click, selector: "#sign .btns .k"}
        - {type: waitFor, selector: ".alert_success", timeout: 12s}
      export:                            # 从页面里取变量，供后续 step 用 {{}} 引用
        formhash: {from: attr, selector: "input[name=formhash]", attr: value}
      persistCookies: true               # 允许把这次拿到的 cookie 回写进任务凭据
```

关键点：
- `transport: browser` **缺省不写就是 `http`**，老规则加载路径完全不变；
- `capture`（现有，从响应体抠变量）与 `export`（新增，从 DOM/cookie 抠变量）分工明确：**能在 HTTP 层拿到的别用浏览器拿**；
- `yaml.Unmarshal` 不启 `KnownFields`，未知键被静默忽略——所以**新字段对旧版本二进制也是安全的**（旧版读到 `transport: browser` 会当普通 HTTP step 执行，结果是"没签到成功"而不是崩，属于可接受的降级；建议在规则 `version:` 上标注最低客户端版本以便规则仓库侧拦截）。

### 2.2 引擎层接口（放哪个包、什么签名）

```
app/internal/sites/browser.go        // 窄接口 + 规则侧数据结构（不引入任何 CDP 依赖）
app/internal/browser/driver.go       // BrowserRunner 的实现与单实例池
app/internal/browser/launcher.go     // 探测 / 启动 / 杀进程组 / 读 DevToolsActivePort
app/internal/browser/chromedp.go     // CDP 客户端（chromedp）
app/internal/browser/cookies.go      // cookiejar ↔ CDP 双向同步
```

`sites` 只依赖一个**四方法以内的接口**，这样 `internal/sites` 不会因为浏览器依赖变重、也不会被 CDP 的类型污染：

```go
// app/internal/sites/browser.go
package sites

type BrowserSpec struct {
    Wait     string                   // selector:<css> | networkidle | load | 超时如 "15s"
    Actions  []BrowserAction          // goto/fill/click/press/waitFor/sleep/eval
    Export   map[string]BrowserExport // 变量名 → 取法
    Persist  bool                     // persistCookies
}

type BrowserResult struct {
    URL      string
    Status   int
    Body     string             // 渲染后的 HTML（有限长度，见 2.6）
    Cookies  []*http.Cookie     // 该域下的全部 cookie，用于回灌 cookiejar
    Exported map[string]string  // export 出来的变量
}

// BrowserRunner 是唯一跨包契约。返回 error 只表示"浏览器这条路走不通"，
// 业务判定仍然由 runSteps 里的 capture/check 完成。
type BrowserRunner interface {
    Available(ctx context.Context) (ok bool, reason string) // 探测：无浏览器/版本过低/内存不足
    RunStep(ctx context.Context, spec BrowserSpec, vars map[string]string,
            cookies []*http.Cookie) (BrowserResult, error)
}
```

`RuleSite` 增加一个字段与一个 setter（`nil` 时：所有 `transport: browser` 的 step 立即返回 `failed/browser_unavailable`，**而不是回退成 HTTP 静默失败**——回退会让规则作者以为浏览器跑通了）：

```go
func (r *RuleSite) SetBrowserRunner(b BrowserRunner)  // main.go 里注入；nil = 无浏览器能力
```

`runSteps()` 的循环体插入点（唯一一处）：

```go
for _, step := range steps {
    if step.Transport == "browser" {                 // ← 新增分支，其余分支一字不动
        res, err := r.browser.RunStep(ctx, *step.Browser, p, jarCookies(jar, step.URL))
        // 把 BrowserResult 转成 stepResp{Status: res.Status, Body: res.Body, URL: res.URL}
        // 同步 jar ← res.Cookies；export 变量写进 p（后续 step 的 {{}} 就能用）
        // 然后与 HTTP 分支汇合到同一段 capture / check / JS 挑战重试逻辑
    }
    ...
}
```

### 2.3 CDP 库选型（已实测体积）

| 方案 | 依赖体积 | 判断 |
|---|---|---|
| **`chromedp`**（推荐） | **实测 +5.1 MB**（见下） | 纯 Go、CDP 封装完整（Network/Input/Page/Runtime 都有）、维护活跃、社区用例最多。它的"高层动作"API 让 `click`/`waitFor` 实现量最小 |
| `go-rod` | 同量级 | API 更顺手、自带 launcher，但它倾向"自己管生命周期"和"自动下载浏览器"，与本项目"用系统浏览器 + 我们要完全控制进程"的定位冲突 |
| 手写 CDP | 最轻（+1~2 MB） | 要为 Page/Network/Input/Runtime 四个域自己写帧处理、事件订阅、目标管理，P0 就会超期；只在"体积是硬约束"时才考虑（现在不是） |

**实测（在临时模块里做的，未污染仓库）**：`go build -ldflags "-s -w"`，hello world 基线 1,491,968 B → 引入 `chromedp` 后 6,817,792 B，**增量 5,325,824 B ≈ +5.1 MB**（windows/amd64；linux/amd64 同量级）。仓库二进制 15.9 MB → 预计 **21 MB 左右**。

**版本必须 pin 在 `v0.13.7`**，这是硬约束不是偏好：

| chromedp 版本 | go.mod 声明的最低 Go |
|---|---|
| v0.24.0 / v0.22.1 / v0.21.1 / v0.20.1 | **go 1.25** |
| v0.19.1 / v0.18.0 / v0.17.1 | go 1.27 |
| v0.16.0 / v0.15.1 | go 1.26 |
| v0.14.2 | go 1.24 |
| **v0.13.7 / v0.12.1** | **go 1.23** ✅ |

仓库是 `go 1.23.12` 且 `GOTOOLCHAIN=local`，取最新版会直接报 `requires go >= 1.25`（我实测报的就是这个错）。**要么 pin v0.13.7，要么先把 Go 工具链升到 1.25+——这是排期前要定的一个选择**，我按 pin v0.13.7 写任务分解。

`v0.13.7` 带来的依赖（全部 indirect，`go mod tidy` 自动加）：
```
github.com/chromedp/cdproto v0.0.0-20250403032234-65de8f5d025b
github.com/chromedp/sysutil v1.1.0
github.com/gobwas/httphead v0.1.0
github.com/gobwas/pool v0.2.1
github.com/gobwas/ws v1.4.0
golang.org/x/sys v0.29.0   （仓库现为 v0.28.0，会被顺带抬高）
```

**三个必须知道的默认行为**（我读了 `allocate.go` 源码确认，不是猜）：

1. **它不下载浏览器**（区别于 `go-rod`）。但路径探测 `findExecPath()` 是按候选名 `headless_shell / chromium / chromium-browser / google-chrome…` 走 `PATH` 找，找不到会回落到字符串 `"google-chrome"` 然后在启动时报一个很误导的错。→ **必须显式 `chromedp.ExecPath("/usr/bin/chromium")`**，别依赖探测。
2. **它已经帮我们做了 `--remote-debugging-port=0`**（`allocate.go:165-166`，除非我们自己覆盖），并从子进程 **stderr 里解析 `DevTools listening on ws://…`**（`allocate.go:288`）。→ 不需要自己读 `DevToolsActivePort` 文件，也不需要 `--remote-debugging-address`。**代价是必须保留 stderr 管道**，否则启动会一直等不到 ws 地址。
3. ⚠️ **`chromedp.Env()` 与 `ModifyCmdFunc` 都压不住继承的 `HOME`**（这一点在实现阶段被推翻了一次，记录在此避免后人再试）：

   - `Env()` 的源码注释是 *appended to the environment of the Go process*，而 **`allocate.go:196-199` 的实际动作是 `cmd.Env = append(os.Environ(), cmd.Env...)`，再 append `initEnv`** —— 两处都把我们的值排在继承值**后面**，而 glibc `getenv` 取第一个匹配，所以继承来的 `HOME` 会赢。
   - 用 `ModifyCmdFunc` 更糟：一旦设了它，chromedp **就不再调用 `allocateCmdOptions`**（`allocate.go:183-187`），而 Linux 下的 `Pdeathsig`（父进程死则子进程被杀）正是在那里设的 —— 等于丢掉一个安全网。

   → **最终实现改为自己 launch、用 `NewRemoteAllocator` 接管**（见 §2.3.1）。这样 `cmd.Env` 是我们给的**完整环境**（不与 `os.Environ()` 合并）、`Setpgid`/`Pdeathsig` 自己设、ws 地址自己从 stderr 抓。chromedp 只当"CDP 客户端"，不碰进程生命周期。

### 2.3.1 最终进程模型：自己 launch + `NewRemoteAllocator`（实现阶段已落地）

```
我们：exec.Command(chromium …) —— 完整 cmd.Env、Setpgid、Pdeathsig、stderr 管道
  ↓ 从 stderr 抓 "DevTools listening on ws://127.0.0.1:PORT/devtools/browser/…"
chromedp.NewRemoteAllocator(ctx, wsURL)  ← 只当 CDP 客户端，不碰进程
  ↓
chromedp.NewContext → 复用一个 tab 上下文，每步 Navigate 覆盖
```

三个好处，都不是"洁癖"：
1. **环境完全可控**：`HOME`/`XDG_*`/`TMPDIR` 指到临时目录，不与 `os.Environ()` 合并（这是实测唯一能压住 HOME 的写法）；
2. **进程收得干净**：`Setpgid` + 退出时 `kill(-pgid)`，并补上 chromedp 在 Linux 下默认会设的 `Pdeathsig`；
3. **"假活"可判**：`DevTools listening on` 由我们自己等（20 s 超时），拿不到就是启动失败——而不是等 chromedp 报一个绕远的错。

副作用：`--remote-debugging-port=0` 也由我们自己写（chromedp 那条默认路径不走了），依旧只绑 `127.0.0.1`。
### 2.3.2 会话生命周期：**首次 `Run` 的 ctx 就是会话的命**

这是实现后踩到、并由 NAS 实测确认的一条硬规则（P0 第一版因此 3/3 全失败）：

> chromedp 把"浏览器/页面会话"绑在**第一次 `Run(ctx, …)` 用的那个 ctx** 上。那个 ctx 一被 cancel，整个会话立即死掉，之后每次 `Run` 都返回 `context canceled` —— 而进程还活着，于是表现为"探测成功、执行永远失败、进程还不回收"。

因此：

1. **初始化会话的那次 `Run` 必须用长生命周期 ctx**（`context.Background()` 派生、只在 Close/回收时取消），不能用带超时的子 ctx；
2. 健康检查这类"需要超时"的动作，放在**会话建好之后**用子 ctx 跑 —— 取消它只影响这一次等待，不碰会话；
3. 每条外部请求的 ctx 只用于"这次要不要等"，**绝不能成为会话的父**；
4. 仍然要留一条自愈：`Run` 失败且判定"会话已死" → 重建会话重试一次（超时不重试）。

对应回归用例：`TestSessionSurvivesRequestCancel`（连续两次不同请求 ctx，每次调用后 cancel）、`TestIdleReaperKillsProcess`。两条都需要真机（无 chromium 时 `SKIP`）。

### 2.3.3 失败的两条约定（P0 实现确定）

1. **失败时不会有本步的响应轨迹**：浏览器步骤失败是 `return` 早于 `resps = append(...)`，所以"步骤轨迹"只到前一步。这是合理的（没有响应体可留），但**定位要靠 `Detail` 里的 `reason=` + `Message`**，别指望在轨迹里看到失败那一步。
2. **环境未就绪不算任务失败**：`RunResult.EnvBlocked=true` 时，调度器**不重试、不计连续失败天数（不自动暂停）、不推送**。判定集中在 `sites.EnvBlockedReason()`，只覆盖"装了/开了就能好"的原因（`browser_missing` / `browser_unavailable` / `browser_disabled` / `browser_low_memory` / `browser_launch_failed`）；`timeout` / `crashed` / `session_lost` / `step_failed` 仍按真失败处理。

> 为什么不是"新增一个状态值"：那要同时动 `StatusLabels`、`isFailure`、`badStatuses`、前端 `BAD` 列表与 PRD，收益不抵风险。也**不是**让调度器解析 `Detail` 字符串 —— 把格式化文本当协议，改一次文案就会静默失效（且失效方向是"又开始重试+自动暂停"，没人会发现）。状态仍是 `failed`，用户看得见、能处理。

**三个通道各司其职**（实现统一走 `browserFail(reason, msg)` 一个构造函数，避免"一条失败有 Data、另一条没有"的半套）：

| 通道 | 读者 | 内容 |
|---|---|---|
| `Message` | 用户 | 人话，如「本机没有可用的浏览器，这条规则需要浏览器能力」 |
| `Detail` | 人 / 日志 | `reason=<code>`，排查时直接可读 |
| `Data["reason"]` | 程序 | 机器可读的同一个 code，供将来接口透传 |
| `EnvBlocked` | 调度器 | 是否豁免重试/暂停/推送（**调度器只读这个，不解析字符串**） |

> ⚠️ `Data` **不会**自动出现在任何接口里：`decorateRuns`、`/api/tasks/{id}/detail` 的 `latestRun` 都是手写字段白名单。将来要在详情页展示"环境未就绪：没有找到 Chromium"，必须在那两处显式加字段（或加一个 `reasonText`）——别以为写了 `Data` 前端就拿到了。

### 2.4 生命周期与并发（按 6 核 / 32 GB 给保守值）

| 参数 | 取值 | 理由 |
|---|---|---|
| 实例数 | **1**（P0/P1 固定 1，不开放配置） | 单实例 RSS ≈500 MB；6 核下 2 实例≈2 核/1 GB，收益极低（WAF 站本来就少），先不引入池化复杂度 |
| 并发 | 1（信号量排队） | 浏览器任务与 HTTP 任务**分池**，避免浏览器步骤把调度器线程占满 |
| 队列上限 | 3，超出直接 `failed/browser_busy` | 排队会让用户以为"卡住"；明确报忙比静默等待好 |
| 空闲退出 | **90 s** | 典型任务 pattern 是"起 → 2~5 s 完事"；90 s 让同一批任务复用一次即退 |
| 单步超时 | 45 s | 52pojie 基线 2.8 s，留 15 倍余量 |
| 单任务总超时 | 120 s | 超过按 `failed/browser_timeout` 结束，避免长尾 |
| 调试端口 | 交给 chromedp：它默认加 `--remote-debugging-port=0` 并从 stderr 解析 ws 地址 | ① 不与用户自己的 9222 冲突 ② 进程只绑 `127.0.0.1` ③ 不需要也不应该指定 `--remote-debugging-address`（该版本实测无效） |
| profile + HOME | 每次启动自建临时 `HOME` 与 `--user-data-dir`（`0700`），退出即删；`profile: persistent` 作为**逐规则**可选项 | **硬约束，见下方 2.4.1**：不给 HOME 会静默失败 |
| 启动前置检查 | `Available()`：路径探测 + `--version` 解析（<110 判不可用）+ `MemAvailable > 1.2 GB` | 内存不足时**不要**硬起，起了一定 OOM 或被 OOM killer 杀掉，现象比"明确报不可用"难查 |
| 退出 | `ModifyCmdFunc` 里设 `SysProcAttr{Setpgid:true}`，关闭时 `kill(-pgid)`，等 5 s 再 `SIGKILL` | Chromium 会派生一堆子进程，只 kill 主进程必留僵尸 |

#### 2.4.1 硬约束：必须自建 `HOME` / `XDG_*`，否则 Chromium **静默退出且退出码 0**

这是本次在用户 NAS 上实测出来的坑，**不写进实现会得到一个"浏览器好像起来了但什么都没抓到"的假象**，且极难排查（没有报错、退出码 0、stdout 空）。

实测现象：
```
$ /usr/bin/chromium --headless=new --no-sandbox ... --dump-dom https://example.com
（stdout 0 字节，退出码 0）
stderr: chrome_crashpad_handler: --database is required
        crashpad/util/linux/socket.cc:120] recvmsg: 连接被对方重设 (104)
```

补三个环境变量后正常渲染。**能跑通的完整命令（实测）**：
```bash
env HOME=/tmp/xxx/home \
    XDG_CONFIG_HOME=/tmp/xxx/home \
    XDG_CACHE_HOME=/tmp/xxx/home \
  /usr/bin/chromium --headless=new --no-sandbox --disable-gpu \
    --disable-dev-shm-usage --disable-breakpad --disable-crash-reporter \
    --user-data-dir=/tmp/xxx/profile --virtual-time-budget=5000 --dump-dom <url>
```

实现要求（四条都不可省）：
1. 每次启动创建独立的临时目录，把 `HOME` / `XDG_CONFIG_HOME` / `XDG_CACHE_HOME` **全部指向它**，`--user-data-dir` 指向其下 `profile/`；
2. 用 `chromedp.ModifyCmdFunc` **替换** `cmd.Env`（不要用 `Env()` 追加，见 2.3 第 3 点），同时在那里设 `Setpgid`；
3. 启动后**必须校验真的活过来了**：拿到 ws 地址只是第一步，还要 `chromedp.Run` 一次 `Navigate("about:blank")` 成功，才算 `Available()=true`。**"进程还在 + 退出码 0"不能作为可用判据**；
4. 退出/异常时整目录删除（含 `profile/`），并清理 24 小时前的残留目录。
5. ⚠️ **回收不能只靠 `kill(-pgid)`**（sidecar 在 NAS 上复现）：Chromium 的 renderer/zygote 会**换到新的进程组**，组信号之后仍会剩一堆 `/usr/lib/chromium/chromium`。可靠做法是四层：同步 `kill(-pgid)` → 断 CDP → 宽限后整树 SIGKILL → **按本次唯一的 `--user-data-dir` 路径扫 `/proc` 兜底**。P0 目前只有第一层，**待验证是否残留**（用 `ps -eo comm= | grep -c chromium`，**不要**用 `pgrep -f /usr/lib/chromium/chromium` —— 它会匹配到执行 pgrep 的 shell 自己，永远不为 0）。

配套启动参数（实测组合）：`--headless=new`、`--no-sandbox`、`--disable-gpu`、`--disable-dev-shm-usage`、`--disable-breakpad`、`--disable-crash-reporter`。

> 关于 `--no-sandbox`：用户 NAS 上应用以**非 root** 用户 `renwutong`（uid=936）运行，但实测命令里带了 `--no-sandbox` 才跑通；**是否必需尚未单独验证**（也可能只是 crashpad 那层的问题）。P0 先带上，并在设置页注明"浏览器以无沙箱模式运行"，别默认它是安全的。

### 2.5 Cookie 注入与回写（这条侧通道比"自动登录"值钱得多）

```
任务凭据字段(cookie/cookies/cookie_str, Keyring 解出)
        │  解析成 []*http.Cookie
        ▼
 [浏览器启动] → Network.setCookies（goto 之前）→ actions → Page.captureScreenshot/HTML
        ▼
 Network.getAllCookies → 过滤本站域 → ①写回本次执行的 cookiejar（后续 HTTP step 立刻能用）
                                     → ②persistCookies=true 且判定通过 → RunResult.CredUpdate
        ▼
 调度器用 Keyring 重新加密（AAD 绑 taskID+field，密文不可跨任务拷贝）→ 落库
```

要点：
1. **必须重新加密**，不能把旧密文拷给新任务（`crypto.Keyring` 的 AAD 是 `v%d|%d|%s`，含 taskID）。
2. **只在判定通过时回写**。失败页里的 cookie 往往是"被踢出登录"的残骸，回写等于把好凭据冲掉。
3. `persistCookies` 必须**逐规则显式开启**，不做全局默认——写凭据是不可逆动作。
4. 回写后要留痕：`runs.detail` 里记 `cookie_updated=true`，用户在任务详情里能看到"凭据已自动续期"。

**为什么这条重要**：一次浏览器会话（2.8 s、500 MB）换回来的是可用 N 天的 Cookie，后续签到全部走纯 HTTP。这正好接上上一份预研的结论——**不要做账号密码自动登录，要做"把昂贵的一次性会话转成可复用凭据"**。

### 2.6 内容长度与安全

- 渲染后 HTML 只取**首 512 KB**（与现有 `runSteps` 一致），否则大页面会把内存和 `capture` 正则拖慢；
- 截图只在 P2 的交互模式里取，且**只推给本机 Web UI**，不落盘；
- 浏览器进程环境变量清空（`env -i` 等价做法），不继承主进程的密钥环境；
- 浏览器日志写 `slog`，脱敏：URL 里的 query 一律截断到 path。

### 2.7 失败降级矩阵（不新增状态值）

`model` 现有状态：`success / already / not_login / failed / manual / cred_unreadable / rule_missing / pending_confirm / missed`。**P0/P1 不新增状态**，用 `failed` + `detail.reason` 表达差异，前端与统计口径都不用改：

| 情况 | 状态 | `detail.reason` | 用户可见文案 |
|---|---|---|---|
| 目标机没浏览器 / 版本 <110 | `failed` | `browser_unavailable` | 「本机没有可用的浏览器，这条规则需要浏览器能力」+ 设置页给出安装提示 |
| 内存不足（Available 判否） | `failed` | `browser_low_memory` | 「可用内存不足，已跳过浏览器任务」 |
| 启动失败（沙箱/权限） | `failed` | `browser_launch_failed` | 「浏览器启动失败」+ 原始错误末 120 字符 |
| 单步超时 | `failed` | `browser_timeout` | 「页面加载超时」 |
| 浏览器中途崩溃 | `failed` | `browser_crashed` | 重试 1 次后仍崩才报 |
| 队列满 | `failed` | `browser_busy` | 「浏览器正忙，稍后重试」 |
| 命中 `waitFor` 的登录元素 / 被跳到登录页 | `not_login` | `login_redirect` | 与现有 `looksLikeLoginRedirect` 同口径 |
| 命中原有 `check.notLogin` | `not_login` | — | 不变 |
| 页面出现图片验证码 / 人机校验 | `manual` | `captcha_required` | 「站点要求人工验证」（P2 才有解法） |
| headless 被识别（页面明显降级/空壳） | `failed` | `headless_blocked` | 「站点可能识别了自动化浏览器」 |

### 2.8 时序图（一次 browser step 的完整链路）

```mermaid
sequenceDiagram
    participant Sch as scheduler
    participant Rule as sites.RuleSite
    participant Steps as runSteps
    participant Br as browser.Runner
    participant CDP as Chromium(CDP)
    participant DB as store/keyring

    Sch->>Rule: RunTask(ctx, key, params)
    Rule->>Steps: runSteps(steps, check, params)
    Steps->>Steps: step.Transport == "browser"
    Steps->>Br: Available(ctx)
    Br-->>Steps: ok / reason
    Steps->>Br: RunStep(spec, vars, cookies)
    Br->>CDP: launch(port=0, temp profile)
    Br->>CDP: Network.setCookies(任务凭据)
    Br->>CDP: Page.navigate / Input.dispatchMouseEvent / Runtime.evaluate
    CDP-->>Br: page HTML + getAllCookies
    Br-->>Steps: BrowserResult{Status,Body,Cookies,Exported}
    Steps->>Steps: 写回 cookiejar + export 进 params
    Steps->>Steps: capture / check / JS挑战重试（原逻辑）
    Steps-->>Rule: RunResult{Status, Detail, CredUpdate?}
    Rule-->>Sch: RunResult
    Sch->>DB: CredUpdate 非空 → Keyring 重新加密落库
    Br->>CDP: 空闲 90s → kill(-pgid)
```

---

## 3. 分阶段落地

### P0 —— 过 JS 挑战（6 人日）

| 项 | 内容 |
|---|---|
| **做** | launcher（探测/启动/杀组/**自建 HOME+XDG 并替换 `cmd.Env`**/健康检查）、chromedp **v0.13.7** 单实例、`transport: browser` + `wait` 最小集（`load` / `selector:` / 超时）、`capture` 复用、cookie **注入**、降级矩阵、`/api/overview` 暴露 `browser{available,path,version}`、设置页开关（**默认关**） |
| **不做** | actions（click/fill）、`export`、`persistCookies` 回写、代理透传、多实例、持久 profile |
| **验收** | ① 52pojie 的 **`login` 任务连续 3 次**判定与页面事实一致（`success` / `not_login` 都算通过，只看**不得为 `failed`**），**单次 <6 s**；② 551 条规则解析数不变、`resolveTasks` warning 数不变、`rules/` 与 `rules-extra/` 既有文件零 diff（`go test ./...` 全绿）；③ 抽样 20 条纯 HTTP 任务，耗时偏差 <5%；④ 把二进制改名使探测失败 → 该任务 `failed/browser_unavailable`，**其它任务不受影响**；⑤ 空闲 90 s 后 `pgrep chromium` 为空、无僵尸；⑥ **故意不设 `HOME` 时 `capable` 必须为 false（而不是"看起来起来了"）**；⑦ 内存峰值 **<700 MB** |
| **禁止** | **不得为了让例子好看去跑签到**，尤其不得用用户正式账号在其它站点上点签到（判定若有偏差会真的签错或重复签） |
| **工时拆** | launcher 1.5 + CDP 客户端 2 + 规则字段与分支 1 + cookie 注入 0.5 + 降级与 UI 状态 1 |

> P0 的可执行任务分解（文件级、带行号锚点、含样例规则与测试计划）在 **`browser-p0-tasks.md`**，工程师可直接照它开工。


### P1 —— 登录类 / 需要点击（7 人日）

| 项 | 内容 |
|---|---|
| **做** | `actions`：`goto / fill / click / press / waitFor / sleep / eval`；`export`（attr / text / html / cookie 四种取法）；`persistCookies` 回写链路（含 `RunResult.CredUpdate` + 调度器落库 + `detail` 留痕）；代理透传（与 `netx` 的 `proxyOverride` 同源，**浏览器实例必须带同一代理**，否则出口 IP 不一致会触发风控） |
| **不做** | 验证码、多实例池、录制回放、脚本沙箱（`eval` 只做表达式求值，不给任意 JS 能力） |
| **验收** | ① 选 1 个登录型站（Discuz 带 `loginhash` 或 PT 站 JS 登录）：浏览器完成登录 → `persistCookies` 回写 → **紧接着的纯 HTTP step 用同一 cookie 拿到"已登录"页面**（这条是整个方案成立与否的关键证明）；② 之后 **连续 3 天**不再起浏览器也能签到成功；③ 故意把 `waitFor` 选择器写错 → 45 s 超时后 `failed/browser_timeout`，且不留残留进程 |
| **工时拆** | actions 3 + export 1.5 + 回写与 Keyring 1.5 + 代理 1 |

### P2 —— 图片验证码（半自动，**可选增强**，9 人日）

> **范围已下调（2026-11 实测后）**：P2 仅覆盖「按 IP 弹图片验证码」一类，且为**可选增强，不是必须收尾**。
> 理由：真机实测证明 Playwright + 系统 Chromium 在**同一 IP** 下打开 52pojie 是 200/72KB 无验证码，而 HTTP 引擎是 403+验证码页 —— 说明 WAF 拦的是"不像浏览器的请求"，不拦真浏览器。**过 JS 挑战的站由 S1/S2（sidecar）直接覆盖，不需要 P2。**

| 项 | 内容 |
|---|---|
| **做** | **不需要远程调试端口**：我们本身是 CDP 客户端，`Page.captureScreenshot` 把画面推到 Web UI 弹层 → 用户点击坐标 → `Input.dispatchMouseEvent` 回灌；3 分钟时长窗；同一浏览器会话保持；成功后 cookie 走 P1 的回写链路 |
| **不做** | 自动打码（识别服务：合规、成本、封号风险三重问题）、无人值守 |
| **验收** | ① 52pojie 的 IP 图片验证码能在网页里 3 分钟内人工完成；② 两次尝试成功 ≥1 次；③ 任务状态先 `manual`、人工完成后转 `success`；④ 超时后浏览器自动关闭、任务保持 `manual` 不误报失败 |
| **工时拆** | 截图流 2 + 交互回灌 2 + 会话保持与超时 2 + 前端弹层 3 |

**合计 22 人日**，不含规则编写（每个需要浏览器的站 0.2~0.5 人日；P0 阶段预计覆盖 3~8 个站）。

---

## 4. 风险与我不知道的事

### 4.1 已由实测排除的关键风险

1. **fnOS 应用沙箱能否 fork 外部进程** —— ✅ **已验证可行（2026-11 实测，用户真实 NAS）**：
   - 应用运行用户 `renwutong`（uid=936, gid=901 AppUsers），**非 root**；
   - 该用户执行 `/usr/bin/chromium --version` → `Chromium 155.0.8059.79`；
   - 直接 headless → **静默失败**（0 字节输出、退出码 0），必须补 `HOME`/`XDG_*` 才能渲染（详见 §2.4.1，这是本次唯一的新增硬约束）；
   - 补环境变量后 `--dump-dom` 正常渲染 `example.com`；内存实测主进程 256 MB + 5 个子进程 70~110 MB，**合计 RSS ≈ 500 MB**。
   
   → **B 形态的根前提成立，可以投人日。**
2. **Chromium 以什么身份跑** —— 已确认应用以**非 root**（`renwutong`, uid=936）运行，但实测命令仍带 `--no-sandbox` 才跑通。**`--no-sandbox` 是否必需未单独验证**（也可能只是 crashpad 那层的问题）。P0 先带上并在设置页注明"以无沙箱模式运行"。
3. **ARM 机型** —— Debian arm64 有 chromium 包，但 fnOS 的 ARM 设备是否有、能否跑 headless 未验证；ARM 上 Chromium 崩溃率历史上高于 x86。B 形态在 ARM 上应默认 `available=false` 并明示原因，不要"试了才知道"。

### 4.2 已知风险（可控但要写进排期）

4. **headless 被识别**：52pojie 第一层（`wzws-waf-cgi` JS 挑战）**实测能过**；第二层（按 IP 弹图片验证码）**注入用户 Cookie 也过不去**，属于"必须人工"的那类，P2 才能缓解。其它站未逐个验证；缓解手段（`--headless=new`、`--disable-blink-features=AutomationControlled`、UA 与 `netx.PickUA()` 对齐、真实视口）能提高通过率但**不保证**。
5. **内存峰值 500 MB**：32 GB 目标机无压力；<4 GB 设备必须默认关（`MemAvailable` 门槛 1.2 GB）。峰值出现在"页面大 + 多子进程"时，若与任务高峰重叠，可能与 SQLite 单连接串行写产生体感卡顿（`store.go` 是 `SetMaxOpenConns(1)`，但写操作很短，实际风险低）。
6. **并发与调度冲突**：调度器并发跑任务，浏览器串行化后仍可能与"保活"任务争 CPU。缓解：浏览器任务独立信号量 + 队列上限 3 + 明确 `browser_busy`。
7. **代理**：`netx` 支持逐任务 `proxyOverride`。P0 不支持浏览器代理，此时若任务带代理又用浏览器 step，**必须显式报 `browser_proxy_unsupported`**，绝不能静默直连——静默直连会让出口 IP 与规则预期不一致，触发风控甚至封号。
8. **安全**：浏览器内存里是明文 Cookie。约束：临时 profile `0700` + 退出即删；`--remote-debugging-port=0` 只绑 localhost；**绝不允许**配置 `--remote-debugging-address`；截图不落盘。
9. **磁盘**：每次启动的临时 profile 约 20~50 MB，异常退出会残留 → 启动时清理 24 小时前的残留目录。
10. **体积**：**实测 +5.1 MB**（15.9 MB → 约 21 MB，`-s -w`、windows/amd64 测量，linux 同量级）。另有一个前置约束：`chromedp` 必须 pin `v0.13.7`（更高版本要求 Go 1.25+，仓库是 1.23.12 + `GOTOOLCHAIN=local`），见 §2.3。这是本方案唯一的包体代价。

### 4.2.1 一个"验证方法"层面的坑（比技术风险更容易踩）

**不要把"进程还活着"或"退出码 0"当成浏览器可用**。本次实测的直接教训：缺 `HOME` 时 Chromium 静默退出、退出码 0、stdout 空 —— 如果验收指标写成"进程起来了"，会得到一条全绿但什么都没抓到的流水线。**可用判据必须是"完成一次 `Navigate("about:blank")` 且能取回 DOM"**。

### 4.3 我明确不知道的

- 551 条规则里到底有多少条**必须**靠浏览器才能跑通。按 52pojie 一类的 WAF 站估算是个位数，但没有人做过逐站清点。**这个数字直接决定"值不值"**（见第 5 节）。建议：P0 落地后先拿 10 个"已失效规则"做一次抽样复测，用真实数据回答。
- 用户真实需求里"未来不只是签到"具体指什么（价格监控？资源搜索？发帖？）。不同答案对架构的要求差别很大，见第 5 节。

---

### 4.4 已知限制（接受，不是待办）

1. **日报的失败数会略偏大**：`store.DigestStats()` 按 `runs.status` 做 SQL 统计，而 `runs` 表没有 `env_blocked` 列 —— 所以"昨天 3 个失败"里会把"没装浏览器/未启用"这类环境失败算进去。
   - **为什么接受**：偏差方向是"数字偏大"，而用户点进任务能看到 `reason=browser_missing` 与「环境未就绪」的文案，不会误判成站点问题。为 P0 动表结构，风险与收益不成比例。
   - **将来要做准的正确做法**：`runs` 加 `env_blocked INTEGER NOT NULL DEFAULT 0`，**且必须同改三处**（漏一处就又是静默错误）：① `schema.sql` 建表；② `store.migrate()` 的 ALTER 列表（老库补列）；③ `DigestStats` 的**两个** SQL —— `COUNT/SUM` 那段与按站点 `GROUP BY` 那段（后者决定"哪几个站点上榜"，同样要 `AND env_blocked=0`）。
   - **不要**用 `detail LIKE 'reason=browser_%'` 打补丁 —— 那是把格式化字符串当协议，改一次文案就静默失效。
2. **失败任务在列表徽标上仍显示「失败」**：环境未就绪不伪造一个"绿色"状态 —— 用户需要看见并处理（去装浏览器或关掉这条规则）。豁免只作用于"重试 / 自动暂停 / 推送"三件事，不改变展示语义。

## 5. 明确回答：这套东西值不值

用户的要求是"一定要做"，但结论必须分清两种目标——**这是两个完全不同的项目，不能用一个方案两头讨好**。

### 5.1 如果目标只是"多覆盖被 WAF 挡住的签到站" → **不值**

- 收益面：按已知证据推测能多覆盖 **3~8 个站**（52pojie 这类），且其中相当一部分最后仍卡在"按 IP 的图片验证码"上，需要 P2 的人工模式才算真跑通；
- 成本面：P0+P1 13 人日 + 长期 500 MB 内存占用 + 一条"目标机没浏览器就不可用"的支持路径；
- **等价替代**：这些站用「规则 + 手工粘贴一次 Cookie + 半年换一次」的覆盖度接近 100%，成本是每个站 10 分钟。上一份预研里真实日志的结论也是同一个方向——**0 个账号出现过自然过期**。
- 结论：**只为签到，不值得**。这不是技术判断，是 ROI 判断。

### 5.2 如果目标是"变成通用网页自动化" → **架构必须不一样**

现在这套"YAML 声明 steps"的 DSL 适合**稳定、少变、无交互**的流程。通用自动化需要的东西它天生缺三样：脚本能力、录制回放、可视化调试。而 Playwright 在 Node/Python 是一等公民，在 Go 里只有 CDP 封装——**在这个 Go 单二进制里把它长成通用平台，是逆着生态走**。

正确的终局形态是 **sidecar**：独立的 `playwright-service`（Node + Playwright）通过 `POST /run {script, vars}` 给主程序提供执行能力，主程序只管调度、凭据、告警、UI。这样：

- 主程序保持 15.9 MB 单二进制；
- 需要通用自动化的用户可选装 sidecar；
- Go 侧接口不变。

### 5.3 所以我建议的做法（决定的不是"做不做"，而是"做成什么形状"）

1. **现在做 P0+P1（13 人日）**，形态选 B；
2. 但**接口按"可替换后端"设计**：
   ```yaml
   browser:
     backend: local-cdp        # local-cdp | remote-playwright（后者先只留接口与配置位，不实现）
   ```
   规则层、调度层、cookie 回写链路对两种后端**完全一致**；
3. **不做多实例池、不做录制回放、不做自动打码**——这三样只有在"通用自动化"被证实是真实需求后才做，且届时应该由 sidecar 承担；
4. P2（人工验证码）**只在 P0/P1 落地后由真实失败数据推动**，不预先投入。

这样做的价值：**用一个窄接口把"要不要变成平台"这个决定推迟到有数据的时候，而代价只是接口设计时多写两行配置位。**

---

## 附：文件清单（实现阶段的改动面）

| 文件 | 动作 | 说明 |
|---|---|---|
| `app/internal/sites/browser.go` | 新增 | `BrowserSpec/Action/Export/Result` + `BrowserRunner` 接口 |
| `app/internal/sites/rule.go` | 修改 | `StepSpec` 增 `Transport` / `Browser`；`runSteps` 循环插一个分支（其余不动）；`RuleSite` 增 `SetBrowserRunner` |
| `app/internal/browser/driver.go` | 新增 | 单实例池、信号量、空闲退出、队列上限 |
| `app/internal/browser/launcher.go` | 新增 | 路径探测、`--version` 校验、启动参数、`DevToolsActivePort`、`kill(-pgid)`、残留 profile 清理 |
| `app/internal/browser/chromedp.go` | 新增 | CDP 实现（导航/点击/填表/等待/取 HTML/cookie） |
| `app/internal/browser/cookies.go` | 新增 | `[]*http.Cookie` ↔ CDP |
| `app/internal/model/model.go` | 修改 | `RunResult` 增 `CredUpdate map[string]string`（`json:",omitempty"`）与 `Detail.reason` 约定 |
| `app/internal/scheduler/*.go` | 修改 | `CredUpdate` 非空时用 Keyring 重新加密落库 + `detail` 留痕 |
| `app/internal/server/overview.go` | 修改 | `/api/overview` 暴露 `browser{available,path,version,reason}`（**不进 `/api/alerts`**） |
| `app/cmd/main.go` | 修改 | 初始化 driver 并注入 `SetBrowserRunner`；退出时关停 |
| `app/web/src/views/Settings.vue` | 修改 | 浏览器开关（默认关）+ 可用性状态与安装提示 |
| `app/internal/sites/rule_test.go` | 修改 | 断言 551 条解析数不变、warning 数不变、`transport` 缺省为 http |
| `app/rules/*.yaml` | 新增用法 | 逐站加 `transport: browser`，先 1 个试点站 |
| `app/go.mod` | 修改 | `+ github.com/chromedp/chromedp` |
| 打包（`app/build/fpk/`） | **不改** | B 形态不增包体；仅需在设置页提示"需要系统 Chromium" |

---

## 附：需要 team-lead / 用户拍板的三件事

1. **先做那个 30 分钟的沙箱实测**（应用内能否 `exec` Chromium），再决定投不投 13 人日——这是唯一能一票否决 B 形态的问题。
2. **P2 要不要现在做**：我的建议是**不**。它 9 人日且只服务"图片验证码"一类站，应该等 P0/P1 跑出真实失败清单再定。
3. **"未来不只是签到"具体指什么**：如果一周内能给出 3 个具体场景，我可以把这 3 个场景代进 P1 的验收，避免 P1 做完发现方向不对。
