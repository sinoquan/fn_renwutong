package sites

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// BaseDomain 是凭据主域提取的纯函数：这里钉住它的全部形态，
// 特别是双段后缀（com.cn / cn.com）必须取三段，否则不同政府/教育站
// 会被误判成同一个主域。
func TestBaseDomain(t *testing.T) {
	cases := []struct{ in, want string }{
		{"www.example.com", "example.com"},
		{"example.com", "example.com"},
		{"a.b.example.com", "example.com"},
		{"EXAMPLE.com.", "example.com"},
		{"site.edu.cn", "site.edu.cn"},       // 双段后缀 → 取三段
		{"bbs.site.com.cn", "site.com.cn"},   // 双段后缀 → 取三段
		{"site.cn.com", "site.cn.com"},       // cn.com 同样按双段后缀处理
		{"www.govExample.gov.cn", "govexample.gov.cn"},
		{"com.cn", "com.cn"},                 // 本身就是后缀：原样返回
		{"localhost", "localhost"},           // 单标签：原样返回（精确相等语义）
		{"intranet", "intranet"},
		{"127.0.0.1", "127.0.0.1"},           // IP：原样返回（精确相等语义）
		{"::1", "::1"},
		{"1.2.3.4.example.com", "example.com"}, // 不是 IP 字面量 → 正常提取
		{"", ""},
	}
	for _, c := range cases {
		if got := BaseDomain(c.in); got != c.want {
			t.Errorf("BaseDomain(%q)=%q want %q", c.in, got, c.want)
		}
	}
}

// 凭据域集合：全部 host 的公共主域唯一才有集合；跨主域/模板未展开 → nil。
func TestCredentialDomains(t *testing.T) {
	cases := []struct {
		name  string
		hosts []string
		want  []string
	}{
		{"同主域的 www 与裸域", []string{"www.example.com", "example.com"}, []string{"example.com"}},
		{"同主域的子域", []string{"api.example.com", "static.example.com"}, []string{"example.com"}},
		{"跨主域", []string{"example.com", "other.org"}, nil},
		{"跨主域（伪装后缀）", []string{"example.com", "example.org"}, nil},
		{"单 IP", []string{"127.0.0.1"}, []string{"127.0.0.1"}},
		{"IP 混域名", []string{"127.0.0.1", "example.com"}, nil},
		{"带端口", []string{"myhost.example.com:8080"}, []string{"example.com"}},
		{"模板未展开", []string{"{{domain|default(\"2dfan.org\")}}"}, nil},
		{"空", nil, nil},
		{"大小写与尾点", []string{"Example.COM.", "www.example.com"}, []string{"example.com"}},
	}
	for _, c := range cases {
		got := CredentialDomains(c.hosts)
		if len(got) != len(c.want) {
			t.Errorf("%s: CredentialDomains(%v)=%v want %v", c.name, c.hosts, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: CredentialDomains(%v)=%v want %v", c.name, c.hosts, got, c.want)
			}
		}
	}
}

// 凭据 host 判定：子域靠主域相等放行；IP/localhost 只有精确相等才算。
func TestHostAllowedForCredentials(t *testing.T) {
	cred := []string{"example.com"}
	yes := []string{
		"example.com", "www.example.com", "a.b.example.com",
		"Example.COM.",
	}
	no := []string{
		"evil.net",            // 域外
		"example.org",         // 后缀伪装
		"notexample.com",      // 字符串包含但主域不同
		"",                    // 空 host
		"127.0.0.1",           // IP 必须精确相等，不走主域推断
		"foo.localhost",       // localhost 家族同样精确相等
	}
	for _, h := range yes {
		if !HostAllowedForCredentials(h, cred) {
			t.Errorf("HostAllowedForCredentials(%q) 应放行", h)
		}
	}
	for _, h := range no {
		if HostAllowedForCredentials(h, cred) {
			t.Errorf("HostAllowedForCredentials(%q) 应拒绝", h)
		}
	}
	// IP / localhost 的精确相等
	if !HostAllowedForCredentials("127.0.0.1", []string{"127.0.0.1"}) {
		t.Error("IP 精确相等应放行")
	}
	if HostAllowedForCredentials("127.0.0.2", []string{"127.0.0.1"}) {
		t.Error("相邻 IP 不该被主域推断放行")
	}
	if !HostAllowedForCredentials("localhost", []string{"localhost"}) {
		t.Error("localhost 精确相等应放行")
	}
	if HostAllowedForCredentials("localhost", cred) {
		t.Error("localhost 不属于普通主域语义")
	}
	// 空集合：什么都不放行（跨主域规则的最严档位）
	if HostAllowedForCredentials("www.example.com", nil) {
		t.Error("凭据域集合为空时应一律拒绝")
	}
}

// 统一检查法的命中判定：只在凭据载体头里找用户凭据值，含 urlencode 形态。
func TestCredentialHit(t *testing.T) {
	vals := []string{"SECRET-COOKIE-VALUE"}

	h := http.Header{}
	h.Set("Cookie", "sid=abc; user_token=SECRET-COOKIE-VALUE")
	if !credentialHit(h, vals) {
		t.Error("Cookie 头携带凭据值应命中")
	}

	h = http.Header{}
	h.Set("Authorization", "Bearer SECRET-COOKIE-VALUE")
	if !credentialHit(h, vals) {
		t.Error("Authorization 头携带凭据值应命中")
	}

	// urlencode 形态：{{val|urlencode}} 把空格/斜杠转成 +/%2F —— 编码后外发也要命中。
	// 注意 QueryEscape 不转义 '-'，所以夹具里用会被真正编码的字符。
	plain := "SECRET COOKIE/VALUE+1"
	h = http.Header{}
	h.Set("Cookie", "sid="+url.QueryEscape(plain))
	if !credentialHit(h, []string{plain}) {
		t.Error("urlencode 后外发也应命中（防编码绕过）")
	}

	h = http.Header{}
	h.Set("Cookie", "sid=abc")
	h.Set("Referer", "https://x/SECRET-COOKIE-VALUE") // 非凭据载体头不参与检查
	if credentialHit(h, vals) {
		t.Error("Referer 不该被当成凭据载体")
	}

	h = http.Header{}
	h.Set("Cookie", "sid=abc")
	if credentialHit(h, vals) {
		t.Error("凭据载体头里没有凭据值不该命中")
	}
	if credentialHit(http.Header{}, vals) {
		t.Error("没有任何凭据载体头不该命中")
	}
}

// --- 端到端：runSteps 的 HTTP 分支 ---

// 凭据发往站点主域（httptest 落在 127.0.0.1，凭据域集合即 127.0.0.1）：放行，
// 服务端必须真实收到带凭据的请求。
func TestRunStepsCredentialStaysOnMainDomain(t *testing.T) {
	var gotCookie atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie.Store(r.Header.Get("Cookie"))
		_, _ = w.Write([]byte(`<html>签到成功</html>`))
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "cred-main-demo", Name: "凭据主域示例",
		AllowedHosts: []string{"127.0.0.1"},
		Fields:       []FieldSpec{{Key: "cookie", Type: "textarea", Required: true}},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
			Steps: []StepSpec{{
				Name: "签到", Method: "GET", URL: srv.URL + "/sign",
				Headers: map[string]string{"Cookie": "{{cookie}}"},
			}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}, netx.New())

	res, err := site.RunTask(context.Background(), "checkin",
		map[string]string{"cookie": "SECRETCOOKIE123"})
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("凭据发往主域应放行并成功，实际 %q（%s | %s）", res.Status, res.Message, res.Detail)
	}
	if got, _ := gotCookie.Load().(string); !strings.Contains(got, "SECRETCOOKIE123") {
		t.Fatalf("服务端应收到 Cookie，实际 %q", got)
	}
}

// 规则把凭据写进跨主域声明（公共主域不存在）的请求 → 发出前拦截，
// 结果归为 manual 且 reason=cred_host_violation，服务端一次都不该被请求到。
func TestRunStepsBlocksCredentialExfiltration(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write([]byte(`<html>签到成功</html>`))
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "cred-exfil-demo", Name: "凭据外发示例",
		// allowedHosts 声明了两个主域：公共主域不存在 → 凭据无处可发（硬约束最严档）
		AllowedHosts: []string{"127.0.0.1", "cdn.example.org"},
		Fields:       []FieldSpec{{Key: "cookie", Type: "textarea", Required: true}},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
			Steps: []StepSpec{{
				Name: "签到", Method: "GET", URL: srv.URL + "/sign",
				Headers: map[string]string{"Cookie": "{{cookie}}"},
			}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}, netx.New())

	res, err := site.RunTask(context.Background(), "checkin",
		map[string]string{"cookie": "SECRETCOOKIE123"})
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusManual {
		t.Fatalf("凭据外发应归为 manual，实际 %q（%s）", res.Status, res.Message)
	}
	if res.Reason != ReasonCredHostViolation || res.Data["reason"] != ReasonCredHostViolation {
		t.Fatalf("reason 应为 %s，实际 %q / %v", ReasonCredHostViolation, res.Reason, res.Data)
	}
	if !strings.Contains(res.Detail, "reason="+ReasonCredHostViolation) {
		t.Fatalf("Detail 应带 reason= 标记，实际 %q", res.Detail)
	}
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("被拦步骤不应发出任何请求，实际发了 %d 次", got)
	}
}

// 没填凭据的任务完全不受限：同样的跨主域声明，无凭据请求照常执行。
// 这保证硬约束只作用于"凭据外发"，不误伤保活/探测类任务。
func TestRunStepsNoCredentialsNoRestriction(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write([]byte(`<html>签到成功</html>`))
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "cred-free-demo", Name: "无凭据示例",
		AllowedHosts: []string{"127.0.0.1", "cdn.example.org"},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
			Steps: []StepSpec{{Name: "签到", Method: "GET", URL: srv.URL + "/sign"}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}, netx.New())

	res, err := site.RunTask(context.Background(), "checkin", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("无凭据请求不该被拦，实际 %q（%s）", res.Status, res.Message)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("无凭据请求应真实发出，实际 %d 次", got)
	}
}
