package browser

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/chromedp/cdproto/network"
)

// toCDP 把任务凭据里的 cookie 转成 CDP 参数。
// URL 一起带上：这样写进去的是 host-only cookie（只对本站生效），
// 不会因为 Domain 留空+host 匹配而污染同域下的其它子站。
func toCDP(pageURL string, cs []*http.Cookie) []*network.CookieParam {
	out := make([]*network.CookieParam, 0, len(cs))
	for _, c := range cs {
		if c == nil || c.Name == "" {
			continue
		}
		out = append(out, &network.CookieParam{
			Name:  c.Name,
			Value: c.Value,
			URL:   pageURL,
		})
	}
	return out
}

// fromCDP 把浏览器里的 cookie 转回 http.Cookie，只保留属于本站（含子域）的。
// P0 只用于"回灌给本次执行的 cookiejar"，落库回写在 P1。
func fromCDP(pageURL string, cs []*network.Cookie) []*http.Cookie {
	host := hostOf(pageURL)
	out := make([]*http.Cookie, 0, len(cs))
	for _, c := range cs {
		if c == nil || c.Name == "" || !domainMatches(host, c.Domain) {
			continue
		}
		out = append(out, &http.Cookie{Name: c.Name, Value: c.Value})
	}
	return out
}

// cookieHeader 拼成 "a=1; b=2"，用于写回任务凭据 / 塞进后续 HTTP step。
func cookieHeader(cs []*http.Cookie) string {
	parts := make([]string, 0, len(cs))
	for _, c := range cs {
		if c == nil || c.Name == "" {
			continue
		}
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// domainMatches 判断 cookie 的 Domain 是否属于 host（含子域，也含 host-only 的空 Domain）。
func domainMatches(host, domain string) bool {
	domain = strings.TrimPrefix(strings.ToLower(domain), ".")
	if host == "" || domain == "" {
		// cookie 没带 Domain 时视为 host-only，直接放行（它本来就是这次会话写的）
		return true
	}
	return host == domain || strings.HasSuffix(host, "."+domain)
}
