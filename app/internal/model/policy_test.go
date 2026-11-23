package model

import "testing"

// 策略表是"惩罚口径的唯一真相"，这张测试把它逐条钉死。
// 任何一条被改动（比如把脚本类改成"计失败"），这里必须同时被改 —— 那才是有人做决定，
// 而不是某天悄悄回归。
func TestPolicyOfTable(t *testing.T) {
	cases := []struct {
		reason       string
		wantRetry    bool
		wantCount    bool
		wantNotify   bool
		wantMaxAttem int
		why          string
	}{
		// 环境类：装了/开了就好 → 三种惩罚全免
		{"browser_missing", false, false, false, 0, "没装 chromium"},
		{"browser_unavailable", false, false, false, 0, "浏览器能力未启用"},
		{"sidecar_unavailable", false, false, false, 0, "sidecar 没起来"},
		{"node_missing", false, false, false, 0, "没装 node"},

		// 脚本类：不重试、不计失败（否则一次脚本 bug 停掉所有脚本任务），但**要推送**
		{"script_step_failed", false, false, true, 0, "选择器失效"},
		{"script_invalid", false, false, true, 0, "脚本语法/hash 错"},

		// 超时：可能偶发 → 重试，但只一次
		{"sidecar_timeout", true, true, true, 1, "整体超时"},

		// 未分类：保守默认（可重试/计失败/推送）
		{"", true, true, true, 0, "空 reason"},
		{"whatever_new_code", true, true, true, 0, "以后新增的错误码"},
	}
	for _, c := range cases {
		t.Run(c.reason, func(t *testing.T) {
			p := PolicyOf(c.reason, false)
			if p.Retryable != c.wantRetry || p.CountFailure != c.wantCount ||
				p.Notify != c.wantNotify || p.MaxAttempt != c.wantMaxAttem {
				t.Fatalf("PolicyOf(%q) = %+v，期望 retry=%v count=%v notify=%v max=%d（%s）",
					c.reason, p, c.wantRetry, c.wantCount, c.wantNotify, c.wantMaxAttem, c.why)
			}
		})
	}
}

// 未识别的 reason 必须走保守默认：默认要是"不重试/不推送"，
// 以后新增一个错误码就会悄悄把告警和重试关掉 —— 这种回归没人会发现。
func TestPolicyDefaultIsConservative(t *testing.T) {
	p := PolicyOf("some_future_error", false)
	if !p.Retryable || !p.CountFailure || !p.Notify {
		t.Fatalf("未知 reason 必须保持原有行为（可重试/计失败/推送），实际 %+v", p)
	}
	if p.MaxAttempt != 0 {
		t.Fatalf("未知 reason 不该限制重试次数，实际 MaxAttempt=%d", p.MaxAttempt)
	}
}

// envBlocked 与 reason 表是两条冗余通道：任一命中都按环境类处理。
// 这条冗余是刻意留的兜底 —— 将来某个环境类 reason 忘了加进表，也不会退化成"重试三次+停用任务"。
//
// 最典型的例子就是 browser_disabled / browser_low_memory / browser_launch_failed：
// sites.EnvBlockedReason 认它们，但今天没有代码会返回，所以策略表里不占行；
// 将来真投产时靠的就是这条冗余通道，不需要回来改表。
func TestPolicyEnvBlockedOverridesUnknownReason(t *testing.T) {
	for _, reason := range []string{"", "brand_new_env_code", "browser_disabled", "browser_low_memory"} {
		p := PolicyOf(reason, true)
		if p.Retryable || p.CountFailure || p.Notify {
			t.Fatalf("envBlocked=true 时 reason=%q 应三种惩罚全免，实际 %+v", reason, p)
		}
	}
}

// 防回归：具体码优先于 envBlocked。
//
// **防御性**：`script_invalid` 按契约 §4.0 **不带** EnvBlocked（它是"我们发布了坏脚本"，
// 用户改不了，只能等发版；而 EnvBlocked 的语义是"这台机器缺东西、用户装/开就能好"，
// 两者混在一个标志里会把标志废掉）。
// 但即使将来有人为了"让它不重试"而给它带上 EnvBlocked，**通知也不能丢** ——
// 否则我们脚本写错了没人知道，会一直坏着。
// 这条测试同时挡住两个方向的改动：把 envBlocked 改回优先级最高、或给脚本类码擅自加 EnvBlocked。
func TestPolicyReasonWinsOverEnvBlocked(t *testing.T) {
	for _, reason := range []string{"script_invalid", "script_step_failed"} {
		p := PolicyOf(reason, true)
		if !p.Notify {
			t.Fatalf("%q 带 envBlocked 时仍必须 Notify=true（我们该修），实际 %+v", reason, p)
		}
		if p.Retryable || p.CountFailure {
			t.Fatalf("%q 不该重试/计失败，实际 %+v", reason, p)
		}
	}
	// 未登记的码带 envBlocked 时，才走兜底（三免）
	p := PolicyOf("brand_new_env_code", true)
	if p.Retryable || p.CountFailure || p.Notify {
		t.Fatalf("未登记 + envBlocked 应三免，实际 %+v", p)
	}
}
