package browser

import (
	"testing"

	"renwutong/internal/model"
	"renwutong/internal/sites"
)

// producedReasons 是**仓库里真的会产出**这些 reason 的地方（每条都标出处）：
//
//	driver.go           browser_missing / browser_launch_failed / browser_crashed /
//	                    browser_timeout / browser_session_lost / browser_step_failed /
//	                    browser_unavailable / browser_busy
//	cmd/main.go:~596    browser_disabled（browserGate 构造 BrowserError 后由 rule.go 的
//	                    browserFail 转成 RunResult.Reason）
//	sidecar/src/launcher.mjs  browser_home_unwritable（#ensureHome）/
//	                          playwright_missing（loadChromium 的 catch）
//
// ⚠️ **这份清单的盲区**：它只能扫到 `internal/browser` 包内的字面量。
// 生产者在**别的 package**（`cmd/main.go`）或**另一门语言**（sidecar 的 Node 代码）时
// 扫不到 —— `browser_disabled` 就因此被漏过一次，把"环境类"错判成"不存在的路径"。
// 所以规矩是：**每条都必须标出处（文件:行 / 模块:函数）**，出处是唯一能让漏检暴露的东西。
//
// 目的是让"策略表里多出一个没人产生的类别"变成红测试，而不是半年后的考古。
//
// **刻意不在清单里**：browser_low_memory / browser_version_failed /
// browser_unsupported_version —— 它们只出现在能力探测结果（overview 的 browser 块）里，
// 不是任何一次任务失败的原因。给它们配策略就是给不存在的路径写代码。
var producedReasons = []string{
	"browser_missing",
	"browser_unavailable",
	"browser_launch_failed",
	"browser_crashed",
	"browser_timeout",
	"browser_session_lost",
	"browser_step_failed",
	"browser_busy",
	"browser_disabled",        // cmd/main.go browserGate
	"browser_home_unwritable", // sidecar/src/launcher.mjs #ensureHome
	"playwright_missing",      // sidecar/src/launcher.mjs loadChromium catch
	// 以下三个由 sidecar 侧产出（脚本的声明通道 + 引擎的分类通道），不是 Go 的浏览器实现：
	"host_not_allowed", // sidecar/src/run-task.mjs 白名单拦截 / page.mjs 的 host_blocked
	"captcha_required", // sidecar 脚本用 ctx.fail 声明（契约允许的三个之一）
	"internal_error",   // sidecar/src/run-task.mjs 兜底分类（classifyError → unknown）
	"manual_required",  // internal/sites/site.go RunTask 的边界收口（所有 StatusManual 统一补）
	"cred_host_violation", // internal/sites/credhost.go 凭据外发硬约束：HTTP 统一检查（rule.go runSteps）
	                       // + 浏览器导航域校验（internal/browser/driver.go RunStep），经 rule.go 转 RunResult.Reason
	"sidecar_disabled", // cmd/main.go 的 sidecarGate（设置里没开）
	"sidecar_busy",     // internal/sidecar/driver.go 的并发闸排队超时（容量类）
	// Rousi（PeerGo）账号密码登录站点（internal/sites/rousi.go）：
	"rousi_bad_credential",    // 登录 401/403/400 → not_login
	"rousi_session_invalid",   // 会话失效 → not_login
	"rousi_mfa_required",      // 2FA → manual
	"rousi_rate_limited",      // 429 限流 → failed 但不可重试
	"rousi_upstream_error",    // 5xx 站点故障 → failed 且可重试
	"rousi_upstream_contract", // internal/sites/rousi.go 的 403 origin_not_allowed（我方实现问题）
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// 双向断言 1：策略表里"当前生效"的每个码，都必须有生产者。
// 否则半年后有人看到表里有 `xxx`、全仓搜不到谁返回它，会以为生产者被删了。
func TestActivePoliciesHaveProducers(t *testing.T) {
	for _, code := range model.ActiveReasonCodes() {
		if !contains(producedReasons, code) {
			t.Fatalf("策略表里 %q 被当成已生效，但本仓没有任何代码会返回它（produced=%v）",
				code, producedReasons)
		}
	}
}

// 双向断言 2：反过来 —— 产出的每个码都必须拿到**契约规定**的处置。
//
// 这里用表而不是"环境 vs 真失败"二分：契约 §4 里有四类处置
// （三免 / 只推送 / 只计失败 / 计失败+推送），二分装不下。
func TestProducedReasonsMapToExpectedPolicy(t *testing.T) {
	defaultPolicy := model.RunPolicy{Retryable: true, CountFailure: true, Notify: true}
	special := map[string]model.RunPolicy{
		// 环境类（装了/开了就能好）→ 三免
		"browser_missing":         {},
		"browser_unavailable":     {},
		"browser_launch_failed":   {},
		"browser_disabled":        {},
		"browser_home_unwritable": {},
		"playwright_missing":      {},
		// 配置写错（白名单/规则声明）→ 不重试、不计失败、**推送**
		"host_not_allowed": {Notify: true},
		// 需人工（对应 StatusManual）→ 不重试、**不计失败**、推送
		// 不计失败的理由：否则"每天要过验证码"的站三天后被自动停用，而那任务没做错任何事
		"captcha_required": {Notify: true},
		// 程序错 → 不重试、计失败、推送
		"internal_error": {CountFailure: true, Notify: true},
		// 需人工：不计失败（isFailure 本来算 manual 失败，靠这一行覆盖）、推送
		"manual_required": {Notify: true},
		// 凭据外发拦截（同 manual_required 语义）：不重试、不计失败、推送
		"cred_host_violation": {Notify: true},
		// sidecar 未启用：环境类（打开设置就好）→ 三免
		"sidecar_disabled": {},
		// 容量类（会自愈）：重试、不计失败、不推送 —— 两个 busy 码必须同处置
		"sidecar_busy": {Retryable: true},
		// Rousi：认证失败不可重试（唯一红线）；2FA 不计失败；429 会自愈不计失败。
		"rousi_bad_credential":    {CountFailure: true, Notify: true},
		"rousi_session_invalid":   {CountFailure: true, Notify: true},
		"rousi_mfa_required":      {Notify: true},
		"rousi_rate_limited":      {},
		"rousi_upstream_contract": {Notify: true},
		"browser_busy":            {Retryable: true},
		// 会话丢失（会自愈，但重建后仍死是 infra 问题）：重试、不计失败、**推送**
		"browser_session_lost": {Retryable: true, Notify: true},
	}
	for _, code := range producedReasons {
		want, ok := special[code]
		if !ok {
			want = defaultPolicy
		}
		got := model.PolicyOf(code, sites.EnvBlockedReason(code))
		if got != want {
			t.Fatalf("%q 的处置应为 %+v（契约 §4），实际 %+v", code, want, got)
		}
	}
}

// 双向断言 3：**预留**的码今天绝不能有生产者 —— 这正是 team-lead 要求的那条断言。
// 一旦 S2 真的开始返回 script_*/sidecar_*，这条会红：提醒把对应码从
// plannedReasons 搬到 reasonPolicies（同时补一条"构造函数确实返回它"的测试）。
func TestPlannedReasonsHaveNoProducerYet(t *testing.T) {
	for _, code := range model.PlannedReasonCodes() {
		if contains(producedReasons, code) {
			t.Fatalf("%q 已经有生产者了，必须从 plannedReasons 搬到 reasonPolicies", code)
		}
	}
	if len(model.PlannedReasonCodes()) == 0 {
		t.Fatal("预留表不该是空的：S2 的口径写在 plannedReasons 里，删了就等于把契约丢了")
	}
}
