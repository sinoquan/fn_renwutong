package sites

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// ---- 判定辅助 ----

func resp(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestCodeOfAndIsAlready(t *testing.T) {
	if codeOf(resp(200, `{"code":0}`), []byte(`{"code":0}`)) != 0 {
		t.Fatal("code 0 应为 0")
	}
	if codeOf(resp(200, `{"code":10001}`), []byte(`{"code":10001}`)) != 10001 {
		t.Fatal("应返回 code 10001")
	}
	if codeOf(resp(200, `{}`), []byte(`{}`)) != 0 {
		t.Fatal("无 code 且 200 应为 0")
	}
	if codeOf(resp(500, `{}`), []byte(`{}`)) != 500 {
		t.Fatal("应退回 HTTP 500")
	}

	if !isAlready(`{"message":"今日已签到"}`) {
		t.Fatal("「已签到」应判 already")
	}
	if !isAlready(`{"message":"already checked in"}`) {
		t.Fatal("already 应判 already")
	}
	if isAlready(`{"message":"ok"}`) {
		t.Fatal("ok 不应判 already")
	}
}

func TestNeedsRefresh(t *testing.T) {
	if !needsRefresh(0, wbRefreshWindow) {
		t.Fatal("expiresAt=0 应视为该刷新")
	}
	if !needsRefresh(time.Now().Add(1*time.Hour).Unix(), wbRefreshWindow) {
		t.Fatal("1 小时后过期应刷新（窗口 2h）")
	}
	if needsRefresh(time.Now().Add(3*time.Hour).Unix(), wbRefreshWindow) {
		t.Fatal("3 小时后过期不该刷新")
	}
}

func TestRedactSecrets(t *testing.T) {
	secret := "eyJhbGciOi.verysecret.token"
	if strings.Contains(redactBody(`{"accessToken":"`+secret+`","message":"ok"}`), secret) {
		t.Fatal("accessToken 明文没被脱敏")
	}
	if strings.Contains(redactBody(`{"device_token":"`+secret+`"}`), secret) {
		t.Fatal("device_token 明文没被脱敏")
	}
	if strings.Contains(redactErr(&testErr{msg: "refreshToken=" + secret}), secret) {
		t.Fatal("refreshToken 明文没被脱敏")
	}
	if !strings.Contains(redactBody(`{"message":"ok"}`), "ok") {
		t.Fatal("无关内容不该被改")
	}
}

type testErr struct{ msg string }

func (e *testErr) Error() string { return e.msg }

// ---- token 解析 ----

func TestParseToken(t *testing.T) {
	raw := `{"accessToken":"at","refreshToken":"rt","expiresAt":123,"uid":"u","nickname":"n"}`
	tok, err := parseToken(raw)
	if err != nil {
		t.Fatalf("parseToken 出错: %v", err)
	}
	if tok.AccessToken != "at" || tok.RefreshToken != "rt" || tok.UID != "u" || tok.ExpiresAt != 123 {
		t.Fatalf("token 解析错：%+v", tok)
	}
	if _, err := parseToken(""); err == nil {
		t.Fatal("空 token 应报错")
	}
	if _, err := parseToken("not json"); err == nil {
		t.Fatal("非 JSON 应报错")
	}
}

// ---- 签到三态（mock 上游）----

func newWBServer(t *testing.T) (*httptest.Server, *int, *int) {
	t.Helper()
	var billingCalls, refreshCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case wbCheckinPath:
			billingCalls++
			switch r.Header.Get("X-User-Id") {
			case "uid-success":
				_, _ = w.Write([]byte(`{"code":0,"message":"ok"}`))
			case "uid-already":
				_, _ = w.Write([]byte(`{"code":1,"message":"今日已签到"}`))
			default:
				_, _ = w.Write([]byte(`{"code":10001,"message":"签到失败"}`))
			}
		case wbRefreshPath:
			refreshCalls++
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"new-at","refreshToken":"new-rt","expiresAt":` + wbItoa(time.Now().Add(24*time.Hour).Unix()) + `}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &billingCalls, &refreshCalls
}

func wbItoa(n int64) string { return strconv.FormatInt(n, 10) }

func newWBTestSite(base string) *workbuddySite {
	u, _ := url.Parse(base)
	return &workbuddySite{client: netx.New(), billingBase: base, chatBase: base, allowedHosts: []string{u.Hostname()}}
}

func tok(uid string, expiresAt int64) WbToken {
	return WbToken{AccessToken: "at-" + uid, RefreshToken: "rt-" + uid, UID: uid, ExpiresAt: expiresAt}
}

func TestCheckinThreeStates(t *testing.T) {
	srv, _, _ := newWBServer(t)
	site := newWBTestSite(srv.URL)
	future := time.Now().Add(24 * time.Hour).Unix()

	if r := site.checkin(context.Background(), tok("uid-success", future)); r.Status != model.StatusSuccess {
		t.Fatalf("success 账号应签到成功，实际 %v", r.Status)
	}
	if r := site.checkin(context.Background(), tok("uid-already", future)); r.Status != model.StatusAlready {
		t.Fatalf("already 账号应判 already，实际 %v", r.Status)
	}
	if r := site.checkin(context.Background(), tok("uid-fail", future)); r.Status != model.StatusFailed {
		t.Fatalf("fail 账号应判 failed，实际 %v", r.Status)
	}
}

func TestCheckinEnterpriseSkipped(t *testing.T) {
	srv, _, billingCalls := newWBServer(t)
	site := newWBTestSite(srv.URL)
	tk := tok("uid-ent", time.Now().Add(24*time.Hour).Unix())
	tk.EnterpriseID = "ent-1"

	r := site.checkin(context.Background(), tk)
	if r.Status != model.StatusAlready {
		t.Fatalf("企业账号应跳过（already），实际 %v", r.Status)
	}
	if *billingCalls != 0 {
		t.Fatalf("企业账号不该发签到请求，实际 %d 次", *billingCalls)
	}
}

func TestCheckinRefreshTemp(t *testing.T) {
	srv, billingCalls, refreshCalls := newWBServer(t)
	site := newWBTestSite(srv.URL)
	tk := tok("uid-success", time.Now().Add(-1*time.Hour).Unix()) // 已过期

	r := site.checkin(context.Background(), tk)
	if r.Status != model.StatusSuccess {
		t.Fatalf("过期 token 临时刷新后应签到成功，实际 %v：%s", r.Status, r.Message)
	}
	if *refreshCalls != 1 {
		t.Fatalf("应临时 refresh 1 次，实际 %d", *refreshCalls)
	}
	if *billingCalls != 1 {
		t.Fatalf("应签到 1 次，实际 %d", *billingCalls)
	}
}

func TestCheckinFreshNoRefresh(t *testing.T) {
	srv, _, refreshCalls := newWBServer(t)
	site := newWBTestSite(srv.URL)
	r := site.checkin(context.Background(), tok("uid-success", time.Now().Add(24*time.Hour).Unix()))
	if r.Status != model.StatusSuccess {
		t.Fatalf("应签到成功，实际 %v", r.Status)
	}
	if *refreshCalls != 0 {
		t.Fatalf("未过期不该 refresh，实际 %d 次", *refreshCalls)
	}
}

// ---- RunTask：从 p["token"] 解凭据 ----

func TestRunTaskUsesTokenField(t *testing.T) {
	srv, billingCalls, _ := newWBServer(t)
	site := newWBTestSite(srv.URL)
	tk := tok("uid-success", time.Now().Add(24*time.Hour).Unix())
	raw, _ := json.Marshal(tk)

	r, err := site.RunTask(context.Background(), wbTaskCheckin, map[string]string{"token": string(raw)})
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if r.Status != model.StatusSuccess {
		t.Fatalf("应签到成功，实际 %v", r.Status)
	}
	if *billingCalls != 1 {
		t.Fatalf("应签到 1 次，实际 %d", *billingCalls)
	}
}

func TestRunTaskMissingToken(t *testing.T) {
	site := newWBTestSite("http://127.0.0.1:1")
	r, err := site.RunTask(context.Background(), wbTaskCheckin, map[string]string{})
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if r.Status != model.StatusFailed {
		t.Fatalf("缺 token 应 failed，实际 %v", r.Status)
	}
}

// ---- Fields / TaskSpecs ----

func TestFieldsDeclaresToken(t *testing.T) {
	site := &workbuddySite{}
	fields := site.Fields()
	if len(fields) != 1 || fields[0].Key != "token" || fields[0].Type != "hidden" || !fields[0].Required {
		t.Fatalf("Fields 应声明必填 hidden 的 token 字段，实际 %+v", fields)
	}
}

// ---- OAuth 登录（mock）----

func TestStartLogin(t *testing.T) {
	var statePath, tokenPath, accountPath bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case wbStatePath:
			statePath = true
			_, _ = w.Write([]byte(`{"code":0,"data":{"state":"s123","authUrl":"https://login.example.com/qr"}}`))
		case wbTokenPath:
			tokenPath = true
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"at","refreshToken":"rt","expiresIn":3600}}`))
		case wbAccountPath:
			accountPath = true
			_, _ = w.Write([]byte(`{"code":0,"data":{"uid":"u1","nickname":"依修","enterpriseId":""}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	site := newWBTestSite(srv.URL)

	state, authURL, err := site.StartLogin(context.Background())
	if err != nil {
		t.Fatalf("StartLogin 出错: %v", err)
	}
	if state != "s123" || authURL != "https://login.example.com/qr" {
		t.Fatalf("state/authUrl 错：%q %q", state, authURL)
	}
	if !statePath {
		t.Fatal("没打到 state 端点")
	}
	_ = tokenPath
	_ = accountPath
}

func TestPollLoginPendingThenDone(t *testing.T) {
	var tokenCalls int
	var accountCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case wbTokenPath:
			tokenCalls++
			if tokenCalls == 1 {
				_, _ = w.Write([]byte(`{"code":1,"message":"login ing"}`))
			} else {
				_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"at","refreshToken":"rt","expiresAt":` + wbItoa(time.Now().Add(24*time.Hour).Unix()) + `}}`))
			}
		case wbAccountPath:
			accountCalls++
			_, _ = w.Write([]byte(`{"code":0,"data":{"uid":"u1","nickname":"依修","enterpriseId":""}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	site := newWBTestSite(srv.URL)

	tok, pending, err := site.PollLogin(context.Background(), "s123")
	if err != nil || !pending {
		t.Fatalf("第一次应 pending，实际 pending=%v err=%v", pending, err)
	}
	tok, pending, err = site.PollLogin(context.Background(), "s123")
	if err != nil || pending {
		t.Fatalf("第二次应完成，实际 pending=%v err=%v", pending, err)
	}
	if tok.AccessToken != "at" || tok.UID != "u1" || tok.Nickname != "依修" {
		t.Fatalf("token/账号信息错：%+v", tok)
	}
	if accountCalls != 1 {
		t.Fatalf("应调 1 次 account，实际 %d", accountCalls)
	}
}

// ---- keepalive（保号）+ UpdatedFields 写回 ----

// 保号：token 已过期 → refresh 后 UpdatedFields["token"] 含新 token。
func TestKeepaliveRefreshesAndUpdates(t *testing.T) {
	srv, _, refreshCalls := newWBServer(t)
	site := newWBTestSite(srv.URL)
	tk := tok("uid-success", time.Now().Add(-1*time.Hour).Unix()) // 已过期

	r := site.keepalive(context.Background(), tk)
	if r.Status != model.StatusSuccess {
		t.Fatalf("保号应成功，实际 %v：%s", r.Status, r.Message)
	}
	if *refreshCalls != 1 {
		t.Fatalf("应 refresh 1 次，实际 %d", *refreshCalls)
	}
	if r.UpdatedFields == nil || r.UpdatedFields["token"] == "" {
		t.Fatal("保号 refresh 后必须回传 UpdatedFields[\"token\"]")
	}
	// 新 token 序列化回来能解出新的 accessToken
	var nt WbToken
	if err := json.Unmarshal([]byte(r.UpdatedFields["token"]), &nt); err != nil {
		t.Fatalf("UpdatedFields token 不是合法 JSON: %v", err)
	}
	if nt.AccessToken != "new-at" || nt.RefreshToken != "new-rt" {
		t.Fatalf("新 token 应含 new-at/new-rt，实际 %+v", nt)
	}
}

// 保号：token 新鲜 → 不 refresh、无 UpdatedFields。
func TestKeepaliveFreshNoRefresh(t *testing.T) {
	srv, _, refreshCalls := newWBServer(t)
	site := newWBTestSite(srv.URL)
	r := site.keepalive(context.Background(), tok("uid-success", time.Now().Add(24*time.Hour).Unix()))
	if r.Status != model.StatusAlready {
		t.Fatalf("token 新鲜应 already，实际 %v", r.Status)
	}
	if *refreshCalls != 0 {
		t.Fatalf("未过期不该 refresh，实际 %d 次", *refreshCalls)
	}
	if len(r.UpdatedFields) != 0 {
		t.Fatalf("未刷新不该有 UpdatedFields，实际 %+v", r.UpdatedFields)
	}
}

// TaskSpecs 应含 checkin + keepalive 两个任务。
func TestTaskSpecsThreeTasks(t *testing.T) {
	site := &workbuddySite{}
	specs := site.TaskSpecs()
	if len(specs) != 3 {
		t.Fatalf("TaskSpecs 应含 3 个任务（checkin/keepalive/reward），实际 %d", len(specs))
	}
	keys := map[string]bool{}
	for _, s := range specs {
		keys[s.Key] = true
	}
	for _, want := range []string{"checkin", "keepalive", "reward"} {
		if !keys[want] {
			t.Fatalf("应含 %s，实际 %v", want, keys)
		}
	}
	if !site.HasTask("keepalive") || !site.HasTask("reward") {
		t.Fatal("HasTask 应认 keepalive 与 reward")
	}
	// reward 的 TypeLabel 应是「领积分」（TAB 上要能看出区别）
	for _, sp := range specs {
		if sp.Key == "reward" && sp.TypeLabel != "领积分" {
			t.Fatalf("reward 的 TypeLabel 应为「领积分」，实际 %q", sp.TypeLabel)
		}
	}
}
