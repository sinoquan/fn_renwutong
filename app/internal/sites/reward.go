package sites

import (
	"log/slog"
	"regexp"
	"strings"
	"unicode"
)

// 签到奖励的提取。
//
// 为什么放在引擎里、而不是规则里：站点"得了多少"的文案差别极大，但绝大多数都是
// 「获得随机奖励 X 21」「获得魔力 3.2」「积分 +5」这几种骨架。规则一条条去写正则
// 既没人写、也没人维护；所以引擎给一套通用兜底，个别文案怪的站点再用 check.reward
// 声明自己的正则（见 CheckSpec.Reward）。两者都不命中就是空串 —— 绝不硬造一个 0，
// 那会让用户以为"这次奖励是 0"。
//
// 输入是各步响应体（已由 toUTF8 转成 UTF-8），按优先级依次尝试，命中即返回。

// 奖励单位：出现频率从高到低。加新单位只影响能抽到的范围，不影响已有站点。
const rewardUnits = `魔力|积分|金币|威望|经验|论坛币|金钱|资源币|元宝|九零币|爆米花`

var (
	// 1) 获得随机奖励 九零币 21 —— 单位在前、数字在后（PT 站最常见）
	rewardRandomRe = regexp.MustCompile(`获得随机奖励\s*([^\s<，。,:：]{1,8}\s*\d+(?:\.\d+)?)`)
	// 2) 获得 5 个积分 / 获得 3 魔力 —— 数字在前、单位在后
	rewardNumFirstRe = regexp.MustCompile(`获得\s*(\d+(?:\.\d+)?\s*个?\s*(?:` + rewardUnits + `))`)
	// 3) 获得魔力 3.2 —— 单位在前、数字在后（没有"随机奖励"这个前缀时的简写）
	rewardUnitFirstRe = regexp.MustCompile(`获得\s*((?:` + rewardUnits + `)\s*\d+(?:\.\d+)?)`)
	// 4) 积分 +5 —— 带加号的增量写法
	rewardPlusRe = regexp.MustCompile(`((?:` + rewardUnits + `)\s*[+＋]\s*\d+(?:\.\d+)?)`)
	// 5) 奖励：魔力 3 / 奖励 21 九零币 —— 兜底
	rewardLabelRe = regexp.MustCompile(`奖励[:：]?\s*([^\s<，。]{1,10}\s*\d+(?:\.\d+)?)`)
)

// rewardPatterns 内置兜底正则，顺序即优先级。
var rewardPatterns = []*regexp.Regexp{
	rewardRandomRe, rewardNumFirstRe, rewardUnitFirstRe, rewardPlusRe, rewardLabelRe,
}

// extractReward 从各步响应里抠出「获得了什么」。
//
// 站点文案五花八门，按优先级依次尝试；取到第一个就返回，形如「九零币 21」「魔力 3.2」。
// 先搜 htmlToText 后的纯文本（"获得随机奖励<br>九零币 21" 会被标签隔断），
// 再退到原始响应体（少数站点的奖励在 <title> / <meta> 里，压平后仍应能命中）。
func extractReward(bodies []string) string {
	return rewardWith(rewardPatterns, bodies)
}

// rewardFrom 先试规则自己声明的 check.reward 正则，再退到内置兜底。
//
// 规则写法有三种，都支持：
//   - 不写 reward（nil）：走内置兜底，绝大多数站点靠它
//   - 带捕获组：取 group1
//   - 不带捕获组：取整段匹配
//   - 空数组 reward: []：规则作者的显式表态——该站没有「本次获得」文案，
//     页面上的数字（积分总数、累计打卡数）不是当日收益，直接不提取。
//     飞牛私有云论坛属此类：打卡只累计「积分: 883」总数，通用正则会把
//     页面里的数字误当收益，才有了这个约定。
//
// 正则写错只记一条 Warn 并跳过 —— 一条规则的正则笔误不该让整个站点跑不动。
func rewardFrom(c CheckSpec, bodies []string) string {
	// 「写了 reward: []」与「没写 reward」意图完全不同，必须区分：
	// yaml.v3 把空数组解析成 nil，值上区分不了，所以靠 UnmarshalYAML
	// 记录的 RewardDeclared 标记（见 rule.go）。
	if c.RewardDeclared && len(c.Reward) == 0 {
		return ""
	}
	if len(c.Reward) > 0 {
		pats := make([]*regexp.Regexp, 0, len(c.Reward))
		for _, raw := range c.Reward {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			re, err := regexp.Compile(raw)
			if err != nil {
				// 规则作者的笔误：跳过这条，继续用下一条/兜底，不打断执行
				slog.Warn("规则 check.reward 正则无效，已跳过", "pattern", raw, "err", err)
				continue
			}
			pats = append(pats, re)
		}
		if len(pats) > 0 {
			// 规则作者显式配了 reward 正则：以配置为准。
			// 全部没命中 = 这次确实没有收益（比如海胆的签到接口报错、页面只有余额），
			// 不能退回 extractReward 去乱抓——那样会把「魔力值: 2,623,400.5」这种余额
			// 当成"本次获得"算进首页收益里。
			return rewardWith(pats, bodies)
		}
	}
	return extractReward(bodies)
}

// rewardWith 用给定的一批正则按顺序在响应里找奖励，返回清洗后的展示文本。
func rewardWith(pats []*regexp.Regexp, bodies []string) string {
	if len(pats) == 0 || len(bodies) == 0 {
		return ""
	}
	texts := make([]string, len(bodies))
	for i, b := range bodies {
		texts[i] = htmlToText(b)
	}
	// 两个视图都搜：先纯文本（更准），再原始体（覆盖被压平的边角情况）。
	for _, view := range [][]string{texts, bodies} {
		for _, re := range pats {
			for _, s := range view {
				if s == "" {
					continue
				}
				m := re.FindStringSubmatch(s)
				if len(m) == 0 {
					continue
				}
				got := m[0]
				if len(m) > 1 && strings.TrimSpace(m[1]) != "" {
					got = m[1]
				}
				if v := cleanReward(got); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

// cleanReward 统一展示形式：多余的加号换成空格、连续空白压成一个、去掉首尾标点，
// 过长截断到 24 个字符（按 rune 截，别把中文/emoji 切半）。
func cleanReward(s string) string {
	s = strings.ReplaceAll(s, "＋", " ")
	s = strings.ReplaceAll(s, "+", " ")
	s = spaceRe.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	// 站点常见写法「获得奖励为：九零币 21」，正则会把「为:」一起捕进来，这里削掉
	for _, pre := range []string{"为:", "为：", "为", "是:", "是：", "：", ":"} {
		s = strings.TrimPrefix(s, pre)
	}
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "，。,.：:;；、-—_ ")
	if s == "" {
		return ""
	}
	// 奖励一定带数字（「九零币 21」「积分 5」）。没有数字的只能是"奖励：""获得"
	// 这类残句，展示出去等于告诉用户"得了点东西但不知道是什么"，不如不显示。
	if !hasDigit(s) {
		return ""
	}
	// 「经验 0」「积分 0」这种等于没得东西：显示出来是噪音，还容易被读成"奖励是 0"。
	// 只有数字全为 0 才丢弃；「九零币 21」这类照旧。
	if numAllZero(s) {
		return ""
	}
	const maxLen = 24
	if r := []rune(s); len(r) > maxLen {
		s = string(r[:maxLen]) + "…"
	}
	return s
}

// hasDigit 判断字符串里有没有数字（含全角数字，站点偶尔会混用）。
func hasDigit(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// numAllZero 判断字符串里的数字是否全为 0（"经验 0"、"0 积分"、"0.0"）。
// 注意 "10" 里有 1，不算全零。
func numAllZero(s string) bool {
	seen := false
	for _, r := range s {
		if !unicode.IsDigit(r) {
			continue
		}
		seen = true
		if r != '0' {
			return false
		}
	}
	return seen
}
