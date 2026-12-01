package sites

import (
	"encoding/base64"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
)

// HeaderCapture 描述「从响应头的哪个位置、怎么解码、怎么截取」一个变量。
//
// 存在的原因：有些站点的图形验证码明文放在 Set-Cookie 里（值本身是 base64），
// 响应体只有一张图片，按响应体正则的 capture 抠不到 —— 这是本类型唯一要解决的问题。
//
// **只对 transport 为 http（缺省）的步骤生效**：runSteps 里只有 HTTP 分支拿得到
// 真实的 http.Header；浏览器（BrowserResult）与 sidecar（SidecarResult）的产出结构里
// 没有响应头字段，那两条路径刻意不调用 applyHeaderCapture，也不硬造空 Header 假装支持。
type HeaderCapture struct {
	// Cookie：Set-Cookie 里的 cookie 名（如 vpnpn888）。与 Header 二选一，Cookie 优先。
	Cookie string `yaml:"cookie"`
	// Header：直接指定响应头名（如 X-Token）。Cookie 为空时才用。
	Header string `yaml:"header"`
	// Decode：""（不处理）/ "base64" / "base64url"。带 padding 与不带 padding 都会尝试。
	Decode string `yaml:"decode"`
	// Split：解码后按此分隔符切段，**跳过第 1 段**（时间戳），其余每段各自
	// base64url 解码后拼接。冲上云霄 vpnpn888 的真实结构就是 "<ts>|<b64>|<b64>|"。
	Split string `yaml:"split"`
	// Regex：在（解码/拼接后的）值上跑正则，取第 1 个捕获组。
	Regex string `yaml:"regex"`
}

// applyHeaderCapture 从这一步的响应头里抠变量（captureHeaders）。
//
// 与 applyCapture 同一策略：取不到就静默跳过、交给 check 判定 ——
// 把"站点改版/没下发 cookie"误报成"网络失败"，会让用户去反复换 Cookie。
//
// 处理顺序固定：取值 → Decode → Split（跳过第 1 段，其余段 base64url 解码拼接）→ Regex(group1)。
func applyHeaderCapture(step StepSpec, h http.Header, params map[string]string) {
	if len(step.CaptureHeaders) == 0 || h == nil {
		return
	}
	for varName, spec := range step.CaptureHeaders {
		if strings.TrimSpace(varName) == "" {
			continue
		}
		raw, ok := headerCaptureRaw(h, spec)
		if !ok {
			slog.Debug("captureHeaders 取不到原始值", "step", step.Name, "var", varName)
			continue
		}
		val, ok := decodeHeaderCapture(raw, spec)
		if !ok {
			slog.Debug("captureHeaders 解码失败", "step", step.Name, "var", varName)
			continue
		}
		if rp := strings.TrimSpace(spec.Regex); rp != "" {
			re, cerr := regexp.Compile(rp)
			if cerr != nil {
				slog.Warn("captureHeaders 正则无效，已跳过", "step", step.Name, "var", varName, "err", cerr)
				continue
			}
			m := re.FindStringSubmatch(val)
			if len(m) < 2 {
				slog.Debug("captureHeaders 正则未匹配", "step", step.Name, "var", varName)
				continue
			}
			val = m[1]
		}
		params[varName] = val
	}
}

// headerCaptureRaw 按 spec 从响应头里取原始字符串。
//   - Cookie 优先：在 Set-Cookie 的多行里找 "<name>=" 前缀，取第一个 ';' 之前的值；
//   - 否则取指定响应头（Header）。
//
// 都没匹配到返回 ok=false（调用方静默跳过，不 panic）。
func headerCaptureRaw(h http.Header, spec HeaderCapture) (string, bool) {
	if name := strings.TrimSpace(spec.Cookie); name != "" {
		prefix := name + "="
		for _, sc := range h.Values("Set-Cookie") {
			sc = strings.TrimSpace(sc)
			if !strings.HasPrefix(sc, prefix) {
				continue
			}
			v := sc[len(prefix):]
			if i := strings.IndexByte(v, ';'); i >= 0 {
				v = v[:i]
			}
			if v = strings.TrimSpace(v); v != "" {
				return v, true
			}
		}
		return "", false
	}
	if name := strings.TrimSpace(spec.Header); name != "" {
		if v := strings.TrimSpace(h.Get(name)); v != "" {
			return v, true
		}
	}
	return "", false
}

// decodeHeaderCapture 依次做 Decode → Split。
//
// Split 为空时直接返回解码结果；否则按分隔符切、**跳过第 1 段**（时间戳），
// 其余非空段逐个尝试 base64url 解码并拼接：能解的是 gob 分段，解不开的
// （如末尾 32 字节原始签名）直接跳过。验证码在 gob 段末尾，跳过签名段不影响结果。
// 实测结构：<ts>|<base64url gob>|<raw sig>。
func decodeHeaderCapture(raw string, spec HeaderCapture) (string, bool) {
	val, ok := decodeHeaderBase64(strings.TrimSpace(raw), spec.Decode)
	if !ok {
		return "", false
	}
	if spec.Split == "" {
		return val, true
	}
	segs := strings.Split(val, spec.Split)
	if len(segs) < 2 {
		return "", false
	}
	var sb strings.Builder
	for _, seg := range segs[1:] {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		b, ok := decodeHeaderBase64(seg, "base64url")
		if !ok {
			// 解不开的段直接跳过，不让整条解码失败：真实样本的第 3 段是 32 字节
			// 原始签名（二进制，不是 base64 文本）。验证码在 gob 段末尾，无影响。
			continue
		}
		sb.WriteString(b)
	}
	if sb.Len() == 0 {
		return "", false
	}
	return sb.String(), true
}

// decodeHeaderBase64 按 mode 解码。带 padding 与不带 padding 两种写法都会试：
// 同一站点不同时刻下发的样本里，段尾有时带 '='、有时被裁掉。
//
// 不认识的 mode 当作"不处理"直接返回原文（与 expand 对未知 filter 的容错一致）。
func decodeHeaderBase64(s, mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "":
		return s, true
	case "base64":
		if b, err := base64.StdEncoding.DecodeString(s); err == nil {
			return string(b), true
		}
		if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
			return string(b), true
		}
		return "", false
	case "base64url":
		if b, err := base64.URLEncoding.DecodeString(s); err == nil {
			return string(b), true
		}
		if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
			return string(b), true
		}
		return "", false
	default:
		return s, true
	}
}
