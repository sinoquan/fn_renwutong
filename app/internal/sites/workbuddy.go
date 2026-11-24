package sites

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// 上游域名（CN realm，见 workbuddy-checkin-plan.md §2.1）。
const (
	wbBillingBase = "https://www.codebuddy.cn"
	wbChatBase    = "https://copilot.tencent.com"
	wbCheckinPath = "/v2/billing/meter/daily-checkin"
	// 积分余额（同一个 billing 域）。签到前后各查一次，用来报「本次 +N · 当前 M」。
	wbResourcePath = "/v2/billing/meter/get-user-resource"
	wbRefreshPath  = "/v2/plugin/auth/token/refresh"
	// 成长中心（连登档位兑换 + 抽奖）—— growth 域，与 checkin 同 base。
	wbStreakPath  = "/activity/growth/streak"
	wbRedeemPath  = "/activity/growth/redeem"
	wbLotteryPath = "/activity/growth/lottery/summary"
	wbDrawPath    = "/activity/growth/lottery/draw"
	// OAuth 设备授权流的三步端点（扫码登录）。
	wbStatePath   = "/v2/plugin/auth/state"
	wbTokenPath   = "/v2/plugin/auth/token"
	wbAccountPath = "/v2/plugin/login/account"
)

// 站点标识与任务 key。
const (
	wbSiteID        = "workbuddy"
	wbTaskCheckin   = "checkin"
	wbTaskKeepalive = "keepalive"
	wbTaskReward    = "reward"
	// accessToken 还剩 2 小时内过期就临时 refresh。
	wbRefreshWindow = 2 * time.Hour
	// OAuth 扫码登录的 state 过期时间：用户 10 分钟内不扫码就作废。
	wbStateTTL = 10 * time.Minute
)

// WbToken 是 WorkBuddy 一个账号的完整凭据（从 OAuth 登录拿到）。
//
// ⚠️ accessToken / refreshToken 是明文凭据：**绝不允许**进入日志、RunResult.Detail、
// 错误信息或任何接口下发字段。所有"要展示"的地方都必须走 redactBody/redactErr。
//
// 在任务里它被序列化成 JSON 存进 `token` 字段，由 keyring 加密（建任务时
// server 对所有字段统一 Encrypt，调度器执行时 Decrypt 后传给 RunTask）。
//
// 导出（WbToken）是因为 server 包的登录 handler 需要这个类型做返回值。
type WbToken struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresAt    int64  `json:"expiresAt"` // unix 秒
	UID          string `json:"uid"`
	Nickname     string `json:"nickname,omitempty"`
	EnterpriseID string `json:"enterpriseId,omitempty"`
	Domain       string `json:"domain,omitempty"`
}

// workbuddySite 实现 Site + TaskRunner + TaskProvider。
//
// 账号来自「WorkBuddy OAuth 扫码登录」：用户扫码登录 → 拿到 token → 存进任务通的
// keyring（`token` 字段）。**与 wb2api 彻底解耦**，不读它的 auths 目录、不写它的文件。
type workbuddySite struct {
	client       *netx.Client
	billingBase  string
	chatBase     string
	allowedHosts []string
}

// NewWorkBuddy 构造 WorkBuddy 站点（扫码登录 + 签到）。
func NewWorkBuddy(c *netx.Client) Site {
	return &workbuddySite{
		client:       c,
		billingBase:  wbBillingBase,
		chatBase:     wbChatBase,
		allowedHosts: []string{"www.codebuddy.cn", "copilot.tencent.com", "www.workbuddy.cn"},
	}
}

// allowed 返回站点白名单（测试可注入 mock host）。
func (w *workbuddySite) allowed() []string {
	if len(w.allowedHosts) > 0 {
		return w.allowedHosts
	}
	return []string{"www.codebuddy.cn", "copilot.tencent.com", "www.workbuddy.cn"}
}

func (w *workbuddySite) Info() model.SiteInfo {
	return model.SiteInfo{
		ID:           wbSiteID,
		Name:         "WorkBuddy 保号",
		URL:          "https://www.workbuddy.cn",
		Aliases:      []string{"workbuddy", "wb", "保号"},
		Category:     model.CatAI,
		Icon:         "ai",
		Summary:      "WorkBuddy 账号签到",
		Description:  "通过 WorkBuddy OAuth 扫码登录添加账号，token 存入本机 keyring，对每个账号做「每日签到」。与 wb2api 完全解耦，不读它的账号文件。accessToken 过期时临时刷新（用完即弃）。",
		RiskLevel:    "none",
		Version:      "1.0.0",
		UpdatedAt:    mustDate("2026-11-23"),
		Kind:         "go",
		AllowedHosts: []string{"www.codebuddy.cn", "copilot.tencent.com", "www.workbuddy.cn"},
		Capability:   "checkin",
	}
}

func (w *workbuddySite) Fields() []model.FormField {
	// 凭据字段：token 是 OAuth 扫码登录后自动填入的 JSON（含 accessToken/refreshToken/
	// expiresAt/uid/nickname），用户不手填，所以用 hidden。值由登录流程回填，
	// 走 keyring 加密（server 建任务时对所有字段统一 Encrypt）。
	//
	// 用单个 token 字段（而非拆开）的理由：token 是登录流程产出的原子凭据块，
	// 拆成 accessToken/refreshToken/expiresAt 多个字段会让"登录回填"和"refresh 更新"
	// 变成多字段一致性维护，容易漏写某一块。
	return []model.FormField{{
		Key:      "token",
		Label:    "凭据",
		Type:     "hidden",
		Required: true,
		Help:     "通过「WorkBuddy 扫码登录」自动填入，无需手输。",
	}}
}

// TaskSpecs 声明任务：签到 + 保活。
func (w *workbuddySite) TaskSpecs() []model.TaskSpec {
	return []model.TaskSpec{
		{
			Key:         wbTaskCheckin,
			Name:        "每日签到",
			Type:        model.TypeCheckin,
			TypeLabel:   "签到",
			IsDefault:   true,
			Description: "用 keyring 里的 token 签到，accessToken 过期则临时 refresh，重复执行幂等",
		},
		{
			Key:         wbTaskKeepalive,
			Name:        "保号",
			Type:        model.TypeKeepalive,
			TypeLabel:   "保活",
			Description: "刷新 token 保持账号有效，新 token 写回 keyring",
		},
		{
			Key:  wbTaskReward,
			Name: "领取积分",
			// Type 用 checkin：它也是"每天一次"的领奖动作；TypeLabel 让 TAB 上看得出区别。
			Type:        model.TypeCheckin,
			TypeLabel:   "领积分",
			Description: "兑换已解锁的连登档位（7/14/28 天），并把抽奖次数抽完",
		},
	}
}

func (w *workbuddySite) HasTask(taskKey string) bool {
	return taskKey == wbTaskCheckin || taskKey == wbTaskKeepalive || taskKey == wbTaskReward
}

// Run 是单任务回退。
func (w *workbuddySite) Run(ctx context.Context, p map[string]string) (model.RunResult, error) {
	return w.RunTask(ctx, wbTaskCheckin, p)
}

// RunTask 分派签到 / 保活。凭据从 p["token"] 解出（调度器已用 keyring 解密）。
func (w *workbuddySite) RunTask(ctx context.Context, taskKey string, p map[string]string) (model.RunResult, error) {
	tok, err := parseToken(p["token"])
	if err != nil {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "凭据不可用：" + err.Error(),
			Reason:  "workbuddy_no_account",
		}, nil
	}
	if tok.AccessToken == "" {
		return model.RunResult{
			Status:  model.StatusNotLogin,
			Message: "缺少 accessToken，请重新扫码登录",
			Reason:  "workbuddy_no_account",
		}, nil
	}
	switch taskKey {
	case wbTaskCheckin:
		return w.checkin(ctx, tok), nil
	case wbTaskKeepalive:
		return w.keepalive(ctx, tok), nil
	case wbTaskReward:
		return w.claimRewards(ctx, tok), nil
	default:
		return model.RunResult{Status: model.StatusFailed, Message: "未知任务：" + taskKey}, nil
	}
}

// parseToken 解析 token 字段里的 JSON 凭据。
func parseToken(raw string) (WbToken, error) {
	var t WbToken
	if strings.TrimSpace(raw) == "" {
		return t, fmt.Errorf("token 为空")
	}
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return t, fmt.Errorf("token 不是合法 JSON")
	}
	return t, nil
}

// checkin 对一个账号执行签到。
func (w *workbuddySite) checkin(ctx context.Context, t WbToken) model.RunResult {
	// 企业账号无签到体系（上游 400 code 10001），跳过签到但不算失败。
	if t.EnterpriseID != "" {
		return model.RunResult{Status: model.StatusAlready, Message: "企业账号无签到，已跳过"}
	}
	// accessToken 过期则临时 refresh（拿新 AT 发这一次签到，不写回 —— 写回由保号任务做，
	// 见 keepalive；签到里的 refresh 是"顺路救急"，不是"长期保活"）。
	if needsRefresh(t.ExpiresAt, wbRefreshWindow) {
		nt, err := w.refreshFull(ctx, t)
		if err != nil {
			return model.RunResult{
				Status:  model.StatusNotLogin,
				Message: "token 过期且刷新失败，请重新扫码登录",
				Reason:  "workbuddy_refresh_failed",
				Detail:  redactErr(err),
			}
		}
		t.AccessToken = nt.AccessToken
	}

	// 签到前查一次余额（**附加信息**：查失败绝不影响签到判定，故错误被吞掉）。
	before, beforeOK := w.creditBalance(ctx, t)

	body, code, err := w.billingCall(ctx, t)
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "签到请求失败：" + redactErr(err)}
	}

	// 签到后再查一次，用来报「本次 +N 积分」。同样吞掉错误。
	after, afterOK := w.creditBalance(ctx, t)

	balanceNote := ""
	if !beforeOK || !afterOK {
		balanceNote = "（余额查询失败，积分信息暂缺）"
	}

	switch {
	case code == 0:
		msg := "签到成功"
		res := model.RunResult{Status: model.StatusSuccess, Message: msg}
		if beforeOK && afterOK {
			delta := after - before
			// delta < 0 说明期间有其它消耗（或统计口径变化），按 0 处理，
			// 避免把别人的消耗算成"签到倒扣"。
			if delta < 0 {
				delta = 0
			}
			msg = fmt.Sprintf("签到成功 · 本次 +%d 积分 · 当前 %d 积分", delta, after)
			if delta > 0 {
				res.Reward = fmt.Sprintf("+%d 积分", delta)
			}
			res.Data = map[string]string{
				"credits_before": strconv.FormatInt(before, 10),
				"credits_after":  strconv.FormatInt(after, 10),
				"credits_delta":  strconv.FormatInt(delta, 10),
			}
		}
		res.Message = msg
		res.Detail = balanceNote
		return res
	case isAlready(body):
		msg := "今日已完成"
		if afterOK {
			msg = fmt.Sprintf("今天已签到 · 当前 %d 积分", after)
		}
		return model.RunResult{Status: model.StatusAlready, Message: msg, Detail: balanceNote}
	default:
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: fmt.Sprintf("签到失败（code=%d）", code),
			Detail:  redactBody(body),
		}
	}
}

// ---- 积分余额（签到前后各查一次，用于报「本次 +N · 当前 M」）----

// wbCreditAccount 是余额接口里单个资源包。
//
// 字段全用 float64：上游给的是数字，但可能是 0/整数，用 float 更宽容；
// 汇总时再转 int64（积分是整数）。
type wbCreditAccount struct {
	PackageName         string  `json:"PackageName"`
	CapacityRemain      float64 `json:"CapacityRemain"`
	CapacityUsed        float64 `json:"CapacityUsed"`
	CapacitySize        float64 `json:"CapacitySize"`
	CycleCapacityRemain float64 `json:"CycleCapacityRemain"`
	CycleCapacitySize   float64 `json:"CycleCapacitySize"`
	CycleCapacityUsed   float64 `json:"CycleCapacityUsed"`
}

// accountRemain 按 wb2api 的 packageRemainUsed 口径算单个包的（剩余, 总量）。
//
// **不要自己简化这条规则**：Cycle 口径优先（有周期包时以周期额度为准），
// 且要处理 remain 越界（<0 归零、>size 截到 size）与"已用量比推断的大"的情况。
func accountRemain(a wbCreditAccount) (remain, size float64) {
	if a.CycleCapacitySize > 0 {
		remain, size = a.CycleCapacityRemain, a.CycleCapacitySize
		if remain < 0 {
			remain = 0
		}
		if remain > size {
			remain = size
		}
		used := size - remain
		if a.CycleCapacityUsed > used {
			used = a.CycleCapacityUsed
			if size >= used {
				remain = size - used
			}
		}
		return remain, size
	}
	remain, size = a.CapacityRemain, a.CapacitySize
	used := a.CapacityUsed
	if used == 0 && size > remain {
		used = size - remain
	}
	return remain, size
}

// creditBalance 查总剩余积分。ok=false 表示查询失败或结构不认识（调用方必须能容忍）。
//
// 它是**附加信息**：任何失败都不该让签到判定失败，所以这里所有错误都转成 ok=false。
// 单次 15s 超时 —— 不让查余额把整个任务拖超时。
func (w *workbuddySite) creditBalance(ctx context.Context, t WbToken) (int64, bool) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	payload, _ := json.Marshal(map[string]any{
		"PageNumber":  1,
		"PageSize":    100,
		"ProductCode": "p_tcaca",
		"Status":      []int{0, 3},
	})
	req, err := http.NewRequestWithContext(cctx, "POST", w.billingBase+wbResourcePath, bytes.NewReader(payload))
	if err != nil {
		return 0, false
	}
	setWBCommonHeaders(req, t)

	resp, err := w.client.Do(req, w.allowed(), "")
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, false
	}

	var parsed struct {
		Code int `json:"code"`
		Data struct {
			Response struct {
				Data struct {
					Accounts []wbCreditAccount `json:"Accounts"`
				} `json:"Data"`
			} `json:"Response"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &parsed); err != nil || parsed.Code != 0 {
		return 0, false
	}
	var total float64
	for _, a := range parsed.Data.Response.Data.Accounts {
		remain, _ := accountRemain(a)
		total += remain
	}
	if total < 0 {
		total = 0
	}
	return int64(total), true
}

// billingCall 调 daily-checkin，返回原始 body 与 code。
func (w *workbuddySite) billingCall(ctx context.Context, t WbToken) (body string, code int, err error) {
	req, err := http.NewRequestWithContext(ctx, "POST", w.billingBase+wbCheckinPath, strings.NewReader("{}"))
	if err != nil {
		return "", 0, err
	}
	setWBCommonHeaders(req, t)
	resp, err := w.client.Do(req, w.allowed(), "")
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	return string(b), codeOf(resp, b), nil
}

// refreshFull 调 token/refresh，返回**完整的新 token**（accessToken + refreshToken + expiresAt）。
//
// WorkBuddy 的 refresh 会轮换 RT（新旧一起返回），且不是严格一次性轮换
// （并发双刷新拿到的两个新 token 都有效），所以旧 RT 刷过仍有效 —— 拿到新 token 后
// 直接整体替换即可，不用做"用旧 RT 再试一次"的补偿。
func (w *workbuddySite) refreshFull(ctx context.Context, t WbToken) (WbToken, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", w.chatBase+wbRefreshPath, strings.NewReader("{}"))
	if err != nil {
		return t, err
	}
	setWBCommonHeaders(req, t)
	req.Header.Set("X-Refresh-Token", t.RefreshToken)
	req.Header.Set("X-Auth-Refresh-Source", "plugin")

	resp, err := w.client.Do(req, w.allowed(), "")
	if err != nil {
		return t, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	var parsed struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresAt    int64  `json:"expiresAt"`
			ExpiresIn    int64  `json:"expiresIn"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &parsed); err != nil {
		return t, fmt.Errorf("refresh 响应解析失败：%v", err)
	}
	if parsed.Code != 0 || parsed.Data.AccessToken == "" {
		return t, fmt.Errorf("refresh 失败 code=%d：%s", parsed.Code, redactBody(parsed.Message))
	}
	expiresAt := parsed.Data.ExpiresAt
	if expiresAt == 0 && parsed.Data.ExpiresIn > 0 {
		expiresAt = time.Now().Unix() + parsed.Data.ExpiresIn
	}
	t.AccessToken = parsed.Data.AccessToken
	if parsed.Data.RefreshToken != "" {
		t.RefreshToken = parsed.Data.RefreshToken
	}
	t.ExpiresAt = expiresAt
	return t, nil
}

// keepalive 保号：需要 refresh 时调 refreshFull，把新 token 放进 UpdatedFields 写回。
func (w *workbuddySite) keepalive(ctx context.Context, t WbToken) model.RunResult {
	if !needsRefresh(t.ExpiresAt, wbRefreshWindow) {
		return model.RunResult{Status: model.StatusAlready, Message: "token 未过期，无需刷新"}
	}
	nt, err := w.refreshFull(ctx, t)
	if err != nil {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "刷新失败：" + redactErr(err),
			Reason:  "workbuddy_refresh_failed",
		}
	}
	// 把整个新 token 序列化，交给调度器写回 keyring（UpdatedFields 是内部通道，
	// 只写单个原子字段 "token"，不拆 accessToken/refreshToken 两个 key）。
	raw, merr := json.Marshal(nt)
	if merr != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "序列化新 token 失败"}
	}
	return model.RunResult{
		Status:  model.StatusSuccess,
		Message: "token 已刷新",
		UpdatedFields: map[string]string{
			"token": string(raw),
		},
	}
}

// ---- 成长中心：连登档位兑换 + 抽奖（「领取积分」任务）----

// wbGrowthEnvelope 是 growth 域的统一信封。
type wbGrowthEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// wbTier 是一个连登档位（7/14/28 天）的奖励构成。
type wbTier struct {
	Tier    string `json:"tier"`
	Days    int    `json:"days"`
	Credit  int    `json:"credit"`
	Energy  int    `json:"energy"`
	Cards   int    `json:"cards"`
	Chances int    `json:"chances"`
}

// wbRedemptionStatus 是连登状态的兑换部分。
type wbRedemptionStatus struct {
	Tier7dStatus  string   `json:"tier_7d_status"`
	Tier14dStatus string   `json:"tier_14d_status"`
	Tier28dStatus string   `json:"tier_28d_status"`
	RemainingDays int      `json:"remaining_days"`
	Tiers         []wbTier `json:"tiers"`
}

// statusOf 取某个档位的状态：claimed / locked / ""（解锁未领）。
func (r wbRedemptionStatus) statusOf(tier string) string {
	switch tier {
	case "7d":
		return strings.ToLower(r.Tier7dStatus)
	case "14d":
		return strings.ToLower(r.Tier14dStatus)
	case "28d":
		return strings.ToLower(r.Tier28dStatus)
	}
	return ""
}

// wbStreakState 是 GET /activity/growth/streak 的 data。
type wbStreakState struct {
	Streak struct {
		Days              int    `json:"days"`
		MonthTotalDays    int    `json:"month_total_days"`
		NextTier          string `json:"next_tier"`
		NextTierRemaining int    `json:"next_tier_remaining"`
	} `json:"streak"`
	RedemptionStatus wbRedemptionStatus `json:"redemption_status"`
	Timezone         string             `json:"timezone"`
}

// wbLotterySummary 是 GET /activity/growth/lottery/summary 的 data。
type wbLotterySummary struct {
	Chances int `json:"chances"`
	Module  struct {
		Enabled bool `json:"enabled"`
	} `json:"module"`
}

// growthDo 发一个 growth 域请求，返回 HTTP 状态、业务 code、msg、data。
//
// 一律复用现有的 wbToken 头（Bearer + X-User-Id + Accept）—— 不新造认证方式。
func (w *workbuddySite) growthDo(ctx context.Context, method, path string, payload any, t WbToken) (int, int, string, json.RawMessage, error) {
	var bodyReader io.Reader = strings.NewReader("{}")
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return 0, 0, "", nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(cctx, method, w.chatBase+path, bodyReader)
	if err != nil {
		return 0, 0, "", nil, err
	}
	setWBCommonHeaders(req, t)

	resp, err := w.client.Do(req, w.allowed(), "")
	if err != nil {
		return 0, 0, "", nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	var env wbGrowthEnvelope
	if json.Unmarshal(b, &env) != nil {
		// 非 JSON 时把状态码与（脱敏后的）片段交回，供上层分类
		return resp.StatusCode, 0, redactBody(string(b)), nil, nil
	}
	return resp.StatusCode, env.Code, env.Msg, env.Data, nil
}

// claimRewards 是「领取积分」任务：兑换已解锁的连登档位，再把抽奖次数抽完。
//
// 只读 token：**不 refresh、不写回**（刷新是 keepalive 的职责）。
// accessToken 过期就按 not_login 报出去，让用户知道该重新登录。
func (w *workbuddySite) claimRewards(ctx context.Context, t WbToken) model.RunResult {
	// ---------- 1. 查连登状态 ----------
	status, code, msg, data, err := w.growthDo(ctx, "GET", wbStreakPath, nil, t)
	if err != nil {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "查询连登状态失败：" + redactErr(err),
			Reason:  "network_error",
		}
	}
	if isWBAuthFailure(status) {
		return model.RunResult{
			Status:  model.StatusNotLogin,
			Message: "登录态已失效，请重新扫码登录",
			Reason:  "workbuddy_no_account",
		}
	}
	if status < 200 || status >= 300 || code != 0 {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: fmt.Sprintf("查询连登状态失败（HTTP %d, code %d）：%s", status, code, redactBody(msg)),
		}
	}
	var st wbStreakState
	if err := json.Unmarshal(data, &st); err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "连登状态解析失败：" + redactErr(err)}
	}

	// ---------- 2. 兑换已解锁未领的档位 ----------
	var redeemed []string
	var credit, energy, cards, chancesSum int
	for _, tier := range st.RedemptionStatus.Tiers {
		s := st.RedemptionStatus.statusOf(tier.Tier)
		// claimed = 已领；locked = 天数不够。只有"解锁未领"才兑换。
		if s == "claimed" || s == "locked" || tier.Tier == "" {
			continue
		}
		rstatus, rcode, rmsg, rdata, rerr := w.growthDo(ctx, "POST", wbRedeemPath,
			map[string]string{"tier": tier.Tier, "client_token": randomUUIDv4()}, t)
		if rerr != nil {
			// 单个档位失败不该让整条任务失败：记下来继续
			continue
		}
		// 403 = 未解锁（业务拒绝），当 locked 跳过，不记失败
		if rstatus == http.StatusForbidden || rstatus == http.StatusTooManyRequests {
			continue
		}
		if isWBAuthFailure(rstatus) {
			return model.RunResult{
				Status:  model.StatusNotLogin,
				Message: "登录态已失效，请重新扫码登录",
				Reason:  "workbuddy_no_account",
			}
		}
		if rstatus < 200 || rstatus >= 300 || rcode != 0 {
			_ = rmsg
			continue
		}
		redeemed = append(redeemed, tier.Tier)
		// 优先用响应里的实际奖励（上游可能调整），拿不到就用清单里的声明值
		var got wbTier
		if len(rdata) > 0 && json.Unmarshal(rdata, &got) == nil {
			credit += got.Credit
			energy += got.Energy
			cards += got.Cards
			chancesSum += got.Chances
		} else {
			credit += tier.Credit
			energy += tier.Energy
			cards += tier.Cards
			chancesSum += tier.Chances
		}
	}

	// ---------- 3. 查抽奖次数 ----------
	drawn := 0
	var firstPrize string
	lstatus, lcode, lmsg, ldata, lerr := w.growthDo(ctx, "GET", wbLotteryPath, nil, t)
	if lerr == nil && lstatus >= 200 && lstatus < 300 && lcode == 0 {
		var lm wbLotterySummary
		if json.Unmarshal(ldata, &lm) == nil && lm.Module.Enabled {
			for i := 0; i < lm.Chances; i++ {
				dstatus, dcode, _, ddata, derr := w.growthDo(ctx, "POST", wbDrawPath,
					map[string]string{"client_token": randomUUIDv4()}, t)
				if derr != nil || dstatus < 200 || dstatus >= 300 || dcode != 0 {
					if isWBAuthFailure(dstatus) {
						return model.RunResult{
							Status:  model.StatusNotLogin,
							Message: "登录态已失效，请重新扫码登录",
							Reason:  "workbuddy_no_account",
						}
					}
					break // 抽奖失败就停，不无限试
				}
				drawn++
				if firstPrize == "" {
					firstPrize = wbPrizeText(ddata)
				}
			}
		}
	} else if isWBAuthFailure(lstatus) {
		return model.RunResult{
			Status:  model.StatusNotLogin,
			Message: "登录态已失效，请重新扫码登录",
			Reason:  "workbuddy_no_account",
		}
	} else if lerr == nil && lcode != 0 {
		_ = lmsg // 抽奖模块不可用不算失败（活动可能未开）
	}

	days := st.Streak.Days
	detail := fmt.Sprintf("连登 %d 天", days)
	if len(redeemed) > 0 {
		detail += "｜兑换 " + strings.Join(redeemed, "+")
	}
	if drawn > 0 {
		detail += fmt.Sprintf("｜抽奖 %d 次", drawn)
	}

	// ---------- 4. 汇总判定 ----------
	if len(redeemed) == 0 && drawn == 0 {
		m := fmt.Sprintf("暂无可领取的积分（连登 %d 天", days)
		if st.Streak.NextTierRemaining > 0 && st.Streak.NextTier != "" {
			m += fmt.Sprintf("，下个档位 %s 还差 %d 天", st.Streak.NextTier, st.Streak.NextTierRemaining)
		}
		m += "）"
		return model.RunResult{Status: model.StatusAlready, Message: m, Detail: detail}
	}

	var parts []string
	if len(redeemed) > 0 {
		p := "兑换 " + strings.Join(redeemed, "+") + " 档"
		if credit > 0 {
			p += fmt.Sprintf(" +%d 积分", credit)
		}
		parts = append(parts, p)
	}
	if drawn > 0 {
		p := fmt.Sprintf("抽奖 %d 次", drawn)
		if firstPrize != "" {
			p += "（" + firstPrize + "）"
		}
		parts = append(parts, p)
	}
	res := model.RunResult{Status: model.StatusSuccess, Message: strings.Join(parts, "，"), Detail: detail}
	data2 := map[string]string{}
	if credit > 0 {
		data2["credit"] = fmt.Sprintf("%d", credit)
	}
	if drawn > 0 {
		data2["draws"] = fmt.Sprintf("%d", drawn)
	}
	if len(data2) > 0 {
		res.Data = data2
	}
	return res
}

// isWBAuthFailure 判断某个 HTTP 状态是否代表"登录态失效"。
func isWBAuthFailure(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

// wbPrizeText 从抽奖响应里取一个可展示的奖品名（拿不到就空串，绝不编）。
func wbPrizeText(data json.RawMessage) string {
	if len(data) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	for _, k := range []string{"prize_name", "name", "title", "reward_name"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// randomUUIDv4 生成标准 UUID v4（crypto/rand）。
// 兑换/抽奖的 client_token 用随机值是对的：每个档位、每次抽奖都是独立动作。
func randomUUIDv4() string {
	var u [16]byte
	if _, err := rand.Read(u[:]); err != nil {
		// crypto/rand 失败极罕见；退化成时间戳派生的合法格式，保证请求不因它中断
		return fmt.Sprintf("%08x-0000-4000-8000-%012x", time.Now().UnixNano()&0xffffffff, time.Now().UnixNano()&0xffffffffffff)
	}
	u[6] = (u[6] & 0x0f) | 0x40
	u[8] = (u[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// ---- OAuth 扫码登录（设备授权流，无 PKCE）----

// oauthEnvelope 是上游所有响应的统一信封。
type oauthEnvelope struct {
	Code    int             `json:"code"`
	Msg     string          `json:"msg"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// wbLoginState 是 auth/state 的返回。
type wbLoginState struct {
	State   string `json:"state"`
	AuthURL string `json:"authUrl"`
}

// wbTokenResp 是 auth/token 的返回（登录完成时）。
type wbTokenResp struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresIn    int64  `json:"expiresIn"`
	ExpiresAt    int64  `json:"expiresAt"`
	Domain       string `json:"domain"`
}

// wbAccountResp 是 login/account 的返回。
type wbAccountResp struct {
	UID          string `json:"uid"`
	Nickname     string `json:"nickname"`
	EnterpriseID string `json:"enterpriseId"`
}

// oauthClient 是设备授权流的客户端参数（固定，来自 wb2api 源码）。
const wbOAuthUA = "CLI/2.63.2 CodeBuddy/2.63.2"

// oauthHeaders 给设备授权流的三个端点加公共头。
func oauthHeaders(req *http.Request) {
	req.Header.Set("Origin", "https://www.codebuddy.cn")
	req.Header.Set("Referer", "https://www.codebuddy.cn/")
	req.Header.Set("User-Agent", wbOAuthUA)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
}

// StartLogin 调 auth/state，返回 state + authUrl。
func (w *workbuddySite) StartLogin(ctx context.Context) (state, authURL string, err error) {
	req, err := http.NewRequestWithContext(ctx, "POST", w.chatBase+wbStatePath+"?platform=CLI", strings.NewReader("{}"))
	if err != nil {
		return "", "", err
	}
	oauthHeaders(req)

	resp, err := w.client.Do(req, w.allowed(), "")
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	var env oauthEnvelope
	if err := json.Unmarshal(b, &env); err != nil {
		return "", "", fmt.Errorf("auth/state 响应解析失败")
	}
	if env.Code != 0 {
		return "", "", fmt.Errorf("auth/state 失败 code=%d：%s", env.Code, redactBody(orMsg(env)))
	}
	var d wbLoginState
	if err := json.Unmarshal(env.Data, &d); err != nil || d.State == "" || d.AuthURL == "" {
		return "", "", fmt.Errorf("auth/state 返回缺 state/authUrl")
	}
	return d.State, d.AuthURL, nil
}

// PollLogin 轮询 auth/token + login/account。返回 (token, pending, err)。
// pending=true 表示用户还没扫码，调用方应稍后重试。
func (w *workbuddySite) PollLogin(ctx context.Context, state string) (WbToken, bool, error) {
	// 第一步：auth/token
	tokURL := fmt.Sprintf("%s%s?state=%s", w.chatBase, wbTokenPath, state)
	req, err := http.NewRequestWithContext(ctx, "GET", tokURL, nil)
	if err != nil {
		return WbToken{}, false, err
	}
	oauthHeaders(req)

	resp, err := w.client.Do(req, w.allowed(), "")
	if err != nil {
		return WbToken{}, false, err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	resp.Body.Close()

	var env oauthEnvelope
	if err := json.Unmarshal(b, &env); err != nil {
		return WbToken{}, false, fmt.Errorf("auth/token 响应解析失败")
	}
	if env.Code != 0 {
		// 未完成登录时上游返回 code!=0 且 message 含 "login" 之类
		msg := strings.ToLower(orMsg(env))
		if strings.Contains(msg, "login") || strings.Contains(msg, "pending") || strings.Contains(msg, "wait") {
			return WbToken{}, true, nil
		}
		return WbToken{}, false, fmt.Errorf("auth/token 失败 code=%d：%s", env.Code, redactBody(orMsg(env)))
	}
	var tr wbTokenResp
	if err := json.Unmarshal(env.Data, &tr); err != nil || tr.AccessToken == "" {
		return WbToken{}, false, fmt.Errorf("auth/token 返回缺 accessToken")
	}
	expiresAt := tr.ExpiresAt
	if expiresAt == 0 && tr.ExpiresIn > 0 {
		expiresAt = time.Now().Unix() + tr.ExpiresIn
	}
	tok := WbToken{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		ExpiresAt:    expiresAt,
		Domain:       tr.Domain,
	}

	// 第二步：login/account 拿 uid/nickname/enterpriseId
	accURL := fmt.Sprintf("%s%s?state=%s", w.chatBase, wbAccountPath, state)
	areq, err := http.NewRequestWithContext(ctx, "GET", accURL, nil)
	if err != nil {
		return WbToken{}, false, err
	}
	oauthHeaders(areq)
	areq.Header.Set("Authorization", "Bearer "+tok.AccessToken)

	aresp, err := w.client.Do(areq, w.allowed(), "")
	if err != nil {
		// 账号信息拿不到不算致命：token 已经有效，签到仍可做（X-User-Id 缺了可能 400，
		// 但先返回 token 让流程能走通，账号信息下次再补）
		return tok, false, nil
	}
	ab, _ := io.ReadAll(io.LimitReader(aresp.Body, 64*1024))
	aresp.Body.Close()

	var aenv oauthEnvelope
	if json.Unmarshal(ab, &aenv) == nil && aenv.Code == 0 {
		var acc wbAccountResp
		if json.Unmarshal(aenv.Data, &acc) == nil {
			tok.UID = acc.UID
			tok.Nickname = acc.Nickname
			tok.EnterpriseID = acc.EnterpriseID
		}
	}
	return tok, false, nil
}

func orMsg(env oauthEnvelope) string {
	if env.Msg != "" {
		return env.Msg
	}
	return env.Message
}

// ---- 判定与脱敏辅助 ----

// needsRefresh 判断 expiresAt 是否已进入"该刷新"的窗口。
func needsRefresh(expiresAt int64, window time.Duration) bool {
	if expiresAt <= 0 {
		return true // 没拿到过期时间，视为该刷新
	}
	return time.Now().Add(window).Unix() >= expiresAt
}

// isAlready 判断签到响应里是否含"已签到"语义。
func isAlready(body string) bool {
	lower := strings.ToLower(body)
	return strings.Contains(lower, "已签到") ||
		strings.Contains(lower, "already") ||
		strings.Contains(lower, "checkin") ||
		strings.Contains(lower, "checked")
}

// codeOf 从签到响应里抠 code；取不到时退回 HTTP 状态码表达错误。
func codeOf(resp *http.Response, body []byte) int {
	var parsed struct {
		Code int `json:"code"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Code != 0 {
		return parsed.Code
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return 0
	}
	return resp.StatusCode
}

// setWBCommonHeaders 填 WorkBuddy 签到/刷新共用的认证头。
func setWBCommonHeaders(req *http.Request, t WbToken) {
	req.Header.Set("Authorization", "Bearer "+t.AccessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-Id", t.UID)
	req.Header.Set("X-Domain", "www.workbuddy.cn")
	req.Header.Set("Accept-Language", "zh-CN")
}

// redactErr / redactBody 按**字段名黑名单**脱敏：accessToken / refreshToken / device_token
// 等字段名，无论值长什么样，一律替换成 ***。这是兜底：真正的保证是"token 根本不进
// 这些字段"，这里防的是上游把 token 回显出来。
var wbSensitiveRe = regexp.MustCompile(`(?i)("?(access_?token|refresh_?token|device_?token|authorization)"?\s*[:=]\s*)("[^"]*"|'[^']*'|\S+)`)

func redactErr(err error) string {
	if err == nil {
		return ""
	}
	return wbSensitiveRe.ReplaceAllString(err.Error(), "${1}***")
}

func redactBody(s string) string {
	return wbSensitiveRe.ReplaceAllString(s, "${1}***")
}
