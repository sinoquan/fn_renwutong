package sites

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// demoCommunity 演示 Go 内核路径：复杂站点（多步登录、签名、验证码）
// 用 Go 实现，规则包覆盖不了的情况都走这里。
type demoCommunity struct {
	base   string
	client *netx.Client
}

func NewDemoCommunity(base string, c *netx.Client) Site {
	return &demoCommunity{base: base, client: c}
}

func (d *demoCommunity) Info() model.SiteInfo {
	return model.SiteInfo{
		ID:          "demo-community",
		Name:        "示例社区（Go 内核）",
		Aliases:     []string{"example", "shili", "社区演示"},
		Category:    model.CatCommunity,
		Icon:        "community",
		Summary:     "演示 Go 实现路径的示例站点",
		Description: "这个站点用 Go 代码实现，用来演示「复杂逻辑走 Go 内核」的路径：多步请求、签名、验证码等规则包表达不了的场景都放在这里。填写任意 Cookie 即可体验成功态；填 expired 体验凭据失效；重复执行体验「今日已签到」。",
		RiskLevel:   "none",
		Version:     "1.0.0",
		UpdatedAt:   mustDate("2026-11-20"),
		Kind:        "go",
		AllowedHosts: []string{"127.0.0.1"},
	}
}

func (d *demoCommunity) Fields() []model.FormField {
	return []model.FormField{{
		Key: "cookie", Label: "Cookie", Type: "password", Required: true,
		Placeholder: "粘贴浏览器里的整串 Cookie",
		Help:        "打开站点 → F12 → Network → 任意请求 → Request Headers → 复制 Cookie 整串。",
		Example:     "session=abc123; uid=1001",
	}}
}

func (d *demoCommunity) Run(ctx context.Context, p map[string]string) (model.RunResult, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", d.base+"/api/mock/checkin", strings.NewReader(""))
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "请求构造失败"}, nil
	}
	req.Header.Set("X-Site", "demo-community")
	req.Header.Set("Cookie", p["cookie"])
	resp, err := d.client.Do(req, d.Info().AllowedHosts, "")
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "网络请求失败：" + err.Error()}, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	body := string(b)
	switch {
	case strings.Contains(body, "请登录"):
		return model.RunResult{Status: model.StatusNotLogin, Message: "凭据已失效，请重新填写 Cookie", Detail: body}, nil
	case strings.Contains(body, "已签到"):
		return model.RunResult{Status: model.StatusAlready, Message: "今日已完成", Detail: body}, nil
	case strings.Contains(body, "签到成功"):
		return model.RunResult{Status: model.StatusSuccess, Message: "执行成功，获得 5 积分", Data: map[string]string{"points": "5"}, Detail: body}, nil
	}
	return model.RunResult{Status: model.StatusFailed, Message: "未匹配到预期结果", Detail: body}, nil
}

func mustDate(s string) (t time.Time) {
	t, _ = time.Parse("2006-01-02", s)
	return
}
