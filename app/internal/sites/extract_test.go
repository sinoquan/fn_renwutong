package sites

import (
	"net/http"
	"os"
	"regexp"
	"testing"

	"renwutong/internal/model"

	"gopkg.in/yaml.v3"
)

func TestParseNumber(t *testing.T) {
	cases := []struct {
		in     string
		want   float64
		wantOK bool
	}{
		{"1,234", 1234, true},
		{"1.2万", 12000, true},
		{"+12", 12, true},
		{"-3", -3, true},
		{"1.5亿", 150000000, true},
		{"3.5K", 3500, true},
		{"88%", 88, true},
		{"88％", 88, true},
		{" 12 ", 12, true},
		{"12GB", 0, false},
		{"", 0, false},
		{"暂无", 0, false},
		{"万", 0, false},
	}
	for _, c := range cases {
		got, ok := parseNumber(c.in)
		if ok != c.wantOK {
			t.Errorf("parseNumber(%q) ok=%v, want %v", c.in, ok, c.wantOK)
			continue
		}
		if ok && got != c.want {
			t.Errorf("parseNumber(%q)=%v, want %v", c.in, got, c.want)
		}
	}
}

// 数字被实体/标签夹断时必须靠 htmlToText 兜住，否则 310 条规则里
// 大量"<span>12</span> 天"的写法都抽不到。
func TestBodyExtractorFallsBackToText(t *testing.T) {
	rr := resolvedResult{
		Spec: RuleResult{Key: "streak", Type: "number"},
		ex:   bodyExtractor{step: 0, re: mustRe(t, `连续签到\s*[:：]?\s*(\d+)\s*天`)},
	}
	resps := []stepResp{{Body: `<div>连续签到&nbsp;：<b>12</b>&nbsp;天</div>`}}
	v, ok := rr.extract(resps)
	if !ok {
		t.Fatal("期望抽到值，实际没取到")
	}
	if !v.HasNum || v.Num != 12 {
		t.Fatalf("期望 12，实际 num=%v hasNum=%v", v.Num, v.HasNum)
	}
}

func TestHeaderExtractor(t *testing.T) {
	rr := resolvedResult{
		Spec: RuleResult{Key: "uid", Type: "text"},
		ex:   headerExtractor{step: 0, name: "x-user-id", re: mustRe(t, `(\d+)`)},
	}
	h := http.Header{}
	h.Set("X-User-Id", "uid-88231")
	v, ok := rr.extract([]stepResp{{Header: h}})
	if !ok || v.Text != "88231" {
		t.Fatalf("期望 88231，实际 ok=%v text=%q", ok, v.Text)
	}
}

func TestJSONExtractor(t *testing.T) {
	body := `{"data":{"total":3,"list":[{"amount":8.5,"expireAt":"2026-12-01"}]}}`
	rr := resolvedResult{
		Spec: RuleResult{Key: "max_amount", Type: "money"},
		ex:   jsonExtractor{step: 0, path: []string{"data", "list", "0", "amount"}},
	}
	v, ok := rr.extract([]stepResp{{Body: body}})
	if !ok || !v.HasNum || v.Num != 8.5 {
		t.Fatalf("期望 8.5，实际 ok=%v num=%v", ok, v.Num)
	}
	if v.Raw != "8.5" {
		t.Fatalf("raw 期望 8.5，实际 %q", v.Raw)
	}
	// 整数不能打印成 1234.000000
	intRR := resolvedResult{
		Spec: RuleResult{Key: "total", Type: "number"},
		ex:   jsonExtractor{step: 0, path: []string{"data", "total"}},
	}
	iv, ok := intRR.extract([]stepResp{{Body: body}})
	if !ok || iv.Text != "3" {
		t.Fatalf("整数期望文本 3，实际 %q", iv.Text)
	}
}

func TestURLExtractor(t *testing.T) {
	rr := resolvedResult{
		Spec: RuleResult{Key: "sign", Type: "text"},
		ex:   urlExtractor{step: 0, re: mustRe(t, `from=([a-z]+)`)},
	}
	v, ok := rr.extract([]stepResp{{URL: "https://x.test/api/profile?from=daily"}})
	if !ok || v.Text != "daily" {
		t.Fatalf("期望 daily，实际 ok=%v text=%q", ok, v.Text)
	}
}

// 抽不到的字段必须整条消失，绝不能产生 0 或空串。
func TestExtractAllDropsMissing(t *testing.T) {
	results := []resolvedResult{
		{Spec: RuleResult{Key: "a", Type: "number"}, ex: bodyExtractor{step: 0, re: mustRe(t, `a=(\d+)`)}},
		{Spec: RuleResult{Key: "b", Type: "number"}, ex: bodyExtractor{step: 0, re: mustRe(t, `b=(\d+)`)}},
	}
	got := extractAll(results, []stepResp{{Body: "a=7"}})
	if len(got) != 1 || got[0].Key != "a" {
		t.Fatalf("期望只落 a 一项，实际 %+v", got)
	}
}

func mustRe(t *testing.T, p string) *regexp.Regexp {
	t.Helper()
	re, err := compileSingleGroupPattern(p)
	if err != nil {
		t.Fatalf("编译 %q 失败: %v", p, err)
	}
	return re
}

// 示例规则是本包最重要的"文档"，这里直接拿它当测试数据，
// 保证样例里的每条 pattern / path 都是真的能抽出值来的。
func TestSampleRulesExtractAllFields(t *testing.T) {
	pack := loadSample(t, "../../rules-sample/hdhome.yaml")
	tasks, defKey, warns := resolveTasks(pack)
	if len(warns) != 0 {
		t.Fatalf("示例规则不应有警告，实际 %v", warns)
	}
	if len(tasks) != 2 {
		t.Fatalf("期望 2 条任务，实际 %d", len(tasks))
	}
	if defKey != "checkin" {
		t.Fatalf("defaultTask 期望 checkin，实际 %q", defKey)
	}
	if TaskTypeLabel(tasks[0].Type) != "签到" || tasks[1].Type != "reward" {
		t.Fatalf("任务类型解析不对: %q %q", tasks[0].Type, tasks[1].Type)
	}

	// 任务 1：签到，一步，两个字段
	checkin := tasks[0]
	if !checkin.Results[0].Spec.Primary {
		t.Fatalf("streak 应该是 primary")
	}
	got := extractAll(checkin.Results, []stepResp{{
		Body: `<table><tr><td>连续签到&nbsp;：<b>12</b>&nbsp;天</td></tr><tr><td>获得 3.5 魔力</td></tr></table>`,
	}})
	if len(got) != 2 {
		t.Fatalf("签到任务期望抽到 2 个字段，实际 %+v", got)
	}
	if got[0].Key != "streak" || got[0].Num != 12 {
		t.Fatalf("streak 期望 12，实际 %+v", got[0])
	}
	if got[1].Key != "today_bonus" || got[1].Num != 3.5 {
		t.Fatalf("today_bonus 期望 3.5，实际 %+v", got[1])
	}

	// 任务 2：领魔力，两段式 + 响应头
	reward := tasks[1]
	if len(reward.Results) != 3 {
		t.Fatalf("领魔力任务期望 3 个字段，实际 %d", len(reward.Results))
	}
	h := http.Header{}
	h.Set("x-user-id", "12345")
	resps := []stepResp{
		{Body: `领取成功，获得 5 魔力`},
		{Body: `魔力值：1,234`, Header: h},
	}
	got = extractAll(reward.Results, resps)
	if len(got) != 3 {
		t.Fatalf("期望 3 个字段全部抽到，实际 %+v", got)
	}
	if got[0].Key != "claimed" || got[0].Num != 5 {
		t.Fatalf("claimed 期望 5（来自 step 0），实际 %+v", got[0])
	}
	if got[1].Key != "magic_total" || got[1].Num != 1234 {
		t.Fatalf("magic_total 期望 1234（来自 step 1），实际 %+v", got[1])
	}
	if got[2].Key != "uid" || got[2].Text != "12345" {
		t.Fatalf("uid 期望 12345（来自 header），实际 %+v", got[2])
	}
}

func TestCouponSampleExtractsJSON(t *testing.T) {
	pack := loadSample(t, "../../rules-sample/coupon-demo.yaml")
	tasks, defKey, warns := resolveTasks(pack)
	if len(warns) != 0 {
		t.Fatalf("示例规则不应有警告，实际 %v", warns)
	}
	if len(tasks) != 1 || defKey != "coupon" {
		t.Fatalf("期望 1 条 coupon 任务，实际 %d / %q", len(tasks), defKey)
	}
	body := `{"data":{"total":3,"list":[{"amount":8.5,"expireAt":"2026-12-01"}]}}`
	got := extractAll(tasks[0].Results, []stepResp{{Body: body}})
	if len(got) != 3 {
		t.Fatalf("期望抽到 3 个字段，实际 %+v", got)
	}
	if got[0].Num != 3 || got[1].Num != 8.5 || got[2].Text != "2026-12-01" {
		t.Fatalf("字段值不对: %+v", got)
	}
}

func TestTwoPhaseSampleExtractsFourWays(t *testing.T) {
	pack := loadSample(t, "../../rules-sample/two-phase-demo.yaml")
	tasks, _, warns := resolveTasks(pack)
	if len(warns) != 0 {
		t.Fatalf("示例规则不应有警告，实际 %v", warns)
	}
	if len(tasks) != 1 || len(tasks[0].Results) != 5 {
		t.Fatalf("期望 1 条任务 5 个字段，实际 %d 条 / %d 字段", len(tasks), len(tasks[0].Results))
	}
	h := http.Header{}
	h.Set("x-request-id", "req-77")
	resps := []stepResp{
		{Body: `领取成功，获得 9 金币`},
		{Body: `余额&nbsp;: <b>1,024</b> 金币`,
			Header: h, URL: "https://example-demo.com/api/profile?from=daily"},
		{Body: `{"data":{"list":[{"level":7}]}}`},
	}
	got := extractAll(tasks[0].Results, resps)
	if len(got) != 5 {
		t.Fatalf("期望 5 个字段全部抽到，实际 %+v", got)
	}
	byKey := map[string]model.ResultValue{}
	for _, v := range got {
		byKey[v.Key] = v
	}
	// 数值字段看 Num（原文里的千分位不影响数值），文本字段看 Text
	wantNum := map[string]float64{"applied": 9, "balance": 1024, "level": 7}
	for k, w := range wantNum {
		if !byKey[k].HasNum || byKey[k].Num != w {
			t.Errorf("字段 %s 期望数值 %v，实际 %+v", k, w, byKey[k])
		}
	}
	wantText := map[string]string{"request_id": "req-77", "sign": "daily"}
	for k, w := range wantText {
		if byKey[k].Text != w {
			t.Errorf("字段 %s 期望 %q，实际 %q", k, w, byKey[k].Text)
		}
	}
}

func loadSample(t *testing.T, path string) RulePack {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取示例规则失败: %v", err)
	}
	var p RulePack
	if err := yaml.Unmarshal(b, &p); err != nil {
		t.Fatalf("解析示例规则失败: %v", err)
	}
	return p
}
