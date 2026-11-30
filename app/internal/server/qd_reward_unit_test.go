package server

import (
	"os"
	"strings"
	"testing"
)

// 用户最在意「奖励单位不能串」（原话「别等下飞牛币变成了魔力，魔力变成了积分」）。
// 33IQ / MC百科 的 check.reward 抠出的是裸数字，靠 rewardMagicNames 补单位，
// 再由 knownRewardUnits 放行进收益统计；这里把三处一起钉住，并加既有站点对照组。
func TestQDRewardUnitMapping(t *testing.T) {
	if got := rewardMagicNames["qd-33iq"]; got != "学识" {
		t.Fatalf("rewardMagicNames[qd-33iq] = %q，期望 学识", got)
	}
	if got := rewardMagicNames["qd-mc"]; got != "知识碎片" {
		t.Fatalf("rewardMagicNames[qd-mc] = %q，期望 知识碎片", got)
	}
	for _, unit := range []string{"学识", "知识碎片"} {
		if !knownRewardUnits[unit] {
			t.Fatalf("knownRewardUnits 未放行 %q，收益统计会静默丢掉该站记录", unit)
		}
	}

	cases := []struct {
		siteID string
		reward string
		unit   string
		amount float64
	}{
		{"qd-33iq", "30", "学识", 30},
		{"qd-mc", "1", "知识碎片", 1},
		// 对照组：新增映射不能影响既有站点的单位（防串台）。
		{"agsvpt", "5", "冰晶", 5},
		{"ptlgs", "5", "工分", 5},
		{"qd-4399", "5", "积分", 5},      // qd- 前缀回落积分，不是魔力
		{"some-pt-site", "5", "魔力", 5}, // 非 qd- 回落魔力，不是积分
	}
	for _, tc := range cases {
		t.Run(tc.siteID, func(t *testing.T) {
			unit, amount, ok := parseRewardUnit(tc.reward, tc.siteID)
			if !ok {
				t.Fatalf("parseRewardUnit(%q, %q) ok=false", tc.reward, tc.siteID)
			}
			if unit != tc.unit || amount != tc.amount {
				t.Fatalf("parseRewardUnit = (%q, %v)，期望 (%q, %v)", unit, amount, tc.unit, tc.amount)
			}
			if !knownRewardUnits[unit] {
				t.Fatalf("单位 %q 未被 knownRewardUnits 放行，收益会丢", unit)
			}
		})
	}
}

// 前端三处 MAGIC_NAME 必须与后端 rewardMagicNames 一致，否则同一条收益
// 在任务卡片显示「学识」、在收益统计里却挂到别的单位行。
func TestQDRewardFrontendMagicNamesMatch(t *testing.T) {
	want := []string{
		"'qd-33iq': '" + rewardMagicNames["qd-33iq"] + "'",
		"'qd-mc': '" + rewardMagicNames["qd-mc"] + "'",
	}
	files := []string{
		"../../web/src/views/Home.vue",
		"../../web/src/views/Tasks.vue",
		"../../web/src/components/TaskDetailPanel.vue",
	}
	for _, f := range files {
		t.Run(f, func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatalf("读不到 %s: %v", f, err)
			}
			txt := string(raw)
			for _, w := range want {
				if !strings.Contains(txt, w) {
					t.Fatalf("%s 缺少与后端一致的 %s", f, w)
				}
			}
		})
	}
}
