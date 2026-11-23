package sites

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"renwutong/internal/model"
)

// SiteSeed 是运行时站点定义，落 data/sites.json（**不含任何凭据**）。
// 凭据走任务字段、加密存储，与站点定义分离。
type SiteSeed struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	AuthType string `json:"authType"` // cookie | token | passkey | none
	Category string `json:"category"`
	UID      string `json:"uid,omitempty"`
	Kind     string `json:"kind"` // nexus | api
	APIBase  string `json:"apiBase,omitempty"`
	APIPath  string `json:"apiPath,omitempty"`
	Proxy    string `json:"proxy,omitempty"` // 站点级代理覆盖，空则用全局
	Note     string `json:"note,omitempty"`
	Source   string `json:"source,omitempty"`
}

func LoadSeeds(path string) ([]SiteSeed, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []SiteSeed
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func SaveSeeds(path string, seeds []SiteSeed) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(seeds, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func (s SiteSeed) Info() model.SiteInfo {
	cat := model.Category(s.Category)
	if cat == "" {
		cat = model.CatPT
	}
	kind := s.Kind
	if kind == "" {
		kind = "nexus"
	}
	desc := "PT 站保号：每天用登录态访问一次站点，维持账号活跃。"
	if s.Note != "" {
		desc += "\n\n" + s.Note
	}
	// 注意：账号 ID / 用户名属于使用者隐私，绝不能出现在界面描述里。
	// 站点定义只描述“怎么执行任务”，不描述“是谁的账号”。
	desc += "\n\n认证方式：" + authLabel(s.AuthType) + "。"
	vs, vn := ResolveVerify(s.ID, CapKeepalive)
	return model.SiteInfo{
		ID: s.ID, Name: s.Name, URL: s.URL, Aliases: []string{s.ID},
		Category: cat, Icon: "pt",
		Capability: CapKeepalive, VerifyStatus: vs, VerifyNote: vn,
		Summary:     "PT 保号 · 每日常规访问",
		Description: desc,
		RiskLevel:   "high",
		RiskNote:    "PT 站对异常请求敏感，短时间高频访问或 IP 变动可能导致账号受限。默认每天只访问一次，并随机错开时间。",
		Version:     "1.0.0",
		UpdatedAt:   time.Now(),
		Kind:        kind,
		AllowedHosts: allowedFor(s.URL),
	}
}

func authLabel(t string) string {
	switch t {
	case "cookie":
		return "Cookie"
	case "token":
		return "API 令牌"
	case "passkey":
		return "Passkey"
	default:
		return "未配置"
	}
}
