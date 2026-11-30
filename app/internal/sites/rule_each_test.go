package sites

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/netx"

	"gopkg.in/yaml.v3"
)

// 本文件只覆盖 v2.0.181 的 each 能力（严格 opt-in）。
// 老规则的回归由同包既有测试保证 —— go test ./... 会把它们一起跑。
// 所有测试函数名都带 Each，便于 go test ./internal/sites/... -run Each -v 单独跑。

// eachSignURL 给各用例造一个「带 as 占位符」的签到步骤模板，
// 方便直接对展开结果做 expand() 断言。
const eachSignURL = "https://tieba.baidu.com/sign/add?kw={{kw|urlencode}}&tbs={{tbs}}"

func eachExpandedNames(steps []StepSpec) []string {
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, s.Name)
	}
	return out
}

// 六种分隔符、首尾空白、连续分隔符、trim，以及每份副本的占位符改写。
func TestExpandEachSteps_SeparatorsTrimAndRewrite(t *testing.T) {
	raw := "  pt  \n alist ,阿里云盘;极空间，海贼王；test\tfoo  \n\n  bar\n"
	want := []string{"pt", "alist", "阿里云盘", "极空间", "海贼王", "test", "foo", "bar"}
	p := map[string]string{"bars": raw, "tbs": "TBS1"}
	steps := []StepSpec{
		{Name: "取 tbs", Method: "GET", URL: "https://tieba.baidu.com/dc/common/tbs"},
		{Name: "逐个签到", Method: "POST", URL: eachSignURL, Body: "kw={{kw|urlencode}}", Each: "bars", As: "kw"},
		{Name: "回首页", Method: "GET", URL: "https://tieba.baidu.com/"},
	}

	got := expandEachSteps(steps, p)
	if len(got) != 2+len(want) {
		t.Fatalf("展开份数应为 2+%d=%d，实际 %d（%v）",
			len(want), 2+len(want), len(got), eachExpandedNames(got))
	}
	if got[0].Name != "取 tbs" || got[len(got)-1].Name != "回首页" {
		t.Fatalf("不带 each 的步骤应原样保留在首尾，实际 %v", eachExpandedNames(got))
	}

	for i, w := range want {
		s := got[1+i]
		if s.Name != "逐个签到 · "+w {
			t.Errorf("第 %d 份 Name 应为 %q，实际 %q", i, "逐个签到 · "+w, s.Name)
		}
		wantURL := "https://tieba.baidu.com/sign/add?kw=" + url.QueryEscape(w) + "&tbs=TBS1"
		if u := expand(s.URL, p); u != wantURL {
			t.Errorf("第 %d 份 URL = %q，期望 %q", i, u, wantURL)
		}
		if b := expand(s.Body, p); b != "kw="+url.QueryEscape(w) {
			t.Errorf("第 %d 份 Body = %q，期望 %q", i, b, "kw="+url.QueryEscape(w))
		}
		if s.Each != "" || s.As != "" {
			t.Errorf("第 %d 份应清空 Each/As，实际 %q/%q", i, s.Each, s.As)
		}
	}

	// 每份副本都往同一张 p 里写了一个内部变量，值就是该项原文
	seen := map[string]bool{}
	for k, v := range p {
		if strings.HasPrefix(k, "__each_") {
			seen[v] = true
		}
	}
	for _, w := range want {
		if !seen[w] {
			t.Errorf("p 里缺少值为 %q 的内部变量", w)
		}
	}
}

// 去重且保序：重复项只保留第一次出现的位置。
func TestExpandEachSteps_DedupKeepsOrder(t *testing.T) {
	p := map[string]string{"bars": "a,b,a,c,b,d，a；d,e", "tbs": "T"}
	steps := []StepSpec{{Name: "签到", Method: "POST", URL: eachSignURL, Each: "bars", As: "kw"}}

	got := expandEachSteps(steps, p)
	want := []string{"a", "b", "c", "d", "e"}
	if len(got) != len(want) {
		t.Fatalf("去重后应有 %d 份，实际 %d（%v）", len(want), len(got), eachExpandedNames(got))
	}
	for i, w := range want {
		if got[i].Name != "签到 · "+w {
			t.Errorf("第 %d 份 Name 应为 %q，实际 %q", i, "签到 · "+w, got[i].Name)
		}
		wantURL := "https://tieba.baidu.com/sign/add?kw=" + url.QueryEscape(w) + "&tbs=T"
		if u := expand(got[i].URL, p); u != wantURL {
			t.Errorf("第 %d 份 URL = %q，期望 %q", i, u, wantURL)
		}
	}
}

// 上限 50，且截断的是尾部（保序）。
func TestExpandEachSteps_MaxFiftyItems(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 60; i++ {
		if i > 0 {
			sb.WriteByte('\n')
		}
		fmt.Fprintf(&sb, "bar%02d", i)
	}
	p := map[string]string{"bars": sb.String(), "tbs": "T"}
	steps := []StepSpec{{Name: "签到", Method: "POST", URL: eachSignURL, Each: "bars", As: "kw"}}

	got := expandEachSteps(steps, p)
	if len(got) != maxEachItems {
		t.Fatalf("最多展开 %d 份，实际 %d", maxEachItems, len(got))
	}
	for i := 0; i < maxEachItems; i++ {
		w := fmt.Sprintf("bar%02d", i)
		if got[i].Name != "签到 · "+w {
			t.Fatalf("第 %d 份应为 %q，实际 %q（截断未保序）", i, w, got[i].Name)
		}
	}
}

// 空列表：变量不存在 / 空串 / 全是分隔符与空白，都展开成 0 份。
func TestExpandEachSteps_EmptyListExpandsToZero(t *testing.T) {
	cases := []struct {
		name string
		p    map[string]string
	}{
		{"变量不存在", map[string]string{"tbs": "T"}},
		{"空串", map[string]string{"bars": ""}},
		{"只有分隔符和空白", map[string]string{"bars": "  , ; ，；\n\t "}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			steps := []StepSpec{
				{Name: "取 tbs", URL: "https://x.test/tbs"},
				{Name: "逐个签到", URL: eachSignURL, Each: "bars", As: "kw"},
			}
			got := expandEachSteps(steps, c.p)
			if len(got) != 1 {
				t.Fatalf("空列表应展开成 0 份，只剩 1 个普通步骤，实际 %d（%v）",
					len(got), eachExpandedNames(got))
			}
			if got[0].Name != "取 tbs" {
				t.Fatalf("普通步骤应原样保留，实际 %q", got[0].Name)
			}
		})
	}

	// 整条任务只有 each 步骤且列表为空 → 0 步（runSteps 会走"未定义请求步骤"早退）
	only := []StepSpec{{Name: "逐个签到", URL: eachSignURL, Each: "bars", As: "kw"}}
	if got := expandEachSteps(only, map[string]string{}); len(got) != 0 {
		t.Fatalf("整条任务只有空的 each 步骤时应展开成 0 步，实际 %d", len(got))
	}
}

// 没有 each 时：返回值是新 slice，且原 step 的字段一个都不改。
func TestExpandEachSteps_NoEachReturnsFreshSlice(t *testing.T) {
	orig := []StepSpec{
		{
			Name: "打开", Method: "GET", URL: "https://x.test/a?tbs={{tbs}}",
			Headers: map[string]string{"Cookie": "{{cookie}}"},
		},
		{
			Name: "提交", Method: "POST", URL: "https://x.test/b", Body: "a=1",
			Capture: map[string]string{"tbs": `x=(.+)`},
		},
	}
	snapshot := make([]StepSpec, len(orig))
	for i := range orig {
		snapshot[i] = orig[i]
	}

	got := expandEachSteps(orig, map[string]string{"tbs": "T", "cookie": "CK"})
	if len(got) != len(orig) {
		t.Fatalf("无 each 时步数不变，期望 %d，实际 %d", len(orig), len(got))
	}
	if &got[0] == &orig[0] {
		t.Fatal("返回值必须是新 slice，不能复用入参数组的底层数组")
	}
	for i := range orig {
		if !reflect.DeepEqual(got[i], snapshot[i]) {
			t.Errorf("第 %d 步字段被改动：got=%+v want=%+v", i, got[i], snapshot[i])
		}
	}

	// 改返回值不影响入参（值拷贝生效）
	got[0].Name = "改过"
	got[1].Body = "改过"
	if orig[0].Name != "打开" || orig[1].Body != "a=1" {
		t.Fatalf("修改返回 slice 不应影响入参，实际 %+v", orig)
	}
}

// 原 step 的 Headers 不能被污染，且每份副本都有独立的新 map。
func TestExpandEachSteps_OriginalHeadersNotPolluted(t *testing.T) {
	origHeaders := map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Referer":      "https://tieba.baidu.com/f?kw={{kw|urlencode}}",
		"Cookie":       "{{cookie}}",
		"X-Raw":        "{{ kw }}",
	}
	step := StepSpec{
		Name: "逐个签到", Method: "POST", URL: "https://tieba.baidu.com/sign/add",
		Body: "kw={{kw|urlencode}}&tbs={{tbs}}", Headers: origHeaders,
		Each: "bars", As: "kw",
	}
	steps := []StepSpec{step}
	p := map[string]string{"bars": "极空间\n海贼王", "tbs": "TBS1", "cookie": "CK1"}

	got := expandEachSteps(steps, p)
	if len(got) != 2 {
		t.Fatalf("应展开成 2 份，实际 %d", len(got))
	}

	// 原 step 一个字段都没动
	base := steps[0]
	if base.Name != "逐个签到" || base.Each != "bars" || base.As != "kw" {
		t.Fatalf("原 step 的 Name/Each/As 被改动：%+v", base)
	}
	if base.Body != "kw={{kw|urlencode}}&tbs={{tbs}}" {
		t.Errorf("原 step 的 Body 被改动：%q", base.Body)
	}
	for k, v := range map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Referer":      "https://tieba.baidu.com/f?kw={{kw|urlencode}}",
		"Cookie":       "{{cookie}}",
		"X-Raw":        "{{ kw }}",
	} {
		if base.Headers[k] != v {
			t.Errorf("原 Headers[%q] 被污染：%q，期望 %q", k, base.Headers[k], v)
		}
	}

	// 每份副本的 Headers 值各不相同（指向各自的内部变量）
	for i, w := range []string{"极空间", "海贼王"} {
		h := got[i].Headers
		if len(h) != len(origHeaders) {
			t.Errorf("第 %d 份 header 数量不对：%d", i, len(h))
		}
		if expand(h["Cookie"], p) != "CK1" {
			t.Errorf("第 %d 份 {{cookie}} 不应受影响，实际 %q", i, expand(h["Cookie"], p))
		}
		if v := expand(h["X-Raw"], p); v != w {
			t.Errorf("第 %d 份 {{ kw }} 应得到 %q，实际 %q", i, w, v)
		}
		wantRef := "https://tieba.baidu.com/f?kw=" + url.QueryEscape(w)
		if v := expand(h["Referer"], p); v != wantRef {
			t.Errorf("第 %d 份 Referer = %q，期望 %q", i, v, wantRef)
		}
		wantBody := "kw=" + url.QueryEscape(w) + "&tbs=TBS1"
		if v := expand(got[i].Body, p); v != wantBody {
			t.Errorf("第 %d 份 Body = %q，期望 %q", i, v, wantBody)
		}
	}
	if got[0].Headers["X-Raw"] == got[1].Headers["X-Raw"] {
		t.Fatal("两份副本的 header 模板必须指向不同的内部变量")
	}

	// 改一份副本的 header，不影响另一份，也不影响原 step —— 证明是不同 map
	got[0].Headers["X-Raw"] = "MUTATED"
	if got[1].Headers["X-Raw"] == "MUTATED" {
		t.Fatal("两份副本共享了同一张 Headers map")
	}
	if base.Headers["X-Raw"] != "{{ kw }}" || origHeaders["X-Raw"] != "{{ kw }}" {
		t.Fatal("展开写回了原 step 的 Headers map")
	}
}

// 占位符改写 + expand 组合：urlencode 过滤、原文、其它占位符不受影响。
func TestExpandEachSteps_PlaceholderRewriteWithExpand(t *testing.T) {
	const jiKongJian = "%E6%9E%81%E7%A9%BA%E9%97%B4" // url.QueryEscape("极空间")
	p := map[string]string{
		"bars":    "极空间\n海贼王",
		"tbs":     "TBS_VALUE",
		"cookie":  "CK_VALUE",
		"keyword": "KEYWORD_VALUE",
		"kw2":     "KW2_VALUE",
	}
	step := StepSpec{
		Name: "逐个签到", Method: "POST",
		URL:  "https://x.test/sign?a={{kw|urlencode}}&b={{kw}}&c={{ kw }}&tbs={{tbs}}&keyword={{keyword}}&kw2={{kw2}}",
		Body: "kw={{kw|urlencode}}&raw={{kw}}&tbs={{tbs}}&cookie={{cookie}}",
		Headers: map[string]string{
			"Referer": "https://x.test/f?kw={{ kw |urlencode }}",
			"Cookie":  "{{cookie}}",
			"X-Raw":   "{{ kw }}",
		},
		Each: "bars", As: "kw",
	}

	got := expandEachSteps([]StepSpec{step}, p)
	if len(got) != 2 {
		t.Fatalf("应展开成 2 份，实际 %d", len(got))
	}

	// 第一项：中文「极空间」的 UTF-8 百分号编码
	wantURL := "https://x.test/sign?a=" + jiKongJian + "&b=极空间&c=极空间" +
		"&tbs=TBS_VALUE&keyword=KEYWORD_VALUE&kw2=KW2_VALUE"
	if u := expand(got[0].URL, p); u != wantURL {
		t.Errorf("URL = %q，期望 %q", u, wantURL)
	}
	wantBody := "kw=" + jiKongJian + "&raw=极空间&tbs=TBS_VALUE&cookie=CK_VALUE"
	if b := expand(got[0].Body, p); b != wantBody {
		t.Errorf("Body = %q，期望 %q", b, wantBody)
	}
	if v := expand(got[0].Headers["Referer"], p); v != "https://x.test/f?kw="+jiKongJian {
		t.Errorf("带空格的 {{ kw |urlencode }} = %q，期望编码 %q", v, jiKongJian)
	}
	if v := expand(got[0].Headers["Cookie"], p); v != "CK_VALUE" {
		t.Errorf("{{cookie}} 不应受影响，实际 %q", v)
	}
	if v := expand(got[0].Headers["X-Raw"], p); v != "极空间" {
		t.Errorf("{{ kw }} 应得到原文「极空间」，实际 %q", v)
	}

	// 第二项：海贼王，且与第一项不串值
	hzEnc := url.QueryEscape("海贼王")
	if u := expand(got[1].URL, p); !strings.Contains(u, "a="+hzEnc) || !strings.Contains(u, "b=海贼王") {
		t.Errorf("第 2 份 URL 应带「海贼王」及其编码，实际 %q", u)
	}
	if v := expand(got[1].Headers["X-Raw"], p); v != "海贼王" {
		t.Errorf("第 2 份 {{ kw }} 应为「海贼王」，实际 %q", v)
	}
	if v := expand(got[1].Headers["Cookie"], p); v != "CK_VALUE" {
		t.Errorf("第 2 份 {{cookie}} 不应受影响，实际 %q", v)
	}
}

// As 缺省时占位符变量名为 item。
func TestExpandEachSteps_DefaultAsIsItem(t *testing.T) {
	p := map[string]string{"bars": "极空间"}
	steps := []StepSpec{
		{Name: "签到", Method: "POST", URL: "https://x.test/?kw={{item|urlencode}}", Each: "bars"},
	}
	got := expandEachSteps(steps, p)
	if len(got) != 1 {
		t.Fatalf("应展开成 1 份，实际 %d", len(got))
	}
	want := "https://x.test/?kw=%E6%9E%81%E7%A9%BA%E9%97%B4"
	if u := expand(got[0].URL, p); u != want {
		t.Fatalf("缺省 as=item 时应展开成 %q，实际 %q", want, u)
	}
}

// 副本清空 Each/As：再展开一次不会再变多（防二次展开）。
func TestExpandEachSteps_NoDoubleExpansion(t *testing.T) {
	p := map[string]string{"bars": "a\nb"}
	steps := []StepSpec{
		{Name: "签到", Method: "POST", URL: "https://x.test/?kw={{kw}}", Each: "bars", As: "kw"},
	}
	once := expandEachSteps(steps, p)
	if len(once) != 2 {
		t.Fatalf("首次应展开成 2 份，实际 %d", len(once))
	}
	twice := expandEachSteps(once, p)
	if len(twice) != len(once) {
		t.Fatalf("二次展开不应再变多，实际 %d → %d", len(once), len(twice))
	}
	for i := range once {
		if !reflect.DeepEqual(once[i], twice[i]) {
			t.Errorf("第 %d 份二次展开后内容变了：%+v → %+v", i, once[i], twice[i])
		}
	}
}

// 端到端：runSteps 里 1 个普通 GET + 1 个带 each 的 POST。
// 验请求次数、每条 body 的 kw 编码、响应素材数量、副本 Name。
func TestExpandEachSteps_EndToEndRunSteps(t *testing.T) {
	type request struct {
		method string
		url    string
		body   string
		header http.Header
	}
	var mu sync.Mutex
	var gets, posts []request

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rec := request{
			method: r.Method, url: r.URL.String(),
			body: string(raw), header: r.Header.Clone(),
		}
		mu.Lock()
		if r.Method == http.MethodPost {
			posts = append(posts, rec)
		} else {
			gets = append(gets, rec)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<html>签到成功</html>`)
	}))
	defer srv.Close()

	bars := []string{"极空间", "海贼王", "pt"}
	// 混合换行 / 中文逗号 / 英文分号，并夹一个重复项（应被去重）
	list := "极空间\n海贼王，pt;极空间"
	steps := []StepSpec{
		{Name: "取 tbs", Method: "GET", URL: srv.URL + "/dc/common/tbs?tbs={{tbs}}"},
		{
			Name: "逐个签到", Method: "POST", URL: srv.URL + "/sign/add",
			Body: "ie=utf-8&kw={{kw|urlencode}}&tbs={{tbs}}",
			Headers: map[string]string{
				"Content-Type": "application/x-www-form-urlencoded",
				"Referer":      srv.URL + "/f?kw={{kw|urlencode}}",
				"Cookie":       "{{cookie}}",
			},
			Each: "bars", As: "kw", EachDelayMs: 1,
		},
	}
	check := CheckSpec{Success: []string{"签到成功"}}
	site := NewRuleSite(RulePack{
		ID: "each-e2e", Name: "逐吧签到", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
			Steps: steps, Check: check,
		}},
	}, netx.New())

	p := map[string]string{"bars": list, "tbs": "TBS123", "cookie": "CK123"}
	res, resps, err := site.runSteps(context.Background(), steps, check, p, false)
	if err != nil {
		t.Fatalf("runSteps 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("应判定成功，实际 %q（%s / %s）", res.Status, res.Message, res.Detail)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gets) != 1 {
		t.Fatalf("普通 GET 步骤应只发 1 次，实际 %d", len(gets))
	}
	if len(posts) != len(bars) {
		t.Fatalf("带 each 的 POST 应发 %d 次，实际 %d", len(bars), len(posts))
	}
	for i, name := range bars {
		rec := posts[i]
		if rec.method != http.MethodPost {
			t.Errorf("第 %d 条应为 POST，实际 %s", i, rec.method)
		}
		wantKW := url.QueryEscape(name)
		if !strings.Contains(rec.body, "kw="+wantKW) {
			t.Errorf("第 %d 条 body 的 kw 应为 %q，实际 body=%q", i, wantKW, rec.body)
		}
		form, perr := url.ParseQuery(rec.body)
		if perr != nil {
			t.Errorf("第 %d 条 body 不是合法表单: %v", i, perr)
		} else {
			if form.Get("kw") != name {
				t.Errorf("第 %d 条 kw 解码后应为 %q，实际 %q", i, name, form.Get("kw"))
			}
			if form.Get("tbs") != "TBS123" {
				t.Errorf("第 %d 条 tbs 应为 TBS123，实际 %q", i, form.Get("tbs"))
			}
		}
		if !strings.Contains(rec.header.Get("Referer"), "kw="+wantKW) {
			t.Errorf("第 %d 条 Referer 应带 %q，实际 %q", i, wantKW, rec.header.Get("Referer"))
		}
		if got := rec.header.Get("Cookie"); got != "CK123" {
			t.Errorf("第 %d 条 Cookie 应为 CK123，实际 %q", i, got)
		}
	}

	// bodies（每步一条响应素材）长度 = 1 + N；resps 与 LastStepBodies 都应与之一致
	want := 1 + len(bars)
	if len(resps) != want {
		t.Fatalf("响应素材数量应为 %d，实际 %d", want, len(resps))
	}
	if n := len(site.LastStepBodies()); n != want {
		t.Fatalf("LastStepBodies 数量应为 %d，实际 %d", want, n)
	}
	if resps[0].Name != "取 tbs" {
		t.Errorf("第 0 步 Name 应为「取 tbs」，实际 %q", resps[0].Name)
	}
	for i, name := range bars {
		wantName := "逐个签到 · " + name
		if resps[1+i].Name != wantName {
			t.Errorf("第 %d 份副本 Name 应为 %q，实际 %q", 1+i, wantName, resps[1+i].Name)
		}
	}
}

// YAML 契约：前面用例都是直接构造 StepSpec，这里补上规则文件那一层 ——
// 规则里写 each/as，经 yaml.Unmarshal → resolveTasks → expandEachSteps → expand
// 整条链路必须真的生效（yaml tag 写错的话前面所有测试都不会发现）。
func TestExpandEachSteps_YAMLContract(t *testing.T) {
	const doc = `
id: tieba-demo
name: 贴吧签到
fields:
- key: bars
  label: 要签到的吧名
  type: textarea
- key: cookie
  label: Cookie
defaultTask: checkin
tasks:
- key: checkin
  name: 每日签到
  type: checkin
  steps:
  - name: 逐个签到
    method: POST
    url: https://tieba.baidu.com/sign/add
    each: bars
    as: kw
    eachDelayMs: 350
    body: 'ie=utf-8&kw={{kw|urlencode}}&tbs={{tbs}}'
    headers:
      referer: https://tieba.baidu.com/f?kw={{kw|urlencode}}
      cookie: '{{cookie}}'
  check:
    success: ['"no":0']
`
	var pack RulePack
	if err := yaml.Unmarshal([]byte(doc), &pack); err != nil {
		t.Fatalf("解析规则失败: %v", err)
	}
	tasks, defKey, _ := resolveTasks(pack)
	if defKey != "checkin" || len(tasks) != 1 || len(tasks[0].Steps) != 1 {
		t.Fatalf("resolveTasks 结果不对：def=%q tasks=%d", defKey, len(tasks))
	}
	st := tasks[0].Steps[0]
	if st.Each != "bars" || st.As != "kw" || st.EachDelayMs != 350 {
		t.Fatalf("yaml tag 没生效：Each=%q As=%q EachDelayMs=%d", st.Each, st.As, st.EachDelayMs)
	}

	p := map[string]string{"bars": "极空间\n海贼王", "tbs": "TBS1", "cookie": "CK1"}
	got := expandEachSteps(tasks[0].Steps, p)
	if len(got) != 2 {
		t.Fatalf("应展开成 2 份，实际 %d", len(got))
	}
	for i, s := range got {
		if s.EachDelayMs != 350 {
			t.Errorf("副本 %d 应保留 eachDelayMs=350，实际 %d", i, s.EachDelayMs)
		}
	}
	// 不带 each 的老步骤不能被凭空加上间隔，否则 550 条老规则每次执行都变慢。
	plain := expandEachSteps([]StepSpec{{Name: "普通步骤", URL: "https://x/"}}, p)
	if len(plain) != 1 || plain[0].EachDelayMs != 0 {
		t.Fatalf("普通步骤不应有间隔：%+v", plain)
	}
	const jiKongJian = "%E6%9E%81%E7%A9%BA%E9%97%B4"
	wantBody := "ie=utf-8&kw=" + jiKongJian + "&tbs=TBS1"
	if b := expand(got[0].Body, p); b != wantBody {
		t.Errorf("Body = %q，期望 %q", b, wantBody)
	}
	if h := expand(got[0].Headers["cookie"], p); h != "CK1" {
		t.Errorf("{{cookie}} 不应受影响，实际 %q", h)
	}
	wantRef := "https://tieba.baidu.com/f?kw=" + jiKongJian
	if h := expand(got[0].Headers["referer"], p); h != wantRef {
		t.Errorf("Referer = %q，期望 %q", h, wantRef)
	}
	if got[0].Each != "" || got[0].As != "" {
		t.Errorf("副本应清空 Each/As，实际 %q/%q", got[0].Each, got[0].As)
	}
}

// runSteps 真的按 EachDelayMs 在每份副本发出前 sleep。
// 上面的用例只验了字段传播；这条验「字段接进了执行循环」，防止只加字段忘了 sleep。
func TestExpandEachSteps_RunStepsSleepsBetweenCopies(t *testing.T) {
	const delayMs = 20
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<html>签到成功</html>`)
	}))
	defer srv.Close()

	steps := []StepSpec{
		{
			Name: "逐个签到", Method: "GET", URL: srv.URL + "/sign?kw={{kw}}",
			Each: "bars", As: "kw", EachDelayMs: delayMs,
		},
	}
	check := CheckSpec{Success: []string{"签到成功"}}
	site := NewRuleSite(RulePack{
		ID: "each-delay", Name: "间隔示例", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Type: model.TypeCheckin, Steps: steps, Check: check,
		}},
	}, netx.New())
	p := map[string]string{"bars": "a\nb\nc"}

	start := time.Now()
	res, resps, err := site.runSteps(context.Background(), steps, check, p, false)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("runSteps 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("应判定成功，实际 %q（%s）", res.Status, res.Message)
	}
	if len(resps) != 3 {
		t.Fatalf("应展开成 3 步，实际 %d", len(resps))
	}
	// 3 份副本各 sleep delayMs（含第一份），总耗时至少 3*delayMs。
	// 下限断言：Go 的 time.Sleep 保证至少睡够，只会更长不会更短，不会 flaky。
	minElapsed := time.Duration(3*delayMs) * time.Millisecond
	if elapsed < minElapsed {
		t.Fatalf("3 份副本各延时 %dms，耗时应 >= %v，实际 %v（sleep 没接进 runSteps？）",
			delayMs, minElapsed, elapsed)
	}
}
