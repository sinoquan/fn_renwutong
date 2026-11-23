package sites

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"renwutong/internal/model"
)

// fakeRunner 是 BrowserRunner 的测试替身：不碰网络、不碰浏览器。
type fakeRunner struct {
	body    string
	bodies  map[string]string // 按 URL 前缀给不同 body（便于验证多步 capture）
	status  int
	cookies []*http.Cookie
	err     error
	gotURL  string
	gotSpec BrowserSpec
	calls   int
}

func (f *fakeRunner) Available(ctx context.Context) (bool, string) { return true, "" }

func (f *fakeRunner) RunStep(ctx context.Context, spec BrowserSpec, vars map[string]string, cookies []*http.Cookie) (BrowserResult, error) {
	f.calls++
	f.gotSpec = spec
	f.gotURL = spec.URL
	if f.err != nil {
		return BrowserResult{}, f.err
	}
	body := f.body
	for prefix, b := range f.bodies {
		if strings.HasPrefix(spec.URL, prefix) {
			body = b
			break
		}
	}
	return BrowserResult{URL: spec.URL, Status: f.status, Body: body, Cookies: f.cookies}, nil
}

func newTestSite(br BrowserRunner) *RuleSite {
	r := &RuleSite{pack: RulePack{ID: "test", Name: "测试"}}
	r.br = br
	return r
}

// 没有注入 runner 时，浏览器步骤必须明确失败，且**不得**退回 HTTP。
func TestBrowserStepWithoutRunner(t *testing.T) {
	r := newTestSite(nil)
	steps := []StepSpec{{Name: "打开", Transport: "browser", URL: "https://example.com/"}}
	res, _, err := r.runSteps(context.Background(), steps, CheckSpec{}, map[string]string{}, false)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.Status != model.StatusFailed {
		t.Fatalf("status = %q, want failed", res.Status)
	}
	if !strings.Contains(res.Detail, "reason=browser_unavailable") {
		t.Fatalf("detail = %q, 期望包含 reason=browser_unavailable", res.Detail)
	}
}

// 浏览器步骤的产出必须走原有的判定：already / not_login / success 三态都由 judgeAll 决定。
func TestBrowserStepSharesJudge(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{"<html>今天已签到，明天再来</html>", model.StatusAlready},
		{"<html><a href=\"login.php\">请登录</a></html>", model.StatusNotLogin},
		{"<html>签到成功 +5 金币</html>", model.StatusSuccess},
	}
	for _, c := range cases {
		r := newTestSite(&fakeRunner{body: c.body, status: 200})
		steps := []StepSpec{{Name: "打开", Transport: "browser", URL: "https://example.com/"}}
		check := CheckSpec{
			Success:  []string{"签到成功"},
			Already:  []string{"已签到"},
			NotLogin: []string{"请登录"},
		}
		res, _, err := r.runSteps(context.Background(), steps, check, map[string]string{}, false)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != c.want {
			t.Fatalf("body=%q status=%q want %q", c.body, res.Status, c.want)
		}
	}
}

// capture 必须在浏览器步骤上同样生效：下一步的 {{token}} 要用到上一步渲染后的 DOM。
func TestBrowserStepCapture(t *testing.T) {
	fr := &fakeRunner{body: `<input name="formhash" value="ABC123">`, status: 200}
	r := newTestSite(fr)
	steps := []StepSpec{
		{Name: "首页", Transport: "browser", URL: "https://example.com/",
			Capture: map[string]string{"token": `name="formhash" value="([^"]+)"`}},
	}
	if _, _, err := r.runSteps(context.Background(), steps, CheckSpec{}, map[string]string{}, false); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	// 复跑一次，用第二个 runner 校验变量已展开进 URL
	fr2 := &fakeRunner{
		status: 200,
		bodies: map[string]string{
			"https://example.com/ ":       "",
			"https://example.com/sign?h=": "签到成功",
		},
	}
	// 首页返回带 formhash 的 DOM，提交步骤返回结果页
	fr2.bodies = map[string]string{
		"https://example.com/sign": "签到成功",
	}
	fr2.body = `<input name="formhash" value="ABC123">`
	r2 := newTestSite(fr2)
	steps2 := []StepSpec{
		{Name: "首页", Transport: "browser", URL: "https://example.com/",
			Capture: map[string]string{"token": `name="formhash" value="([^"]+)"`}},
		{Name: "提交", Transport: "browser", URL: "https://example.com/sign?h={{token}}"},
	}
	if _, _, err := r2.runSteps(context.Background(), steps2, CheckSpec{Success: []string{"ok"}}, map[string]string{}, false); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if fr2.gotURL != "https://example.com/sign?h=ABC123" {
		t.Fatalf("第二个步骤的 URL = %q，期望 token 已展开", fr2.gotURL)
	}
}

// 不写 transport 的步骤仍然走 HTTP（这是 551 条老规则的默认路径，不能变）。
func TestTransportDefaultsToHTTP(t *testing.T) {
	r := newTestSite(&fakeRunner{body: "should-not-be-used", status: 200})
	// 指向一个必然连不上的地址：走 HTTP 分支会得到"网络请求失败"，
	// 走浏览器分支则会调用 fakeRunner 并得到 success —— 用这两者的差异判定分支。
	steps := []StepSpec{{Name: "请求", Method: "GET", URL: "http://127.0.0.1:1/x"}}
	res, _, err := r.runSteps(context.Background(), steps, CheckSpec{Success: []string{"should-not-be-used"}}, map[string]string{}, false)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.Status != model.StatusFailed || !strings.Contains(res.Message, "网络请求失败") {
		t.Fatalf("status=%q msg=%q，期望走 HTTP 分支并报网络失败", res.Status, res.Message)
	}
}

func TestParseCookieHeader(t *testing.T) {
	got := ParseCookieHeader("a=1; b=x=y; c=; ; =nope")
	if len(got) != 3 {
		t.Fatalf("解析出 %d 项，期望 3 项（a/b/c）", len(got))
	}
	if got[1].Name != "b" || got[1].Value != "x=y" {
		t.Fatalf("含 = 的值解析错误：%q=%q", got[1].Name, got[1].Value)
	}
}

func TestCookiesFromParamsAliases(t *testing.T) {
	for _, key := range []string{"cookie", "cookies", "cookie_str"} {
		cs := CookiesFromParams(map[string]string{key: "sid=abc"})
		if len(cs) != 1 || cs[0].Name != "sid" {
			t.Fatalf("别名 %q 没取到 cookie", key)
		}
	}
	if cs := CookiesFromParams(map[string]string{}); cs != nil {
		t.Fatalf("空参数应返回 nil，实际 %v", cs)
	}
}

// 浏览器失败的三个通道必须一致：Detail 给人看、Data 给程序读、EnvBlocked 给调度器判。
// 这条钉住的是"别把 Detail 字符串当协议"——调度器读 EnvBlocked，不读 Detail。
func TestBrowserFailChannels(t *testing.T) {
	cases := []struct {
		reason string
		env    bool
	}{
		{"browser_missing", true},
		{"browser_unavailable", true},
		{"browser_disabled", true},
		{"browser_low_memory", true},
		{"browser_launch_failed", true},
		{"browser_timeout", false},
		{"browser_crashed", false},
		{"browser_session_lost", false},
		{"browser_step_failed", false},
	}
	for _, c := range cases {
		r := browserFail(c.reason, "msg")
		if r.Status != model.StatusFailed {
			t.Fatalf("%s: status=%q", c.reason, r.Status)
		}
		if r.Detail != "reason="+c.reason {
			t.Fatalf("%s: detail=%q", c.reason, r.Detail)
		}
		if got := r.Data["reason"]; got != c.reason {
			t.Fatalf("%s: data.reason=%q", c.reason, got)
		}
		if r.EnvBlocked != c.env {
			t.Fatalf("%s: EnvBlocked=%v want %v", c.reason, r.EnvBlocked, c.env)
		}
	}
}

// 无 runner 时的失败也必须带上 reason 与 EnvBlocked（否则环境问题会被当成任务失败重试三天）。
func TestBrowserNoRunnerIsEnvBlocked(t *testing.T) {
	r := newTestSite(nil)
	steps := []StepSpec{{Name: "打开", Transport: "browser", URL: "https://example.com/"}}
	res, _, err := r.runSteps(context.Background(), steps, CheckSpec{}, map[string]string{}, false)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !res.EnvBlocked {
		t.Fatal("没有 runner 属于环境未就绪，EnvBlocked 必须为 true")
	}
	if res.Data["reason"] != "browser_unavailable" {
		t.Fatalf("data.reason=%q", res.Data["reason"])
	}
}
