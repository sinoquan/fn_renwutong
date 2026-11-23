package importer

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"

	"renwutong/internal/sites"
)

// Result 导入结果。Credentials 只用于立即加密入库，不落明文文件。
type Result struct {
	Seeds       []sites.SiteSeed
	Credentials map[string]map[string]string
	Warnings    []string
}

type cookieItem struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	Value  string `json:"value"`
}

// apiEndpoints 已知的 API 型站点。端点未经验证时留空，站点会提示“需手动处理”。
var apiEndpoints = map[string][2]string{
	"mteam": {"https://api.m-team.io", "/api/member/profile"},
}

// ImportPTD 解析 PT-Depiler 备份包（cookies.json / metadata.json / userInfo.json）。
func ImportPTD(zipPath string) (*Result, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("打开备份包失败: %w", err)
	}
	defer zr.Close()

	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(rc, 20<<20))
		rc.Close()
		if err == nil {
			files[f.Name] = b
		}
	}
	if files["metadata.json"] == nil {
		return nil, fmt.Errorf("备份包缺少 metadata.json")
	}

	var meta struct {
		Sites       map[string]map[string]any `json:"sites"`
		SiteNameMap map[string]string         `json:"siteNameMap"`
	}
	if err := json.Unmarshal(files["metadata.json"], &meta); err != nil {
		return nil, fmt.Errorf("metadata.json 解析失败: %w", err)
	}

	cookies := map[string][]cookieItem{}
	if b := files["cookies.json"]; b != nil {
		_ = json.Unmarshal(b, &cookies)
	}

	uids := map[string]string{}
	if b := files["userInfo.json"]; b != nil {
		var ui map[string]map[string]struct {
			ID int `json:"id"`
		}
		if json.Unmarshal(b, &ui) == nil {
			for site, byDate := range ui {
				dates := make([]string, 0, len(byDate))
				for d := range byDate {
					dates = append(dates, d)
				}
				sort.Strings(dates)
				if len(dates) > 0 {
					if v := byDate[dates[len(dates)-1]]; v.ID > 0 {
						uids[site] = fmt.Sprint(v.ID)
					}
				}
			}
		}
	}

	res := &Result{Credentials: map[string]map[string]string{}}
	ids := make([]string, 0, len(meta.Sites))
	for id := range meta.Sites {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		cfg := meta.Sites[id]
		rawURL, _ := cfg["url"].(string)
		if rawURL == "" {
			res.Warnings = append(res.Warnings, id+": 缺少站点地址，已跳过")
			continue
		}
		name := meta.SiteNameMap[id]
		if name == "" {
			name = id
		}

		seed := sites.SiteSeed{
			ID: id, Name: name, URL: rawURL,
			AuthType: "cookie", Category: "pt", Kind: "nexus",
			Source: "ptd",
		}

		// 特殊凭据：token 优先（API 型站点通常没有登录 Cookie）
		if raw, ok := cfg["inputSetting"].(map[string]any); ok {
			if tk, ok := raw["token"].(string); ok && strings.TrimSpace(tk) != "" {
				seed.AuthType, seed.Kind = "token", "api"
				if ep, ok := apiEndpoints[id]; ok {
					seed.APIBase, seed.APIPath = ep[0], ep[1]
					seed.Note = "该站点使用 API 令牌访问；端点如失效需按站点最新文档调整。"
				} else {
					seed.Note = "该站点使用 API 令牌访问，端点尚未确认。"
				}
				res.Credentials[id] = map[string]string{"token": tk}
			}
		}

		// Cookie：能匹配到就用 Cookie，Cookie 比 passkey 更适合无人值守。
		cookieStr := matchCookie(cookies, rawURL)
		if seed.AuthType == "cookie" && cookieStr != "" {
			res.Credentials[id] = map[string]string{"cookie": cookieStr}
		}

		// Passkey 仅在拿不到 Cookie 时作为主要凭据
		if raw, ok := cfg["inputSetting"].(map[string]any); ok && seed.AuthType == "cookie" {
			if pk, ok := raw["passkey"].(string); ok && strings.TrimSpace(pk) != "" {
				if cookieStr == "" {
					seed.AuthType = "passkey"
					seed.Note = "该站点以 Passkey 作为主要凭据，备份里没有可用的登录 Cookie，需手动登录一次。"
					res.Credentials[id] = map[string]string{"passkey": pk}
				} else {
					seed.Note = "备份中同时存在 Passkey 与 Cookie，已优先使用 Cookie 以便自动保号。"
				}
			}
		}

		if seed.AuthType == "cookie" && cookieStr == "" {
			res.Warnings = append(res.Warnings, id+": 备份里没有匹配的 Cookie，需手动补填")
		}

		res.Seeds = append(res.Seeds, seed)
	}
	return res, nil
}

var skipCookie = map[string]bool{
	"_ga": true, "_gid": true, "_gcl_au": true, "_pk_id.2.0268": true,
	"__itrace_wid": true, "_ga_P7FXS6LFMX": true,
}

func matchCookie(all map[string][]cookieItem, rawURL string) string {
	host := strings.ToLower(hostOf(rawURL))
	if host == "" {
		return ""
	}
	var parts []string
	for domain, items := range all {
		d := strings.ToLower(strings.TrimPrefix(domain, "."))
		if host != d && !strings.HasSuffix(host, "."+d) && !strings.HasSuffix(d, "."+host) {
			continue
		}
		for _, it := range items {
			if it.Name == "" || skipCookie[it.Name] {
				continue
			}
			parts = append(parts, it.Name+"="+it.Value)
		}
	}
	return strings.Join(parts, "; ")
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
