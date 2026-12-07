package agent

// 失败文案人话化：所有会话失败都经 humanizeError 转成三段 ——
//
//	title      给用户看的一句结论（失败卡标题）
//	detail     给用户看的解释 + 下一步建议（AI 文本气泡）
//	technical  技术细节（会话顶层 error 字段，前端折叠展示）
//
// 分类只看错误文本特征（不引入新的错误类型穿透 ai 层）：
//   - 模型输出不可解析 / 空内容  → 提示换模型
//   - 站点访问不通               → 换时段 / 代理 / 核对网址
//   - AI 请求网络失败 / 超时     → 稍后重试、检查网络与 Base URL
//   - AI 未配置                  → 引导去设置
//   - AI 服务报错（4xx/5xx）     → 检查 Key / 模型名 / 余额
//   - 其他                       → 通用

import (
	"errors"
	"strings"
)

// 失败卡标题（人话，契约里 card.title 的取值）。
const (
	errTitleModelOutput = "这个页面我没能分析出来"
	errTitleSiteUnreach = "站点访问不通"
	errTitleAITimeout   = "等太久了，超时了"
	errTitleAINetwork   = "AI 服务暂时连不上"
	errTitleNoSettings  = "还没有配置 AI"
	errTitleAIService   = "AI 服务报错"
	errTitleGeneric     = "这一步没做成"
)

// humanizeError 把任意错误转成 (title, detail, technical)。
func humanizeError(err error) (title, detail, technical string) {
	if err == nil {
		return errTitleGeneric, "出了点问题。你可以说「重试」。", ""
	}
	technical = strings.TrimSpace(err.Error())
	msg := strings.ToLower(technical)
	has := func(kws ...string) bool {
		for _, k := range kws {
			if strings.Contains(msg, k) {
				return true
			}
		}
		return false
	}
	short := shortMsg(technical)

	switch {
	case errors.Is(err, ErrNoSettings) || has("ai 未配置", "base url 未配置", "模型名未配置"):
		return errTitleNoSettings,
			"请先到 设置 → AI 配置 填写 Base URL、API Key 和模型名，然后回来说「重试」。",
			technical

	case has("ai 返回无法解析", "响应里没有 json 对象", "json 解析失败",
		"ai 返回了空内容", "ai 没有返回规则内容"):
		return errTitleModelOutput,
			"当前配置的 AI 模型不适合做结构化分析（它把思考过程当成了回答）。" +
				"建议到 设置 → AI 配置 换一个模型（DeepSeek、Qwen 系列都可以）再让我重试。",
			technical

	case has("访问站点失败", "站点无法访问", "拒绝访问内网", "不在站点白名单"):
		return errTitleSiteUnreach,
			"这个地址现在连不上（" + short + "）。可能是站点临时故障、网址写错，或网络需要代理；" +
				"可以换个时段说「重试」，或确认一下网址是否正确。",
			technical

	case has("超时", "timeout", "deadline exceeded", "context canceled"):
		return errTitleAITimeout,
			"这一步等太久了（" + short + "）。网络或 AI 服务可能比较慢，稍后说「重试」就好；" +
				"一直超时的话换个时段或换个模型试试。",
			technical

	case has("ai 请求失败", "dial tcp", "connection refused", "no such host",
		"unexpected eof", "连接", "网络"):
		return errTitleAINetwork,
			"请求 AI 模型时网络出了问题（" + short + "）。稍后说「重试」即可；" +
				"一直失败就检查一下网络，或 设置 → AI 配置 里的 Base URL 是否正确。",
			technical

	case has("ai 服务返回", "ai 服务报错", "ai 响应不是合法 json", "ai 响应缺少 choices"):
		return errTitleAIService,
			"AI 服务返回了错误（" + short + "）。请检查 设置 → AI 配置 里的 API Key、模型名和余额，" +
				"然后说「重试」。",
			technical

	default:
		return errTitleGeneric,
			"出了点问题（" + short + "）。你可以说「重试」，或换个网址再试。",
			technical
	}
}
