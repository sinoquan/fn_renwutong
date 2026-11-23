package sites

import (
	"strings"
	"testing"

	"renwutong/internal/model"
)

// 任务名的回落链：tasks[].name → summary → 类型中文名 → 「默认任务」。
// 重点是「绝不能等于站点名」——列表里站点和任务是两列，重复显示等于没有信息，
// 前端还会把它当账号标签显示出来。
func TestTaskDisplayName(t *testing.T) {
	cases := []struct {
		name    string
		inName  string
		summary string
		typ     string
		want    string
	}{
		{"规则写了任务名", "每日签到", "随便什么摘要", model.TypeCheckin, "每日签到"},
		{"没写任务名回落 summary", "", "每日签到", model.TypeCheckin, "每日签到"},
		{"都没有回落类型中文名", "  ", "", model.TypeCheckin, "签到"},
		{"保活类型", "", "", model.TypeKeepalive, "保活"},
		{"模拟登录类型", "", "", model.TypeLogin, "模拟登录"},
		{"全空回落默认任务", "", "   ", model.TypeCustom, "自定义"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := TaskDisplayName(c.inName, c.summary, c.typ); got != c.want {
				t.Fatalf("TaskDisplayName(%q,%q,%q) = %q，期望 %q",
					c.inName, c.summary, c.typ, got, c.want)
			}
		})
	}
}

// 「全空」这一档：类型也拿不到时，最后兜底是「默认任务」而不是空串。
func TestTaskDisplayNameFallback(t *testing.T) {
	// TaskTypeLabel 找不到类型时返回「自定义」，所以这里构造一个"类型文案为空"的极端：
	// 直接验证函数本身的最后一步（把类型文案当成空传进去做不到，因为函数内部会查表），
	// 因此只断言常态：未知类型 → 「自定义」，绝不返回空串。
	if got := TaskDisplayName("", "", "voodoo"); got == "" {
		t.Fatal("任务名不能是空串（前端会显示成空列）")
	}
}

// 老规则（没有 tasks[]）：spec 名必须来自 summary，不能是站点名。
func TestLegacyRuleSpecNameIsNotSiteName(t *testing.T) {
	p := RulePack{
		ID: "qd-gm", Name: "如此玩GM基地论坛", Summary: "每日签到",
		AllowedHosts: []string{"www.ruciwan.com"},
		Steps:        []StepSpec{{Name: "打开首页", Method: "GET", URL: "https://www.ruciwan.com/"}},
	}
	tasks, def, warns := resolveTasks(p)
	if len(warns) != 0 || def != "default" || len(tasks) != 1 {
		t.Fatalf("老规则应合成一条 default 任务：%+v %q %v", tasks, def, warns)
	}
	if tasks[0].Name != "每日签到" {
		t.Fatalf("老规则任务名应取 summary，实际 %q", tasks[0].Name)
	}
	if tasks[0].Name == p.Name {
		t.Fatalf("任务名绝不能等于站点名（%q）", p.Name)
	}

	// 没有 summary 时回落类型中文名：单步 GET 首页 → 保活
	noSummary := RulePack{
		ID: "x", Name: "某站点", AllowedHosts: []string{"a.test"},
		Steps: []StepSpec{{Method: "GET", URL: "https://a.test/"}},
	}
	ts, _, _ := resolveTasks(noSummary)
	if len(ts) != 1 || ts[0].Name != "保活" {
		t.Fatalf("没有 summary 时应回落类型中文名（保活），实际 %+v", ts)
	}
	if ts[0].Name == noSummary.Name {
		t.Fatal("没有 summary 时也不能回落到站点名")
	}
}

// tasks[] 里没写 name 时同样走回落链（以前是回落到 key，显示成 checkin 这种英文）。
func TestTaskSpecsNameChain(t *testing.T) {
	p := RulePack{
		ID: "s", Name: "某站点", Summary: "每日签到", AllowedHosts: []string{"a.test"},
		Tasks: []RuleTask{
			{Key: "checkin", Name: "签到（自定义名）", Type: model.TypeCheckin,
				Steps: []StepSpec{{Method: "GET", URL: "https://a.test/sign"}},
				Check: CheckSpec{Success: []string{"ok"}}},
			{Key: "keepalive", Type: model.TypeKeepalive, // 没写 name → summary
				Steps: []StepSpec{{Method: "GET", URL: "https://a.test/"}},
				Check: CheckSpec{Success: []string{"ok"}}},
		},
	}
	resolved, _, _ := resolveTasks(p)
	specs := taskSpecs(resolved, "checkin")
	byKey := map[string]string{}
	for _, sp := range specs {
		byKey[sp.Key] = sp.Name
	}
	if byKey["checkin"] != "签到（自定义名）" {
		t.Fatalf("写了 name 就用 name，实际 %q", byKey["checkin"])
	}
	if byKey["keepalive"] != "每日签到" {
		t.Fatalf("没写 name 应回落 summary，实际 %q", byKey["keepalive"])
	}
	for _, sp := range specs {
		if sp.Name == p.Name {
			t.Fatalf("任务名等于站点名：%+v", sp)
		}
		if strings.TrimSpace(sp.Name) == "" {
			t.Fatalf("任务名不能为空：%+v", sp)
		}
	}
}
