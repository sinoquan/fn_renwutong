package sites

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// ---- parseAuths / 文件读写 ----

func writeAuthFixture(t *testing.T, dir, uid, nickname, enterpriseID string, expiresAt int64) {
	t.Helper()
	f := workbuddyAuthFile{}
	f.Account.UID = uid
	f.Account.Nickname = nickname
	f.Account.EnterpriseID = enterpriseID
	f.Auth.AccessToken = "at-" + uid
	f.Auth.RefreshToken = "rt-" + uid
	f.Auth.Domain = "www.workbuddy.cn"
	f.Auth.Realm = "cn"
	f.Auth.ExpiresAt = expiresAt
	b, _ := json.MarshalIndent(f, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "workbuddy-"+uid+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestParseAuths(t *testing.T) {
	dir := t.TempDir()
	writeAuthFixture(t, dir, "uid-a", "甲", "", 0)
	writeAuthFixture(t, dir, "uid-b", "乙", "ent-1", 0)
	_ = os.WriteFile(filepath.Join(dir, "workbuddy-broken.json"), []byte("not json"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "state.json"), []byte("{}"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "README.txt"), []byte("x"), 0o600)

	auths, err := parseAuths(dir)
	if err != nil {
		t.Fatalf("parseAuths 出错: %v", err)
	}
	if len(auths) != 2 {
		t.Fatalf("应解析出 2 个账号，实际 %d", len(auths))
	}
	if auths[0].UID != "uid-a" || auths[1].UID != "uid-b" {
		t.Fatalf("应按 uid 排序，实际 %v", []string{auths[0].UID, auths[1].UID})
	}
	if auths[0].AccessToken != "at-uid-a" || auths[1].RefreshToken != "rt-uid-b" {
		t.Fatalf("token 解析错：%+v %+v", auths[0], auths[1])
	}
	if auths[1].EnterpriseID != "ent-1" {
		t.Fatalf("enterpriseId 解析错：%q", auths[1].EnterpriseID)
	}
}

func TestParseAuthsMissingDir(t *testing.T) {
	_, err := parseAuths(filepath.Join(t.TempDir(), "nope"))
	if err == nil {
		t.Fatal("目录不存在应报错")
	}
}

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

// ---- 脱敏 ----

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

// ---- 端到端：签到三态 + 企业账号跳过 + refresh 原子写 ----

func newWBServer(t *testing.T) (*httptest.Server, *int, *int) {
	t.Helper()
	var billingCalls, refreshCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case wbCheckinPath:
			billingCalls++
			if r.Header.Get("Authorization") == "" || r.Header.Get("X-User-Id") == "" {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"code":400}`))
				return
			}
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
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"new-at","refreshToken":"new-rt","expiresAt":` + strconv.FormatInt(time.Now().Add(24*time.Hour).Unix(), 10) + `}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &billingCalls, &refreshCalls
}

// newTestSite 构造指向 mock 上游的 site（base 可注入，测试才能直连）。
func newWorkbuddyTestSite(dir, base string) *workbuddySite {
	u, _ := url.Parse(base)
	return &workbuddySite{authsDir: dir, client: netx.New(), billingBase: base, chatBase: base,
		allowedHosts: []string{u.Hostname()}}
}

func TestCheckinThreeStates(t *testing.T) {
	srv, _, _ := newWBServer(t)
	dir := t.TempDir()
	writeAuthFixture(t, dir, "uid-success", "", "", time.Now().Add(24*time.Hour).Unix())
	writeAuthFixture(t, dir, "uid-already", "", "", time.Now().Add(24*time.Hour).Unix())
	writeAuthFixture(t, dir, "uid-fail", "", "", time.Now().Add(24*time.Hour).Unix())

	site := newWorkbuddyTestSite(dir, srv.URL)

	// 单账号：success
	r := site.checkin(context.Background(), mustAuth(t, site, "uid-success"))
	if r.Status != model.StatusSuccess {
		t.Fatalf("success 账号应签到成功，实际 %v", r.Status)
	}
	// 单账号：already
	r = site.checkin(context.Background(), mustAuth(t, site, "uid-already"))
	if r.Status != model.StatusAlready {
		t.Fatalf("already 账号应判 already，实际 %v", r.Status)
	}
	// 单账号：failed
	r = site.checkin(context.Background(), mustAuth(t, site, "uid-fail"))
	if r.Status != model.StatusFailed {
		t.Fatalf("fail 账号应判 failed，实际 %v", r.Status)
	}
}

func mustAuth(t *testing.T, site *workbuddySite, uid string) workbuddyAuth {
	t.Helper()
	auths, err := parseAuths(site.authsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range auths {
		if a.UID == uid {
			return a
		}
	}
	t.Fatalf("找不到账号 %s", uid)
	return workbuddyAuth{}
}

func TestCheckinEnterpriseSkipped(t *testing.T) {
	srv, _, billingCalls := newWBServer(t)
	dir := t.TempDir()
	writeAuthFixture(t, dir, "uid-ent", "", "ent-1", time.Now().Add(24*time.Hour).Unix())
	site := newWorkbuddyTestSite(dir, srv.URL)

	r := site.checkin(context.Background(), mustAuth(t, site, "uid-ent"))
	if r.Status != model.StatusAlready {
		t.Fatalf("企业账号应跳过签到（already），实际 %v", r.Status)
	}
	if *billingCalls != 0 {
		t.Fatalf("企业账号不该发签到请求，实际发了 %d 次", *billingCalls)
	}
}

// 签到前 token 已过期 → 临时 refresh 拿新 AT，**但不写回 auths 文件**（只读）。
func TestCheckinRefreshTempNotPersisted(t *testing.T) {
	srv, billingCalls, refreshCalls := newWBServer(t)
	dir := t.TempDir()
	// 已过期：应触发临时 refresh（uid 用 uid-success，刷新后能签到成功）
	writeAuthFixture(t, dir, "uid-success", "", "", time.Now().Add(-1*time.Hour).Unix())
	site := newWorkbuddyTestSite(dir, srv.URL)

	// 记录签到前文件内容
	before, _ := os.ReadFile(filepath.Join(dir, "workbuddy-uid-success.json"))

	r := site.checkin(context.Background(), mustAuth(t, site, "uid-success"))
	if r.Status != model.StatusSuccess {
		t.Fatalf("过期 token 临时刷新后应签到成功，实际 %v：%s", r.Status, r.Message)
	}
	if *refreshCalls != 1 {
		t.Fatalf("应临时 refresh 1 次，实际 %d", *refreshCalls)
	}
	if *billingCalls != 1 {
		t.Fatalf("应签到 1 次，实际 %d", *billingCalls)
	}
	// 关键：auths 文件**不变**（任务通只读不写）
	after, _ := os.ReadFile(filepath.Join(dir, "workbuddy-uid-success.json"))
	if string(before) != string(after) {
		t.Fatal("签到不该写回 auths 文件（只读不写，保活是 wb2api 的活）")
	}
	// 无 .tmp 残留
	if _, err := os.Stat(filepath.Join(dir, "workbuddy-uid-success.json.tmp")); !os.IsNotExist(err) {
		t.Fatal("应无 .tmp 残留")
	}
}

// token 未过期时签到不触发 refresh。
func TestCheckinFreshTokenNoRefresh(t *testing.T) {
	srv, _, refreshCalls := newWBServer(t)
	dir := t.TempDir()
	writeAuthFixture(t, dir, "uid-success", "", "", time.Now().Add(24*time.Hour).Unix())
	site := newWorkbuddyTestSite(dir, srv.URL)

	r := site.checkin(context.Background(), mustAuth(t, site, "uid-success"))
	if r.Status != model.StatusSuccess {
		t.Fatalf("应签到成功，实际 %v", r.Status)
	}
	if *refreshCalls != 0 {
		t.Fatalf("未过期不该 refresh，实际 %d 次", *refreshCalls)
	}
}

// ---- 一账号一任务（决策 1）----

// RunTask 必须用 p["uid"] 定位单个账号，缺 uid 报 workbuddy_no_account（不是批量跑）。
func TestRunTaskRequiresUID(t *testing.T) {
	srv, _, _ := newWBServer(t)
	dir := t.TempDir()
	writeAuthFixture(t, dir, "uid-success", "", "", time.Now().Add(24*time.Hour).Unix())
	site := newWorkbuddyTestSite(dir, srv.URL)

	r, err := site.RunTask(context.Background(), wbTaskCheckin, map[string]string{})
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if r.Status != model.StatusFailed || r.Reason != "workbuddy_no_account" {
		t.Fatalf("缺 uid 应报 workbuddy_no_account，实际 %q / %q", r.Status, r.Reason)
	}
}

// RunTask 指定 uid 只签那一个账号。
func TestRunTaskSingleAccount(t *testing.T) {
	srv, billingCalls, _ := newWBServer(t)
	dir := t.TempDir()
	writeAuthFixture(t, dir, "uid-success", "", "", time.Now().Add(24*time.Hour).Unix())
	writeAuthFixture(t, dir, "uid-already", "", "", time.Now().Add(24*time.Hour).Unix())
	site := newWorkbuddyTestSite(dir, srv.URL)

	r, err := site.RunTask(context.Background(), wbTaskCheckin, map[string]string{"uid": "uid-success"})
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if r.Status != model.StatusSuccess {
		t.Fatalf("指定 uid-success 应签到成功，实际 %v", r.Status)
	}
	if *billingCalls != 1 {
		t.Fatalf("只该签到 1 个账号，实际 %d 次", *billingCalls)
	}
}

// Fields 必须声明 uid 身份字段（AccountFP 据此判重，一账号一任务）。
func TestFieldsDeclaresUID(t *testing.T) {
	site := &workbuddySite{}
	fields := site.Fields()
	if len(fields) != 1 || fields[0].Key != "uid" || !fields[0].Required {
		t.Fatalf("Fields 应声明必填的 uid 字段，实际 %+v", fields)
	}
}

// TaskSpecs 只含 checkin（决策 2：保活删掉）。
func TestTaskSpecsOnlyCheckin(t *testing.T) {
	site := &workbuddySite{}
	specs := site.TaskSpecs()
	if len(specs) != 1 || specs[0].Key != "checkin" {
		t.Fatalf("TaskSpecs 应只剩 checkin，实际 %+v", specs)
	}
	if site.HasTask("keepalive") {
		t.Fatal("keepalive 任务已删，HasTask 不该再认它")
	}
}

// ListAccounts 只回 uid/nickname/enterpriseId，绝不带 token。
func TestListAccountsNoToken(t *testing.T) {
	dir := t.TempDir()
	writeAuthFixture(t, dir, "uid-a", "甲", "", time.Now().Add(24*time.Hour).Unix())
	writeAuthFixture(t, dir, "uid-b", "乙", "ent-1", time.Now().Add(24*time.Hour).Unix())
	site := &workbuddySite{authsDir: dir}

	accounts, err := site.ListAccounts()
	if err != nil {
		t.Fatalf("ListAccounts 出错: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("应返回 2 个账号，实际 %d", len(accounts))
	}
	// 序列化后绝不能出现 token 明文
	b, _ := json.Marshal(accounts)
	if strings.Contains(string(b), "at-uid") || strings.Contains(string(b), "rt-uid") {
		t.Fatalf("ListAccounts 泄了 token：%s", string(b))
	}
	if accounts[0].UID != "uid-a" || accounts[0].Nickname != "甲" {
		t.Fatalf("账号字段错：%+v", accounts[0])
	}
}
