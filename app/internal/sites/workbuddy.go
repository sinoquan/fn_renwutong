package sites

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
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
	wbRefreshPath = "/v2/plugin/auth/token/refresh"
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
	}
}

func (w *workbuddySite) HasTask(taskKey string) bool {
	return taskKey == wbTaskCheckin || taskKey == wbTaskKeepalive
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

	body, code, err := w.billingCall(ctx, t)
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "签到请求失败：" + redactErr(err)}
	}

	switch {
	case code == 0:
		return model.RunResult{Status: model.StatusSuccess, Message: "签到成功"}
	case isAlready(body):
		return model.RunResult{Status: model.StatusAlready, Message: "今日已完成"}
	default:
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: fmt.Sprintf("签到失败（code=%d）", code),
			Detail:  redactBody(body),
		}
	}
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
