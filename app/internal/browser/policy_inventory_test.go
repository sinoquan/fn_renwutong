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

// 双向断言 2：反过来 —— 凡是"环境类"的生产者，都必须能在策略表里查到（或被 EnvBlocked 覆盖）。
// 这里用真实的 browserFail 语义核对：环境码必须三免，真失败必须保留惩罚。
func TestProducedReasonsMapToExpectedPolicy(t *testing.T) {
	for _, code := range producedReasons {
		p := model.PolicyOf(code, sites.EnvBlockedReason(code))
		if sites.EnvBlockedReason(code) {
			if p.Retryable || p.CountFailure || p.Notify {
				t.Fatalf("环境码 %q 必须三种惩罚全免，实际 %+v", code, p)
			}
			continue
		}
		// 真失败（超时/崩溃/会话断开/步骤失败/忙）保持原有惩罚
		if !p.Retryable || !p.CountFailure || !p.Notify {
			t.Fatalf("真失败 %q 必须保持可重试/计失败/推送，实际 %+v", code, p)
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
