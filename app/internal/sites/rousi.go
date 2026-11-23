package sites

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"strings"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// Rousi（PeerGo）站点的固定参数。全部实测确认（见 team-lead 的任务说明）。
const (
	// 站点 ID 用 rousipro：规则库里 rousi 指 rousi.zip（另一个镜像站），
	// rousipro 指 rousi.pro（本实现的目标站）。规则版 rousipro 走 /attendance.php，
	// 而 PeerGo 是 SPA、该路径只返回骨架页 —— 规则版本身跑不通，由本实现覆盖。
	rousiSiteID         = "rousipro"
	rousiTaskCheckin    = "checkin"
	rousiBase           = "https://rousi.pro"
	rousiSessionPath    = "/api/v1/session"
	rousiAttendancePath = "/api/v1/me/attendance"
	// 单步请求预算：登录/查状态/签到各自 20s 足够（PeerGo 是纯 JSON API，无浏览器）。
	rousiStepTimeout = 20 * time.Second
)

// rousiSite 是「账号密码登录」型 Go 内核站点。
//
// 与其他站点的最大不同：用户填的是**用户名 + 密码**（不是 cookie）。
// 每次执行时现登录换 session cookie（只存在内存 jar 里，不落库、不写日志），
// 用完即弃 —— 不持久化 session，避免长期保存会话凭据。
//
// 密码由 keyring 加密存储（建任务时 server 对所有字段统一 Encrypt），
// 调度器解密后通过 p["password"] 传进来；本文件里它**绝不**出现在
// Message/Detail/日志/错误信息中（见 rousiRedact）。
type rousiSite struct {
	client       *netx.Client
	base         string
	allowedHosts []string
}

// NewRousi 构造 Rousi（PeerGo）站点。
func NewRousi(c *netx.Client) Site {
	return &rousiSite{
		client:       c,
		base:         rousiBase,
		allowedHosts: []string{"rousi.pro"},
	}
}

func (r *rousiSite) allowed() []string {
	if len(r.allowedHosts) > 0 {
		return r.allowedHosts
	}
	return []string{"rousi.pro"}
}

// origin 返回写请求要带的 Origin（生产是 https://rousi.pro；测试注入 mock 的地址）。
func (r *rousiSite) origin() string {
	if strings.TrimSpace(r.base) != "" {
		return strings.TrimSuffix(r.base, "/")
	}
	return rousiBase
}

func (r *rousiSite) Info() model.SiteInfo {
	return model.SiteInfo{
		ID:           rousiSiteID,
		Name:         "Rousi（PeerGo）",
		URL:          rousiBase,
		// 别把裸 "rousi" 当别名：规则库里 rousi 是 rousi.zip 那个站，搜索会串台。
		Aliases:      []string{"rousipro", "peergo", "RousiPro", "肉丝"},
		Category:     model.CatPT,
		Icon:         "pt",
		Summary:      "PT 站保号 · 每日签到",
		Description:  "用账号密码登录 Rousi（PeerGo）后自动每日签到。密码加密存在本机、不上传任何地方；登录换到的 session 只存在本次执行的内存里，用完即弃，不落库。",
		RiskLevel:    "high",
		RiskNote:     "PT 站对异常请求敏感，短时间高频或异地登录可能触发风控。默认每天只执行一次。",
		Version:      "1.0.0",
		UpdatedAt:    mustDate("2026-11-23"),
		Kind:         "go",
		AllowedHosts: []string{"rousi.pro"},
		Capability:   "checkin",
	}
}

func (r *rousiSite) Fields() []model.FormField {
	return []model.FormField{
		{
			Key:      "username",
			Label:    "用户名或邮箱",
			Type:     "text",
			Required: true,
			Help:     "填 PeerGo 站的登录用户名或邮箱",
		},
		{
			Key:      "password",
			Label:    "密码",
			Type:     "password",
			Required: true,
			Help:     "只用于登录换 session，加密存在本机，不上传任何地方",
		},
	}
}

// TaskSpecs 只有一个「签到」任务（第一期）。
func (r *rousiSite) TaskSpecs() []model.TaskSpec {
	return []model.TaskSpec{
		{
			Key:         rousiTaskCheckin,
			Name:        "每日签到",
			Type:        model.TypeCheckin,
			TypeLabel:   "签到",
			IsDefault:   true,
			Description: "账号密码登录后签到，已签到不会重复领（服务端幂等）",
		},
	}
}

func (r *rousiSite) HasTask(taskKey string) bool { return taskKey == rousiTaskCheckin }

// Run 是单任务回退。
func (r *rousiSite) Run(ctx context.Context, p map[string]string) (model.RunResult, error) {
	return r.RunTask(ctx, rousiTaskCheckin, p)
}

// rousiLoginResp 是 POST /api/v1/session 的响应。
type rousiLoginResp struct {
	CSRFToken string `json:"csrf_token"`
	ExpiresAt string `json:"expires_at"`
	User      struct {
		DisplayName string `json:"display_name"`
		Username    string `json:"username"`
		ID          string `json:"id"`
	} `json:"user"`
}

// rousiAttendance 是 GET/POST /api/v1/me/attendance 的响应。
type rousiAttendance struct {
	ClaimedToday  bool `json:"claimed_today"`
	CurrentStreak int  `json:"current_streak"`
	// 奖励相关字段上游命名不固定，尽量宽松地捞几个可能的；
	// 都捞不到就把 Reward 留空（绝不编造数字）。
	Reward       any    `json:"reward"`
	RewardAmount any    `json:"reward_amount"`
	Experience   any    `json:"experience"`
	Message      string `json:"message"`
}

// rousiErrResp 是上游错误信封（409 等）。
type rousiErrResp struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Title  string `json:"title"`
	Status int    `json:"status"`
}

// RunTask 执行签到：登录 → 查状态 → 签到。
//
// 三步共用同一个 cookie jar：登录时 Set-Cookie 的 __Host-peergo_session 会自动进 jar，
// 后续两步靠它带 session。session 只存在内存里，不落库。
func (r *rousiSite) RunTask(ctx context.Context, taskKey string, p map[string]string) (model.RunResult, error) {
	if taskKey != rousiTaskCheckin {
		return model.RunResult{Status: model.StatusFailed, Message: "未知任务：" + taskKey}, nil
	}
	username := strings.TrimSpace(p["username"])
	password := p["password"]
	if username == "" || password == "" {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "缺少用户名或密码，请重新填写凭据",
			Reason:  "rousi_no_credential",
		}, nil
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "初始化会话失败"}, nil
	}

	// ---------- 1. 登录 ----------
	login, res := r.login(ctx, jar, username, password)
	if res != nil {
		return *res, nil
	}
	who := login.User.DisplayName
	if who == "" {
		who = login.User.Username
	}
	if who == "" {
		who = "账号"
	}

	// ---------- 2. 查签到状态 ----------
	st, res := r.getAttendance(ctx, jar)
	if res != nil {
		return *res, nil
	}
	if st.ClaimedToday {
		msg := "今天已经签到"
		if st.CurrentStreak > 0 {
			msg = fmt.Sprintf("今天已经签到（连续 %d 天）", st.CurrentStreak)
		}
		return model.RunResult{
			Status:  model.StatusAlready,
			Message: msg,
			Detail:  fmt.Sprintf("登录成功 display_name=%s → 今日已签到", who),
		}, nil
	}

	// ---------- 3. 签到 ----------
	return r.claimAttendance(ctx, jar, login.CSRFToken, login.User.ID, who), nil
}

// login 调 /api/v1/session。成功返回登录信息；失败返回 (nil, 结果)。
func (r *rousiSite) login(ctx context.Context, jar http.CookieJar, username, password string) (*rousiLoginResp, *model.RunResult) {
	body, _ := json.Marshal(map[string]any{
		"identifier":  username,
		"password":    password,
		"remember_me": true,
	})
	cctx, cancel := context.WithTimeout(ctx, rousiStepTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(cctx, "POST", r.base+rousiSessionPath, bytes.NewReader(body))
	if err != nil {
		return nil, &model.RunResult{Status: model.StatusFailed, Message: "登录请求构造失败"}
	}
	req.Header.Set("Content-Type", "application/json")
	setRousiHeaders(req, r.origin())

	resp, err := r.client.DoJar(req, r.allowed(), "", jar)
	if err != nil {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: "登录请求失败：" + rousiRedact(err.Error()),
			Reason:  "network_error",
		}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	// 2FA / MFA：上游会在错误体里提到两步验证。这属于「需要人工处理」，不是密码错。
	if rousiLooksLikeMFA(b) {
		return nil, &model.RunResult{
			Status:  model.StatusManual,
			Message: "该账号启用了两步验证，需要在站点设置里关闭，或暂不支持两步验证账号",
			Reason:  "rousi_mfa_required",
		}
	}

	// 请求来源被拒（403 origin_not_allowed）：跟凭据无关，**不能报 not_login**
	// —— 报"密码错"会把用户引去改密码，而真正的问题是我们的实现没带 Origin。
	if isOriginRejected(resp.StatusCode, b) {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: "站点拒绝了请求来源（Origin），需要更新实现",
			Reason:  "rousi_upstream_contract",
			Detail:  rousiRedact(string(b)),
		}
	}

	// 凭据错：401/403（以及 400 —— PeerGo 对畸形凭据体也回 400）。不可重试。
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
		resp.StatusCode == http.StatusBadRequest {
		return nil, &model.RunResult{
			Status:  model.StatusNotLogin,
			Message: "用户名或密码不正确",
			Reason:  "rousi_bad_credential",
		}
	}
	// 429 限流：重试只会更糟。
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: "站点限流，稍后再试",
			Reason:  "rousi_rate_limited",
			Detail:  rousiRedact(string(b)),
		}
	}
	// 5xx 站点故障：唯一该重试的情形。
	if resp.StatusCode >= 500 {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: fmt.Sprintf("站点故障（HTTP %d），稍后自动重试", resp.StatusCode),
			Reason:  "rousi_upstream_error",
			Detail:  rousiRedact(string(b)),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: fmt.Sprintf("登录失败（HTTP %d）", resp.StatusCode),
			Detail:  rousiRedact(string(b)),
		}
	}

	var lr rousiLoginResp
	if err := json.Unmarshal(b, &lr); err != nil {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: "登录响应解析失败：" + rousiRedact(err.Error()),
		}
	}
	if strings.TrimSpace(lr.CSRFToken) == "" {
		return nil, &model.RunResult{
			Status:  model.StatusNotLogin,
			Message: "登录未返回 csrf_token，可能需要重新登录",
			Reason:  "rousi_bad_credential",
		}
	}
	return &lr, nil
}

// getAttendance 查今日签到状态。
func (r *rousiSite) getAttendance(ctx context.Context, jar http.CookieJar) (*rousiAttendance, *model.RunResult) {
	cctx, cancel := context.WithTimeout(ctx, rousiStepTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(cctx, "GET", r.base+rousiAttendancePath, nil)
	if err != nil {
		return nil, &model.RunResult{Status: model.StatusFailed, Message: "查询签到状态请求构造失败"}
	}
	setRousiHeaders(req, r.origin())

	resp, err := r.client.DoJar(req, r.allowed(), "", jar)
	if err != nil {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: "查询签到状态失败：" + rousiRedact(err.Error()),
			Reason:  "network_error",
		}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, &model.RunResult{
			Status:  model.StatusNotLogin,
			Message: "会话已失效，请检查账号密码",
			Reason:  "rousi_session_invalid",
		}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: "站点限流，稍后再试",
			Reason:  "rousi_rate_limited",
			Detail:  rousiRedact(string(b)),
		}
	}
	if resp.StatusCode >= 500 {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: fmt.Sprintf("站点故障（HTTP %d），稍后自动重试", resp.StatusCode),
			Reason:  "rousi_upstream_error",
			Detail:  rousiRedact(string(b)),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: fmt.Sprintf("查询签到状态失败（HTTP %d）", resp.StatusCode),
			Detail:  rousiRedact(string(b)),
		}
	}
	var st rousiAttendance
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, &model.RunResult{
			Status:  model.StatusFailed,
			Message: "签到状态响应解析失败：" + rousiRedact(err.Error()),
		}
	}
	return &st, nil
}

// claimAttendance 执行签到。Idempotency-Key 必须是 UUID v4（实测非 UUID 会 400），
// 且由 (uid, 本地日期) 确定性派生 —— 同一天重试用同一个 key，幂等才真正生效。
func (r *rousiSite) claimAttendance(ctx context.Context, jar http.CookieJar, csrf, uid, who string) model.RunResult {
	// 本地日期（按本机时区）：签到是按"站点的今天"，但用本机日期做 key 已足够
	// —— 同一天内的多次重试必须是同一个 key，这是幂等的关键。
	day := time.Now().Format("2006-01-02")
	idem := idemKeyFor(uid, day)
	cctx, cancel := context.WithTimeout(ctx, rousiStepTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(cctx, "POST", r.base+rousiAttendancePath, bytes.NewReader([]byte(`{"mode":"fixed"}`)))
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "签到请求构造失败"}
	}
	req.Header.Set("Content-Type", "application/json")
	setRousiHeaders(req, r.origin())
	req.Header.Set("X-CSRF-Token", csrf)
	req.Header.Set("Idempotency-Key", idem)

	resp, err := r.client.DoJar(req, r.allowed(), "", jar)
	if err != nil {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "签到请求失败：" + rousiRedact(err.Error()),
			Reason:  "network_error",
		}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	if resp.StatusCode == http.StatusOK {
		res := model.RunResult{
			Status:  model.StatusSuccess,
			Message: "签到成功",
			Detail:  fmt.Sprintf("登录成功 display_name=%s → 今日未签到 → 签到成功", who),
		}
		var at rousiAttendance
		if json.Unmarshal(b, &at) == nil {
			res.Reward = rousiRewardText(at)
			if at.CurrentStreak > 0 {
				res.Data = map[string]string{"streak": fmt.Sprintf("%d", at.CurrentStreak)}
			}
		}
		return res
	}

	// 409 + attendance_already_claimed = 幂等（今天已领过）
	if resp.StatusCode == http.StatusConflict {
		var er rousiErrResp
		_ = json.Unmarshal(b, &er)
		if er.Code == "attendance_already_claimed" {
			return model.RunResult{
				Status:  model.StatusAlready,
				Message: "今天已经签到",
				Detail:  fmt.Sprintf("登录成功 display_name=%s → 今日已签到（服务端幂等）", who),
			}
		}
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "签到被拒绝（HTTP 409）：" + rousiRedact(er.Detail),
			Detail:  rousiRedact(string(b)),
		}
	}
	if isOriginRejected(resp.StatusCode, b) {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "站点拒绝了请求来源（Origin），需要更新实现",
			Reason:  "rousi_upstream_contract",
			Detail:  rousiRedact(string(b)),
		}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return model.RunResult{
			Status:  model.StatusNotLogin,
			Message: "签到时会话失效，请检查账号密码",
			Reason:  "rousi_session_invalid",
		}
	}
	// 429 限流：重试只会把限流窗口拉长 —— 不重试、不计失败。
	if resp.StatusCode == http.StatusTooManyRequests {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "站点限流，稍后再试",
			Reason:  "rousi_rate_limited",
			Detail:  rousiRedact(string(b)),
		}
	}
	// 5xx 站点故障：唯一该重试的情形。
	if resp.StatusCode >= 500 {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: fmt.Sprintf("站点故障（HTTP %d），稍后自动重试", resp.StatusCode),
			Reason:  "rousi_upstream_error",
			Detail:  rousiRedact(string(b)),
		}
	}
	return model.RunResult{
		Status:  model.StatusFailed,
		Message: fmt.Sprintf("签到失败（HTTP %d）", resp.StatusCode),
		Detail:  rousiRedact(string(b)),
	}
}

// rousiRewardText 从签到响应里尽力拼出奖励文案；拿不到就返回空串（绝不编数字）。
func rousiRewardText(at rousiAttendance) string {
	if at.Message != "" {
		return at.Message
	}
	for _, v := range []any{at.RewardAmount, at.Reward, at.Experience} {
		if v == nil {
			continue
		}
		switch t := v.(type) {
		case float64:
			return fmt.Sprintf("%g", t)
		case string:
			if strings.TrimSpace(t) != "" {
				return t
			}
		case map[string]any:
			// 上游可能给 {"amount": 10, "unit": "积分"} 这类结构
			if amt, ok := t["amount"]; ok {
				return fmt.Sprintf("%v", amt)
			}
		}
	}
	return ""
}

// setRousiHeaders 给请求统一加头。
//
// **写请求（POST）必须带 Origin + Referer**：PeerGo 有 CSRF 保护，所有写请求必须是
// "受信任的同源来源"，否则直接 403 origin_not_allowed（NAS 实测：同一个 cookie+csrf，
// 不带 Origin 的 POST 一律 403，带上就正常）。GET 不需要，但带上也无害 —— 为一致性统一加。
//
// 这个坑 mock 测试发现不了（mock 不校验 Origin），所以测试里专门断言了它存在。
func setRousiHeaders(req *http.Request, referer string) {
	if referer == "" {
		req.Header.Set("Origin", "https://rousi.pro")
		req.Header.Set("Referer", "https://rousi.pro/")
	} else {
		req.Header.Set("Origin", referer)
		req.Header.Set("Referer", referer+"/")
	}
	req.Header.Set("Accept", "application/json")
}

// isOriginRejected 判断这响应是不是 PeerGo 的"请求来源被拒"（403 origin_not_allowed）。
//
// 必须与"密码错"分开：origin_not_allowed 跟凭据无关，报 not_login 会误导用户去改密码，
// 而真正的问题是我们的实现没带 Origin（或者站点改了来源策略）。
func isOriginRejected(status int, body []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	var er rousiErrResp
	if json.Unmarshal(body, &er) == nil && strings.EqualFold(er.Code, "origin_not_allowed") {
		return true
	}
	low := strings.ToLower(string(body))
	return strings.Contains(low, "origin_not_allowed") || strings.Contains(string(body), "请求来源")
}

// rousiLooksLikeMFA 判断登录失败是否因为两步验证。
func rousiLooksLikeMFA(b []byte) bool {
	low := strings.ToLower(string(b))
	for _, k := range []string{"second_factor", "two_factor", "2fa", "mfa", "verification_code", "totp"} {
		if strings.Contains(low, k) {
			return true
		}
	}
	return false
}

// ---- UUID v4 格式（从确定性 hash 派生，不引第三方库）----

// idemKeyFor 由 (账号 uid, 本地日期) 确定性派生 Idempotency-Key。
//
// 为什么不用随机 UUID：每次重试都生成新 UUID 的话，服务端看到的是两个不同的 claim 请求，
// "幂等"就变成假的（409 只是"已签到"的 409，不是幂等保护起作用）。用 (uid, 日期) 派生后，
// 同一天重试用的是同一个 key，服务端会返回第一次的结果，幂等语义才成立。
//
// 服务端要求 UUID 格式（实测非 UUID 会 400），所以把 sha256 的前 16 字节格式化成
// xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx，并置上 version=4 / variant=10xx 位。
func idemKeyFor(uid, day string) string {
	sum := sha256.Sum256([]byte(uid + ":" + day))
	var u [16]byte
	copy(u[:], sum[:16])
	u[6] = (u[6] & 0x0f) | 0x40 // version 4
	u[8] = (u[8] & 0x3f) | 0x80 // variant 10xx
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// ---- 脱敏 ----

// rousiSensitiveRe 按字段名黑名单脱敏：password / session / csrf / cookie / authorization。
// 兜底用 —— 真正的保证是这些值根本不进 Message/Detail。这里防的是上游把凭据回显出来。
var rousiSensitiveRe = regexp.MustCompile(
	`(?i)("?(pass_?word|peergo_session|__Host-peergo_session|session|csrf_?token|cookie|authorization)"?\s*[:=]\s*)("[^"]*"|'[^']*'|\S+)`)

func rousiRedact(s string) string {
	if s == "" {
		return ""
	}
	return rousiSensitiveRe.ReplaceAllString(s, "${1}***")
}
