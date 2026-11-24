package sites

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"renwutong/internal/model"
)

// creditMock 是「签到 + 余额」的 mock：按请求顺序记录路径，并按需返回余额。
type creditMock struct {
	mu    sync.Mutex
	order []string
	// 余额响应：依次返回 balances 里的值；用尽后重复最后一个
	balances []string
	balanceI int
	// 签到响应
	checkinStatus int
	checkinBody   string
	// 余额接口 HTTP 状态（默认 200）
	balanceStatus int
}

func newCreditMock(t *testing.T, balances []string, checkinStatus int, checkinBody string) (*creditMock, *httptest.Server) {
	t.Helper()
	m := &creditMock{balances: balances, checkinStatus: checkinStatus, checkinBody: checkinBody, balanceStatus: 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.order = append(m.order, r.URL.Path)
		m.mu.Unlock()

		switch r.URL.Path {
		case wbResourcePath:
			if m.balanceStatus != 200 {
				w.WriteHeader(m.balanceStatus)
				_, _ = io.WriteString(w, `{"code":500,"msg":"boom"}`)
				return
			}
			m.mu.Lock()
			body := "0"
			if len(m.balances) > 0 {
				idx := m.balanceI
				if idx >= len(m.balances) {
					idx = len(m.balances) - 1
				}
				body = m.balances[idx]
				m.balanceI++
			}
			m.mu.Unlock()
			_, _ = io.WriteString(w, creditRespJSON(body))
		case wbCheckinPath:
			w.WriteHeader(m.checkinStatus)
			_, _ = io.WriteString(w, m.checkinBody)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return m, srv
}

// creditRespJSON 造一个余额响应，总剩余 = remain（放在单个 Account 里，Cycle 口径）。
func creditRespJSON(remain string) string {
	return `{"code":0,"msg":"OK","data":{"Response":{"Data":{"TotalCount":1,"TotalDosage":0,"Accounts":[` +
		`{"PackageName":"pkg","CapacityUnit":"credits","CapacityRemain":0,"CapacityUsed":100,"CapacitySize":100,` +
		`"CycleCapacityRemain":` + remain + `,"CycleCapacitySize":1000,"CycleCapacityUsed":0,` +
		`"CycleEndTime":"2026-12-03 02:26:53","DeductionEndTime":1796236013000}]}}}}`
}

func creditTok() WbToken {
	return WbToken{AccessToken: "at-secret", RefreshToken: "rt-secret", UID: "uid-1",
		ExpiresAt: time.Now().Add(24 * time.Hour).Unix()}
}

// 1. 签到成功 + before=4930/after=5030 → Message/Reward/Data 都对。
func TestCheckinReportsCredits(t *testing.T) {
	m, srv := newCreditMock(t, []string{"930", "1030"}, 200, `{"code":0,"msg":"ok"}`)
	site := newWBTestSite(srv.URL)

	res := site.checkin(context.Background(), creditTok())
	if res.Status != model.StatusSuccess {
		t.Fatalf("应成功，实际 %q（%s）", res.Status, res.Message)
	}
	// cycle size=1000，remain 930/1030 → 截到 1000（remain>size 归 size）
	// 930 → remain 930；1030 → 归到 1000。delta = 70
	if !strings.Contains(res.Message, "本次 +70 积分") {
		t.Fatalf("Message 应含「本次 +70 积分」，实际 %q", res.Message)
	}
	if !strings.Contains(res.Message, "当前 1000 积分") {
		t.Fatalf("Message 应含「当前 1000 积分」，实际 %q", res.Message)
	}
	if res.Reward != "+70 积分" {
		t.Fatalf("Reward 应为「+70 积分」，实际 %q", res.Reward)
	}
	if res.Data["credits_before"] != "930" || res.Data["credits_after"] != "1000" || res.Data["credits_delta"] != "70" {
		t.Fatalf("Data 三字段不对：%+v", res.Data)
	}
	_ = m
}

// 2. before == after → Message 含「本次 +0 积分」，Reward 为空。
func TestCheckinZeroDelta(t *testing.T) {
	_, srv := newCreditMock(t, []string{"500", "500"}, 200, `{"code":0}`)
	site := newWBTestSite(srv.URL)

	res := site.checkin(context.Background(), creditTok())
	if res.Status != model.StatusSuccess {
		t.Fatalf("应成功，实际 %q", res.Status)
	}
	if !strings.Contains(res.Message, "本次 +0 积分") {
		t.Fatalf("delta=0 应写「本次 +0 积分」，实际 %q", res.Message)
	}
	if res.Reward != "" {
		t.Fatalf("delta=0 不该写 Reward，实际 %q", res.Reward)
	}
}

// 3. 已签到 → Message 含「今天已签到」「当前 X 积分」，不写 Reward。
func TestCheckinAlreadyReportsBalance(t *testing.T) {
	_, srv := newCreditMock(t, []string{"5030", "5030"}, 200, `{"code":10001,"message":"今日已签到"}`)
	site := newWBTestSite(srv.URL)

	res := site.checkin(context.Background(), creditTok())
	if res.Status != model.StatusAlready {
		t.Fatalf("应 already，实际 %q（%s）", res.Status, res.Message)
	}
	if !strings.Contains(res.Message, "今天已签到") || !strings.Contains(res.Message, "当前 1000 积分") {
		t.Fatalf("Message 应含已签到 + 当前积分，实际 %q", res.Message)
	}
	if res.Reward != "" {
		t.Fatalf("已签到不该写 Reward，实际 %q", res.Reward)
	}
}

// 4. 余额接口 500 → 签到仍 success，且 Message 不含积分数字。
func TestCheckinBalanceFailureDoesNotFailCheckin(t *testing.T) {
	m, srv := newCreditMock(t, nil, 200, `{"code":0}`)
	m.balanceStatus = 500
	site := newWBTestSite(srv.URL)

	res := site.checkin(context.Background(), creditTok())
	if res.Status != model.StatusSuccess {
		t.Fatalf("余额查询失败不该影响签到判定，实际 %q（%s）", res.Status, res.Message)
	}
	if res.Message != "签到成功" {
		t.Fatalf("查不到余额时 Message 应只是「签到成功」，实际 %q", res.Message)
	}
	if strings.Contains(res.Message, "积分") {
		t.Fatalf("查不到余额时不该出现积分数字，实际 %q", res.Message)
	}
	if res.Reward != "" {
		t.Fatalf("查不到余额时不该写 Reward，实际 %q", res.Reward)
	}
}

// 5. token 不泄漏。
func TestCheckinCreditsNoTokenLeak(t *testing.T) {
	_, srv := newCreditMock(t, []string{"930", "1030"}, 200, `{"code":0}`)
	site := newWBTestSite(srv.URL)
	tk := creditTok()

	res := site.checkin(context.Background(), tk)
	for _, s := range []string{res.Message, res.Detail, res.Reward} {
		if strings.Contains(s, tk.AccessToken) || strings.Contains(s, tk.RefreshToken) {
			t.Fatalf("token 泄漏：%q", s)
		}
	}
	for _, v := range res.Data {
		if strings.Contains(v, tk.AccessToken) {
			t.Fatalf("Data 里泄漏 token：%v", res.Data)
		}
	}
}

// 6. 请求顺序必须是 [余额, 签到, 余额]。
func TestCheckinRequestOrder(t *testing.T) {
	m, srv := newCreditMock(t, []string{"930", "1030"}, 200, `{"code":0}`)
	site := newWBTestSite(srv.URL)

	_ = site.checkin(context.Background(), creditTok())

	m.mu.Lock()
	defer m.mu.Unlock()
	want := []string{wbResourcePath, wbCheckinPath, wbResourcePath}
	if len(m.order) != len(want) {
		t.Fatalf("请求数应为 %d（余额/签到/余额），实际 %d：%v", len(want), len(m.order), m.order)
	}
	for i := range want {
		if m.order[i] != want[i] {
			t.Fatalf("第 %d 个请求应为 %s，实际 %s（全部：%v）", i+1, want[i], m.order[i], m.order)
		}
	}
}

// 7. accountRemain 口径：Cycle 优先、越界处理。
func TestAccountRemain(t *testing.T) {
	// 无 Cycle 包 → Capacity 口径
	r, sz := accountRemain(wbCreditAccount{CapacityRemain: 30, CapacityUsed: 70, CapacitySize: 100})
	if r != 30 || sz != 100 {
		t.Fatalf("Capacity 口径应为 (30,100)，实际 (%v,%v)", r, sz)
	}
	// Cycle 优先
	r, sz = accountRemain(wbCreditAccount{CapacityRemain: 999, CapacitySize: 999,
		CycleCapacityRemain: 500, CycleCapacitySize: 1000})
	if r != 500 || sz != 1000 {
		t.Fatalf("Cycle 口径应为 (500,1000)，实际 (%v,%v)", r, sz)
	}
	// Cycle remain > size → 截到 size
	r, _ = accountRemain(wbCreditAccount{CycleCapacityRemain: 1200, CycleCapacitySize: 1000})
	if r != 1000 {
		t.Fatalf("remain>size 应截到 1000，实际 %v", r)
	}
	// Cycle remain < 0 → 0
	r, _ = accountRemain(wbCreditAccount{CycleCapacityRemain: -5, CycleCapacitySize: 1000})
	if r != 0 {
		t.Fatalf("remain<0 应归零，实际 %v", r)
	}
	// CycleCapacityUsed 比推断的大 → 用 used 反推
	r, _ = accountRemain(wbCreditAccount{CycleCapacityRemain: 900, CycleCapacitySize: 1000, CycleCapacityUsed: 300})
	if r != 700 {
		t.Fatalf("used 更大时应用 size-used=700，实际 %v", r)
	}
}

var _ = json.Marshal
