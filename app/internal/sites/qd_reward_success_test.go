package sites

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"

	"renwutong/internal/model"
)

// 33IQ / MC百科 的真实响应样本（2026-12-01 实测，原文也写在两条规则的 description 里）。
// 本次 NAS 最终验证里这 3 条自动签到都落 already（探测阶段已真实签到过一次），
// 没走到 success 态，所以「success → reward → 单位映射」这条链路一直没端到端验证。
// 这里用样本把判定与奖励提取钉住，避免奖励单位/判据串台。
const (
	r33Success = `{"signDays":"1","status":"success","weekNum":"1","score":"30"}`
	r33Already = `{"signDays":"1","status":"signed"}`
	r33Guest   = `{"status":"guest"}`

	rMcSuccess  = `{"state":0,"amount":1}`
	rMcAlready  = `{"state":182}`
	rMcGuest108 = `{"state":108}`
	rMcGuest109 = `{"state":109}`
)

// loadQDRewardCheck 从规则文件本身读 check —— 规则是唯一真相源，
// 测试里另抄一份判据的话，规则改了测试还绿，就失去意义了（照 qd_cookie_test.go）。
// 用 yaml.Unmarshal 到 RulePack 取 pack.Check：CheckSpec.UnmarshalYAML 在嵌套
// 解析时同样会被调用，RewardDeclared / Reward 与真实加载路径一致（见 reward_test.go）。
func loadQDRewardCheck(t *testing.T, file string) CheckSpec {
	t.Helper()
	raw, err := os.ReadFile("../../rules-extra/" + file)
	if err != nil {
		t.Fatalf("读不到 %s: %v", file, err)
	}
	var pack RulePack
	if err := yaml.Unmarshal(raw, &pack); err != nil {
		t.Fatalf("解析 %s 失败: %v", file, err)
	}
	if !pack.Check.RewardDeclared {
		t.Fatalf("%s 未声明 check.reward，reward 正则/空数组的意图无法区分", file)
	}
	return pack.Check
}

// judgeAll 用规则本身的判据，对 success / already / 凭据失效样本逐一判定。
// 含冒号的 JSON 字面量判据必须带 contains: 前缀，这条测试也会在判据被改坏时变红。
func TestQDRewardJudgesRealResponses(t *testing.T) {
	cases := []struct {
		name string
		file string
		body string
		want string
	}{
		{"33IQ success", "qd-33iq.yaml", r33Success, model.StatusSuccess},
		{"33IQ already", "qd-33iq.yaml", r33Already, model.StatusAlready},
		{"33IQ 凭据失效", "qd-33iq.yaml", r33Guest, model.StatusNotLogin},

		{"MC百科 success", "qd-mc.yaml", rMcSuccess, model.StatusSuccess},
		{"MC百科 already", "qd-mc.yaml", rMcAlready, model.StatusAlready},
		{"MC百科 凭据失效 108", "qd-mc.yaml", rMcGuest108, model.StatusNotLogin},
		{"MC百科 凭据失效 109", "qd-mc.yaml", rMcGuest109, model.StatusNotLogin},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := loadQDRewardCheck(t, tc.file)
			got := judgeAll([]string{tc.body}, tc.body, c)
			if got.Status != tc.want {
				t.Fatalf("判定 = %s，期望 %s（%s）", got.Status, tc.want, got.Message)
			}
		})
	}
}

// rewardFrom 从规则 check.reward 读到正则后：success 提出 30 / 1，already 提出空串。
// already 响应里没有 score / amount 字段；且显式配了 reward 正则时 rewardFrom
// 不会退回内置兜底（reward.go:84-89），所以不会把累计数字误报成本次收益。
func TestQDRewardFromSuccessAndAlready(t *testing.T) {
	cases := []struct {
		name       string
		file       string
		success    string
		wantReward string
		already    string
	}{
		{"33IQ → 30", "qd-33iq.yaml", r33Success, "30", r33Already},
		{"MC百科 → 1", "qd-mc.yaml", rMcSuccess, "1", rMcAlready},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := loadQDRewardCheck(t, tc.file)
			if len(c.Reward) != 1 {
				t.Fatalf("%s 的 check.reward 应有 1 条正则，实际 %v", tc.file, c.Reward)
			}
			if got := rewardFrom(c, []string{tc.success}); got != tc.wantReward {
				t.Fatalf("success 样本 rewardFrom = %q，期望 %q", got, tc.wantReward)
			}
			if got := rewardFrom(c, []string{tc.already}); got != "" {
				t.Fatalf("already 样本 rewardFrom = %q，期望空串", got)
			}
		})
	}
}
