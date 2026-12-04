package model

import "sort"

// 失败处理策略：一个错误码应该"怎么被对待"的唯一真相。
//
// 为什么要有这张表：同一件事（这次失败该不该重试、该不该记成任务失败、
// 该不该推送）原本散在调度器的三个函数里，各自 if 一遍。加一类错误就要改三处，
// 漏一处不会有编译错误，只会表现成"又开始重试/又开始自动暂停"这种很难发现的回归。
//
// 三条硬约定（写下来防复发）：
//  1. **键是机器可读的 reason**（写进 RunResult.Reason），不是 Detail 里的文案，
//     也不是 Data["reason"] 的展示值。三处各自独立，改文案不会影响策略。
//  2. **调度器里不出现任何 reason 字符串字面量** —— 它只调 PolicyOf。
//  3. **未识别的 reason（含空串）一律返回"保守默认"**：可重试、计失败、推送。
//     默认必须保守，否则以后新增一个错误码会悄悄关掉告警与重试。
type RunPolicy struct {
	// Retryable 这次失败值不值得重试（窗口内 10/25/40 分钟各一次）。
	Retryable bool
	// CountFailure 算不算"任务失败"：会记连续失败天数，累计 3 天自动停用任务。
	CountFailure bool
	// Notify 要不要进通知队列（合并后推送）。
	Notify bool
	// MaxAttempt >0 时覆盖"按任务类型算出的重试上限"，取两者较小值。
	MaxAttempt int
}

// defaultRunPolicy 保守默认：保持加这张表之前的行为。
var defaultRunPolicy = RunPolicy{Retryable: true, CountFailure: true, Notify: true}

// envPolicy 环境类：不是任务也不是站点的问题，装了/开了就好。
// 不重试（重试只会再起一次注定失败的东西）、不计失败（否则 3 天后任务被自动停用）、
// 不推送（每天一条"没有找到 Chromium"会把真正要处理的通知淹掉）。
var envPolicy = RunPolicy{}

// scriptPolicy 脚本类：我们自己的规则/脚本写错了。
// 不重试（重放同一个错误没有意义，正确动作是改脚本发版）、
// 不记失败（一次脚本 bug 不该把走脚本的任务全部自动停用）、
// **要推送**（这是我们该修的，没人知道就会一直坏着）。
var scriptPolicy = RunPolicy{Notify: true}

// timeoutPolicy 超时：可能是偶发（站点慢、机器忙），值得再试一次，但只一次 ——
// 脚本整体超时通常意味着等待条件写得太宽，多试几次只是把 45 秒拖成几分钟。
var timeoutPolicy = RunPolicy{Retryable: true, CountFailure: true, Notify: true, MaxAttempt: 1}

// reasonPolicies 错误码 → 策略，**只放当前真的有生产者的码**。
// 新增错误码只在这里加一行，调度器一行都不用改。
//
// 这份清单是**判断结论**，不是"现状抄写"：新增一个码时先问一句
// **"换个时间 / 换台机器会不会自愈？"**
//
//	· 会自愈（容量、会话重建、环境缺件）→ 显式登记，且**不计失败**（否则停用惩罚的是用户）；
//	· 不会（连续三天仍超时 / 找不到元素 / 崩在页面上）→ 留在默认（重试 + 计失败 + 推送），
//	  这时"三天后停用"是逃生阀，不是误伤。
//
// **刻意不登记的只有三个真失败码**：`browser_timeout` / `browser_step_failed` / `browser_crashed`。
// 所以"producedReasons 十几个、策略表十几行"对不上是正常的，别照着 producedReasons 补表。
//
// 判据"有没有生产者"是可以被测试的：`ActiveReasonCodes()` 就是这张表的键，
// `internal/browser/policy_inventory_test.go` 里有一条测试把它与"仓库里实际能产出的
// reason 集合"对齐 —— 谁往这里加了个没人产生的码，那条测试会红。
// （注意那份清单的盲区：**跨 package / 跨语言**的生产者扫不到，所以它每条都标出处行号。）
var reasonPolicies = map[string]RunPolicy{
	// ---- 环境类：浏览器这边没准备好（由 sites.EnvBlockedReason 判定）----
	//
	// 只列**会出现在 RunResult.Reason 里**的码（引擎 / 规则分支 / cmd 层真的会返回它们）。
	//
	// `browser_low_memory` / `browser_version_failed` / `browser_unsupported_version`
	// 不在表里：它们只出现在**能力探测**结果（overview 的 browser 块）里，
	// 不是任何一次任务失败的原因。真有一天它们成了失败原因，`EnvBlocked`
	// 那条冗余通道也会自动把环境类待遇兜住。
	"browser_missing":       envPolicy,
	"browser_unavailable":   envPolicy,
	"browser_launch_failed": envPolicy,
	// 生产点在 cmd/main.go 的 browserGate（sites.BrowserError{Reason:"browser_disabled"}）：
	// 能力开关关着、而某条规则声明了 transport: browser 时，任务失败原因就是它。
	// 注意它**不在** internal/browser 包里 —— 这条正是"跨 package 生产者扫不到"的例子。
	"browser_disabled": envPolicy,
	// sidecar（Node）新增的两个环境码，生产点在 sidecar/src/launcher.mjs：
	// #ensureHome（HOME 不可写）与 loadChromium 的 catch（依赖没装）。
	// 跨语言新增的码 Go 侧不会编译报错，只会静默降级 —— 所以必须在这里显式登记。
	"browser_home_unwritable": envPolicy,
	"playwright_missing":      envPolicy,
	// sidecar 未启用（设置里没开）—— 环境类：用户把开关打开就好
	"sidecar_disabled": envPolicy,
	// 容量类（sidecar 并发闸排队超时）：**会自愈**（队列排空、换个时间就能跑），
	// 所以重试但**不计失败**、不推送 —— 否则忙时被拒一次，正常任务三天后会被停用，
	// 而用户看到的是"站点一直好好的，任务自己停了"。
	// 不算环境类（EnvBlocked=false）：它不是"装个东西就能解决"。
	"sidecar_busy": RunPolicy{Retryable: true},

	// 容量类（浏览器并发闸拒绝）：与 sidecar_busy **必须同处置**，否则同一现象两个码两种待遇。
	"browser_busy": RunPolicy{Retryable: true},

	// 会话/进程丢失：也**会自愈**（重建一次就好），所以不计失败；
	// 但"重建后仍死"是我们的 infra 问题 —— **该叫人查，但不该因此停掉用户的任务**。
	"browser_session_lost": RunPolicy{Retryable: true, Notify: true},

	// ---- sidecar（Node）侧会产出的另外三个码 ----
	// 它们由 sidecar/src/run-task.mjs 的 SCRIPT_FAIL_REASONS / FAILURE_KINDS 产出，
	// S2 映射成 RunResult.Reason 后必须能在这里查到，否则会落到"保守默认"
	// （重试三次 + 计失败日 + 三天后自动停用），而契约 §4 对它们的处置是不同的。
	// 这条是 `sidecar/tools/reason-diff.mjs` 扫出来的，不是人记得的。
	"host_not_allowed": RunPolicy{Notify: true}, // 配置写错：不重试、不计失败、**推送**
	// 需人工（对应 StatusManual）：装东西没用、改脚本也没用，必须人点一下。
	// **不算失败** —— 否则"每天要过验证码"的站三天后被自动停用，而那任务什么都没做错；
	// **要推送** —— 不推的话用户永远不知道"这个站需要你去点一下"，只能自己翻列表。
	"captcha_required": RunPolicy{Notify: true},
	// 程序错：计失败、推送。**不重试**这里显式写出来（Retryable: false）——
	// 零值虽然等价，但"没写"在文档里读起来像"应该有"，PRD 已经因此把这一格写错过一次；
	// 而且程序错重放三次只会得到三次 panic，还会把 45s 拖成几分钟。
	"internal_error": RunPolicy{Retryable: false, CountFailure: true, Notify: true},

	// 需人工（对应 StatusManual）：验证码 / Cloudflare / 前置步骤 —— 该叫人，但任务没做错。
	//
	// ⚠️ **必须显式写 CountFailure=false**：`isFailure()` 是把 StatusManual 算作失败的，
	// 所以"不计失败"不能指望状态本身，只能靠这一行覆盖。否则"每天要过验证码/过 Cloudflare"
	// 的站三天后会被自动停用 —— 线上已真实发生过（failDays 在涨、任务被停），
	// 而那条任务什么都没做错，用户回来只会看到任务消失。
	// Notify=true：不推的话用户永远不知道"这个站需要你去点一下"。
	//
	// 它与 script_* 的区别：`script_invalid` 是**一份坏脚本影响多个任务**（计失败会一次停掉所有脚本任务，
	// 所以不计）；`internal_error` 更可能是**单个任务/规则触发**（计失败让那个任务三天后被隔离，
	// 反而是逃生阀）。别为了"统一"把三者合并。
	"manual_required": RunPolicy{Notify: true},

	// 凭据外发拦截（StatusManual）：规则要把用户凭据发往站点主域之外，
	// 被引擎硬约束拦下（internal/sites/credhost.go）。这不是任务失败
	// （约束不会因重试消失），也不是环境问题（装东西没用）；
	// 处置与 manual_required 一致：不重试、不计失败、**推送** ——
	// 该看到的人必须看到，否则用户不知道这条任务一直被安全策略挡着。
	"cred_host_violation": RunPolicy{Notify: true},

	// ---- Rousi（PeerGo）账号密码登录站点的错误码 ----
	//
	// 认证失败是**唯一红线**：密码错了不会自己好，重试只会把「密码错」放大成
	// 「一天 4 次登录失败」，按 IP 计数的站点可能直接招风控。所以这类必须不可重试。
	// （注：`not_login` / `manual` 状态本身已在 retryable() 的状态闸里被挡掉，
	//  这里的显式 reason 是为了"机器可读 + 不看状态也能判定"，双保险。）
	"rousi_bad_credential":  RunPolicy{Retryable: false, CountFailure: true, Notify: true},
	"rousi_session_invalid": RunPolicy{Retryable: false, CountFailure: true, Notify: true},
	// 需人工（2FA）：装东西没用、改脚本也没用，必须人去站点关掉两步验证 —— 不计失败、要推送。
	"rousi_mfa_required": RunPolicy{Retryable: false, Notify: true},
	// 429 限流：**会自愈**（过一会儿就好），按"会自愈就不计失败"的判据 → 不重试、不计失败、
	// 不推送。重试只会更糟（把限流窗口拉长）。
	"rousi_rate_limited": RunPolicy{Retryable: false},
	// 5xx 站点故障：**唯一该重试的情形** —— 临时故障往往几分钟就好。
	"rousi_upstream_error": RunPolicy{Retryable: true, CountFailure: true, Notify: true},
	// 上游契约变化（如 PeerGo 的 403 origin_not_allowed）：**是我们的实现问题**，不是用户的
	// 账号或任务问题 —— 重试没用、也不该算用户失败，但必须推送让我们知道要改代码。
	// 与 scriptPolicy 同一族（我们自己的错 → 不计失败、要推送）。
	"rousi_upstream_contract": RunPolicy{Notify: true},
}

// plannedReasons 是**当前还没有任何生产者**、等 S2 接 sidecar 才会产生的错误码。
//
// 为什么单独一个 map 而不混进 reasonPolicies：半年后有人看到表里有
// `script_step_failed` 而全仓搜不到谁返回它，会以为"生产者被谁删了"，
// 于是去补一个不该补的东西 —— 分开存放 + 这份注释就是防这个的。
//
// 为什么现在就写：S2 加 sidecar 时，构造函数一上线就自动走对的口径，
// 不需要那时候再回来改判据 —— 改判据的回归面（重试 / 暂停 / 推送 / 前端状态）
// 比现在多写几行表大得多。口径出处：`sidecar-plan.md` §3.2。
//
// **S2 落地时要做的事**：把对应码从这张表搬到 reasonPolicies，并补一条断言
// "它的构造函数确实会返回这个码"（也就是上面说的双向测试）。
var plannedReasons = map[string]RunPolicy{
	// 环境类：sidecar / Node 没起来、内存不足 —— 装了/开了就好
	"sidecar_unavailable": envPolicy,
	"sidecar_not_running": envPolicy,
	"node_missing":        envPolicy,
	"low_memory":          envPolicy,

	// 脚本类：我们的脚本写错了。不重试（重放同一个错误没意义，正确动作是改脚本发版）、
	// 不记失败（一次脚本 bug 不该把走脚本的任务全部自动停用）、**要推送**（我们该修）。
	"script_step_failed": scriptPolicy,
	"script_invalid":     scriptPolicy,

	// 超时：可能偶发，重试但只一次（脚本整体超时通常意味着等待条件写得太宽）
	"sidecar_timeout": timeoutPolicy,
}

// PolicyOf 返回这次失败应该怎么被对待。
//
// 判定顺序（**顺序本身是契约**）：
//  1. 认识的 reason → 听它的。具体码永远比粗分类准：`script_invalid` 带了 EnvBlocked
//     也仍然要"不重试、计失败=否、**要推送**"，不能被 envPolicy 的 Notify=false 接管；
//  2. 预留码（S2 才会产生）→ 听它；
//  3. `envBlocked` → 只兜"没登记过的码"，保证新环境码漏登记时不至于重试三次 + 三天停用；
//  4. 都没有 → 保守默认（可重试 / 计失败 / 推送）。
//
// 换句话说：envBlocked 是**兜底**，不是**优先**。反过来的话，"要不要叫人"这类语义
// 就会取决于一个粗粒度的布尔，而不是具体错误码。
func PolicyOf(reason string, envBlocked bool) RunPolicy {
	if p, ok := reasonPolicies[reason]; ok {
		return p
	}
	if p, ok := plannedReasons[reason]; ok {
		return p
	}
	if envBlocked {
		return envPolicy
	}
	return defaultRunPolicy
}

// ActiveReasonCodes 返回**当前真的有生产者**的错误码（排序后）。
// 供一致性测试与排查用；plannedReasons 刻意不在其中。
func ActiveReasonCodes() []string { return sortedCodes(reasonPolicies) }

// PlannedReasonCodes 返回 S2 之前不会有生产者的错误码（排序后）。
// 让"这是预留、不是遗漏"这件事可以被测试和代码检索验证。
func PlannedReasonCodes() []string { return sortedCodes(plannedReasons) }

func sortedCodes(m map[string]RunPolicy) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
