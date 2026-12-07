package cookiecloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ErrNotConfigured 表示 CookieCloud 开关打开但服务器地址 / KEY 没填。
// 文案直接给用户看：要么补全，要么关掉同步，别让它每天在日志里刷屏。
var ErrNotConfigured = errors.New("CookieCloud 未配置完整：请在设置里填写服务器地址和 KEY，或关闭同步")

// Configured 判断服务器地址与 KEY 是否都已填写（其余字段如密码由 FetchAll 再校验）。
func Configured(server, key string) bool {
	return strings.TrimSpace(server) != "" && strings.TrimSpace(key) != ""
}

// FetchAll 从 CookieCloud 服务器（自建或官方）拉取密文并解密，
// 返回「域名 -> Cookie 字符串」。server 形如 http://nas:35432/cc 或 https://movie-pilot.org/cookiecloud
func FetchAll(server, key, password string) (map[string]string, error) {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	key = strings.TrimSpace(key)
	if !Configured(server, key) {
		return nil, ErrNotConfigured
	}
	if password == "" {
		return nil, fmt.Errorf("解密秘钥为空")
	}

	client := &http.Client{Timeout: 20 * time.Second}
	url := server + "/get/" + key
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("连不上 CookieCloud 服务：%v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("服务返回 %d（KEY 可能不对）", resp.StatusCode)
	}

	var rec struct {
		Encrypted string `json:"encrypted"`
		Action    string `json:"action"`
	}
	if err := json.Unmarshal(body, &rec); err != nil || rec.Encrypted == "" {
		return nil, fmt.Errorf("返回内容里没有 encrypted 字段")
	}

	plain, err := Decrypt(key, password, rec.Encrypted)
	if err != nil {
		return nil, err
	}
	return cookieMap(plain), nil
}

// cookieMap 把解密后的明文整理成「域名 -> "k=v; k2=v2"」。
func cookieMap(plain map[string]any) map[string]string {
	data, _ := plain["cookie_data"].(map[string]any)
	if len(data) == 0 {
		data = plain // 0.1.5 之前的老格式
	}
	out := map[string]string{}
	for domain, raw := range data {
		list, ok := raw.([]any)
		if !ok {
			continue
		}
		var parts []string
		for _, it := range list {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			name, _ := m["name"].(string)
			value, _ := m["value"].(string)
			if name == "" {
				continue
			}
			parts = append(parts, name+"="+value)
		}
		if len(parts) > 0 {
			out[strings.ToLower(strings.TrimPrefix(domain, "."))] = strings.Join(parts, "; ")
		}
	}
	return out
}

// Match 从域名表里找 host 对应的 Cookie，取最长后缀匹配，避免拿错站的凭据。
func Match(cookies map[string]string, host string) string {
	host = strings.ToLower(strings.TrimPrefix(host, "."))
	best, val := "", ""
	for dom, ck := range cookies {
		d := strings.ToLower(strings.TrimPrefix(dom, "."))
		if host == d || strings.HasSuffix(host, "."+d) {
			if len(d) > len(best) {
				best, val = d, ck
			}
		}
	}
	return val
}

// InBlacklist 判断域名是否被用户排除，逗号分隔。
func InBlacklist(list, host string) bool {
	host = strings.ToLower(host)
	for _, item := range strings.Split(list, ",") {
		item = strings.ToLower(strings.TrimSpace(item))
		if item == "" {
			continue
		}
		if host == item || strings.HasSuffix(host, "."+item) {
			return true
		}
	}
	return false
}
