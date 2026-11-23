package sites

import (
	"encoding/json"
	"os"
	"sync"
)

// SiteMeta 是运行时抓取的站点画像：真实标题、简介、分类、图标。
// 站点定义（yaml）只描述"怎么执行任务"，这里描述"这是个什么站"。
type SiteMeta struct {
	Host     string `json:"host"`
	Title    string `json:"title"`
	Desc     string `json:"desc"`
	Category string `json:"category"`
	Icon     string `json:"icon"`
	Base     string `json:"base"`
}

var (
	metaOnce sync.Once
	metaMap  map[string]SiteMeta
)

// LoadSiteMeta 读取抓取结果，缺失时返回空表（不影响启动）。
func LoadSiteMeta(path string) map[string]SiteMeta {
	metaOnce.Do(func() {
		metaMap = map[string]SiteMeta{}
		b, err := os.ReadFile(path)
		if err != nil {
			return
		}
		_ = json.Unmarshal(b, &metaMap)
	})
	return metaMap
}

// LookupMeta 取站点画像。
func LookupMeta(id string) (SiteMeta, bool) {
	if metaMap == nil {
		return SiteMeta{}, false
	}
	m, ok := metaMap[id]
	return m, ok
}

// fieldLabels 把模板里的英文变量名翻成人话。
// 这些变量名来自 HAR 抓包，用户不可能知道 "uba" 是什么。
var fieldLabels = map[string][2]string{
	"cookie":    {"Cookie", "登录站点后，按 F12 → Network → 随便点一个请求 → 复制 Request Headers 里的 Cookie 整串"},
	"cookies":   {"Cookie", "登录站点后，按 F12 → Network → 复制 Request Headers 里的 Cookie 整串"},
	"cookie_str": {"Cookie", "登录站点后按 F12 复制 Cookie 整串"},
	"token":     {"接口令牌", "站点个人设置里的 API Token / 密钥"},
	"passkey":   {"Passkey", "站点个人设置里的 Passkey（一串十六进制）"},
	"username":  {"账号", "登录站点用的用户名或邮箱"},
	"user":      {"账号", "登录站点用的用户名或邮箱"},
	"email":     {"邮箱", "登录站点用的邮箱"},
	"password":  {"密码", "登录站点用的密码"},
	"pass":      {"密码", "登录站点用的密码"},
	"pwd":       {"密码", "登录站点用的密码"},
	"domain":    {"站点域名", "例如 example.com，不带 https://"},
	"ua":        {"浏览器标识", "一般不用改，留空使用默认浏览器标识"},
	"useragent": {"浏览器标识", "一般不用改，留空使用默认浏览器标识"},
	"id":        {"用户 ID", "站点个人资料页地址里的数字 id"},
	"uid":       {"用户 ID", "站点个人资料页地址里的数字 id"},
	"sign":      {"签名参数", "站点页面里的签名串，通常会自动获取，留空即可"},
	"key":       {"密钥", "站点提供的接口密钥"},
	"client_id": {"客户端 ID", "第三方应用授权时提供的 Client ID"},
	"secret":    {"客户端密钥", "第三方应用授权时提供的 Secret"},
}

// FieldLabel 返回中文标签与帮助文案，未收录的变量原样返回并给出通用提示。
func FieldLabel(key string) (string, string) {
	if v, ok := fieldLabels[lower(key)]; ok {
		return v[0], v[1]
	}
	return key, "该参数来自站点抓包，按站点要求填写；不确定可留空先试跑一次"
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 32
		}
	}
	return string(b)
}
