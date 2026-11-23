package sites

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"renwutong/internal/model"
)

// SidecarSpec 是规则里 `script:` 块（transport: sidecar 时必填）。
//
// 与 BrowserSpec 同一条设计原则：sidecar 不是"另一条执行路径"，而是**这一步的传输层**。
// 它只回答"页面发生了什么"，产出的 SidecarResult 会被转成 stepResp，
// 交给原有的 capture / check / reward —— 判定权不外移。
type SidecarSpec struct {
	// ID 脚本 id（形如 `52pojie/login`），必须命中 sidecar 的 scripts/manifest.json。
	ID string `yaml:"id"`
	// Version 脚本版本；一个 id 允许多版本共存（老任务跑老版本，不被迫升级）。
	Version string `yaml:"version"`
	// TimeoutMs 这一步的总预算（含冷启动）。0 = 用清单里的默认值。
	TimeoutMs int `yaml:"timeoutMs"`
	// URL 这一步要打开的地址，由 runSteps 用 expand() 展开后填入（不在 yaml 里声明）。
	URL string `yaml:"-"`
	// AllowedHosts 由 runSteps 从规则声明里填（站点允许的域名），传给 sidecar 做网络白名单。
	// 脚本侧只能**收窄**它，不能放大 —— 这条在 sidecar 的 isSubsetOfHosts 里硬校验。
	AllowedHosts []string `yaml:"-"`
}

// SidecarResult 是 sidecar 这一步的产出，字段刻意与 stepResp 对齐。
type SidecarResult struct {
	URL     string
	Status  int // 主文档响应码；拿不到给 0
	Body    string
	Cookies []*CookiePair
	Data    map[string]string
	// Reason/Kind 是 sidecar 的分类结果（契约 §4 / §2.1.1）；成功时为空。
	Reason     string
	Kind       string
	EnvBlocked bool
	Message    string
}

// CookiePair 是 sidecar 交回来的 cookie（已脱敏规则之外的"交付物"）。
type CookiePair struct {
	Name  string
	Value string
}

// SidecarRunner 是 internal/sites 对 sidecar 的全部依赖。
//
// 实现放在 internal/sidecar（那里才会 spawn 子进程）——sites 包不得 import 任何
// 子进程/JSON 解析细节，否则规则引擎会跟着一起变重，也无法在无 node 的机器上测试。
type SidecarRunner interface {
	// Available 报告本机当前能否跑 sidecar。必须真的能起来才算可用
	// （只看文件存在会把"依赖没装"误报成"可用"）。
	Available(ctx context.Context) (ok bool, reason string)
	// RunStep 跑一个脚本并返回这一步的产出。
	// 返回 error 只表示"sidecar 这条路走不通"，业务判定仍由 runSteps 完成。
	RunStep(ctx context.Context, spec SidecarSpec, vars map[string]string) (SidecarResult, error)
}

// SidecarError 带上机器可读的 reason/kind，供 runSteps 写进 RunResult。
type SidecarError struct {
	Reason string // 契约 §4 的封闭集合：sidecar_unavailable / script_* / host_not_allowed / sidecar_timeout / sidecar_busy ...
	Kind   string // 契约 §2.1.1 的封闭枚举（排障细分，不参与策略）
	Msg    string
}

func (e *SidecarError) Error() string { return e.Msg }

// SidecarReasonOf 取 error 里的 reason；不是 SidecarError 时返回空串。
func SidecarReasonOf(err error) string {
	var se *SidecarError
	if errors.As(err, &se) {
		return se.Reason
	}
	return ""
}

// SidecarKindOf 取 error 里的 kind（排障细分）。
func SidecarKindOf(err error) string {
	var se *SidecarError
	if errors.As(err, &se) {
		return se.Kind
	}
	return ""
}

// SidecarTimeout 取 spec 里的超时预算（0 表示交给实现用清单默认值）。
func (s SidecarSpec) Timeout() time.Duration {
	if s.TimeoutMs <= 0 {
		return 0
	}
	return time.Duration(s.TimeoutMs) * time.Millisecond
}

// sidecarFail 造一条"sidecar 这一步没跑成"的结果。
//
// 四通道与 browserFail 完全一致（这是刻意的：两个执行器的失败形状必须一样，
// 否则 S2 的映射与前端展示会分成两套）：
//   - Detail 写 "reason=xxx"：给人看；
//   - Data["reason"]：给接口层/前端；
//   - Reason：给调度器（model.PolicyOf 的唯一输入）；
//   - EnvBlocked：环境类的便捷标志，与 reason 表互为冗余兜底。
func sidecarFail(reason, kind, msg string) model.RunResult {
	if reason == "" {
		reason = "internal_error"
	}
	if kind == "" {
		kind = "unclassified"
	}
	detail := "reason=" + reason + " kind=" + kind
	return model.RunResult{
		Status:     model.StatusFailed,
		Message:    msg,
		Detail:     detail,
		Data:       map[string]string{"reason": reason, "kind": kind},
		Reason:     reason,
		EnvBlocked: EnvBlockedReason(reason),
	}
}

// firstNonEmpty 取第一个非空串（sidecar 的 url 可能为空，回落到这一步声明的 url）。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// httpCookies 把 sidecar 交回的 cookie 转成 http.Cookie，用于回灌 cookiejar。
//
// 只填 Name/Value/Path：Domain 由调用方按目标 URL 决定（sidecar 里的 domain 可能与
// 我们后续请求的主机不同，直接信任会把 cookie 带到错误的域）。
func httpCookies(pairs []*CookiePair) []*http.Cookie {
	out := make([]*http.Cookie, 0, len(pairs))
	for _, p := range pairs {
		if p == nil || strings.TrimSpace(p.Name) == "" {
			continue
		}
		out = append(out, &http.Cookie{Name: p.Name, Value: p.Value, Path: "/"})
	}
	return out
}
