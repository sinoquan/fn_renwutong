package sites

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// 1. manualOnly：返回 manual + hint + Detail 含站点地址，且**一条请求都不发**。
func TestManualOnlyNoRequests(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(500)
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "manual-demo", Name: "手工站", Category: "pt", AllowedHosts: []string{"127.0.0.1"},
		ManualOnly: true, ManualHint: "请手工签到",
		Tasks: []RuleTask{{
			Key: "login", Name: "提醒签到", Type: model.TypeLogin,
			// 故意给一个 step：证明 manualOnly 短路在 step 之前，不会去打它
			Steps: []StepSpec{{Name: "访问", Method: "GET", URL: srv.URL + "/x"}},
		}},
	}, netx.New())

	res, err := site.RunTask(context.Background(), "login", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusManual {
		t.Fatalf("manualOnly 应返回 manual，实际 %q", res.Status)
	}
	if res.Message != "请手工签到" {
		t.Fatalf("Message 应为 manualHint，实际 %q", res.Message)
	}
	if !strings.Contains(res.Detail, "http") {
		t.Fatalf("Detail 应含站点地址，实际 %q", res.Detail)
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("manualOnly 绝不能发网络请求，实际发了 %d 次", n)
	}
}

// 2. manualHint 为空 → 默认文案。
func TestManualOnlyDefaultHint(t *testing.T) {
	site := NewRuleSite(RulePack{
		ID: "manual-demo2", Name: "手工站2", AllowedHosts: []string{"ubits.club"},
		ManualOnly: true,
		Tasks:      []RuleTask{{Key: "login", Type: model.TypeLogin}},
	}, netx.New())

	res, _ := site.RunTask(context.Background(), "login", nil)
	if res.Status != model.StatusManual {
		t.Fatalf("应 manual，实际 %q", res.Status)
	}
	if !strings.Contains(res.Message, "人机验证") {
		t.Fatalf("空 hint 应使用默认文案（含「人机验证」），实际 %q", res.Message)
	}
	// 没有 step 时，Detail 的 URL 应回落到 allowedHosts[0]
	if !strings.Contains(res.Detail, "ubits.club") {
		t.Fatalf("无 step 时 Detail 应用 allowedHosts 回落，实际 %q", res.Detail)
	}
}

// 3. 普通规则（manualOnly=false）行为不变：确实会发请求。
func TestNormalRuleStillRuns(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`<html>签到成功</html>`))
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "normal-demo", Name: "普通站", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Type: model.TypeCheckin,
			Steps: []StepSpec{{Name: "访问", Method: "GET", URL: srv.URL + "/x"}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}, netx.New())

	res, err := site.RunTask(context.Background(), "checkin", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("普通规则应正常执行成功，实际 %q（%s）", res.Status, res.Message)
	}
	if n := atomic.LoadInt32(&hits); n == 0 {
		t.Fatal("普通规则应该真的发请求（manualOnly 只影响 manual 包）")
	}
}

// 4. yaml 解析：manualOnly / manualHint 正确读入。
func TestManualOnlyParsedFromYAML(t *testing.T) {
	dir := t.TempDir()
	yaml := `id: ubits
name: "UBits"
category: pt
allowedHosts: [ubits.club]
manualOnly: true
manualHint: "自定义提示"
fields: []
tasks:
  - key: login
    name: 提醒签到
    type: login
`
	if err := os.WriteFile(filepath.Join(dir, "ubits.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	sites := LoadRuleDir(dir, netx.New())
	if len(sites) != 1 {
		t.Fatalf("应载入 1 个站点，实际 %d", len(sites))
	}
	rs, ok := sites[0].(*RuleSite)
	if !ok {
		t.Fatalf("应是 *RuleSite，实际 %T", sites[0])
	}
	if !rs.pack.ManualOnly {
		t.Fatal("manualOnly 未解析进 RulePack")
	}
	if rs.pack.ManualHint != "自定义提示" {
		t.Fatalf("manualHint 未解析正确，实际 %q", rs.pack.ManualHint)
	}
	// 走一遍 RunTask 确认端到端生效
	res, _ := rs.RunTask(context.Background(), "login", nil)
	if res.Status != model.StatusManual || res.Message != "自定义提示" {
		t.Fatalf("yaml 载入后应 manual + 自定义提示，实际 %q / %q", res.Status, res.Message)
	}
}

// 5. manual 的处置：不重试、不计失败、要推送（供 lead 判断是否每天太吵）。
func TestManualPolicy(t *testing.T) {
	site := NewRuleSite(RulePack{
		ID: "manual-demo3", ManualOnly: true, AllowedHosts: []string{"ubits.club"},
		Tasks: []RuleTask{{Key: "login", Type: model.TypeLogin}},
	}, netx.New())
	// 走**包级** RunTask（调度器实际调的就是它），这样才经过 StatusManual 的边界收口
	res, _ := RunTask(context.Background(), site, "login", nil)

	// RunTask 边界收口会给 StatusManual 补 reason=manual_required
	if res.Reason != ReasonManualRequired {
		t.Fatalf("manual 应被补 reason=%s，实际 %q", ReasonManualRequired, res.Reason)
	}
	p := model.PolicyOf(res.Reason, res.EnvBlocked)
	if p.Retryable {
		t.Fatalf("manual 不该重试，实际 %+v", p)
	}
	if p.CountFailure {
		t.Fatalf("manual 不该计失败（否则任务三天后被自动停用），实际 %+v", p)
	}
	if !p.Notify {
		t.Fatalf("manual 应该推送（用户需要被提醒），实际 %+v", p)
	}
}

// 6. manualOnly 且任务**没有 steps** 时，任务不能被丢弃。
//
// 这是回归护栏：resolveTasks 原本对"无 steps 的任务"一律跳过，
// 那会让 manualOnly 站点的 tasks 变成 0 → 用户已建好的任务（taskKey=login）
// 被判成「规则已下架」（RuleMissing），用户已经踩过这个坑。
func TestManualOnlyKeepsSteplessTask(t *testing.T) {
	site := NewRuleSite(RulePack{
		ID: "manual-nostep", Name: "手工站", AllowedHosts: []string{"ubits.club"},
		ManualOnly: true,
		Tasks:      []RuleTask{{Key: "login", Name: "提醒签到", Type: model.TypeLogin}},
	}, netx.New())

	if !site.HasTask("login") {
		t.Fatal("manualOnly 站点必须保留 login 任务（否则老任务变「规则已下架」）")
	}
	specs := site.TaskSpecs()
	if len(specs) != 1 || specs[0].Key != "login" {
		t.Fatalf("TaskSpecs 应含唯一的 login，实际 %+v", specs)
	}
}

// 7. 对照组：非 manualOnly 的无 steps 任务仍按老逻辑跳过（不能因为我放宽了 manual 就误放行）。
func TestNormalSteplessTaskStillDropped(t *testing.T) {
	site := NewRuleSite(RulePack{
		ID: "normal-nostep", Name: "普通站", AllowedHosts: []string{"example.com"},
		Tasks: []RuleTask{{Key: "login", Type: model.TypeLogin}},
	}, netx.New())
	if site.HasTask("login") {
		t.Fatal("非 manualOnly 的无 steps 任务应被跳过（老口径不能变）")
	}
}

// ---- 任务级 manual（站点级 manualOnly 会连累整站，已下沉到任务级）----

// 8. 任务级 manual：只拦这一条，零请求；同站的 login 照常执行。
func TestTaskManualOnlySkipsThatTask(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`<html>logout.php 个人中心</html>`))
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "task-manual", Name: "部分手工站", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{
			{
				Key: "checkin", Name: "签到", Type: model.TypeCheckin,
				Manual: true, ManualHint: "签到要图片验证码，自己点",
				Steps: []StepSpec{{Name: "签到", Method: "GET", URL: srv.URL + "/attendance.php"}},
				Check: CheckSpec{Success: []string{"签到成功"}},
			},
			{
				Key: "login", Name: "模拟登录", Type: model.TypeLogin,
				Steps: []StepSpec{{Name: "检查登录态", Method: "GET", URL: srv.URL + "/"}},
				Check: CheckSpec{Success: []string{"logout.php"}},
			},
		},
	}, netx.New())

	// checkin 是 manual → manual + 自己的 hint，且不发请求
	res, _ := RunTask(context.Background(), site, "checkin", nil)
	if res.Status != model.StatusManual {
		t.Fatalf("任务级 manual 应返回 manual，实际 %q", res.Status)
	}
	if res.Message != "签到要图片验证码，自己点" {
		t.Fatalf("应用任务自己的 hint，实际 %q", res.Message)
	}
	if !strings.Contains(res.Detail, "http") {
		t.Fatalf("Detail 应含站点地址，实际 %q", res.Detail)
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("任务级 manual 绝不能发请求，实际 %d 次", n)
	}

	// 同站的 login 不受影响：正常执行
	res2, _ := RunTask(context.Background(), site, "login", nil)
	if res2.Status != model.StatusSuccess {
		t.Fatalf("同站 login 应正常执行成功，实际 %q（%s）", res2.Status, res2.Message)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("login 应恰好发 1 次请求，实际 %d", n)
	}
}

// 9. hint 回落链：任务级空 → 站点级 → 默认文案。
func TestTaskManualHintFallback(t *testing.T) {
	mk := func(taskHint string, packHint string) model.RunResult {
		site := NewRuleSite(RulePack{
			ID: "hint-fallback", AllowedHosts: []string{"x.example"},
			ManualHint: packHint,
			Tasks: []RuleTask{{
				Key: "checkin", Type: model.TypeCheckin, Manual: true, ManualHint: taskHint,
				Check: CheckSpec{Success: []string{"ok"}},
			}},
		}, netx.New())
		res, _ := RunTask(context.Background(), site, "checkin", nil)
		return res
	}

	if r := mk("任务级提示", "站点级提示"); r.Message != "任务级提示" {
		t.Fatalf("应优先用任务级 hint，实际 %q", r.Message)
	}
	if r := mk("", "站点级提示"); r.Message != "站点级提示" {
		t.Fatalf("任务级空应回落站点级，实际 %q", r.Message)
	}
	if r := mk("", ""); !strings.Contains(r.Message, "需要人工完成") {
		t.Fatalf("都空应回落默认文案，实际 %q", r.Message)
	}
}

// 10. 站点级 manualOnly 仍然整站短路（回归）。
func TestSiteManualOnlyStillShortCircuits(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "site-manual", AllowedHosts: []string{"127.0.0.1"},
		ManualOnly: true,
		Tasks: []RuleTask{{
			Key: "login", Type: model.TypeLogin,
			Steps: []StepSpec{{Name: "访问", Method: "GET", URL: srv.URL + "/"}},
			Check: CheckSpec{Success: []string{"ok"}},
		}},
	}, netx.New())
	res, _ := RunTask(context.Background(), site, "login", nil)
	if res.Status != model.StatusManual {
		t.Fatalf("站点级 manualOnly 应整站 manual，实际 %q", res.Status)
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("站点级 manualOnly 不该发请求，实际 %d", n)
	}
}

// 11. 任务级 manual 且无 steps：任务必须保留（不能被「无 steps 跳过」吃掉）。
func TestTaskManualSteplessTaskKept(t *testing.T) {
	site := NewRuleSite(RulePack{
		ID: "task-manual-nostep", AllowedHosts: []string{"tjupt.org"},
		Tasks: []RuleTask{
			{Key: "checkin", Type: model.TypeCheckin, Manual: true, ManualHint: "自己签",
				Check: CheckSpec{Success: []string{"签到"}}},
			{Key: "login", Type: model.TypeLogin,
				Steps: []StepSpec{{Name: "首页", Method: "GET", URL: "https://tjupt.org/"}},
				Check: CheckSpec{Success: []string{"logout.php"}}},
		},
	}, netx.New())

	if !site.HasTask("checkin") {
		t.Fatal("任务级 manual 的无 steps 任务必须保留（否则老任务变「规则已下架」）")
	}
	if !site.HasTask("login") {
		t.Fatal("login 应保留")
	}
	res, _ := RunTask(context.Background(), site, "checkin", nil)
	if res.Status != model.StatusManual {
		t.Fatalf("应 manual，实际 %q", res.Status)
	}
}
