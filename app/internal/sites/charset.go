package sites

import (
	"bytes"
	"regexp"
	"strings"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// toUTF8 把 GBK/GB2312/GB18030 的响应体转成 UTF-8。
//
// 为什么必须做：Discuz 系站点大量使用 GBK，响应头里写 charset=gbk，
// 但我们按 UTF-8 读进来就是一串乱码，check 里的中文关键词（签到成功 / 已签到）
// 永远匹配不上，最后被判定成"未匹配到预期结果，站点可能已改版" ——
// 用户看到这句话会去换 Cookie、删任务，而真正的原因只是编码。
func toUTF8(b []byte, contentType string) []byte {
	if len(b) == 0 || !isGBK(contentType, b) {
		return b
	}
	out, _, err := transform.Bytes(simplifiedchinese.GB18030.NewDecoder(), b)
	if err != nil {
		return b
	}
	return out
}

// isGBK 先看响应头，再嗅探前 2KB 里的 meta charset。
func isGBK(contentType string, body []byte) bool {
	lc := strings.ToLower(contentType)
	if strings.Contains(lc, "gbk") || strings.Contains(lc, "gb2312") || strings.Contains(lc, "gb18030") {
		return true
	}
	head := body
	if len(head) > 2048 {
		head = head[:2048]
	}
	lh := strings.ToLower(string(head))
	// 只在确认是 gb 系时才转；utf-8 与未声明的一律不动
	for _, marker := range []string{"charset=gbk", "charset=\"gbk\"", "charset=gb2312", `charset="gb2312"`, "charset=gb18030"} {
		if bytes.Contains([]byte(lh), []byte(marker)) {
			return true
		}
	}
	return false
}

// stepTrace 把每一步的名称和状态码串成一行，例如：
// 「打开首页 200 → 打开签到页 200 → 提交签到 403 → 确认签到结果 200」
func stepTrace(resps []stepResp) string {
	parts := make([]string, 0, len(resps))
	for _, r := range resps {
		name := r.Name
		if name == "" {
			name = shortURL(r.URL)
		}
		parts = append(parts, name+" "+itoa(r.Code))
	}
	return strings.Join(parts, " → ")
}

func shortURL(u string) string {
	if len(u) > 40 {
		return u[:40] + "…"
	}
	return u
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// pluginLinks 抓页面里出现的 plugin.php 链接，用于排查"操作名不对"这类问题。
// 只取 k_misign / zqlj / sign 这类明显和签到相关的，避免把整页链接都倒出来。
func pluginLinks(body string) []string {
	if body == "" {
		return nil
	}
	re := regexp.MustCompile(`plugin\.php\?id=[a-zA-Z0-9_:%]+[^"'\s<>]*`)
	all := re.FindAllString(body, 8)
	out := make([]string, 0, 3)
	for _, u := range all {
		if strings.Contains(u, "operation") || strings.Contains(u, "sign") {
			if len(u) > 120 {
				u = u[:120] + "…"
			}
			out = append(out, strings.ReplaceAll(u, "&amp;", "&"))
		}
	}
	return out
}

// maskURL 去掉 URL 里可能带出的敏感参数，并截断过长部分。
func maskURL(u string) string {
	if u == "" {
		return ""
	}
	if i := strings.Index(u, "?"); i > 0 {
		base, q := u[:i], u[i+1:]
		parts := strings.Split(q, "&")
		for k, p := range parts {
			lp := strings.ToLower(p)
			if strings.HasPrefix(lp, "cookie=") || strings.HasPrefix(lp, "token=") {
				parts[k] = p[:strings.Index(p, "=")+1] + "***"
			}
		}
		u = base + "?" + strings.Join(parts, "&")
	}
	if len(u) > 130 {
		u = u[:130] + "…"
	}
	return u
}

// looksLikeLoginRedirect 判断错误串里是否带着登录页/通行证页的特征。
func looksLikeLoginRedirect(msg string) bool {
	l := strings.ToLower(msg)
	for _, k := range []string{"passport.", "/login", "login.", "member.php?mod=logging", "signin"} {
		if strings.Contains(l, k) {
			return true
		}
	}
	return false
}
