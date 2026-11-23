package sites

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// uuidV4Re 是标准 UUID v4 的正则（version=4、variant=8/9/a/b）。
var uuidV4Re = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func newRousiTestSite(base string) *rousiSite {
	u, _ := url.Parse(base)
	return &rousiSite{client: netx.New(), base: base, allowedHosts: []string{u.Hostname()}}
}

// rousiMock 是三步上游的 mock，行为可按参数调整。
type rousiMock struct {
	srv        *httptest.Server
	loginCalls int
	stateCalls int
	claimCalls int
	// 记录签到请求里带的 csrf / idem
	gotCSRF string
	gotIdem string
	// 记录三步是否都带上了 session cookie
	stateHadCookie bool
	claimHadCookie bool
	// 记录写请求是否带了 Origin（PeerGo CSRF 要求，缺了真机 403）
	loginOrigin string
	claimOrigin string
}

// newRousiMock 构造 mock：
// - 登录：按 loginStatus 返回；成功时下发 session cookie + csrf_token
// - 状态：按 claimedToday 返回
// - 签到：按 claimStatus / claimCode 返回
func newRousiMock(t *testing.T, loginStatus int, loginBody string, claimedToday bool, claimStatus int, claimBody string) *rousiMock {
	t.Helper()
	m := &rousiMock{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case rousiSessionPath:
			m.loginCalls++
			m.loginOrigin = r.Header.Get("Origin")
			if loginStatus != http.StatusOK {
				w.WriteHeader(loginStatus)
				_, _ = io.WriteString(w, loginBody)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "__Host-peergo_session", Value: "sess-abc", Path: "/"})
			_, _ = io.WriteString(w, loginBody)
		case rousiAttendancePath:
			switch r.Method {
			case http.MethodGet:
				m.stateCalls++
				_, cErr := r.Cookie("__Host-peergo_session")
				m.stateHadCookie = cErr == nil
				if claimedToday {
					_, _ = io.WriteString(w, `{"claimed_today":true,"current_streak":732}`)
				} else {
					_, _ = io.WriteString(w, `{"claimed_today":false,"current_streak":731}`)
				}
			case http.MethodPost:
				m.claimCalls++
				_, cErr := r.Cookie("__Host-peergo_session")
				m.claimHadCookie = cErr == nil
				m.gotCSRF = r.Header.Get("X-CSRF-Token")
				m.gotIdem = r.Header.Get("Idempotency-Key")
				m.claimOrigin = r.Header.Get("Origin")
				w.WriteHeader(claimStatus)
				_, _ = io.WriteString(w, claimBody)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

const okLoginBody = `{"csrf_token":"csrf-xyz","expires_at":"2026-11-30T19:06:12Z","user":{"display_name":"依修","username":"quanmingxin","id":"01b6fcc1"}}`

func rousiCreds() map[string]string {
	return map[string]string{"username": "quanmingxin", "password": "s3cret-pw"}
}

// 1. 正常签到：三步，cookie 贯穿，csrf + UUID 正确。
func TestRousiCheckinSuccess(t *testing.T) {
	m := newRousiMock(t, 200, okLoginBody, false, 200, `{"message":"签到成功","current_streak":732}`)
	site := newRousiTestSite(m.srv.URL)

	res, err := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("应签到成功，实际 %q（%s）", res.Status, res.Message)
	}
	if m.loginCalls != 1 || m.stateCalls != 1 || m.claimCalls != 1 {
		t.Fatalf("应登录/状态/签到各 1 次，实际 %d/%d/%d", m.loginCalls, m.stateCalls, m.claimCalls)
	}
	// cookie 必须贯穿到查状态和签到
	if !m.stateHadCookie {
		t.Fatal("查状态请求必须带上 session cookie")
	}
	if !m.claimHadCookie {
		t.Fatal("签到请求必须带上 session cookie")
	}
	// csrf 必须来自登录响应
	if m.gotCSRF != "csrf-xyz" {
		t.Fatalf("X-CSRF-Token 应为登录返回的 csrf-xyz，实际 %q", m.gotCSRF)
	}
	// Idempotency-Key 必须是 UUID v4 格式，且由 (uid,日期) 确定性派生
	if !uuidV4Re.MatchString(m.gotIdem) {
		t.Fatalf("Idempotency-Key 必须是 UUID v4 格式，实际 %q", m.gotIdem)
	}
	if want := idemKeyFor("01b6fcc1", time.Now().Format("2006-01-02")); m.gotIdem != want {
		t.Fatalf("Idempotency-Key 应由 (uid,日期) 确定性派生，期望 %q 实际 %q", want, m.gotIdem)
	}
}

// 2. 今天已签：只 2 次请求（登录 + 查状态），不发签到。
func TestRousiAlreadyClaimed(t *testing.T) {
	m := newRousiMock(t, 200, okLoginBody, true, 200, `{}`)
	site := newRousiTestSite(m.srv.URL)

	res, err := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusAlready {
		t.Fatalf("今天已签应判 already，实际 %q", res.Status)
	}
	if !strings.Contains(res.Message, "732") {
		t.Fatalf("already 的 message 应带连续天数，实际 %q", res.Message)
	}
	if m.claimCalls != 0 {
		t.Fatalf("已签到时不该发签到请求，实际 %d 次", m.claimCalls)
	}
	if m.loginCalls+m.stateCalls != 2 {
		t.Fatalf("应只发 2 次请求，实际 %d", m.loginCalls+m.stateCalls)
	}
}

// 3. 密码错（401）→ not_login。
func TestRousiBadPassword(t *testing.T) {
	m := newRousiMock(t, 401, `{"detail":"invalid credentials"}`, false, 200, `{}`)
	site := newRousiTestSite(m.srv.URL)

	res, err := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusNotLogin {
		t.Fatalf("密码错应判 not_login，实际 %q", res.Status)
	}
	if m.stateCalls != 0 || m.claimCalls != 0 {
		t.Fatal("登录失败后不该继续查状态/签到")
	}
}

// 4. 2FA → manual。
func TestRousiTwoFactor(t *testing.T) {
	m := newRousiMock(t, 200, `{"error":"second_factor_required"}`, false, 200, `{}`)
	site := newRousiTestSite(m.srv.URL)

	res, err := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusManual {
		t.Fatalf("2FA 应判 manual，实际 %q", res.Status)
	}
}

// 5. 签到 409 幂等 → already。
func TestRousiClaim409Already(t *testing.T) {
	m := newRousiMock(t, 200, okLoginBody, false, 409,
		`{"code":"attendance_already_claimed","detail":"每天只能领取一次签到奖励。","status":409,"title":"今天已经签到"}`)
	site := newRousiTestSite(m.srv.URL)

	res, err := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusAlready {
		t.Fatalf("409 幂等应判 already，实际 %q（%s）", res.Status, res.Message)
	}
}

// 7. 脱敏：Message/Detail 里不含密码明文。
func TestRousiNoPasswordLeak(t *testing.T) {
	// 让登录失败并把响应体写成"回显 password"的极端情况
	m := newRousiMock(t, 500, `{"password":"s3cret-pw","detail":"boom"}`, false, 200, `{}`)
	site := newRousiTestSite(m.srv.URL)

	res, _ := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if strings.Contains(res.Message, "s3cret-pw") || strings.Contains(res.Detail, "s3cret-pw") {
		t.Fatalf("密码明文泄漏到结果里：message=%q detail=%q", res.Message, res.Detail)
	}
}

// 8. 空凭据 → failed，且不发任何请求。
func TestRousiMissingCredential(t *testing.T) {
	m := newRousiMock(t, 200, okLoginBody, false, 200, `{}`)
	site := newRousiTestSite(m.srv.URL)

	res, err := site.RunTask(context.Background(), rousiTaskCheckin, map[string]string{"username": "x"})
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusFailed {
		t.Fatalf("缺密码应 failed，实际 %q", res.Status)
	}
	if m.loginCalls != 0 {
		t.Fatal("缺凭据不该发请求")
	}
}

// 9. 站点元信息与字段。
func TestRousiSiteMeta(t *testing.T) {
	site := &rousiSite{}
	info := site.Info()
	if info.ID != "rousipro" || info.Category != model.CatPT || info.Icon != "pt" {
		t.Fatalf("站点元信息不对：%+v", info)
	}
	if len(info.AllowedHosts) != 1 || info.AllowedHosts[0] != "rousi.pro" {
		t.Fatalf("AllowedHosts 应为 rousi.pro，实际 %v", info.AllowedHosts)
	}
	fields := site.Fields()
	if len(fields) != 2 {
		t.Fatalf("应有 2 个字段（username/password），实际 %d", len(fields))
	}
	keys := map[string]string{}
	for _, f := range fields {
		keys[f.Key] = f.Type
	}
	if keys["username"] != "text" || keys["password"] != "password" {
		t.Fatalf("字段类型不对：%v", keys)
	}
	specs := site.TaskSpecs()
	if len(specs) != 1 || specs[0].Key != "checkin" || !specs[0].IsDefault {
		t.Fatalf("TaskSpecs 应只有一个默认 checkin，实际 %+v", specs)
	}
}

// 10. 签到响应里的奖励被带出来（有 message 就用它）。
func TestRousiRewardExtracted(t *testing.T) {
	m := newRousiMock(t, 200, okLoginBody, false, 200, `{"message":"获得 10 积分","current_streak":732}`)
	site := newRousiTestSite(m.srv.URL)
	res, _ := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if res.Reward != "获得 10 积分" {
		t.Fatalf("Reward 应为响应里的 message，实际 %q", res.Reward)
	}
	if res.Data["streak"] != "732" {
		t.Fatalf("streak 应写进 Data，实际 %v", res.Data)
	}
}

var _ = json.Marshal

// 6. Idempotency-Key 确定性派生：同 (uid,日期) 两次调用值相同；不同则不同。
func TestIdemKeyDeterministic(t *testing.T) {
	a := idemKeyFor("uid-1", "2026-11-24")
	b := idemKeyFor("uid-1", "2026-11-24")
	if a != b {
		t.Fatalf("同 uid+日期 必须是同一个 key，实际 %q vs %q", a, b)
	}
	if !uuidV4Re.MatchString(a) {
		t.Fatalf("必须是 UUID v4 格式（服务端要求），实际 %q", a)
	}
	// 换日期 / 换 uid 都应不同
	if idemKeyFor("uid-1", "2026-11-25") == a {
		t.Fatal("换日期应产生不同 key")
	}
	if idemKeyFor("uid-2", "2026-11-24") == a {
		t.Fatal("换 uid 应产生不同 key")
	}
}

// 6b. 同一天重试两次 → 服务端看到的是同一个 Idempotency-Key（幂等真正生效）。
func TestRousiRetrySameKey(t *testing.T) {
	var keys []string
	// 第一次签到返回 429（可重试场景不存在，这里只验证 key 一致）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case rousiSessionPath:
			http.SetCookie(w, &http.Cookie{Name: "__Host-peergo_session", Value: "s", Path: "/"})
			_, _ = io.WriteString(w, okLoginBody)
		case rousiAttendancePath:
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, `{"claimed_today":false,"current_streak":0}`)
				return
			}
			keys = append(keys, r.Header.Get("Idempotency-Key"))
			w.WriteHeader(200)
			_, _ = io.WriteString(w, `{"message":"ok"}`)
		}
	}))
	defer srv.Close()
	site := newRousiTestSite(srv.URL)

	_, _ = site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	_, _ = site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())

	if len(keys) != 2 {
		t.Fatalf("应发 2 次签到请求，实际 %d", len(keys))
	}
	if keys[0] != keys[1] {
		t.Fatalf("同一天两次签到必须用同一个 Idempotency-Key，实际 %q vs %q", keys[0], keys[1])
	}
}

// 11. 429 → failed + rousi_rate_limited（不可重试）。
func TestRousiRateLimited(t *testing.T) {
	m := newRousiMock(t, 200, okLoginBody, false, 429, `{"detail":"too many requests"}`)
	site := newRousiTestSite(m.srv.URL)

	res, _ := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if res.Status != model.StatusFailed || res.Reason != "rousi_rate_limited" {
		t.Fatalf("429 应 failed+rousi_rate_limited，实际 %q / %q", res.Status, res.Reason)
	}
	if p := model.PolicyOf(res.Reason, res.EnvBlocked); p.Retryable {
		t.Fatalf("429 不该重试（只会拉长限流窗口），实际 %+v", p)
	}
}

// 12. 5xx → failed + rousi_upstream_error（可重试，唯一该重试的情形）。
func TestRousiUpstream5xxRetryable(t *testing.T) {
	m := newRousiMock(t, 200, okLoginBody, false, 502, `{"detail":"bad gateway"}`)
	site := newRousiTestSite(m.srv.URL)

	res, _ := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if res.Status != model.StatusFailed || res.Reason != "rousi_upstream_error" {
		t.Fatalf("5xx 应 failed+rousi_upstream_error，实际 %q / %q", res.Status, res.Reason)
	}
	if p := model.PolicyOf(res.Reason, res.EnvBlocked); !p.Retryable {
		t.Fatalf("5xx 应可重试，实际 %+v", p)
	}
}

// 13. 401→not_login 不可重试；2FA→manual 不可重试（状态闸 + reason 双保险）。
func TestRousiAuthFailuresNotRetryable(t *testing.T) {
	m := newRousiMock(t, 401, `{}`, false, 200, `{}`)
	site := newRousiTestSite(m.srv.URL)
	res, _ := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if res.Status != model.StatusNotLogin {
		t.Fatalf("401 应 not_login，实际 %q", res.Status)
	}
	// not_login 状态本身已不可重试（retryable 只看 failed），reason 也显式不可重试
	if p := model.PolicyOf(res.Reason, res.EnvBlocked); p.Retryable {
		t.Fatalf("密码错不该重试，实际 %+v", p)
	}

	m2 := newRousiMock(t, 200, `{"error":"mfa_required"}`, false, 200, `{}`)
	site2 := newRousiTestSite(m2.srv.URL)
	res2, _ := site2.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if res2.Status != model.StatusManual {
		t.Fatalf("2FA 应 manual（不能是 failed，否则落进重试放大链路），实际 %q", res2.Status)
	}
	if p := model.PolicyOf(res2.Reason, res2.EnvBlocked); p.Retryable {
		t.Fatalf("2FA 不该重试，实际 %+v", p)
	}
}

// 14. 429 在登录阶段也要分开（不是一律 generic failed）。
func TestRousiLogin429(t *testing.T) {
	m := newRousiMock(t, 429, `{"detail":"rate limited"}`, false, 200, `{}`)
	site := newRousiTestSite(m.srv.URL)
	res, _ := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if res.Status != model.StatusFailed || res.Reason != "rousi_rate_limited" {
		t.Fatalf("登录 429 应 failed+rousi_rate_limited，实际 %q / %q", res.Status, res.Reason)
	}
}

// 15. 写请求必须带 Origin（PeerGo CSRF 要求；mock 测不出真机 403，所以这里显式断言）。
func TestRousiPostRequestsCarryOrigin(t *testing.T) {
	m := newRousiMock(t, 200, okLoginBody, false, 200, `{"message":"ok"}`)
	site := newRousiTestSite(m.srv.URL)

	if _, err := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds()); err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	wantOrigin := site.origin()
	if m.loginOrigin != wantOrigin {
		t.Fatalf("登录 POST 必须带 Origin=%q（真机缺了会 403 origin_not_allowed），实际 %q", wantOrigin, m.loginOrigin)
	}
	if m.claimOrigin != wantOrigin {
		t.Fatalf("签到 POST 必须带 Origin=%q，实际 %q", wantOrigin, m.claimOrigin)
	}
}

// 16. 403 origin_not_allowed → failed + rousi_upstream_contract，**不是** not_login。
func TestRousiOriginRejectedNotLogin(t *testing.T) {
	const originRejected = `{"code":"origin_not_allowed","detail":"写请求必须来自受信任的同源页面。","status":403,"title":"请求来源无效"}`

	// 登录阶段被拒
	m := newRousiMock(t, 403, originRejected, false, 200, `{}`)
	site := newRousiTestSite(m.srv.URL)
	res, _ := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if res.Status != model.StatusFailed {
		t.Fatalf("origin_not_allowed 应 failed（不能报 not_login 误导用户改密码），实际 %q", res.Status)
	}
	if res.Reason != "rousi_upstream_contract" {
		t.Fatalf("应 reason=rousi_upstream_contract，实际 %q", res.Reason)
	}

	// 签到阶段被拒
	m2 := newRousiMock(t, 200, okLoginBody, false, 403, originRejected)
	site2 := newRousiTestSite(m2.srv.URL)
	res2, _ := site2.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if res2.Status != model.StatusFailed || res2.Reason != "rousi_upstream_contract" {
		t.Fatalf("签到阶段 origin_not_allowed 应 failed+rousi_upstream_contract，实际 %q / %q", res2.Status, res2.Reason)
	}
	// 不可重试（重试改不了来源契约）
	if p := model.PolicyOf(res2.Reason, res2.EnvBlocked); p.Retryable {
		t.Fatalf("rousi_upstream_contract 不该重试，实际 %+v", p)
	}
	// 不该计失败（是我方实现问题，不是用户任务问题）
	if p := model.PolicyOf(res2.Reason, res2.EnvBlocked); p.CountFailure {
		t.Fatalf("rousi_upstream_contract 不该计失败，实际 %+v", p)
	}
}

// 17. 真 403（非 origin_not_allowed）仍是 not_login。
func TestRousiPlain403IsNotLogin(t *testing.T) {
	m := newRousiMock(t, 403, `{"detail":"invalid credentials"}`, false, 200, `{}`)
	site := newRousiTestSite(m.srv.URL)
	res, _ := site.RunTask(context.Background(), rousiTaskCheckin, rousiCreds())
	if res.Status != model.StatusNotLogin {
		t.Fatalf("普通 403 应 not_login，实际 %q", res.Status)
	}
}
