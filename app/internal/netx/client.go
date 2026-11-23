package netx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	xproxy "golang.org/x/net/proxy"
)

var userAgents = []string{
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/129.0.0.0 Safari/537.36 Edg/129.0.0.0",
}

// PickUA 每次请求随机 UA，避免同一下载器指纹集中。
func PickUA() string { return userAgents[rand.Intn(len(userAgents))] }

// Client 统一出站客户端：超时、重定向限制、出站 host 校验、按需代理。
type Client struct {
	mu      sync.RWMutex
	proxy   string
	pool    map[string]*http.Transport
}

func New() *Client {
	return &Client{pool: map[string]*http.Transport{}}
}

// SetProxy 设置全局代理，空字符串表示直连。支持 http/https/socks5。
func (c *Client) SetProxy(p string) {
	c.mu.Lock()
	c.proxy = strings.TrimSpace(p)
	c.mu.Unlock()
}

func (c *Client) Proxy() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.proxy
}

func (c *Client) transport(proxyURL string) (*http.Transport, error) {
	if proxyURL == "" {
		return &http.Transport{
			MaxIdleConns:        20,
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     60 * time.Second,
			TLSHandshakeTimeout: 15 * time.Second,
		}, nil
	}
	c.mu.RLock()
	if t, ok := c.pool[proxyURL]; ok {
		c.mu.RUnlock()
		return t, nil
	}
	c.mu.RUnlock()

	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("代理地址无法解析")
	}
	t := &http.Transport{
		MaxIdleConns:        10,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second,
	}
	switch u.Scheme {
	case "http", "https":
		t.Proxy = http.ProxyURL(u)
	case "socks5", "socks5h":
		dialer, derr := xproxy.SOCKS5("tcp", u.Host, proxyAuth(u), xproxy.Direct)
		if derr != nil {
			return nil, fmt.Errorf("SOCKS5 代理初始化失败")
		}
		if cd, ok := dialer.(xproxy.ContextDialer); ok {
			t.DialContext = cd.DialContext
		} else {
			t.DialContext = func(_ context.Context, network, addr string) (net.Conn, error) {
				return dialer.Dial(network, addr)
			}
		}
	default:
		return nil, fmt.Errorf("不支持的代理协议：%s", u.Scheme)
	}
	c.mu.Lock()
	c.pool[proxyURL] = t
	c.mu.Unlock()
	return t, nil
}

func proxyAuth(u *url.URL) *xproxy.Auth {
	if u.User == nil {
		return nil
	}
	pw, _ := u.User.Password()
	return &xproxy.Auth{User: u.User.Username(), Password: pw}
}

// Do 发起请求。proxyOverride 为空时使用全局代理。
func (c *Client) Do(req *http.Request, allowed []string, proxyOverride string) (*http.Response, error) {
	if err := EnsureHost(req.URL.String(), allowed); err != nil {
		return nil, err
	}
	p := proxyOverride
	switch strings.TrimSpace(p) {
	case "@direct":
		p = ""
	case "":
		p = c.Proxy()
	}
	// 本机地址永不代理：否则本地演示/自建服务会被代理吞掉。
	if h := normalizeHost(req.URL.Hostname()); h == "127.0.0.1" || h == "localhost" || h == "::1" {
		p = ""
	}
	tr, err := c.transport(strings.TrimSpace(p))
	if err != nil {
		return nil, err
	}
	hc := &http.Client{
		Timeout:   30 * time.Second,
		Transport: tr,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("重定向次数过多")
			}
			if len(via) > 0 && !sameSite(via[0].URL, r.URL) {
				return fmt.Errorf("拒绝跨域重定向：%s -> %s", via[0].URL.Host, r.URL.Host)
			}
			r.Header.Del("Referer")
			return nil
		},
	}
	return hc.Do(req)
}

// sameSite 允许同主域跳转（www、http→https、镜像子域），跨主域拒绝。
func sameSite(a, b *url.URL) bool {
	ha := normalizeHost(a.Hostname())
	hb := normalizeHost(b.Hostname())
	if ha == hb {
		return true
	}
	return strings.HasSuffix(ha, "."+hb) || strings.HasSuffix(hb, "."+ha)
}

func normalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	return strings.TrimPrefix(h, "www.")
}

// DoJar 与 Do 相同，但把 cookie 存进 jar。
// Cloudflare 这类防护需要先访问首页拿 cf_clearance，再带上去请求目标路径。
func (c *Client) DoJar(req *http.Request, allowed []string, proxyOverride string, jar http.CookieJar) (*http.Response, error) {
	if err := EnsureHost(req.URL.String(), allowed); err != nil {
		return nil, err
	}
	p := proxyOverride
	switch strings.TrimSpace(p) {
	case "@direct":
		p = ""
	case "":
		p = c.Proxy()
	}
	if h := normalizeHost(req.URL.Hostname()); h == "127.0.0.1" || h == "localhost" || h == "::1" {
		p = ""
	}
	tr, err := c.transport(strings.TrimSpace(p))
	if err != nil {
		return nil, err
	}
	hc := &http.Client{
		Timeout:   30 * time.Second,
		Transport: tr,
		Jar:       jar,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 4 {
				return errors.New("重定向次数过多")
			}
			if len(via) > 0 && !sameSite(via[0].URL, r.URL) {
				return fmt.Errorf("拒绝跨域重定向")
			}
			r.Header.Del("Referer")
			return nil
		},
	}
	return hc.Do(req)
}

// TestProxy 用指定代理请求探测地址，返回出口 IP 与耗时。
// 指向空字符串表示测试直连。
//
// 为什么探测多个地址：以前只打 api.ipify.org，这个域名在国内很多网络下自己就不通，
// 于是代理明明是好的也会被判"不通"（用户反馈的现象）。现在按顺序试几个，
// 任意一个拿到响应就算通 —— 我们要验证的是"代理能不能出去"，不是"ipify 能不能访问"。
func TestProxy(proxyURL string) (map[string]any, error) {
	type probe struct {
		url  string
		host string
		json bool
	}
	probes := []probe{
		{"https://api.ipify.org?format=json", "api.ipify.org", true},
		{"https://myip.ipip.net/json", "myip.ipip.net", true},
		{"http://ip-api.com/json/?lang=zh-CN", "ip-api.com", true},
		{"https://www.baidu.com/", "www.baidu.com", false},
	}
	c := New()
	var lastErr error
	for _, p := range probes {
		start := time.Now()
		req, err := http.NewRequest("GET", p.url, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", PickUA())
		resp, err := c.Do(req, []string{p.host}, proxyURL)
		if err != nil {
			lastErr = err
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			lastErr = fmt.Errorf("%s 返回 %d", p.host, resp.StatusCode)
			continue
		}
		out := map[string]any{
			"elapsedMs": time.Since(start).Milliseconds(),
			"status":    resp.StatusCode,
			"via":       p.host,
		}
		if ip := extractIP(b); ip != "" {
			out["ip"] = ip
		}
		return out, nil
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的探测地址")
	}
	return nil, lastErr
}

// extractIP 从几种常见返回体里抠出口 IP：
// ipify {"ip":"1.2.3.4"}、ipip {"data":{"ip":"..."}}、ip-api {"query":"..."}。
func extractIP(b []byte) string {
	var m map[string]any
	if json.Unmarshal(b, &m) == nil {
		if v, ok := m["ip"].(string); ok && v != "" {
			return v
		}
		if v, ok := m["query"].(string); ok && v != "" {
			return v
		}
		if d, ok := m["data"].(map[string]any); ok {
			if v, ok := d["ip"].(string); ok && v != "" {
				return v
			}
		}
	}
	// 纯文本返回（ip.sb / ifconfig.me 之类）里直接找第一个 IPv4
	re := regexp.MustCompile(`\b(\d{1,3}(?:\.\d{1,3}){3})\b`)
	if mm := re.FindSubmatch(b); len(mm) > 1 {
		return string(mm[1])
	}
	return ""
}

// EnsureHost 校验目标域名是否在站点声明的白名单内，并拒绝内网/回环字面量。
func EnsureHost(rawURL string, allowed []string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("地址无法解析")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("仅支持 http/https")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("缺少域名")
	}
	if len(allowed) == 0 {
		return fmt.Errorf("站点未声明允许的域名")
	}
	matched := false
	exact := false
	for _, a := range allowed {
		a = strings.ToLower(strings.TrimPrefix(a, "."))
		if host == a {
			matched, exact = true, true
			break
		}
		if strings.HasSuffix(host, "."+a) {
			matched = true
		}
	}
	if !matched {
		return fmt.Errorf("域名 %s 不在站点白名单内", host)
	}
	if ip := net.ParseIP(host); ip != nil && !exact {
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return fmt.Errorf("拒绝访问内网地址")
		}
	}
	return nil
}
