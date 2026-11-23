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
	wbSiteID        = "workbuddy"
	wbTaskCheckin   = "checkin"
	wbTaskKeepalive = "keepalive"
	// refreshIfNeeded 的阈值：token 还剩 2 小时内过期就刷新。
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
		Summary:      "WorkBuddy 账号签到与 token 保活",
		Description:  "复用本机 wb2api 的账号文件，对每个 WorkBuddy 账号做「每日签到 + token 保活」。凭证来自本地 auths 目录，不落库、不进日志；token 刷新后原子写回原文件，与 wb2api 兼容。",
		RiskLevel:    "none",
		Version:      "1.0.0",
		UpdatedAt:    mustDate("2026-11-23"),
		Kind:         "go",
		AllowedHosts: []string{"www.codebuddy.cn", "copilot.tencent.com", "www.workbuddy.cn"},
		Capability:   "checkin",
	}
}

func (w *workbuddySite) Fields() []model.FormField {
	// 账号来自 auths 目录，不是用户表单。空字段列表 = 无需用户填凭据。
	return nil
}

// TaskSpecs 声明两个任务：签到（默认）+ 保活。
func (w *workbuddySite) TaskSpecs() []model.TaskSpec {
	return []model.TaskSpec{
		{
			Key:         wbTaskCheckin,
			Name:        "每日签到",
			Type:        model.TypeCheckin,
			TypeLabel:   "签到",
			IsDefault:   true,
			Description: "刷新过期 token 后调用 daily-checkin，重复执行幂等（already）",
		},
		{
			Key:         wbTaskKeepalive,
			Name:        "token 保活",
			Type:        model.TypeKeepalive,
			TypeLabel:   "保活",
			Description: "token 剩余 ≤2 小时时刷新并写回 auths 文件",
		},
	}
}

func (w *workbuddySite) HasTask(taskKey string) bool {
	return taskKey == wbTaskCheckin || taskKey == wbTaskKeepalive
}

// Run 是单任务回退：等价于对全部账号做"签到"。
func (w *workbuddySite) Run(ctx context.Context, p map[string]string) (model.RunResult, error) {
	return w.RunTask(ctx, wbTaskCheckin, p)
}

// RunTask 分派两个任务。
func (w *workbuddySite) RunTask(ctx context.Context, taskKey string, p map[string]string) (model.RunResult, error) {
	auths, err := parseAuths(w.authsDir)
	if err != nil {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "读取 auths 目录失败：" + err.Error(),
			Reason:  "workbuddy_auths_unavailable",
		}, nil
	}
	if len(auths) == 0 {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "auths 目录里没有账号（请确认 wb2api 已配置）",
			Reason:  "workbuddy_no_account",
		}, nil
	}

	// 指定 uid 则只对这个账号动作；否则对全部账号，取"最差"结果作为整条任务的结果。
	target := strings.TrimSpace(p["uid"])
	if target == "" {
		target = strings.TrimSpace(p["_wb_uid"])
	}

	switch taskKey {
	case wbTaskCheckin:
		return w.runAll(ctx, auths, target, "签到", func(a workbuddyAuth) model.RunResult {
			return w.checkin(ctx, a)
		})
	case wbTaskKeepalive:
		return w.runAll(ctx, auths, target, "保活", func(a workbuddyAuth) model.RunResult {
			return w.keepalive(ctx, a)
		})
	default:
		return model.RunResult{Status: model.StatusFailed, Message: "未知任务：" + taskKey}, nil
	}
}

// runAll 对一组账号逐个跑 fn，汇总结果。
//
// 汇总口径：只要有一个 failed 就 failed；全 success 则 success；有 already 且无 failed
// 则 already；NotLogin 优先（凭据失效最该被看见）。Message/Detail 里绝不拼 token。
func (w *workbuddySite) runAll(ctx context.Context, auths []workbuddyAuth, target string,
	verb string, fn func(workbuddyAuth) model.RunResult) (model.RunResult, error) {

	selected := auths
	if target != "" {
		selected = nil
		for _, a := range auths {
			if a.UID == target || a.Nickname == target {
				selected = append(selected, a)
			}
		}
		if len(selected) == 0 {
			return model.RunResult{Status: model.StatusFailed, Message: "找不到账号：" + target}, nil
		}
	}

	// 汇总：优先级 notLogin > failed > already > success。
	// 用显式的"升级"而不是条件覆盖，避免边界（如 summary=already 被 r=success 覆盖成 success，
	// 或 summary=failed 被 r=success 悄悄降级）难读也难测。
	rank := map[string]int{
		model.StatusSuccess:  0,
		model.StatusAlready:  1,
		model.StatusFailed:   2,
		model.StatusNotLogin: 3,
	}
	var summary model.RunResult
	summaryRank := -1
	var parts []string
	for _, a := range selected {
		r := fn(a)
		parts = append(parts, fmt.Sprintf("%s=%s", displayName(a), r.Status))
		if rank[r.Status] > summaryRank {
			summary = r
			summaryRank = rank[r.Status]
		}
	}

	if len(selected) == 1 {
		summary.Detail = parts[0]
		return summary, nil
	}
	// 多账号：Message 说清"几个账号、各自结果"，Detail 是脱敏后的分号串
	summary.Detail = strings.Join(parts, "; ")
	if summary.Status == model.StatusSuccess || summary.Status == model.StatusAlready {
		summary.Message = fmt.Sprintf("%s：%d 个账号完成", verb, len(selected))
	}
	return summary, nil
}

// checkin 对一个账号执行签到。
func (w *workbuddySite) checkin(ctx context.Context, a workbuddyAuth) model.RunResult {
	// 企业账号无签到体系（上游 400 code 10001），跳过签到但不算失败。
	if a.EnterpriseID != "" {
		return model.RunResult{Status: model.StatusAlready, Message: "企业账号无签到，已跳过"}
	}
	// 过期 token 先刷新（签到需要有效的 accessToken）
	if needsRefresh(a.ExpiresAt, wbRefreshWindow) {
		if err := w.refresh(ctx, &a); err != nil {
			return model.RunResult{
				Status:  model.StatusNotLogin,
				Message: "token 过期且刷新失败",
				Reason:  "workbuddy_refresh_failed",
				Detail:  redactErr(err),
			}
		}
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

// keepalive 对一个账号做保活：token 剩余 ≤2h 才刷新。
func (w *workbuddySite) keepalive(ctx context.Context, a workbuddyAuth) model.RunResult {
	if !needsRefresh(a.ExpiresAt, wbRefreshWindow) {
		return model.RunResult{Status: model.StatusAlready, Message: "token 未过期，无需刷新"}
	}
	if err := w.refresh(ctx, &a); err != nil {
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: "刷新失败：" + redactErr(err),
			Reason:  "workbuddy_refresh_failed",
		}
	}
	return model.RunResult{Status: model.StatusSuccess, Message: "token 已刷新"}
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

// refresh 调 token/refresh 并原子写回 auths 文件。
//
// ⚠️ 会修改 wb2api 的 auths 文件（temp + rename，与 wb2api 兼容），
// 除此之外不碰它的 state.json / config.json。
func (w *workbuddySite) refresh(ctx context.Context, a *workbuddyAuth) error {
	req, err := http.NewRequestWithContext(ctx, "POST", w.chatBase+wbRefreshPath, strings.NewReader("{}"))
	if err != nil {
		return err
	}
	setWBCommonHeaders(req, *a)
	req.Header.Set("X-Refresh-Token", a.RefreshToken)
	req.Header.Set("X-Auth-Refresh-Source", "plugin")

	resp, err := w.client.Do(req, w.allowed(), "")
	if err != nil {
		return err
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
		return fmt.Errorf("refresh 响应解析失败：%v", err)
	}
	if parsed.Code != 0 || parsed.Data.AccessToken == "" {
		return fmt.Errorf("refresh 失败 code=%d：%s", parsed.Code, redactBody(parsed.Message))
	}

	// 更新内存里的值，供后续签到用
	a.AccessToken = parsed.Data.AccessToken
	if parsed.Data.RefreshToken != "" {
		a.RefreshToken = parsed.Data.RefreshToken
	}
	if parsed.Data.ExpiresAt > 0 {
		a.ExpiresAt = parsed.Data.ExpiresAt
	}

	// 原子写回文件（temp + rename）
	return writeAuthFile(w.authsDir, *a)
}

// ---- auths 文件读写 ----

// parseAuths 读 auths 目录，解析全部 workbuddy-*.json。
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

// writeAuthFile 原子写回单个账号文件（temp + rename，与 wb2api 兼容）。
func writeAuthFile(dir string, a workbuddyAuth) error {
	file := workbuddyAuthFile{}
	file.Account.EnterpriseID = a.EnterpriseID
	file.Account.Nickname = a.Nickname
	file.Account.UID = a.UID
	file.Auth.AccessToken = a.AccessToken
	file.Auth.RefreshToken = a.RefreshToken
	file.Auth.Domain = a.Domain
	file.Auth.Realm = a.Realm
	file.Auth.ExpiresAt = a.ExpiresAt

	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, "workbuddy-"+a.UID+".json")
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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

// redactErr / redactBody 把可能含 token 的文本里的敏感片段替换成 ***。
// 只是"尽力脱敏"的兜底：真正的保证是"token 根本不进这些字段"，这两个函数防的是
// 上游把 token 回显在 message/body 里被带出来。
var wbSensitiveRe = regexp.MustCompile(`(?i)("?(access_?token|refresh_?token|authorization)"?\s*[:=]\s*)("[^"]*"|'[^']*'|\S+)`)

func redactErr(err error) string {
	if err == nil {
		return ""
	}
	return wbSensitiveRe.ReplaceAllString(err.Error(), "${1}***")
}

func redactBody(s string) string {
	return wbSensitiveRe.ReplaceAllString(s, "${1}***")
}
