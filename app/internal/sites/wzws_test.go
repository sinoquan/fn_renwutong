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

// wzwsChallengePage 构造一个 >4096 字节的创宇盾挑战页：
// 200 状态、30KB 级别、只含固定文案 + 混淆 JS 占位，**没有** location.href
// —— 这正是老 looksLikeJSChallenge("403 + location.href + 4KB 以内") 抓不到的形状。
func wzwsChallengePage() string {
	var sb strings.Builder
	sb.WriteString("<html><head><noscript><h1><strong>Please enable JavaScript and refresh the page.</strong></h1></noscript></head><body>")
	sb.WriteString("<script type=\"text/javascript\">(function(o,s){var x=\"")
	// 塞够 5000 字节的混淆 JS 占位，确保超过老的 4096 上限
	sb.WriteString(strings.Repeat("abcdefghij", 500))
	sb.WriteString("\";})(window,document);</script>")
	sb.WriteString("<script src=\"/wzws-waf-cgi/json2.js\"></script>")
	sb.WriteString("</body></html>")
	return sb.String()
}

// 创宇盾：首次 200+挑战页并下发 wzws_sid cookie，带 cookie 重试即正常。
func TestWzwsChallengeRetryOnce(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if _, err := r.Cookie("wzws_sid"); err == nil {
			// 第二次：带上了挑战页下发的 cookie → 正常页面
			_, _ = w.Write([]byte(`<html>签到成功</html>`))
			return
		}
		// 第一次：200 + 挑战页 + 下发会话 cookie
		http.SetCookie(w, &http.Cookie{Name: "wzws_sid", Value: "challenge-token", Path: "/"})
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(wzwsChallengePage()))
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "wzws-demo", Name: "创宇盾示例", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
			Steps: []StepSpec{{Name: "打开签到页", Method: "GET", URL: srv.URL + "/sign"}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}, netx.New())

	res, err := site.RunTask(context.Background(), "checkin", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("创宇盾挑战重试后应成功，实际 %q（%s）", res.Status, res.Message)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("应发 2 次请求（首次挑战 + 带 cookie 重试），实际 %d 次", got)
	}
}

// 反向：正常页面不含挑战特征 → 只发 1 次请求，不误触发重试。
func TestNormalPageNoChallengeRetry(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write([]byte(`<html>签到成功</html>`))
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "normal-demo", Name: "正常示例", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
			Steps: []StepSpec{{Name: "打开签到页", Method: "GET", URL: srv.URL + "/sign"}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}, netx.New())

	res, err := site.RunTask(context.Background(), "checkin", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("正常页面应成功，实际 %q", res.Status)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("正常页面只应发 1 次请求，实际 %d 次（说明误触发了重试）", got)
	}
}

// 判定函数本身的边界：挑战页要 >4096 字节（证明老 403+4KB 规则抓不到它）。
func TestLooksLikeWzwsChallenge(t *testing.T) {
	page := wzwsChallengePage()
	if len(page) <= 4096 {
		t.Fatalf("测试夹具应 >4096 字节，实际 %d", len(page))
	}
	if looksLikeJSChallenge(page) {
		t.Fatal("老判定不该命中创宇盾页（它没有 location.href 且超 4KB）")
	}
	if !looksLikeWzwsChallenge(page) {
		t.Fatal("新判定必须命中创宇盾页")
	}
	// 只有 wzws-waf-cgi 路径也算
	if !looksLikeWzwsChallenge(`<script src="/wzws-waf-cgi/json2.js"></script>`) {
		t.Fatal("含 wzws-waf-cgi 应命中")
	}
	// 正常页面不命中
	if looksLikeWzwsChallenge(`<html>签到成功</html>`) {
		t.Fatal("正常页面不该命中")
	}
	if looksLikeWzwsChallenge("") {
		t.Fatal("空页面不该命中")
	}
}
