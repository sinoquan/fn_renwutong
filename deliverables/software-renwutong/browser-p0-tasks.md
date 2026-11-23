# 内置浏览器 P0 任务分解（可直接开工）

> 配套设计文档：`prd-browser.md`。本文只讲 **P0 怎么落**：改哪些文件、在哪一行、写成什么形状、怎么验。
> 范围：**只做"能过 JS 挑战"**。不做点击/填表、不做 cookie 回写、不做代理、不做多实例。

---

## 0. 前提（已验证，不需要再探）

| 前提 | 状态 |
|---|---|
| fnOS 应用沙箱能 fork 外部进程 | ✅ 已验证：应用用户 `renwutong`(uid=936) 可执行 `/usr/bin/chromium --version` → `Chromium 155.0.8059.79` |
| headless 能渲染 | ✅ 补 `HOME`/`XDG_*` 后可 `--dump-dom`（**不补则静默失败、退出码 0**，见 §3.2 硬约束） |
| `chromedp` 能在本仓库编译 | ✅ 已验证：用 `go 1.23.12` 在临时模块构建成功（依赖见 §1） |
| 542→551 条规则的加载路径 | ✅ `yaml.Unmarshal` 未启 `KnownFields`，新增字段对旧规则无影响 |

**已定决策（team-lead 已拍，写死，不可自行变更）**：

1. **Go 工具链不动**：`go.mod` 保持 `go 1.23.12`；`chromedp` **pin `v0.13.7`**。
   理由：升 Go 1.23→1.25 会让 `modernc.org/sqlite`、binutils 打包流程等全部暴露在新行为下，而 P0 的目的是验证"浏览器当传输层"这条路，不是升级工具链。
   **若 v0.13.7 在 Go 1.23 下缺某个高层 API（例如 `page.*` 辅助），一律用原始 CDP 命令绕过**（在 `chromedp.ActionFunc` 里直接 `cdp.Page.*` / `cdp.Network.*`），**不许为此动工具链**。
   只有一种情况可以回来改决策：**v0.13.7 在 Go 1.23 下根本编不过**（不是"某个 API 不好用"）。
2. 形态 B（调系统浏览器）；单实例、并发 1；设置页开关默认 **关**。
3. **只做 P0**：不做点击/填表、不做 cookie 回写、不做代理、不做多实例；**不动现有执行路径的判定逻辑**（`judgeAll` / `rewardFrom` / `looseOK` / Cloudflare 判定一行不改）。


---

## 1. 依赖与 `go.mod` 增量

```
require github.com/chromedp/chromedp v0.13.7

// indirect（go mod tidy 自动补）
github.com/chromedp/cdproto v0.0.0-20250403032234-65de8f5d025b
github.com/chromedp/sysutil v1.1.0
github.com/gobwas/httphead v0.1.0
github.com/gobwas/pool v0.2.1
github.com/gobwas/ws v1.4.0
golang.org/x/sys v0.29.0        // 仓库现为 v0.28.0，会被抬高
```

**体积（实现后实测）**：合成模块对照实测依赖增量 **+5.1 MB**；成品二进制 `go build -ldflags "-s -w"` = **13.3 MB**（windows/amd64）。
> 更正我早前的估算：文档初稿写"15.9 MB → 21 MB"是把**未加 `-s -w` 的旧构建**当了基线，偏大；加上 `-s -w` 后实际只有 ~13 MB 量级，Linux 构建同量级。

**构建参数不变**：`go build -ldflags "-s -w" -o build/fpk/app/renwutong ./cmd`（`scripts/build_fpk.py:61`）。

---

## 2. 文件改动清单

| # | 文件 | 动作 | 锚点 / 要点 |
|---|---|---|---|
| 1 | `internal/sites/browser.go` | **新增** | `BrowserSpec` / `BrowserResult` / `BrowserRunner` 接口（见 §3.1）。**此文件不 import chromedp**，`internal/sites` 不得出现 CDP 类型 |
| 2 | `internal/sites/rule.go` | 修改 | ① `StepSpec`（**L66**）加 `Transport string` + `Browser *BrowserSpec`；② `RuleSite`（**L97**）加 `br BrowserRunner` 字段 + `SetBrowserRunner`；③ `runSteps` 步骤循环（**L442**）开头插入浏览器分支（见 §3.3） |
| 3 | `internal/browser/launcher.go` | **新增** | 探测、启动、健康检查、`kill(-pgid)`、临时目录（§3.2） |
| 4 | `internal/browser/driver.go` | **新增** | 实现 `sites.BrowserRunner`：单实例上下文、`sem(1)`、队列上限、空闲 90 s 退出（§3.4） |
| 5 | `internal/browser/cookies.go` | **新增** | `cookie 字符串 ↔ []*http.Cookie`、`[]*http.Cookie ↔ CDP`（§5） |
| 6 | `cmd/main.go` | 修改 | 规则加载后（**L279-296 之后**）建 driver → `for _, s := range reg.All() { if rs, ok := s.(*sites.RuleSite); ok { rs.SetBrowserRunner(drv) } }`；`defer drv.Close()`。注入点必须在 `server.New`（**L360**）之前 |
| 7 | `internal/server/server.go` | 修改 | `handleOverview`（**L139**）返回体加浏览器能力块（见 §3.5）。**不进 `/api/alerts`** |
| 8 | `web/src/views/Settings.vue` | 修改 | 浏览器开关（默认关）+ 状态行（可用/不可用+原因）+ 安装提示文案（含"以无沙箱模式运行"） |
| 9 | `internal/sites/rule_test.go` | 修改 | 三条硬断言：规则总数不变、`resolveTasks` warning 数不变、`transport` 缺省为 http |
| 10 | `rules-extra/qd-52pojie-browser.yaml` | **新增（试点）** | 见 §4 完整样例 |

> 不改：`internal/netx`（HTTP 路径不动）、`internal/store`、`internal/crypto`、`model.RunResult`（P0 不回写凭据，`CredUpdate` 留到 P1）。

---

## 3. 代码结构

### 3.1 `internal/sites/browser.go`（跨包唯一契约）

```go
package sites

import (
    "context"
    "net/http"
)

// BrowserSpec 是规则里 browser: 块。P0 只用 Wait 与 Headers。
type BrowserSpec struct {
    Wait     string            `yaml:"wait"`     // "load" | "networkidle" | "selector:<css>" | "15s"
    Headers  map[string]string `yaml:"headers"`  // 额外请求头（UA/Cookie 除外，见 §5）
    // P1 才实现，P0 解析但忽略：Actions / Export / Persist
}

// BrowserResult 必须能直接喂给现有 stepResp，判定逻辑才不用改。
type BrowserResult struct {
    URL     string
    Status  int          // 用最后一次主文档响应的状态码；拿不到给 0
    Body    string       // 渲染后的 HTML（已截断 512KB、已 toUTF8）
    Cookies []*http.Cookie
}

// BrowserRunner 是 internal/sites 对浏览器的全部依赖。
// 返回 error 只表示"浏览器这条路走不通"；业务判定仍由 runSteps 的 capture/check 完成。
type BrowserRunner interface {
    Available(ctx context.Context) (ok bool, reason string)
    RunStep(ctx context.Context, spec BrowserSpec, vars map[string]string,
        cookies []*http.Cookie) (BrowserResult, error)
}
```

`rule.go` 侧新增：

```go
type StepSpec struct {
    Name      string            `yaml:"name"`
    Method    string            `yaml:"method"`
    URL       string            `yaml:"url"`
    Headers   map[string]string `yaml:"headers"`
    Body      string            `yaml:"body"`
    Capture   map[string]string `yaml:"capture"`
    Transport string            `yaml:"transport"` // "" | "http" | "browser"
    Browser   *BrowserSpec      `yaml:"browser"`
}

func (r *RuleSite) SetBrowserRunner(b BrowserRunner) { r.br = b }
```

### 3.2 `internal/browser/launcher.go`（三处硬约束 · 实现阶段已按此落地）

> ⚠️ 实现时发现原文的一处设计要改：**不要用 `chromedp.ModifyCmdFunc`**。设了它之后 chromedp 不再调用
> `allocateCmdOptions`（Linux 下的 `Pdeathsig` 就在那里设），而且 `allocate.go:196-199` 会把我们的
> `cmd.Env` **追加在 `os.Environ()` 之后**，glibc `getenv` 取第一个匹配 —— 继承的 `HOME` 依然会赢。
> **最终做法：自己 `exec.Command` 拉起浏览器，用 `chromedp.NewRemoteAllocator(ctx, wsURL)` 接管**，
> 环境直接赋 `cmd.Env`（不合并），`Setpgid`/`Pdeathsig` 自己设，ws 地址自己从 stderr 抓。
> 下面的片段保留原始意图，但以 `internal/browser/launcher.go` 的实现为准。

```go
// 1) 环境必须"替换"而不是"追加"。
//    chromedp.Env() 是 append 到 os.Environ()（源码注释原文），glibc getenv 取第一个匹配，
//    继承来的 HOME 会赢 —— 必须用 ModifyCmdFunc 直接替换 cmd.Env。
chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
    cmd.Env = []string{
        "HOME=" + homeDir,
        "XDG_CONFIG_HOME=" + homeDir,
        "XDG_CACHE_HOME=" + homeDir,
        "PATH=/usr/local/bin:/usr/bin:/bin",
        "LANG=C.UTF-8",
    }
    cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // 供 kill(-pgid)
})

// 2) 参数：实测能跑通的组合
opts := []chromedp.ExecAllocatorOption{
    chromedp.ExecPath("/usr/bin/chromium"),   // 必须显式：findExecPath 找不到会回落成 "google-chrome"
    chromedp.UserDataDir(filepath.Join(homeDir, "profile")),
    chromedp.Flag("headless", "new"),
    chromedp.Flag("disable-gpu", true),
    chromedp.Flag("disable-dev-shm-usage", true),
    chromedp.Flag("disable-breakpad", true),
    chromedp.Flag("disable-crash-reporter", true),
    chromedp.NoSandbox,                       // 实测带它才通；设置页要注明
    chromedp.Flag("lang", "zh-CN"),
    chromedp.Flag("window-size", "1366,768"),
}
// 3) 可用判据不能是"进程活着 / 退出码 0"——必须真的跑通一次：
//    chromedp.Run(ctx, chromedp.Navigate("about:blank"), chromedp.OuterHTML("html", &s))
```

`Available()` 逻辑顺序（每步失败都要给出可读 `reason`）：
1. `os.Stat(execPath)` + `--version` 解析（`Chromium 155.x` → 取主版本，`<110` 判 `browser_unsupported_version`）；
2. `MemAvailable` 读 `/proc/meminfo`，`< 1.2 GB` 判 `browser_low_memory`；
3. 真起一次并 `Navigate("about:blank")`（失败 → `browser_launch_failed`，附 stderr 末 200 字符）。

### 3.3 `runSteps` 插入点（唯一一处，保证判定复用）

现状（`rule.go:442` 循环开头）：

```go
for _, step := range steps {
    method := strings.ToUpper(defaultStr(step.Method, "GET"))
    rawURL := expand(step.URL, p)
    ...构造 req / 设置 header / progressOf / DoJar / 读 body / JS挑战重试 / toUTF8 / capture / resps append
}
```

改成（**只加一个分支，其余一字不动**）：

```go
for _, step := range steps {
    if step.Transport == "browser" {
        if fn := progressOf(ctx); fn != nil && step.Name != "" { fn(step.Name) }
        if r.br == nil {
            return model.RunResult{Status: model.StatusFailed,
                Message: "本机没有可用的浏览器，这条规则需要浏览器能力",
                Detail:  "reason=browser_unavailable"}, resps, nil
        }
        spec := BrowserSpec{}
        if step.Browser != nil { spec = *step.Browser }
        if spec.Wait == "" { spec.Wait = "load" }
        br, err := r.br.RunStep(ctx, spec, p, cookiesFromParams(p))
        if err != nil {
            return model.RunResult{Status: model.StatusFailed,
                Message: browserErrText(err), Detail: "reason=" + browserErrReason(err)}, resps, nil
        }
        // ↓↓↓ 从这里开始与 HTTP 分支汇合：完全复用现有代码
        b := []byte(br.Body)          // 已 512KB 截断 + toUTF8，由 driver 负责
        lastBody = string(b)
        lastCode = br.Status
        lastURL = br.URL
        for varName, pattern := range step.Capture {   // 原逻辑，capture 照用
            ... // 与 L512-530 相同
        }
        bodies = append(bodies, lastBody)
        resps = append(resps, stepResp{Name: step.Name, Body: lastBody, Header: http.Header{}, URL: lastURL, Code: lastCode})
        continue
    }
    // ... 原 HTTP 代码
}
```

**"判定复用"的硬保证**：`judgeAll`（**L627**）、`rewardFrom`（`reward.go:57`）、`looseOK` 放宽（**L552 起**）、Cloudflare 判定都在循环之后，**一行都不用改**，因为它们只吃 `bodies/lastBody/lastCode`。单测里加一条断言：`grep -c "judgeAll(" internal/sites/*.go == 1`（避免有人给浏览器另起一套判定）。

### 3.4 `internal/browser/driver.go`（生命周期）

```go
type driver struct {
    mu      sync.Mutex
    sem     chan struct{}   // 容量 1
    queue   atomic.Int32    // 最多 3，超出直接返回 browser_busy
    ctx     context.Context // 懒创建
    cancel  context.CancelFunc
    idle    *time.Timer     // 90s 无活动 → cancel + 删临时目录
    homeDir string
}
```

- `RunStep`：`sem` 拿不到 → 若 `queue >= 3` 返回 `ErrBusy`；否则阻塞等待（带 `ctx` 超时 45 s）；
- 每次 `RunStep` 成功/失败后重置 idle 计时器；
- 退出：`cancel()` → launcher 的 `Setpgid` + `kill(-pgid)` → 等 5 s → `SIGKILL` → `os.RemoveAll(homeDir)`；
- 单任务总超时 120 s 由调度器那边已有的 `context.WithTimeout` 兜（`scheduler.go:139`），driver 不要重复加。

---

## 3.5 `browser_capable` 的语义（team-lead 明确要求：不许"文件存在就 true"）

仓库里目前**没有** `binInfo` / `browser_capable` 这个字段（我 grep 过，零命中），所以这里把形状定下来；命名如需沿用 `binInfo.browser_capable` 也照此语义实现。

**接口形状**（放在 `GET /api/overview` 的返回体里，与现有 `version` 等同级）：

```json
"browser": {
  "capable":    true,            // ★ 唯一可用于"能否跑浏览器规则"的判据
  "path":       "/usr/bin/chromium",
  "version":    "155.0.8059.79",
  "reason":     "",              // capable=false 时非空：browser_missing / browser_unsupported_version / browser_low_memory / browser_launch_failed
  "probedAt":   1763000000       // 探测时间，便于排查"是不是缓存太旧"
}
```

**`capable` 的三条硬规则**：

1. **必须真起一次浏览器才算 true**：探测 = `os.Stat` + `--version` 解析 + **`chromedp.Run(ctx, chromedp.Navigate("about:blank"), chromedp.OuterHTML(...))`**。只过了前两步而没跑通第三步的，一律 `capable=false`（这正是 `--headless=new` 失败、或 `HOME` 没给时"静默退出码 0"的真实形态）。
2. **启动时探一次、进程内缓存**，不每次请求都起浏览器（`/api/overview` 是 15 秒轮询的接口，不能带启动副作用）。用户点设置页「重新检测」时才强制重探。
3. **失败即降级为 http**：`capable=false` 时，所有 `transport: browser` 的 step 直接返回 `failed` + `reason`（**不回退成 HTTP 静默执行**——回退会让规则作者以为浏览器跑通了），其它规则完全不受影响。

4. **重新探测要能手动触发**：探测结果缓存后，"装完浏览器仍需重启"会让设置页的「重新检测」变成摆设。实现里加了 `GET /api/overview?probe=1` → 丢弃缓存并重探一次；**只有显式带参才重探**，15 秒轮询路径绝不带（否则每轮都起一次浏览器）。

对应单测：`TestOverviewBrowserCapableFalseWhenLaunchFails`（把 ExecPath 指向不存在的文件 → `capable=false` 且 `reason=browser_launch_failed`）、`TestOverviewBrowserProbedOnce`（连续两次请求只探测一次）。

---


## 4. 规则 schema + 完整样例（P0 试点站：吾爱破解）

### 4.1 字段说明

```yaml
steps:
  - name: 请求
    transport: browser        # 缺省不写 = http（551 条老规则零影响）
    url: "https://www.52pojie.cn/forum.php"
    browser:
      wait: networkidle       # load | networkidle | selector:<css> | 15s
      headers:                # 可选：额外请求头（UA / Cookie 由 driver 统一处理）
        referer: "https://www.52pojie.cn/portal.php"
    capture:                  # 与 HTTP step 完全同语义，从渲染后的 DOM 里抠
      someToken: 'name="formhash" value="([^"]+)"'
```

### 4.2 完整可用样例（新增文件 `rules-extra/qd-52pojie-browser.yaml`）

```yaml
id: qd-52pojie-browser
name: 吾爱破解（浏览器）
category: forum
icon: community
summary: 社区每日任务（需浏览器过 JS 挑战）
description: |
  任务地址：https://www.52pojie.cn/forum.php
  作用：该站有 WAF 的 JS 挑战，纯请求会被挡。本规则用内置浏览器打开页面，
       让挑战在真实浏览器里完成，再用渲染后的 HTML 做判定。
  前置：目标机需安装 chromium（设置页可见状态）。
risk: none
version: 0.1.0
updatedAt: 2026-11-23
allowedHosts: [www.52pojie.cn]
fields:
  - key: cookie
    label: Cookie
    type: password
    required: true
    help: 登录站点后 F12 → Network → 复制 Cookie 整串
defaultTask: checkin
tasks:
  - key: checkin
    name: 每日签到
    type: checkin
    description: 用浏览器打开社区首页并判定登录态与签到结果
    steps:
      - name: 打开首页（浏览器）
        transport: browser
        url: "https://www.52pojie.cn/forum.php"
        browser:
          wait: networkidle
      - name: 打开任务页（浏览器）
        transport: browser
        url: "https://www.52pojie.cn/home.php?mod=task&do=apply&id=2"
        browser:
          wait: load
    check:
      notLogin: [请登录, 登录后方可, login.php, 你需要启用 cookies]
      already: [已签到, 已经签到, 今天已签到, 已完成]
      success: [签到成功, 领取成功, 任务完成, 获得积分]
  - key: login
    name: 模拟登录
    type: login
    description: 用浏览器访问首页确认 Cookie 是否仍有效
    steps:
      - name: 检查登录态（浏览器）
        transport: browser
        url: "https://www.52pojie.cn/index.php"
        browser:
          wait: load
    check:
      notLogin: [takelogin.php, 登录 / 注册, 请登录, 登录后方可]
      success: [logout.php, 退出登录, 个人中心, 我的账户]
```

> 试点先只验 `login` 这条（不需要签到成功，只要能把"未登录/已登录"判对），因为 `checkin` 的第二层 IP 图片验证码在 P2 才解决——**P0 的验收目标是"浏览器链路通 + 判定正确"，不是"签到成功"**。这一点务必在联调时和 team-lead 对齐，否则会被当成 P0 失败。

---

## 5. Cookie：P0 只注入，P1 才回写

### P0（必做）：任务 Cookie → 浏览器

```go
// internal/browser/cookies.go
// cookiesFromParams 从参数里取任务凭据（三种历史写法都认）
func cookiesFromParams(p map[string]string) []*http.Cookie {
    for _, k := range []string{"cookie", "cookies", "cookie_str"} {
        if v := strings.TrimSpace(p[k]); v != "" { return parseCookieHeader(v) }
    }
    return nil
}
// 注入时机：Navigate 之前
chromedp.ActionFunc(func(ctx context.Context) error {
    return network.SetCookies().WithCookies(toCDP(domain, cookies)).Do(ctx)
})
```

域名用 `spec.URL` 的 host；`network.SetCookies` 时 `Domain` 留空（host-only），避免污染其它子域。

### P1（接口先留好，P0 不实现）

回写链路的现有方法（**都在仓库里，不需要新写 store/crypto**）：

```go
plain, err := key.Decrypt(taskID, field, enc)          // crypto/keyring.go:90
enc2, err := key.Encrypt(taskID, field, newPlain)      // crypto/keyring.go:65
err = st.UpdateTaskFields(taskID, map[string]string{field: enc2}) // store/store.go:301
```

落点：`RunResult` 增 `CredUpdate map[string]string`（P1）→ `scheduler.runTask` 在 `InsertRun`（**scheduler.go:168**）之后、`notifyIfNeeded` 之前处理，条件：`persistCookies == true && status ∈ {success, already}`。P0 不改 `model.RunResult`。

---

## 6. 测试计划

### 6.1 单测（必须，全部离线）

| 用例 | 断言 |
|---|---|
| `TestRulePackTransportDefaultsToHTTP` | 551 条规则里没有 `transport` 的一律按 http 执行，`resolveTasks` warning 数与改动前一致 |
| `TestBrowserStepWithoutRunner` | `SetBrowserRunner(nil)` + `transport: browser` → `failed`，`Detail` 含 `reason=browser_unavailable`，且**不打网络** |
| `TestBrowserStepMergesIntoJudge` | 假 runner 返回含"已签到"的 HTML → 最终 `Status=already`；返回含 `login.php` → `not_login`；返回 `just a moment` → `manual` |
| `TestBrowserStepCapture` | 假 runner 返回带 `formhash` 的 DOM + `capture` 规则 → 第二步骤的 `{{formhash}}` 被替换 |
| `TestCookieParse` | `a=1; b=2` ↔ `[]*http.Cookie` 双向往返，含含 `=` 与空值项 |
| `TestLauncherEnvReplaced` | 构造 `cmd` 后断言 `cmd.Env` **不含**继承的 `HOME`（防回归到 `chromedp.Env` 追加写法） |

### 6.2 真实联调（NAS 上，口径已由 team-lead 拍定）

**只跑 `login` 任务，跑 3 次，绝不跑签到。**

| 约束 | 说明 |
|---|---|
| 联调对象 | `qd-52pojie-browser` 的 **`login`** 任务（无写操作）；Rousi Pro / OpenCD 这类同样可用 |
| 绝对禁止 | **不得为了"例子好看"跑签到**；尤其不得用用户正式账号在其它站上点签到 —— 判定若有偏差，可能真的签错或重复签 |
| 通过判据 | 3 次都能拿到**真实 DOM** 且判定与页面事实一致；**判定为 `success` 或 `not_login` 都算通过**（"登录态未失效/已失效"两种结论都正确），只要不是 `failed` |

**三个必测指标（team-lead 定的数）**：
1. **单次执行耗时**（起浏览器 → 过挑战 → 拿到 HTML）**< 6 s**；
2. **内存峰值**（`chromedp` 单实例）**< 700 MB**（`ps -o rss= -p <pid>` 求和，采样间隔 200 ms）；
3. **零回归**：`go test ./...` 全绿；**551 条规则一条不改**（`rules/` 与 `rules-extra/` 的既有文件零 diff，新试点规则单独新增）。

**附加反面用例**（不占主指标，但必须过）：
- `mv /usr/bin/chromium{,.bak}` → 任务 `failed/browser_unavailable`，其它任务耗时不变，**进程表无 chromium 残留**；
- 故意不设 `HOME` → `Available()` 返回 false（不许"假活"）；
- 空闲 90 s 后 `pgrep -u renwutong chromium` 为空，临时目录只剩当前 1 个或 0 个。


---

## 7. 工时与顺序（P0 = 6 人日）

| 顺序 | 小步 | 人日 | 完成标志 |
|---|---|---|---|
| T1 | `internal/browser/launcher.go` + 健康检查（含 env 替换） | 1.5 | 手工小工具能跑 `about:blank` 并取回 DOM；缺 `HOME` 时返回 false 而不是"假活" |
| T2 | `internal/browser/driver.go`（池/信号量/空闲退出/kill 组） | 1.0 | 连续 20 次调用无残留进程、无临时目录泄漏 |
| T3 | `internal/sites/browser.go` + `rule.go` 字段与分支 | 1.0 | 单测 6.1 全绿，551 条规则解析数不变 |
| T4 | `internal/browser/cookies.go` + 注入 | 0.5 | 注入后 52pojie 页面呈现登录态 |
| T5 | `/api/overview` + 设置页状态与开关 + 降级文案 | 1.0 | 关掉开关/删二进制两种情况都在 UI 上说得清 |
| T6 | 联调 + 验收（§6.2） | 1.0 | 三条指标达标 |

**依赖**：T1 → T2 → (T3 可与 T2 并行) → T4 → T5 → T6。

---

## 8. 明确不做（P0）

- 不做 `actions`（click/fill/waitFor 动作）、不做 `export`、不做 `persistCookies` 回写（留 P1）；
- 不做代理透传：任务带 `proxyOverride` 又用浏览器 step → **显式** `failed` + `reason=browser_proxy_unsupported`，**绝不静默直连**；
- 不做多实例池、不做持久 profile、不做截图/人工交互（P2）；
- 不改 `judgeAll` / `rewardFrom` / Cloudflare 判定 / `looseOK` —— 一旦要改，说明结构做错了。

## 9. 两个决策（team-lead 已拍，见 §0）

1. **Go 工具链不升，`chromedp` pin `v0.13.7`**；缺高层 API 时用 `cdp.*` 原始命令绕过；只有"根本编不过"才回报。
2. **P0 验收 = 链路通 + 判定正确，不是签到成功**；联调**只跑 `login`（3 次）**，**禁止跑签到**；指标为 <6 s / <700 MB / `go test ./...` 全绿 + 551 条规则零 diff。

这两条已经写进 §0 与 §6.2，实现时不需要再确认。
