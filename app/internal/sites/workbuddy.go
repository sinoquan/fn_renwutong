package sites

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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
)

// 站点标识与任务 key。
const (
	wbSiteID      = "workbuddy"
	wbTaskCheckin = "checkin"
	// refreshIfNeeded 的阈值：token 还剩 2 小时内过期就临时刷新。
	wbRefreshWindow = 2 * time.Hour
)

// workbuddyAuth 是 wb2api auths 目录里单个账号文件的解析结果。
//
// ⚠️ accessToken / refreshToken 是明文凭据：**绝不允许**进入日志、RunResult.Detail、
// 错误信息或任何接口下发字段。所有"要展示"的地方都必须走 redactAuth。
type workbuddyAuth struct {
	UID          string
	Nickname     string
	EnterpriseID string
	AccessToken  string
	RefreshToken string
	Domain       string
	Realm        string
	ExpiresAt    int64 // unix 秒
}

// workbuddyAuthFile 是磁盘上 auths 文件的原始结构（与 wb2api 兼容，字段原样）。
type workbuddyAuthFile struct {
	Account struct {
		EnterpriseID string `json:"enterpriseId"`
		Nickname     string `json:"nickname"`
		UID          string `json:"uid"`
	} `json:"account"`
	Auth struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		Domain       string `json:"domain"`
		Realm        string `json:"realm"`
		ExpiresAt    int64  `json:"expiresAt"`
	} `json:"auth"`
}

// workbuddySite 实现 Site + TaskRunner + TaskProvider。
//
// 账号不来自任务的 Fields（用户填 Cookie），而是来自 wb2api 的 auths 目录 ——
// 每个 workbuddy-<uid>.json 是一个账号。所以 Fields 为空、Run/RunTask 里
// 用 p["uid"] 或 p["_wb_uid"] 指定"对哪个账号动作"；未指定时作用于全部账号。
type workbuddySite struct {
	authsDir     string
	client       *netx.Client
	billingBase  string
	chatBase     string
	allowedHosts []string
}

// NewWorkBuddy 构造 WorkBuddy 保号站点。
// authsDir 指向 wb2api 的 auths 目录，空则用默认路径。
func NewWorkBuddy(authsDir string, c *netx.Client) Site {
	if authsDir == "" {
		authsDir = DefaultWbAuthsDir
	}
	return &workbuddySite{
		authsDir:     authsDir,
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

// DefaultWbAuthsDir 是 wb2api auths 目录的默认位置（NAS 实测）。
const DefaultWbAuthsDir = "/vol1/@appdata/wb2api/auths"

func (w *workbuddySite) Info() model.SiteInfo {
	return model.SiteInfo{
		ID:           wbSiteID,
		Name:         "WorkBuddy 保号",
		URL:          "https://www.workbuddy.cn",
		Aliases:      []string{"workbuddy", "wb", "保号"},
		Category:     model.CatAI,
		Icon:         "ai",
		Summary:      "WorkBuddy 账号签到",
		Description:  "复用本机 wb2api 的账号文件，对每个 WorkBuddy 账号做「每日签到」。凭证来自本地 auths 目录，不落库、不进日志；accessToken 过期时临时刷新（不落盘），用完即弃。token 保活由 wb2api 负责。",
		RiskLevel:    "none",
		Version:      "1.0.0",
		UpdatedAt:    mustDate("2026-11-23"),
		Kind:         "go",
		AllowedHosts: []string{"www.codebuddy.cn", "copilot.tencent.com", "www.workbuddy.cn"},
		Capability:   "checkin",
	}
}

func (w *workbuddySite) Fields() []model.FormField {
	// 账号身份字段：uid 来自 auths 目录，前端建任务时填这个 uid，一条任务对应一个账号。
	// 任务通的 AccountFP 判重、AccountKey 分组、failDays 统计、自动停用、任务大厅
	// 「站点+账号」分组，全是「一账号一任务」模型 —— 这里必须用 uid 作为身份字段，
	// 不能用空字段列表（否则会退化成"一条任务批量跑全部账号"，跟整个系统打架）。
	return []model.FormField{{
		Key:      "uid",
		Label:    "账号 UID",
		Type:     "hidden",
		Required: true,
		Help:     "来自 wb2api auths 目录里的账号 UID（GET /api/workbuddy/accounts 可查）。",
	}}
}

// TaskSpecs 声明任务：第一期只有一个「签到」。
//
// **没有「保活」任务**：token 保活完全留给 wb2api（单写者）。任务通若加保活，
// 会变成双写者竞态 —— refreshToken 一次性轮换，两个进程拿同一个旧 RT 去刷，
// 第二个 401 且覆盖第一个刚刷出的新 RT。见 workbuddy-checkin-plan.md §3.3。
func (w *workbuddySite) TaskSpecs() []model.TaskSpec {
	return []model.TaskSpec{
		{
			Key:         wbTaskCheckin,
			Name:        "每日签到",
			Type:        model.TypeCheckin,
			TypeLabel:   "签到",
			IsDefault:   true,
			Description: "读 auths 拿 accessToken，过期则临时 refresh（不落盘），调 daily-checkin，重复执行幂等",
		},
	}
}

func (w *workbuddySite) HasTask(taskKey string) bool {
	return taskKey == wbTaskCheckin
}

// Run 是单任务回退：等价于对「单个账号」做签到（账号由 p["uid"] 指定）。
func (w *workbuddySite) Run(ctx context.Context, p map[string]string) (model.RunResult, error) {
	return w.RunTask(ctx, wbTaskCheckin, p)
}

// RunTask 只做签到，且**必须**用 p["uid"] 定位单个账号。
//
// 刻意不做「未指定 uid 就批量跑全部」：任务通的 AccountFP 判重、AccountKey 分组、
// failDays 统计、自动停用、任务大厅分组，全部是「一账号一任务」模型。批量跑会
// 把 10 个账号的失败算在一条任务头上（一个失败整条失败、三天后整条停用）。
func (w *workbuddySite) RunTask(ctx context.Context, taskKey string, p map[string]string) (model.RunResult, error) {
	if taskKey != wbTaskCheckin {
		return model.RunResult{Status: model.StatusFailed, Message: "未知任务：" + taskKey}, nil
	}
	uid := strings.TrimSpace(p["uid"])
	if uid == "" {
		uid = strings.TrimSpace(p["_wb_uid"])
	}
	if uid == "" {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "缺少账号 UID（fields.uid）",
			Reason:  "workbuddy_no_account",
		}, nil
	}

	auths, err := parseAuths(w.authsDir)
	if err != nil {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "读取 auths 目录失败：" + err.Error(),
			Reason:  "workbuddy_auths_unavailable",
		}, nil
	}

	a, ok := findByUID(auths, uid)
	if !ok {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "找不到账号：" + uid,
			Reason:  "workbuddy_no_account",
		}, nil
	}
	return w.checkin(ctx, a), nil
}

// findByUID 按 uid（或 nickname）定位单个账号。
func findByUID(auths []workbuddyAuth, uid string) (workbuddyAuth, bool) {
	for _, a := range auths {
		if a.UID == uid || a.Nickname == uid {
			return a, true
		}
	}
	return workbuddyAuth{}, false
}

// checkin 对一个账号执行签到。
func (w *workbuddySite) checkin(ctx context.Context, a workbuddyAuth) model.RunResult {
	// 企业账号无签到体系（上游 400 code 10001），跳过签到但不算失败。
	if a.EnterpriseID != "" {
		return model.RunResult{Status: model.StatusAlready, Message: "企业账号无签到，已跳过"}
	}
	// 过期 token 先临时刷新（签到需要有效的 accessToken）。
	// ⚠️ 临时刷新**不落盘**：token 保活只有一个主人（wb2api），任务通若写回会变成
	// 双写者竞态（refreshToken 一次性轮换，两个进程同时刷会互相覆盖）。
	// 这里拿新 accessToken 只为发这一次签到请求，用完即弃。
	if needsRefresh(a.ExpiresAt, wbRefreshWindow) {
		newAT, err := w.refreshTemp(ctx, a)
		if err != nil {
			return model.RunResult{
				Status:  model.StatusNotLogin,
				Message: "token 过期且临时刷新失败",
				Reason:  "workbuddy_refresh_failed",
				Detail:  redactErr(err),
			}
		}
		a.AccessToken = newAT
	}

	body, code, err := w.billingCall(ctx, a)
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "签到请求失败：" + redactErr(err)}
	}

	// 判定：code==0 成功；code!=0 含已签到/already/checkin → already；其余失败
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
func (w *workbuddySite) billingCall(ctx context.Context, a workbuddyAuth) (body string, code int, err error) {
	req, err := http.NewRequestWithContext(ctx, "POST", w.billingBase+wbCheckinPath, strings.NewReader("{}"))
	if err != nil {
		return "", 0, err
	}
	setWBCommonHeaders(req, a)
	resp, err := w.client.Do(req, w.allowed(), "")
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	return string(b), codeOf(resp, b), nil
}

// refreshTemp 调 token/refresh，返回新的 accessToken，**不写回 auths 文件**。
//
// 为什么只拿不写：一个账号的 token 保活只能有一个主人（第一期是 wb2api）。
// 任务通写回 auths 会与 wb2api 形成双写者竞态 —— refreshToken 一次性轮换，
// 第二个用旧 RT 的进程会 401，还会把第一个刚刷出的新 RT 覆盖掉。原子写救不了竞态，
// 它只保证文件不写坏，不保证两个进程不打架。
func (w *workbuddySite) refreshTemp(ctx context.Context, a workbuddyAuth) (string, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", w.chatBase+wbRefreshPath, strings.NewReader("{}"))
	if err != nil {
		return "", err
	}
	setWBCommonHeaders(req, a)
	req.Header.Set("X-Refresh-Token", a.RefreshToken)
	req.Header.Set("X-Auth-Refresh-Source", "plugin")

	resp, err := w.client.Do(req, w.allowed(), "")
	if err != nil {
		return "", err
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
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &parsed); err != nil {
		return "", fmt.Errorf("refresh 响应解析失败：%v", err)
	}
	if parsed.Code != 0 || parsed.Data.AccessToken == "" {
		return "", fmt.Errorf("refresh 失败 code=%d：%s", parsed.Code, redactBody(parsed.Message))
	}
	// 只返回新 accessToken；refreshToken 也一并拿到但**丢弃**（不落盘、不更新内存里的旧 RT）
	return parsed.Data.AccessToken, nil
}

// ---- auths 文件读取（只读，不写回）----

// parseAuths 读 auths 目录，解析全部 workbuddy-*.json。
//
// **只读**：任务通对 wb2api 的耦合是单向的 —— 只读 auths、绝不写回。token 保活由
// wb2api 单写者负责（见 refreshTemp 的注释）。
func parseAuths(dir string) ([]workbuddyAuth, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []workbuddyAuth
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "workbuddy-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("读 %s 失败：%w", e.Name(), err)
		}
		var f workbuddyAuthFile
		if err := json.Unmarshal(raw, &f); err != nil {
			// 残缺文件（wb2api 正在原子写、或历史损坏）跳过，不整体失败：
			// 一个账号文件坏了不该拖垮其它 9 个账号的签到。
			continue
		}
		if f.Account.UID == "" {
			continue // 残缺文件跳过，不整体失败
		}
		out = append(out, workbuddyAuth{
			UID:          f.Account.UID,
			Nickname:     f.Account.Nickname,
			EnterpriseID: f.Account.EnterpriseID,
			AccessToken:  f.Auth.AccessToken,
			RefreshToken: f.Auth.RefreshToken,
			Domain:       f.Auth.Domain,
			Realm:        f.Auth.Realm,
			ExpiresAt:    f.Auth.ExpiresAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out, nil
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

// setWBCommonHeaders 填 WorkBuddy 签到/刷新共用的认证头（不碰 refresh 专属的两个）。
func setWBCommonHeaders(req *http.Request, a workbuddyAuth) {
	req.Header.Set("Authorization", "Bearer "+a.AccessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-Id", a.UID)
	req.Header.Set("X-Domain", "www.workbuddy.cn")
	req.Header.Set("Accept-Language", "zh-CN")
}

// displayName 账号展示名：优先 nickname，否则 uid 前 8 位。
func displayName(a workbuddyAuth) string {
	if strings.TrimSpace(a.Nickname) != "" {
		return a.Nickname
	}
	if len(a.UID) > 8 {
		return a.UID[:8]
	}
	return a.UID
}

// AccountInfo 是账号发现接口下发的最小账号信息 —— **绝不含 token**。
type AccountInfo struct {
	UID          string `json:"uid"`
	Nickname     string `json:"nickname"`
	EnterpriseID string `json:"enterpriseId,omitempty"`
}

// ListAccounts 返回 auths 目录里的账号列表（uid + nickname + enterpriseId）。
//
// 供 `GET /api/workbuddy/accounts` 用：前端据此展示"发现 N 个账号"，用户勾选后
// 逐个建任务（fields={"uid": ...}）。**这里 token 一个字都不能出** —— 只有
// UID/Nickname/EnterpriseID 三个字段，它们不是凭据。
func (w *workbuddySite) ListAccounts() ([]AccountInfo, error) {
	auths, err := parseAuths(w.authsDir)
	if err != nil {
		return nil, err
	}
	out := make([]AccountInfo, 0, len(auths))
	for _, a := range auths {
		out = append(out, AccountInfo{
			UID:          a.UID,
			Nickname:     a.Nickname,
			EnterpriseID: a.EnterpriseID,
		})
	}
	return out, nil
}

// redactErr / redactBody 按**字段名黑名单**脱敏：accessToken / refreshToken / device_token
// 三个字段名，无论值长什么样，一律替换成 ***。不是"字符串截断"，是"字段名匹配 + 值替换"。
// 这是兜底：真正的保证是"token 根本不进这些字段"，这里防的是上游把 token 回显出来。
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
