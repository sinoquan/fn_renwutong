package sites

import (
	"strings"
	"testing"

	"renwutong/internal/model"
)

func step(url string) StepSpec { return StepSpec{Method: "GET", URL: url} }

func okCheck() CheckSpec { return CheckSpec{Success: []string{"成功"}} }

func TestResolveTasksLegacyRule(t *testing.T) {
	p := RulePack{
		ID: "audiences", Name: "Audiences",
		Steps: []StepSpec{step("https://audiences.me/attendance.php")},
		Check: okCheck(),
	}
	tasks, def, warns := resolveTasks(p)
	if len(warns) != 0 {
		t.Fatalf("老规则不该产生任何警告，实际 %v", warns)
	}
	if len(tasks) != 1 || def != "default" {
		t.Fatalf("期望 1 条 default 任务，实际 %d / %q", len(tasks), def)
	}
	if tasks[0].Type != model.TypeCheckin {
		t.Fatalf("地址含 attendance，类型应为 checkin，实际 %q", tasks[0].Type)
	}
}

func TestResolveTasksKeepaliveInference(t *testing.T) {
	p := RulePack{
		ID: "keep", Name: "Keep",
		Steps: []StepSpec{step("https://example.com/")},
		Check: CheckSpec{Success: []string{"ok"}},
	}
	tasks, _, _ := resolveTasks(p)
	if len(tasks) != 1 || tasks[0].Type != model.TypeKeepalive {
		t.Fatalf("单个 GET 根路径应为 keepalive，实际 %+v", tasks)
	}
}

func TestResolveTasksEmptyLegacy(t *testing.T) {
	tasks, def, warns := resolveTasks(RulePack{ID: "x", Name: "X"})
	if tasks != nil || def != "" || len(warns) != 0 {
		t.Fatalf("没有 steps 的老规则应返回 nil 且无警告，实际 %+v %q %v", tasks, def, warns)
	}
}

func TestResolveTasksValidation(t *testing.T) {
	p := RulePack{
		ID: "multi", Name: "Multi",
		Tasks: []RuleTask{
			{Key: "checkin", Name: "签到", Type: model.TypeCheckin,
				Steps: []StepSpec{step("https://a.test/sign")}, Check: okCheck()},
			// key 不合法 → 跳过
			{Key: "Bad-Key", Steps: []StepSpec{step("https://a.test/x")}, Check: okCheck()},
			// key 重复 → 跳过
			{Key: "checkin", Steps: []StepSpec{step("https://a.test/y")}, Check: okCheck()},
			// 没有 steps → 跳过
			{Key: "nosteps", Check: okCheck()},
			// check 全空 → 跳过
			{Key: "nocheck", Steps: []StepSpec{step("https://a.test/z")}},
			// type 不在枚举 → 降级 custom，但不跳过
			{Key: "weird", Type: "voodoo",
				Steps: []StepSpec{step("https://a.test/w")}, Check: okCheck()},
		},
	}
	tasks, def, warns := resolveTasks(p)
	if len(tasks) != 2 {
		t.Fatalf("期望保留 2 条任务（checkin + weird），实际 %d: %+v", len(tasks), tasks)
	}
	if def != "checkin" {
		t.Fatalf("默认任务应为 checkin，实际 %q", def)
	}
	if tasks[1].Key != "weird" || tasks[1].Type != model.TypeCustom {
		t.Fatalf("未知 type 应降级 custom，实际 %+v", tasks[1])
	}
	if len(warns) != 5 {
		t.Fatalf("期望 5 条警告（非法 key / 重复 / 缺 steps / 缺 check / type 降级），实际 %d: %v", len(warns), warns)
	}
	if got := strings.Join(warns, "\n"); !strings.Contains(got, "voodoo") {
		t.Fatalf("未知 type 应有一条降级警告，实际 %v", warns)
	}
}

func TestResolveTasksAllSkipped(t *testing.T) {
	p := RulePack{ID: "bad", Name: "Bad", Tasks: []RuleTask{
		{Key: "a"}, {Key: "b"},
	}}
	tasks, def, warns := resolveTasks(p)
	if tasks != nil || def != "" {
		t.Fatalf("全部跳过时应返回 nil，实际 %+v %q", tasks, def)
	}
	if len(warns) == 0 {
		t.Fatal("全部跳过应留下警告")
	}
}

func TestDefaultTaskResolutionOrder(t *testing.T) {
	base := []RuleTask{
		{Key: "reward", Type: model.TypeReward, Steps: []StepSpec{step("https://a.test/bonus")}, Check: okCheck()},
		{Key: "checkin", Type: model.TypeCheckin, Steps: []StepSpec{step("https://a.test/sign")}, Check: okCheck()},
		{Key: "game", Type: model.TypeGame, Steps: []StepSpec{step("https://a.test/game")}, Check: okCheck()},
	}
	// 1) 显式声明优先
	_, def, _ := resolveTasks(RulePack{ID: "a", Name: "A", DefaultTask: "game", Tasks: base})
	if def != "game" {
		t.Fatalf("defaultTask 显式声明应生效，实际 %q", def)
	}
	// 2) 未声明 → 第一个 checkin
	_, def, _ = resolveTasks(RulePack{ID: "a", Name: "A", Tasks: base})
	if def != "checkin" {
		t.Fatalf("未声明时应取第一个 checkin，实际 %q", def)
	}
	// 3) 没有 checkin → tasks[0]
	noCheckin := base[:1]
	_, def, _ = resolveTasks(RulePack{ID: "a", Name: "A", Tasks: noCheckin})
	if def != "reward" {
		t.Fatalf("没有 checkin 时应取 tasks[0]，实际 %q", def)
	}
	// 4) defaultTask 指向不存在的 key → 落回规则
	_, def, _ = resolveTasks(RulePack{ID: "a", Name: "A", DefaultTask: "gone", Tasks: base})
	if def != "checkin" {
		t.Fatalf("defaultTask 指向不存在的 key 时应落回 checkin，实际 %q", def)
	}
}

func TestResolveResultsValidation(t *testing.T) {
	specs := []RuleResult{
		// 正常
		{Key: "a", From: "body", Pattern: `a=(\d+)`, Primary: true},
		// 0 组 → 丢
		{Key: "nogroup", From: "body", Pattern: `a=\d+`},
		// 2 组 → 丢
		{Key: "twogroup", From: "body", Pattern: `(a)=(\d+)`},
		// 编译失败 → 丢
		{Key: "badre", From: "body", Pattern: `([`},
		// from=header 缺 name → 丢
		{Key: "noname", From: "header"},
		// from=json 缺 path → 丢
		{Key: "nopath", From: "json"},
		// from 不支持 → 丢
		{Key: "badfrom", From: "ftp", Pattern: `(\d+)`},
		// step 越界 → 回退到最后一步，不丢
		{Key: "farstep", From: "body", Step: 9, Pattern: `b=(\d+)`},
		// 第二个 primary → 降级
		{Key: "b", From: "body", Pattern: `b=(\d+)`, Primary: true, ShowTrend: true},
	}
	got, warns := resolveResults(specs, 2)
	if len(got) != 3 {
		t.Fatalf("期望保留 3 项（a / farstep / b），实际 %d: %v", len(got), keysOf(got))
	}
	if got[0].Spec.Primary != true {
		t.Fatal("a 应该保留 primary")
	}
	if got[2].Spec.Primary != false {
		t.Fatal("第二个 primary 应降级为 false")
	}
	if got[1].Spec.Step != 1 {
		t.Fatalf("越界 step 应回退到 1，实际 %d", got[1].Spec.Step)
	}
	if len(warns) != 8 {
		t.Fatalf("期望 8 条警告，实际 %d: %v", len(warns), warns)
	}
}

func keysOf(rs []resolvedResult) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Spec.Key)
	}
	return out
}

func TestTaskSpecsHideImplementation(t *testing.T) {
	p := RulePack{ID: "s", Name: "S", Tasks: []RuleTask{{
		Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
		Steps: []StepSpec{step("https://a.test/sign")}, Check: okCheck(),
		Result: []RuleResult{{Key: "streak", Label: "连续签到", Type: "number",
			Unit: "天", From: "body", Pattern: `(\d+)`, Primary: true, ShowTrend: true}},
	}}}
	tasks, def, _ := resolveTasks(p)
	specs := taskSpecs(tasks, def)
	if len(specs) != 1 {
		t.Fatalf("期望 1 条 spec，实际 %d", len(specs))
	}
	s := specs[0]
	if s.TypeLabel != "签到" || !s.IsDefault {
		t.Fatalf("spec 元信息不对: %+v", s)
	}
	if len(s.Result) != 1 || s.Result[0].Label != "连续签到" || !s.Result[0].Primary {
		t.Fatalf("result schema 不对: %+v", s.Result)
	}
}
