package sites

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// allowedFor 由站点地址推导出站白名单：主机 + 主域（覆盖 www / 镜像子域）。
func allowedFor(raw string) []string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	out := []string{host}
	base := host
	if strings.HasPrefix(base, "www.") {
		base = base[4:]
	}
	if base != host {
		out = append(out, base)
	}
	parts := strings.Split(base, ".")
	if len(parts) >= 2 {
		root := strings.Join(parts[len(parts)-2:], ".")
		if root != base {
			out = append(out, root)
		}
	}
	return out
}

// NexusSite 覆盖 NexusPHP 系站点（本机导入的 39 个 PT 站大多属于此类）。
// 保号动作 = 带登录态访问一次站点首页；同时尽量抓取魔力值，便于展示。
type NexusSite struct {
	seed   SiteSeed
	client *netx.Client
}

func NewNexusSite(seed SiteSeed, c *netx.Client) *NexusSite { return &NexusSite{seed: seed, client: c} }

func (n *NexusSite) Info() model.SiteInfo { return n.seed.Info() }

func (n *NexusSite) Fields() []model.FormField {
	if n.seed.AuthType == "passkey" {
		return []model.FormField{{
			Key: "passkey", Label: "Passkey", Type: "password", Required: true,
			Help: "在站点「控制面板 → 安全设定」里查看。该站点保号依赖 Passkey，目前只能手动登录，自动执行会提示需人工处理。",
		}}
	}
	return []model.FormField{{
		Key: "cookie", Label: "Cookie", Type: "password", Required: true,
		Placeholder: "从浏览器复制的整串 Cookie",
		Help:        "登录站点 → F12 → Network → 任意请求 → 复制 Request Headers 里的 Cookie。NexusPHP 站点通常是 c_secure_uid + c_secure_pass。",
		Example:     "c_secure_uid=xxxx; c_secure_pass=xxxx; c_secure_ssl=1",
	}}
}

// Warmup 打开站点首页，拿一份正常会话，模拟真人进来先逛一下。
func (n *NexusSite) Warmup(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, "GET", n.seed.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", netx.PickUA())
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	resp, err := n.client.Do(req, allowedFor(n.seed.URL), n.seed.Proxy)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return nil
}

func (n *NexusSite) Run(ctx context.Context, p map[string]string) (model.RunResult, error) {
	if n.seed.AuthType == "passkey" {
		return model.RunResult{
			Status:  model.StatusManual,
			Message: "该站点保号依赖 Passkey，暂不支持自动执行，请手动登录一次",
		}, nil
	}
	cookie := strings.TrimSpace(p["cookie"])
	if cookie == "" {
		return model.RunResult{Status: model.StatusNotLogin, Message: "未填写 Cookie"}, nil
	}

	target := strings.TrimRight(n.seed.URL, "/") + "/index.php"
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "请求构造失败"}, nil
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("User-Agent", netx.PickUA())
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := n.client.Do(req, allowedFor(n.seed.URL), n.seed.Proxy)
	if err != nil {
		msg := clip(err.Error(), 160)
		if strings.Contains(msg, "timeout") || strings.Contains(msg, "Timeout") || strings.Contains(msg, "context deadline") {
			msg = "连接超时：站点可能不可达，检查网络或代理设置"
		}
		return model.RunResult{Status: model.StatusFailed, Message: "网络请求失败：" + msg}, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	body := string(b)

	// 站点侧的特殊状态先分类，避免一律报“失败”让用户去反复重填凭据。
	switch resp.StatusCode {
	case 401, 403:
		return model.RunResult{
			Status:  model.StatusManual,
			Message: fmt.Sprintf("站点拒绝了请求（HTTP %d），通常开启了访问防护，需要浏览器环境或代理", resp.StatusCode),
			Detail:  clip(body, 256),
		}, nil
	case 429:
		return model.RunResult{Status: model.StatusFailed, Message: "触发站点限流（HTTP 429），建议稍后重试", Detail: clip(body, 256)}, nil
	case 520, 521, 522, 523, 524:
		return model.RunResult{Status: model.StatusFailed, Message: fmt.Sprintf("站点源站异常（HTTP %d），不是你的凭据问题", resp.StatusCode), Detail: clip(body, 256)}, nil
	}

	status := judgeNexus(body)
	res := model.RunResult{Status: status, Detail: clip(body, 512)}
	switch status {
	case model.StatusNotLogin:
		res.Message = "登录态已失效，请重新复制 Cookie"
	case model.StatusSuccess:
		res.Message = "保号访问成功"
		if bonus := extractBonus(body); bonus != "" {
			res.Message += " · 魔力值 " + bonus
			res.Data = map[string]string{"bonus": bonus}
		}
	case model.StatusManual:
		res.Message = "该站点为前后端分离站点，首页不含登录态信息，需要单独适配数据接口"
	case model.StatusFailed:
		res.Message = fmt.Sprintf("站点返回结构未识别（HTTP %d），可能改版或需要验证", resp.StatusCode)
	}
	return res, nil
}

func judgeNexus(body string) string {
	low := strings.ToLower(body)
	// 先判未登录：出现登录表单且没有登出入口，基本就是掉登录态了。
	if (strings.Contains(low, "login.php") || strings.Contains(body, "登录")) && !strings.Contains(low, "logout.php") {
		return model.StatusNotLogin
	}
	if strings.Contains(low, "logout.php") || strings.Contains(body, "退出") ||
		strings.Contains(body, "魔力值") || strings.Contains(low, "bonus") {
		return model.StatusSuccess
	}
	// 前后端分离（PeerGo / React / Vue 壳）：HTML 里没有登录态信息，
	// 不能判成“失败”，否则用户会以为凭据失效而去反复重填。
	if strings.Contains(low, "modulepreload") || strings.Contains(low, `id="root"`) ||
		strings.Contains(low, `id="app"`) || strings.Contains(low, "__next_data__") {
		return model.StatusManual
	}
	return model.StatusFailed
}

var bonusRe = regexp.MustCompile(`(?:魔力值|积分|Bonus|bonus)[^0-9]{0,16}([0-9][0-9,\.]*)`)

func extractBonus(body string) string {
	m := bonusRe.FindStringSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimRight(m[1], ".,")
}

func clip(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// APISite 用于只提供 API 令牌的站点（如 M-Team）。
type APISite struct {
	seed   SiteSeed
	client *netx.Client
}

func NewAPISite(seed SiteSeed, c *netx.Client) *APISite { return &APISite{seed: seed, client: c} }

func (a *APISite) Info() model.SiteInfo { return a.seed.Info() }

func (a *APISite) Fields() []model.FormField {
	return []model.FormField{{
		Key: "token", Label: "API 令牌", Type: "password", Required: true,
		Help: "在站点「控制面板 → 实验室 / 存取令牌」里生成，通常是一串 UUID。",
	}}
}

func (a *APISite) Run(ctx context.Context, p map[string]string) (model.RunResult, error) {
	token := strings.TrimSpace(p["token"])
	if token == "" {
		return model.RunResult{Status: model.StatusNotLogin, Message: "未填写 API 令牌"}, nil
	}
	if a.seed.APIBase == "" || a.seed.APIPath == "" {
		return model.RunResult{Status: model.StatusManual, Message: "该站点 API 端点尚未确认，请先手动登录一次"}, nil
	}
	target := strings.TrimRight(a.seed.APIBase, "/") + a.seed.APIPath
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "请求构造失败"}, nil
	}
	req.Header.Set("x-api-key", token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", netx.PickUA())

	resp, err := a.client.Do(req, []string{strings.TrimPrefix(strings.TrimPrefix(a.seed.APIBase, "https://"), "http://")}, a.seed.Proxy)
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "API 请求失败：" + clip(err.Error(), 100)}, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	detail := clip(string(b), 512)
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return model.RunResult{Status: model.StatusNotLogin, Message: "API 令牌无效或已过期", Detail: detail}, nil
	case resp.StatusCode == 200:
		return model.RunResult{Status: model.StatusSuccess, Message: "API 连接正常", Detail: detail}, nil
	default:
		return model.RunResult{Status: model.StatusFailed, Message: fmt.Sprintf("API 返回 HTTP %d", resp.StatusCode), Detail: detail}, nil
	}
}
