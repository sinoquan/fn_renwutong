package sites

// 凭据外发硬约束：「凭据只发站点主域」。
//
// 背景：allowedHosts 是规则自己声明的（RulePack.AllowedHosts），引擎原来只校验
// "目标 ∈ 规则声明的 allowedHosts"（netx.EnsureHost）—— 规则作者（以及即将上线的
// AI Agent）完全可以声明任意域名、把 {{cookie}} 这类用户凭据写进它的请求头，
// 引擎拦不住凭据外发。本文件加一条**引擎级硬约束**：
//
//	用户凭据只允许发往 allowedHosts 全部 host 的公共主域及其子域；
//	越界的请求在发出前被拒绝，该步结果归为 manual，reason=cred_host_violation。
//
// 两条通路，两个执行点：
//   - HTTP：runSteps 发请求前，把用户凭据字段值与「本次将发出的凭据载体头」
//     （Cookie / Authorization / Proxy-Authorization / X-Token）做包含检查，
//     命中才校验目标 host（没带凭据的请求完全不受限）→ checkCredentialExfil；
//   - 浏览器：带用户 Cookie 的导航（driver 的 SetCookies 按**导航目标**下发用户
//     Cookie，因此导航本身就是在发凭据），目标 URL 必须落在凭据主域内 →
//     driver.RunStep 入口校验，域集合经 BrowserSpec（yaml:"-" 字段）传入。
//
// jar 路径不需要处理：net/http 的 cookiejar 按域精确匹配发送，不构成跨域外发；
// 显式 header 注入与浏览器导航才是通路。
//
// 为什么凭据域集合取"公共主域"而不是 allowedHosts 的并集：并集挡不住
// "声明 [站点主域, 收集站域名] 再往第二个域发凭据" 的规则 —— 只有
// 全部 host 共同的主域才是"这个站点"本身。规则真的需要跨主域带凭据时，
// 公共主域不存在，凭据一步都发不出去（归 manual，由人处理），这是刻意的。

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"renwutong/internal/model"
)

// ReasonCredHostViolation 凭据外发被拦截的机器可读 reason。
// 处置与 manual_required 一致（不重试、不计失败、推送），登记在 model.reasonPolicies。
const ReasonCredHostViolation = "cred_host_violation"

// twoLevelSuffixes 双段公共后缀（eTLD+2）：这些后缀本身不能当主域，
// 必须再往前取一段，否则 a.gov.cn 与 b.gov.cn 会被误判成同一个主域。
// 覆盖国内常见双段后缀与 cn.com 注册局；宁可多收（多收 = 主域更具体 = 更严格），
// 漏掉的后果是"两个不相关站点被判成同主域"，方向是放松 —— 所以这份表只增不删。
var twoLevelSuffixes = map[string]bool{
	"com.cn": true, "net.cn": true, "org.cn": true, "gov.cn": true,
	"edu.cn": true, "ac.cn": true, "mil.cn": true,
	"cn.com": true,
	"co.uk": true, "org.uk": true,
	"com.hk": true, "com.tw": true, "com.au": true, "co.jp": true,
}

// BaseDomain 提取主域（eTLD+1；双段后缀取 eTLD+2）。
//
// 纯函数，无 IO 无状态：
//   - IP（v4/v6 字面量）与单标签（localhost、内网主机名）：原样返回，
//     由调用方按**精确相等**处理 —— 它们没有可推导的"主域"；
//   - 普通域名：com.cn / org.cn / edu.cn / gov.cn / net.cn / cn.com 等
//     双段后缀取三段，其余取末两段。
func BaseDomain(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return ""
	}
	if net.ParseIP(host) != nil {
		return host
	}
	parts := strings.Split(host, ".")
	if len(parts) <= 2 {
		return host
	}
	last2 := parts[len(parts)-2] + "." + parts[len(parts)-1]
	if twoLevelSuffixes[last2] {
		return parts[len(parts)-3] + "." + last2
	}
	return last2
}

// stripPortBestEffort 去掉 host 里的端口（host:8080 / [::1]:8080）。
// 非 host:port 形态原样返回：域名不该有端口，但规则写错了也不能 panic。
func stripPortBestEffort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil && h != "" {
		return h
	}
	return host
}

// CredentialDomains 由 allowedHosts 全部 host 计算「凭据可发往的域集合」。
//
// 返回值语义：
//   - 恰好一个公共主域（含 IP/localhost 条目原样保留）：[主域]，
//     子域通过 BaseDomain 相等天然覆盖，IP/localhost 由调用方精确匹配；
//   - host 间没有公共主域（规则声明跨主域）或全是未展开的模板变量：nil，
//     即**没有任何域可以接收凭据** —— 硬约束的最严档位，不做部分放行。
//
// 规则需要"同一站点多主域"（PT 站镜像、备用域名）时，用 credDomains 显式
// 声明（见 CredentialDomainSet）；本函数保持"只看 allowedHosts"的推导语义，
// 供推导项与声明项合并前的独立计算使用。
func CredentialDomains(hosts []string) []string {
	seen := make(map[string]bool, len(hosts))
	var bases []string
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		h = strings.TrimSuffix(h, ".")
		// 未展开的模板变量定义不了可信的主域；带着 {{ 的串参与比较只会产生
		// 假的"公共主域"，直接跳过（全跳过 = nil = 凭据不发，方向安全）。
		if h == "" || strings.Contains(h, "{{") {
			continue
		}
		b := BaseDomain(stripPortBestEffort(h))
		if b == "" || seen[b] {
			continue
		}
		seen[b] = true
		bases = append(bases, b)
	}
	if len(bases) == 1 {
		return bases
	}
	return nil
}

// CredentialDomainSet 合成凭据域集合：allowedHosts 推导的公共主域 ∪ credDomains 显式声明域。
//
// declared 是规则 credDomains 字段展开后的列表（规则作者按 eTLD+1 级别声明，
// 如 PT 站镜像场景填 [m-team.cc, m-team.io]）。每项经形状检查 + BaseDomain 归一：
//   - 含模板（{{）或形状不像域名的条目静默丢弃 —— 坏声明只会让集合变窄
//     （凭据被拦、归 manual），不会让集合意外变宽，方向安全；
//   - 合法条目归一到主域级别，与 HostAllowedForCredentials 的匹配口径一致。
//
// 规则不声明 credDomains 时，本函数返回值与 CredentialDomains(hosts) 完全一致
//（向后兼容）；注意声明域**不是**请求白名单 —— 它只放宽"凭据可以去哪"，
// 请求本身能不能发出去仍由 allowedHosts（EnsureHost）管。
func CredentialDomainSet(hosts, declared []string) []string {
	seen := make(map[string]bool, len(hosts)+len(declared))
	var out []string
	add := func(b string) {
		if b == "" || seen[b] {
			return
		}
		seen[b] = true
		out = append(out, b)
	}
	for _, b := range CredentialDomains(hosts) {
		add(b)
	}
	for _, d := range declared {
		d = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(d, ".")))
		// 展开残留的模板 / 形状不像域名的条目：丢弃（见上，方向安全）。
		if d == "" || strings.Contains(d, "{{") || !looksLikeDomain(d) {
			continue
		}
		add(BaseDomain(stripPortBestEffort(d)))
	}
	return out
}

// looksLikeDomain 声明域的基本形状检查：不含协议/路径/空白/通配符/端口/@，
// 各段只含字母数字连字符且不以连字符开头结尾，至少两段（IP 字面量天然满足，
// 单标签 localhost 会被拒 —— 凭据域声明没有"单标签"这个概念）。
// ruleslint 是第一道闸（写规则时就能看到），这里是加载侧的第二道兜底。
func looksLikeDomain(d string) bool {
	if d == "" || strings.ContainsAny(d, ":/\\ \t*?@#") {
		return false
	}
	segs := strings.Split(d, ".")
	if len(segs) < 2 {
		return false
	}
	for _, seg := range segs {
		if seg == "" || seg[0] == '-' || seg[len(seg)-1] == '-' {
			return false
		}
		for _, r := range seg {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// HostAllowedForCredentials 判断 host 是否可以接收用户凭据。
//
//   - credDomains 为空（跨主域 / 模板未展开）：一律 false；
//   - IP 与 *.localhost：只有精确相等才算（它们没有"主域"可推导，
//     按 BaseDomain 推会把 1.2.3.5 判成 1.2.3.4 的"子域"）；
//   - 普通域名：BaseDomain(host) 与集合中某个主域相等即放行
//     （主域本身与其全部子域都在集合语义内）。
func HostAllowedForCredentials(host string, credDomains []string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(credDomains) == 0 {
		return false
	}
	host = stripPortBestEffort(host)
	if host == "" {
		return false
	}
	if net.ParseIP(host) != nil || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		for _, d := range credDomains {
			if d == host {
				return true
			}
		}
		return false
	}
	b := BaseDomain(host)
	if b == "" {
		return false
	}
	for _, d := range credDomains {
		if d == b {
			return true
		}
	}
	return false
}

// credentialValues 从任务参数里取用户填写的凭据值。
//
// 只取 fields 填的值：跳过引擎内部键（__base 等 __ 前缀），跳过空值。
// 刻意**不含** capture 抠出来的会话令牌（formhash/sign 等）—— 它们由站点当场
// 下发、当次使用，不是用户凭据； credValues 在步骤循环之前一次性取好，
// 因此 capture 对 params 的后续写入不会混进来。
func credentialValues(p map[string]string) []string {
	out := make([]string, 0, len(p))
	for k, v := range p {
		if strings.HasPrefix(k, "__") {
			continue
		}
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// credCarrierHeaders 凭据出站的载体头（统一检查法固定名单）。
//
// 为什么收窄到这四个：它们是凭据在 HTTP 里的常规载体；User-Agent / Referer
// 这类公共头加入只会制造巧合命中（比如用户名恰好是 UA 里的某个词），
// 把没带凭据的请求误伤成 manual。规则把凭据写进其它自定义头属于少见路径，
// 还有 allowedHosts 白名单与规则审核两道防线兜着。
var credCarrierHeaders = []string{"Cookie", "Authorization", "Proxy-Authorization", "X-Token"}

// credentialHit 判断任一用户凭据值是否出现在本次将发出的凭据载体头里。
//
// 除原文外同时查 url.QueryEscape 形态：expand 的过滤器链支持 {{cookie|urlencode}}，
// 只查原文的话"先编码再外发"就能绕过包含检查。
func credentialHit(header http.Header, values []string) bool {
	var blob strings.Builder
	for _, name := range credCarrierHeaders {
		if v := header.Get(name); v != "" {
			if blob.Len() > 0 {
				blob.WriteByte('\n') // 头与头之间隔开，避免跨头拼出假命中
			}
			blob.WriteString(v)
		}
	}
	if blob.Len() == 0 {
		return false
	}
	hay := blob.String()
	for _, v := range values {
		if strings.Contains(hay, v) || strings.Contains(hay, url.QueryEscape(v)) {
			return true
		}
	}
	return false
}

// credViolationResult 组装"凭据外发被拦"的 RunResult：归为 manual（需要人工），
// 四条通道（Detail / Data / Reason / Status）都带上机器可读的 reason。
// EnvBlocked 保持 false：这不是环境问题，装什么都不会好。
func credViolationResult(targetHost string, credDomains []string) model.RunResult {
	host := strings.TrimSpace(targetHost)
	if host == "" {
		host = "未知域名"
	}
	scope := strings.Join(credDomains, ", ")
	if scope == "" {
		scope = "（规则 allowedHosts 跨主域，未形成公共主域）"
	}
	return model.RunResult{
		Status: model.StatusManual,
		Reason: ReasonCredHostViolation,
		Message: "安全拦截：凭据只允许发送到站点主域，已阻止发往 " + host +
			"，请人工完成或到规则库反馈",
		Detail: "reason=" + ReasonCredHostViolation +
			" · 本次请求把用户凭据（Cookie/Authorization 等）发往 " + host +
			"，不在凭据允许的主域 " + scope + " 范围内，请求已在发出前被引擎拦截。",
		Data: map[string]string{"reason": ReasonCredHostViolation},
	}
}

// checkCredentialExfil 是 HTTP 步骤发出前的统一检查（runSteps 的 HTTP 分支调用）。
//
// 统一检查法：先确认本次请求头里带了用户凭据（没带凭据 → 直接放行，零开销），
// 命中后再校验目标 host 是否落在凭据域集合内。越界返回 non-nil 的 RunResult
// （Status=manual, reason=cred_host_violation），调用方原样返回即可终止本次执行。
func checkCredentialExfil(req *http.Request, credValues []string, credDomains []string) *model.RunResult {
	if req == nil || req.URL == nil || len(credValues) == 0 {
		return nil
	}
	if !credentialHit(req.Header, credValues) {
		return nil
	}
	if HostAllowedForCredentials(req.URL.Hostname(), credDomains) {
		return nil
	}
	res := credViolationResult(req.URL.Hostname(), credDomains)
	return &res
}
