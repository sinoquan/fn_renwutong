package sites

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"renwutong/internal/model"
	"renwutong/internal/netx"

	"gopkg.in/yaml.v3"
)

// 奖励抽取的文案（都取自线上执行记录里出现过的原文形状）。
// 覆盖四种骨架 + 一条"没有奖励" + 一条被标签隔断的。
func TestExtractReward(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			// PT 站最常见的「随机奖励」：单位在前、数字在后
			name: "随机奖励_九零币",
			body: `恭喜你签到成功!获得随机奖励 九零币 21 .`,
			want: "九零币 21",
		},
		{
			name: "随机奖励_金币",
			body: `恭喜你签到成功!获得随机奖励 金币 4 .`,
			want: "金币 4",
		},
		{
			// 没有"随机奖励"前缀，单位在前、数字在后（含小数）
			name: "获得魔力_小数",
			body: `签到成功，获得魔力 3.2`,
			want: "魔力 3.2",
		},
		{
			// 增量写法：积分 +5。输出统一成「积分 5」（去掉加号）——
			// 加号是站点的书写习惯，展示成"积分 +5"会让用户以为是"比上次多 5"。
			name: "积分加号",
			body: `签到成功 积分 +5`,
			want: "积分 5",
		},
		{
			// 今日已签：页面上没有任何"获得"，必须返回空串，绝不硬造 0
			name: "已签到_无奖励",
			body: `您今日已经签到，请明天再来！`,
			want: "",
		},
		{
			// 数字在前、单位在后
			name: "获得N个积分",
			body: `签到成功，获得 5 个积分`,
			want: "5 个积分",
		},
		{
			// 标签把文案隔断：先压成纯文本再匹配
			name: "标签隔断",
			body: `<div>获得随机奖励<br/>九零币 <b>21</b></div>`,
			want: "九零币 21",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := extractReward([]string{c.body}); got != c.want {
				t.Fatalf("extractReward(%q) = %q, 期望 %q", c.body, got, c.want)
			}
		})
	}

	// 多步响应：奖励出现在非最后一步（签到页 → 回首页），也要能抽到
	if got := extractReward([]string{`<html>欢迎回来</html>`, `签到成功，获得魔力 1.5`}); got != "魔力 1.5" {
		t.Fatalf("非最后一步的奖励也要抽到，实际 %q", got)
	}
}

// 规则声明的 check.reward 优先于内置兜底；写错的正则被跳过，不影响兜底。
func TestRewardFromRulePattern(t *testing.T) {
	body := `打卡完成，本次收获 幸运星 x 3 枚`
	if got := extractReward([]string{body}); got != "" {
		t.Fatalf("内置兜底不该命中这种文案，实际 %q", got)
	}

	// 带捕获组：取 group1
	got := rewardFrom(CheckSpec{Reward: []string{`收获\s*(幸运星\s*x?\s*\d+\s*枚)`}}, []string{body})
	if got != "幸运星 x 3 枚" {
		t.Fatalf("规则正则应生效，实际 %q", got)
	}

	// 坏正则：跳过它，回落到内置兜底（这里兜底能命中）
	bad := CheckSpec{Reward: []string{`([unclosed`}}
	if got := rewardFrom(bad, []string{`获得随机奖励 金币 4 .`}); got != "金币 4" {
		t.Fatalf("坏正则应被跳过并回落到内置兜底，实际 %q", got)
	}

	// 没有捕获组：取整段匹配
	noGroup := CheckSpec{Reward: []string{`九零币\s*\d+`}}
	if got := rewardFrom(noGroup, []string{`获得随机奖励 九零币 7 .`}); got != "九零币 7" {
		t.Fatalf("无捕获组时应取整段匹配，实际 %q", got)
	}
}

// 端到端：RunTask → runSteps → judgeAll → 奖励抽取。
// 单测只验正则，这里验"真的从一次执行里带出来"，避免接错层（比如只加了字段没赋值）。
func TestRunTaskExtractsReward(t *testing.T) {
	const page = `<html><body>恭喜你签到成功!获得随机奖励 九零币 21 .</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, page)
	}))
	defer srv.Close()

	newSite := func(ck CheckSpec) *RuleSite {
		return NewRuleSite(RulePack{
			ID: "reward-demo", Name: "奖励示例", AllowedHosts: []string{"127.0.0.1"},
			Tasks: []RuleTask{{
				Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
				Steps: []StepSpec{{Name: "签到", Method: "GET", URL: srv.URL + "/sign"}},
				Check: ck,
			}},
		}, netx.New())
	}

	// 内置兜底能抽到
	res, err := newSite(CheckSpec{Success: []string{"签到成功"}, Already: []string{"已经签到"}}).
		RunTask(context.Background(), "checkin", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("应判定成功，实际 %q（%s）", res.Status, res.Message)
	}
	if res.Reward != "九零币 21" {
		t.Fatalf("Reward 应为「九零币 21」，实际 %q", res.Reward)
	}

	// 规则声明了 reward：优先于内置兜底
	res, err = newSite(CheckSpec{
		Success: []string{"签到成功"}, Reward: []string{`奖励\s*([^\s<]{1,8}\s*\d+)`},
	}).RunTask(context.Background(), "checkin", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Reward != "九零币 21" {
		t.Fatalf("规则 reward 正则应生效，实际 %q", res.Reward)
	}
}

// 展示形式：加号归一成空格、空白压缩、超长截断（按 rune 截，不切中文）。
func TestCleanReward(t *testing.T) {
	cases := map[string]string{
		"  积分  +5  ": "积分 5",
		"九零币 21 .":   "九零币 21",
		"魔力 3.2":     "魔力 3.2",
		"":           "",
		"奖励：":        "",
	}
	for in, want := range cases {
		if got := cleanReward(in); got != want {
			t.Fatalf("cleanReward(%q) = %q, 期望 %q", in, got, want)
		}
	}

	// 超长截断：24 个汉字 + " 21" → 截成 24 字 + 省略号
	long := strings.Repeat("奖", 24) + " 21"
	got := cleanReward(long)
	if n := len([]rune(got)); n != 25 {
		t.Fatalf("截断后应为 24 字 + 省略号（25 rune），实际 %d rune: %q", n, got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("截断后应带省略号，实际 %q", got)
	}
}


// 规则配了 reward 正则但一条都没命中时，必须返回空——
// 不能退回通用兜底去抓页面上的余额（海胆签名接口报错时，
// 兜底把「魔力值: 2,623,400.5」当成了本次签到收益）。
func TestRewardFromConfiguredButNotMatched(t *testing.T) {
	c := CheckSpec{Reward: []string{`本次签到获得[\s\S]{0,80}?([0-9,]+)`}}
	body := "等级积分: 13,333 魔力值: 2,623,400.5(0/h) 分享率: 40.475"
	if got := rewardFrom(c, []string{body}); got != "" {
		t.Fatalf("配置了 reward 且未命中时应返回空，实际拿到 %q（说明退回了兜底正则）", got)
	}
}

// 没配 reward 时兜底仍然生效（老规则靠它）
func TestRewardFallbackWhenUnconfigured(t *testing.T) {
	c := CheckSpec{}
	body := "签到成功，获得 21 个魔力"
	if got := rewardFrom(c, []string{body}); got == "" {
		t.Fatal("未配置 reward 时应走兜底提取，实际为空")
	}
}

// reward: [] 是规则作者的显式表态：该站没有「本次获得」文案，页面上的数字
// （积分总数、累计打卡数）不是当日收益，禁止提取。飞牛私有云论坛属此类。
// yaml.v3 把空数组解析成 nil，与「没写 reward」值上无法区分 —— 靠 CheckSpec
// 的 UnmarshalYAML 记录键是否出现过（RewardDeclared）来区分意图。
func TestRewardEmptyArrayMeansNoExtraction(t *testing.T) {
	var c CheckSpec
	if err := yaml.Unmarshal([]byte("reward: []"), &c); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !c.RewardDeclared {
		t.Fatal("写了 reward: [] 时 RewardDeclared 应为 true，实际 false（无法与未配置区分）")
	}
	if got := rewardFrom(c, []string{"打卡成功，您的积分: 883，累计打卡 5156 次"}); got != "" {
		t.Fatalf("reward: [] 时不应提取任何奖励，实际 %q", got)
	}

	// 嵌套路径（真实规则文件的形态）：check: { reward: [] } 经 RulePack 解析同样生效
	var rp RulePack
	if err := yaml.Unmarshal([]byte("id: demo\ncheck:\n  reward: []"), &rp); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !rp.Check.RewardDeclared {
		t.Fatal("经 RulePack 嵌套解析时 RewardDeclared 应为 true，实际 false")
	}
	if got := rewardFrom(rp.Check, []string{"打卡成功，您的积分: 883"}); got != "" {
		t.Fatalf("嵌套解析后 reward: [] 不应提取奖励，实际 %q", got)
	}

	// 对照组：不写 reward 时，同样的页面文案仍走兜底（老规则不受影响）
	var plain CheckSpec
	if err := yaml.Unmarshal([]byte("success: [打卡成功]"), &plain); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if plain.RewardDeclared {
		t.Fatal("未写 reward 时 RewardDeclared 应为 false，实际 true")
	}
	if got := rewardFrom(plain, []string{"签到成功，获得 21 个魔力"}); got == "" {
		t.Fatal("未写 reward 时兜底应仍然生效")
	}
}
