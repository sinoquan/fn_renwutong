package sites

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"renwutong/internal/model"
)

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// growthMock 是成长中心（连登 + 抽奖）的 mock。
type growthMock struct {
	redeemCalls int
	drawCalls   int
	redeemTiers []string
	redeemToken []string
	drawTokens  []string
}

// newGrowthMock 构造 mock：
//   - streakBody: GET /activity/growth/streak 的响应（完整信封）
//   - redeemStatus: POST /redeem 返回的 HTTP 状态（0/200 表示成功并回 code=0）
//   - chances: 抽奖次数
func newGrowthMock(t *testing.T, streakBody string, redeemStatus int, chances int) (*growthMock, *httptest.Server) {
	t.Helper()
	m := &growthMock{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case wbStreakPath:
			_, _ = io.WriteString(w, streakBody)
		case wbRedeemPath:
			m.redeemCalls++
			var req struct {
				Tier        string `json:"tier"`
				ClientToken string `json:"client_token"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &req)
			m.redeemTiers = append(m.redeemTiers, req.Tier)
			m.redeemToken = append(m.redeemToken, req.ClientToken)
			if redeemStatus != 0 && redeemStatus != http.StatusOK {
				w.WriteHeader(redeemStatus)
				_, _ = io.WriteString(w, `{"code":4031,"msg":"not unlocked"}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"tier":"`+req.Tier+`","credit":50,"energy":3,"cards":1,"chances":1}}`)
		case wbLotteryPath:
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"chances":`+itoaInt(chances)+`,"module":{"enabled":true}}}`)
		case wbDrawPath:
			m.drawCalls++
			var req struct {
				ClientToken string `json:"client_token"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &req)
			m.drawTokens = append(m.drawTokens, req.ClientToken)
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"prize_name":"10 积分"}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return m, srv
}

func itoaInt(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf []byte
	for n > 0 {
		buf = append([]byte{byte('0' + n%10)}, buf...)
		n /= 10
	}
	if neg {
		return "-" + string(buf)
	}
	return string(buf)
}

// streakJSON 造一个连登状态响应。tierStatus 传 "claimed"/"locked"/""（解锁未领）。
func streakJSON(days int, nextTier string, remaining int, status7, status14, status28 string) string {
	return `{"code":0,"msg":"OK","data":{` +
		`"streak":{"days":` + itoaInt(days) + `,"month_total_days":` + itoaInt(days) +
		`,"next_tier":"` + nextTier + `","next_tier_remaining":` + itoaInt(remaining) + `},` +
		`"redemption_status":{"tier_7d_status":"` + status7 + `","tier_14d_status":"` + status14 +
		`","tier_28d_status":"` + status28 + `","remaining_days":` + itoaInt(days) + `,` +
		`"tiers":[{"tier":"7d","days":7,"credit":0,"energy":2,"cards":1,"chances":1},` +
		`{"tier":"14d","days":14,"credit":50,"energy":3,"cards":1,"chances":1},` +
		`{"tier":"28d","days":28,"credit":150,"energy":5,"cards":1,"chances":1}]}}}`
}

// 1. 有可兑换档位 + 有抽奖次数 → success，redeem/draw 次数正确，client_token 是 UUID。
func TestClaimRewardsSuccess(t *testing.T) {
	// 7d/14d 已领，28d 解锁未领（""）
	m, srv := newGrowthMock(t, streakJSON(28, "28d", 0, "claimed", "claimed", ""), 0, 2)
	site := newWBTestSite(srv.URL)

	res := site.claimRewards(context.Background(), tok("uid-success", 0))
	if res.Status != model.StatusSuccess {
		t.Fatalf("应 success，实际 %q（%s）", res.Status, res.Message)
	}
	if m.redeemCalls != 1 {
		t.Fatalf("只有 28d 解锁未领，应 redeem 1 次，实际 %d", m.redeemCalls)
	}
	if m.redeemTiers[0] != "28d" {
		t.Fatalf("应兑换 28d，实际 %q", m.redeemTiers[0])
	}
	if m.drawCalls != 2 {
		t.Fatalf("chances=2 应抽奖 2 次，实际 %d", m.drawCalls)
	}
	// client_token 必须是 UUID v4（随机值，每次不同）
	for _, tk := range append(append([]string{}, m.redeemToken...), m.drawTokens...) {
		if !uuidRe.MatchString(tk) {
			t.Fatalf("client_token 必须是 UUID v4，实际 %q", tk)
		}
	}
	if res.Reward != "" {
		t.Fatalf("Reward 字段应通过 Message 表达（本实现不设 Reward），实际 %q", res.Reward)
	}
	if !strings.Contains(res.Message, "28d") || !strings.Contains(res.Message, "抽奖 2 次") {
		t.Fatalf("Message 应汇总兑换与抽奖，实际 %q", res.Message)
	}
}

// 2. 全部 claimed + chances=0 → already，且不调 redeem/draw。
func TestClaimRewardsNothingToClaim(t *testing.T) {
	m, srv := newGrowthMock(t, streakJSON(24, "28d", 4, "claimed", "claimed", "locked"), 0, 0)
	site := newWBTestSite(srv.URL)

	res := site.claimRewards(context.Background(), tok("uid-success", 0))
	if res.Status != model.StatusAlready {
		t.Fatalf("无可领取应 already，实际 %q（%s）", res.Status, res.Message)
	}
	if m.redeemCalls != 0 {
		t.Fatalf("全 claimed/locked 时不该 redeem，实际 %d", m.redeemCalls)
	}
	if m.drawCalls != 0 {
		t.Fatalf("chances=0 不该抽奖，实际 %d", m.drawCalls)
	}
	if !strings.Contains(res.Message, "24") || !strings.Contains(res.Message, "4") {
		t.Fatalf("message 应写连登天数与差几天，实际 %q", res.Message)
	}
}

// 3. redeem 403（未解锁）→ 跳过不判失败；若无其它动作且无抽奖 → already。
func TestClaimRewardsRedeem403Skipped(t *testing.T) {
	m, srv := newGrowthMock(t, streakJSON(10, "14d", 4, "claimed", "", "locked"), http.StatusForbidden, 0)
	site := newWBTestSite(srv.URL)

	res := site.claimRewards(context.Background(), tok("uid-success", 0))
	if m.redeemCalls != 1 {
		t.Fatalf("14d 解锁未领应尝试 redeem 1 次，实际 %d", m.redeemCalls)
	}
	// 403 = 未解锁，当 locked 跳过，不算成功也不算失败
	if res.Status == model.StatusFailed {
		t.Fatalf("redeem 403 不该判失败，实际 %q（%s）", res.Status, res.Message)
	}
	if res.Status != model.StatusAlready {
		t.Fatalf("没有实际兑换成功时应 already，实际 %q", res.Status)
	}
}

// 4. streak 401 → not_login。
func TestClaimRewardsNotLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":401,"msg":"unauthorized"}`)
	}))
	defer srv.Close()
	site := newWBTestSite(srv.URL)

	res := site.claimRewards(context.Background(), tok("uid-x", 0))
	if res.Status != model.StatusNotLogin {
		t.Fatalf("401 应 not_login，实际 %q（%s）", res.Status, res.Message)
	}
}

// 5. Detail/Message 不含 token 明文。
func TestClaimRewardsNoTokenLeak(t *testing.T) {
	m, srv := newGrowthMock(t, streakJSON(28, "28d", 0, "claimed", "claimed", ""), 0, 1)
	_ = m
	site := newWBTestSite(srv.URL)
	tk := tok("uid-success", 0) // AccessToken = "at-uid-success"

	res := site.claimRewards(context.Background(), tk)
	if strings.Contains(res.Message, tk.AccessToken) || strings.Contains(res.Detail, tk.AccessToken) {
		t.Fatalf("token 泄漏：msg=%q detail=%q", res.Message, res.Detail)
	}
	if strings.Contains(res.Detail, tk.RefreshToken) {
		t.Fatalf("refreshToken 泄漏：%q", res.Detail)
	}
}

// 6. RunTask 分派 reward；HasTask 认它。
func TestRunTaskDispatchesReward(t *testing.T) {
	_, srv := newGrowthMock(t, streakJSON(28, "28d", 0, "claimed", "claimed", ""), 0, 1)
	site := newWBTestSite(srv.URL)

	raw, _ := json.Marshal(tok("uid-success", 0))
	res, err := site.RunTask(context.Background(), wbTaskReward, map[string]string{"token": string(raw)})
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("reward 任务应走 claimRewards 并成功，实际 %q（%s）", res.Status, res.Message)
	}
	if !site.HasTask(wbTaskReward) {
		t.Fatal("HasTask 应认 reward")
	}
}

// 7. randomUUIDv4 格式与唯一性。
func TestRandomUUIDv4(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		u := randomUUIDv4()
		if !uuidRe.MatchString(u) {
			t.Fatalf("不是合法 UUID v4：%q", u)
		}
		if seen[u] {
			t.Fatalf("重复 UUID：%q", u)
		}
		seen[u] = true
	}
}
