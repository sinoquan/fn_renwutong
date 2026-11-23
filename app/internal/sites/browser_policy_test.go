package sites

import (
	"testing"

	"renwutong/internal/model"
)

// 两张表必须一致：`EnvBlockedReason`（sites 侧：这是不是环境问题）
// 与 `model.PolicyOf` 的 reason 表（model 侧：该怎么惩罚）。
//
// 分成两处是有意的 —— env 概念属于站点/引擎层，惩罚口径属于策略层。
// 但它们一旦不同步，症状是"环境失败又开始重试并三天后自动停用任务"，
// 所以用这条测试把两边钉在一起：任何一边加了码、另一边忘了，这里立刻红。
func TestEnvBlockedReasonsAgreeWithPolicy(t *testing.T) {
	envReasons := []string{
		"browser_missing", "browser_unavailable", "browser_disabled",
		"browser_low_memory", "browser_launch_failed",
		// sidecar（Node）侧的环境码：由 sidecar/src/launcher.mjs 产出、S2 映射过来。
		// 它们必须同时被 EnvBlockedReason 与环境类策略覆盖，否则会退化成
		// "重试三次 + 三天后自动停用所有 sidecar 任务"。
		"browser_home_unwritable", "playwright_missing",
	}
	for _, r := range envReasons {
		if !EnvBlockedReason(r) {
			t.Fatalf("%q 应被 EnvBlockedReason 认定为环境类", r)
		}
		// 走真实构造路径核对：browserFail 会把 EnvBlocked 一起算出来，
		// 所以哪怕策略表里没这一行（未投产的码），也必须拿到"三免"待遇。
		res := browserFail(r, "msg")
		if !res.EnvBlocked {
			t.Fatalf("browserFail(%q) 应置 EnvBlocked=true", r)
		}
		if p := model.PolicyOf(res.Reason, res.EnvBlocked); p.Retryable || p.CountFailure || p.Notify {
			t.Fatalf("环境类 %q 必须三种惩罚全免，实际 %+v", r, p)
		}
	}

	// 反向：真正该重试/该报警的浏览器错误不能被当成环境类
	realFailures := []string{
		"browser_timeout", "browser_crashed", "browser_session_lost",
		"browser_step_failed", "browser_busy",
	}
	for _, r := range realFailures {
		if EnvBlockedReason(r) {
			t.Fatalf("%q 是真失败，不该被 EnvBlockedReason 认定为环境类", r)
		}
		res := browserFail(r, "msg")
		if res.EnvBlocked {
			t.Fatalf("browserFail(%q) 不该置 EnvBlocked", r)
		}
		if p := model.PolicyOf(res.Reason, res.EnvBlocked); !p.Retryable || !p.CountFailure || !p.Notify {
			t.Fatalf("%q 是真失败，必须保留原有惩罚（可重试/计失败/推送），实际 %+v", r, p)
		}
	}
}
