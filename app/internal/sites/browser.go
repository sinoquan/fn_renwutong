package sites

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// BrowserSpec 是规则里 `browser:` 块。P0 只用到 Wait 与 Headers。
//
// 设计原则：浏览器不是"另一条执行路径"，而是"这一步的传输层"。
// 它产出的 BrowserResult 会被转成 stepResp 交给原有的 capture / check / reward，
// 所以这里刻意只描述"怎么把页面打开"，不描述"怎么判定成功"。
type BrowserSpec struct {
	// Wait 打开页面后等什么：
	//   "load"（缺省）   —— 等 load 事件
	//   "networkidle"    —— 等网络静默（WAF 的 JS 挑战靠这个）
	//   "selector:<css>" —— 等某个元素出现
	//   "15s" / "3s"     —— 固定等待
	Wait string `yaml:"wait"`

	// URL 是这一步要打开的地址，由 runSteps 用 expand() 展开后填入。
	// 不在 yaml 里声明（步级 url 已经声明过了），所以标 json/yaml 忽略。
	URL string `yaml:"-"`

	// Headers 额外请求头（如 referer）。User-Agent 与 Cookie 由 driver 统一处理，
	// 这里写了也会被忽略 —— 避免规则作者以为能在这层改 UA。
	Headers map[string]string `yaml:"headers"`

	// CredEnforce / CredDomains 是凭据外发硬约束的注入点（凭据只发站点主域，
	// 见 credhost.go）。yaml 不声明，由 runSteps 在任务携带用户凭据时填入：
	// CredEnforce=true 时 driver 必须在 Navigate 前校验目标 URL 落在
	// CredDomains（凭据主域集合）内，越界返回 BrowserError{Reason: cred_host_violation}。
	CredEnforce bool     `yaml:"-"`
	CredDomains []string `yaml:"-"`
}

// BrowserResult 是浏览器这一步的产出，字段刻意与 stepResp 对齐，
// 让 runSteps 里"只换传输层、判定不动"成为可能。
type BrowserResult struct {
	URL     string
	Status  int // 主文档响应码；拿不到给 0
	Body    string
	Cookies []*http.Cookie
}

// BrowserRunner 是 internal/sites 对浏览器的全部依赖。
//
// 实现放在 internal/browser（那里才会 import chromedp）——sites 包不得出现任何 CDP 类型，
// 否则规则引擎会跟着浏览器的依赖一起变重，也无法在无浏览器的机器上测试。
type BrowserRunner interface {
	// Available 报告本机当前能否跑浏览器步骤。必须"真起一次"才算可用，
	// 不能只看文件存在（--headless=new 起不来时进程会静默退出、退出码仍为 0）。
	Available(ctx context.Context) (ok bool, reason string)
	// RunStep 打开一个页面并返回渲染后的 HTML 与 cookie。
	// 返回 error 只表示"浏览器这条路走不通"，业务判定仍由 runSteps 完成。
	RunStep(ctx context.Context, spec BrowserSpec, vars map[string]string, cookies []*http.Cookie) (BrowserResult, error)
}

// BrowserError 带上机器可读的 reason，供 runSteps 写进 RunResult.Detail（reason=xxx）。
type BrowserError struct {
	Reason string // browser_unavailable / browser_low_memory / browser_launch_failed / browser_timeout / browser_busy / browser_crashed
	Msg    string
}

func (e *BrowserError) Error() string { return e.Msg }

// ReasonOf 取 error 里的 reason；不是 BrowserError 时返回空串。
func ReasonOf(err error) string {
	var be *BrowserError
	if errors.As(err, &be) {
		return be.Reason
	}
	return ""
}

// EnvBlockedReason 判断某个 reason 属于"环境未就绪"而不是"任务失败"。
//
// 只列"装了/开了就能好"的原因。timeout / crashed / session_lost / step_failed
// 一律**不**算 —— 那些是真的执行失败，该重试、该计数、该报警。
func EnvBlockedReason(reason string) bool {
	switch reason {
	case "browser_missing", "browser_unavailable", "browser_disabled",
		"browser_low_memory", "browser_launch_failed",
		// sidecar（Node）侧的环境码：HOME 不可写、依赖没装。
		// 它们由 sidecar/src/launcher.mjs 产出，经 S2 映射成 RunResult.Reason ——
		// 不在这里登记的话，S2 会把它们当任务失败（重试三次 + 三天停用）。
		"browser_home_unwritable", "playwright_missing",
		// sidecar 未启用 = 用户把设置开关打开就好，属环境类。
		// **`sidecar_busy` 不在这里**：那是容量（同时在跑的任务太多），不是环境没准备好。
		"sidecar_disabled":
		return true
	}
	return false
}

var (
	ErrBrowserUnavailable = &BrowserError{Reason: "browser_unavailable", Msg: "本机没有可用的浏览器"}
	ErrBrowserTimeout     = &BrowserError{Reason: "browser_timeout", Msg: "页面加载超时"}
	ErrBrowserBusy        = &BrowserError{Reason: "browser_busy", Msg: "浏览器正忙，稍后重试"}
)

// CookieFieldKeys 是任务凭据里可能装 cookie 的字段名（三种历史写法）。
// 与 server 侧 credentialKeys 的 cookie 组保持一致，别在这加新别名而不加那边。
var CookieFieldKeys = []string{"cookie", "cookies", "cookie_str"}

// CookiesFromParams 从任务参数里取 cookie（已解密的明文）。
func CookiesFromParams(p map[string]string) []*http.Cookie {
	for _, k := range CookieFieldKeys {
		if v := strings.TrimSpace(p[k]); v != "" {
			return ParseCookieHeader(v)
		}
	}
	return nil
}

// ParseCookieHeader 把 "a=1; b=2" 解析成 []*http.Cookie。
// 值里可能含 '='（base64、JWT），所以只在第一个 '=' 处切分。
func ParseCookieHeader(s string) []*http.Cookie {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ";")
	out := make([]*http.Cookie, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, value, ok := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			continue
		}
		out = append(out, &http.Cookie{Name: name, Value: strings.TrimSpace(value)})
	}
	return out
}
