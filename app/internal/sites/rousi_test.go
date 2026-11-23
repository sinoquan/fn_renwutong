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
	// Idempotency-Key 必须是 UUID v4
	if !uuidV4Re.MatchString(m.gotIdem) {
		t.Fatalf("Idempotency-Key 必须是 UUID v4，实际 %q", m.gotIdem)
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

// 6. UUID v4 格式 + 唯一性。
func TestUUIDv4(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		u, err := uuidV4()
		if err != nil {
			t.Fatalf("uuidV4 出错: %v", err)
		}
		if !uuidV4Re.MatchString(u) {
			t.Fatalf("不是合法 UUID v4：%q", u)
		}
		if seen[u] {
			t.Fatalf("生成重复 UUID：%q", u)
		}
		seen[u] = true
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
	if info.ID != "rousi" || info.Category != model.CatPT || info.Icon != "pt" {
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
