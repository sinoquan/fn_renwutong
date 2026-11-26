package sites

import (
	"strings"

	"renwutong/internal/model"
)

// 本文件是「失败自愈」：纯 GET 的 http 规则失败后，自动改用浏览器重跑一次。
//
// 为什么需要它：规则里 transport 默认是 http，站点一改版（或本身是前端渲染、
// 需要执行 JS 才出内容）就直接判失败，最后落到「需要人工处理」。
// 这类站点用浏览器打开往往就正常，所以给它一次自动重试的机会，
// 而不是每天报一次"需要你去点"。
//
// 三条硬约束（都在 canFallbackToBrowser 里）：
//  1. 只救「真失败」—— notLogin 是凭据问题、manual 是要人、env 问题是环境没装好，都不降级
//  2. 只降级纯 GET 的 http 步骤 —— 浏览器步骤只能导航，不能提交表单/带 body
//  3. 只降一次 —— 浏览器也失败就直接失败，不做循环

// canFallbackToBrowser 判断这次失败值不值得用浏览器重试一次。
func (r *RuleSite) canFallbackToBrowser(steps []StepSpec, res model.RunResult) bool {
	// 只救"真失败"。not_login 是凭据问题（降级也没用，还白起一次浏览器）；
	// manual 是要人；already/success 本来就不是失败。
	if res.Status != model.StatusFailed {
		return false
	}
	// 本机没有浏览器能力时不降级 —— 保持原行为，不要让失败原因从
	// "站点未匹配预期" 变成 "浏览器不可用"（后者会误导用户去装浏览器）。
	if r.br == nil {
		return false
	}
	// 开关：nil = 未注入 → 按开启处理（设置项默认 true）。
	if r.autoFallback != nil && !r.autoFallback() {
		return false
	}
	if len(steps) == 0 {
		return false
	}
	for _, s := range steps {
		// 已经是 browser / sidecar 的步骤不降级：再降就是同一件事做两次。
		// 只要有一条不是 http，整条规则都不降级（半 http 半浏览器混跑的语义太含糊）。
		if s.Transport != "" && s.Transport != "http" {
			return false
		}
		// 浏览器只能导航到 URL，不能提交表单/带 body。
		// 对 POST 步骤强行降级只会得出一个错误的"成功"（页面打开了但没提交）。
		if m := strings.ToUpper(strings.TrimSpace(s.Method)); m != "" && m != "GET" {
			return false
		}
		if strings.TrimSpace(s.Body) != "" {
			return false
		}
	}
	return true
}

// fallbackSteps 把纯 GET 的 http 步骤整体改成浏览器执行。
//
// 不改 URL/Headers：URL 由 runSteps 在浏览器分支里 expand 后填入，
// Headers 只用于 HTTP 请求（浏览器分支的 UA/Cookie 由 driver 统一处理）。
func fallbackSteps(steps []StepSpec) []StepSpec {
	out := make([]StepSpec, len(steps))
	for i, s := range steps {
		out[i] = s
		out[i].Transport = "browser"
		// 会走到降级的站点，基本就是"要执行 JS 才出内容"的那一类，
		// 等网络静默比等 load 事件可靠得多（load 触发时 XHR 往往还没回来）。
		if s.Browser == nil {
			out[i].Browser = &BrowserSpec{Wait: "networkidle"}
			continue
		}
		b := *s.Browser
		if strings.TrimSpace(b.Wait) == "" {
			b.Wait = "networkidle"
		}
		out[i].Browser = &b
	}
	return out
}

// appendDetail 把一段说明追加到 detail 后面（已有内容用分号分隔）。
// detail 只给人看，不参与任何判定 —— 这里不需要做转义或脱敏以外的处理。
func appendDetail(detail, note string) string {
	if strings.TrimSpace(detail) == "" {
		return note
	}
	return detail + "；" + note
}
