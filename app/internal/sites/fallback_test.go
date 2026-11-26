package sites

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// 造一个只有 checkin 任务的规则站点。http 步骤的 URL 由调用方给。
func newFallbackSite(t *testing.T, br BrowserRunner, url string, check CheckSpec) *RuleSite {
	t.Helper()
	site := NewRuleSite(RulePack{
		ID: "fallback-demo", Name: "降级示例", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "签到", Type: model.TypeCheckin,
			Steps: []StepSpec{{Name: "打开签到页", Method: "GET", URL: url}},
			Check: check,
		}},
	}, netx.New())
	site.SetBrowserRunner(br)
	return site
}

// 1. http 步骤失败 + 浏览器步骤成功 → 最终 success，且 message 标注「降级」。
func TestFallbackToBrowserSucceeds(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		// http 这条路拿不到签到成功标志（模拟"站点改版 / 需要 JS 渲染"）
		_, _ = w.Write([]byte(`<html>loading...</html>`))
	}))
	defer srv.Close()

	br := &fakeRunner{body: `<html>签到成功</html>`, status: 200}
	site := newFallbackSite(t, br, srv.URL+"/attendance.php",
		CheckSpec{Success: []string{"签到成功"}})

	res, err := site.RunTask(context.Background(), "checkin", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("降级后应成功，实际 %q（%s / %s）", res.Status, res.Message, res.Detail)
	}
	if !strings.Contains(res.Message, "降级") {
		t.Fatalf("message 应标注降级，实际 %q", res.Message)
	}
	// 浏览器确实被调用了一次（只一次）
	if br.calls != 1 {
		t.Fatalf("浏览器应只被调用 1 次，实际 %d", br.calls)
	}
	// 降级时等网络静默（会走降级的站点基本都靠 JS 渲染）
	if br.gotSpec.Wait != "networkidle" {
		t.Fatalf("降级步骤应 wait=networkidle，实际 %q", br.gotSpec.Wait)
	}
	// 原失败原因留在 detail 里，便于排查
	if !strings.Contains(res.Detail, "原 http 请求失败") {
		t.Fatalf("detail 应记录原失败原因，实际 %q", res.Detail)
	}
}

// 2. notLogin 失败 → **不**降级（凭据问题，降级没用还白起浏览器）。
func TestFallbackSkippedOnNotLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>请先登录</html>`))
	}))
	defer srv.Close()

	br := &fakeRunner{body: `<html>签到成功</html>`, status: 200}
	site := newFallbackSite(t, br, srv.URL+"/attendance.php", CheckSpec{
		NotLogin: []string{"请先登录"},
		Success:  []string{"签到成功"},
	})

	res, err := site.RunTask(context.Background(), "checkin", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusNotLogin {
		t.Fatalf("应判 not_login，实际 %q", res.Status)
	}
	if br.calls != 0 {
		t.Fatalf("凭据问题不该降级，浏览器被调用 %d 次", br.calls)
	}
}

// 3. 开关关掉 → 不降级。
func TestFallbackRespectsSwitchOff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>loading...</html>`))
	}))
	defer srv.Close()

	br := &fakeRunner{body: `<html>签到成功</html>`, status: 200}
	site := newFallbackSite(t, br, srv.URL+"/attendance.php",
		CheckSpec{Success: []string{"签到成功"}})
	site.SetAutoFallbackBrowser(func() bool { return false })

	res, _ := site.RunTask(context.Background(), "checkin", nil)
	if res.Status != model.StatusFailed {
		t.Fatalf("开关关闭时应保持原失败，实际 %q", res.Status)
	}
	if br.calls != 0 {
		t.Fatalf("开关关闭时不该调浏览器，实际 %d 次", br.calls)
	}
}

// 4. 本机无浏览器能力 → 不降级，保持原失败（不要让失败原因变成"浏览器不可用"）。
func TestFallbackSkippedWithoutBrowser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>loading...</html>`))
	}))
	defer srv.Close()

	site := newFallbackSite(t, nil, srv.URL+"/attendance.php",
		CheckSpec{Success: []string{"签到成功"}})

	res, _ := site.RunTask(context.Background(), "checkin", nil)
	if res.Status != model.StatusFailed {
		t.Fatalf("无浏览器时应保持原失败，实际 %q", res.Status)
	}
	if strings.Contains(res.Detail, "browser_unavailable") {
		t.Fatalf("没有降级就不该出现浏览器原因，实际 %q", res.Detail)
	}
}

// 5. POST 步骤不降级（浏览器不能提交表单，硬降会得出错误的"成功"）。
func TestFallbackSkippedForPostSteps(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`<html>loading...</html>`))
	}))
	defer srv.Close()

	br := &fakeRunner{body: `<html>签到成功</html>`, status: 200}
	site := NewRuleSite(RulePack{
		ID: "post-demo", Name: "POST 站", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Type: model.TypeCheckin,
			Steps: []StepSpec{{Name: "提交", Method: "POST", URL: srv.URL + "/do", Body: "a=1"}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}, netx.New())
	site.SetBrowserRunner(br)

	res, _ := site.RunTask(context.Background(), "checkin", nil)
	if res.Status != model.StatusFailed {
		t.Fatalf("POST 步骤失败应保持失败，实际 %q", res.Status)
	}
	if br.calls != 0 {
		t.Fatalf("POST 步骤不该降级，浏览器被调用 %d 次", br.calls)
	}
}

// 6. 浏览器也失败 → 直接失败（不循环），保留原始失败信息。
func TestFallbackBrowserAlsoFailsNoLoop(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>loading...</html>`))
	}))
	defer srv.Close()

	br := &fakeRunner{body: `<html>还是没有</html>`, status: 200}
	site := newFallbackSite(t, br, srv.URL+"/attendance.php",
		CheckSpec{Success: []string{"签到成功"}})

	res, _ := site.RunTask(context.Background(), "checkin", nil)
	if res.Status != model.StatusFailed {
		t.Fatalf("浏览器也失败时应 failed，实际 %q", res.Status)
	}
	if br.calls != 1 {
		t.Fatalf("只该降级一次，浏览器被调用 %d 次", br.calls)
	}
	if !strings.Contains(res.Detail, "已尝试自动降级") {
		t.Fatalf("detail 应说明降级已试过，实际 %q", res.Detail)
	}
}

// 7. 已经是 browser 步骤的规则不降级（避免同一件事做两次）。
func TestFallbackSkippedForBrowserSteps(t *testing.T) {
	br := &fakeRunner{body: `<html>x</html>`, status: 200}
	site := NewRuleSite(RulePack{
		ID: "browser-demo", Name: "浏览器站", AllowedHosts: []string{"example.com"},
		Tasks: []RuleTask{{
			Key: "checkin", Type: model.TypeCheckin,
			Steps: []StepSpec{{Name: "打开", Transport: "browser", URL: "https://example.com/"}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}, netx.New())
	site.SetBrowserRunner(br)

	_, _ = site.RunTask(context.Background(), "checkin", nil)
	if br.calls != 1 {
		t.Fatalf("浏览器步骤应只执行 1 次（不重复降级），实际 %d", br.calls)
	}
}
