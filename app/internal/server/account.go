package server

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"renwutong/internal/sites"
)

// 账号指纹的取字段顺序（PRD C4 定稿）：
// 稳定身份字段（username/uid/account/email）优先；只有一类都没有时，
// 才退化为凭据内容哈希（cookie/token/...）。
//
// 将来若要改回"凭据优先"，只需把 accountFingerprintGroups 里的两组对调，
// 不必改任何调用点。
var identityKeys = []string{"username", "uid", "account", "email", "user"}

// 凭据类字段：只有一类身份字段都没有时才退化为凭据内容哈希。
//
// 这里列的是"规则可能声明的字段名的全部别名"：
//   - cookie / cookies / cookie_str —— 同一样东西的三种历史写法，PT 系规则
//     声明的是 cookies，Discuz 系用的是 cookie_str（meta.go 已把它们都映射到中文标签）。
//     少列一个，AccountFingerprint 对该字段恒返回空串 → 唯一索引拦不住重复建任务。
//   - 顺序不影响结果（同组内是拼接后整体哈希），但为了老库指纹稳定，只追加不改名。
var credentialKeys = []string{"cookie", "cookies", "cookie_str", "token", "access_token", "passkey", "api_key", "session"}

var accountFingerprintGroups = [][]string{identityKeys, credentialKeys}

var multiSpaceRe = regexp.MustCompile(`\s+`)

// AccountFingerprint 从解密后的凭据派生账号指纹（16 hex）。
//
// 绝不使用 Task.name —— 用户改个名就能绕过唯一约束（C4⑤ 明确禁止）。
// 无凭据站点返回 ""（天然只允许一条任务），也不能退化成 name 的哈希。
func AccountFingerprint(fields map[string]string) string {
	for gi, group := range accountFingerprintGroups {
		lower := gi == 0 // 第一组是 identity，大小写不敏感
		parts := make([]string, 0, len(group))
		for _, k := range group {
			if v := strings.TrimSpace(fields[k]); v != "" {
				parts = append(parts, k+"="+normalizeForFP(v, lower))
			}
		}
		if len(parts) > 0 {
			sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
			return hex.EncodeToString(sum[:8]) // 8 字节 = 16 hex
		}
	}
	return ""
}

// normalizeForFP 去掉对稳定性无意义的抖动：全角空格、首尾空白、
// cookie 末尾的分号、连续空白；identity 类再统一小写。
// 不裁剪内容本身 —— 凭据内容的任何一个字符都可能是有意义的。
func normalizeForFP(v string, lower bool) string {
	v = strings.ReplaceAll(v, "\u3000", " ")
	v = strings.TrimSpace(v)
	if !lower {
		// cookie 一类：末尾分号是手工复制时常见的噪声，去掉不影响语义
		v = strings.TrimSpace(strings.TrimRight(v, ";"))
	}
	v = multiSpaceRe.ReplaceAllString(v, " ")
	if lower {
		v = strings.ToLower(v)
	}
	return v
}

// siteFingerprint 是"账本身份"的唯一算法入口：**先按站点规则声明的字段收窄，
// 再算 AccountFingerprint**。
//
// 为什么必须收窄：规则改过字段名的任务（`cookie` → `cookies` 就是现成的例子）
// 库里会残留已经不再声明的老字段密文。这些字段永远渲染不进请求，却会参与
// AccountFingerprint，于是"同一个账号"在两条路径上算出不同指纹：
//   - 建任务只拿到本次表单的字段（只有 cookies）；
//   - 改凭据拿到的是"库里全部字段 + 本次表单"（cookie + cookies）。
//
// 两边指纹不等 → CountTaskBinding 判不出重复 → 同一账号能重复建同类型任务
// （PRD C4②）。收窄到声明字段后，两条路径拿到的是同一组值。
//
// declared 为空表示站点没有声明任何字段（无凭据站点），此时**原样返回**：
// 收窄成空 map 会让这类站点的指纹全变成 ""，等于把查重关掉。
func siteFingerprint(site sites.Site, fields map[string]string) string {
	if site == nil {
		return AccountFingerprint(fields)
	}
	declared := site.Fields()
	if len(declared) == 0 {
		return AccountFingerprint(fields)
	}
	narrowed := make(map[string]string, len(declared))
	for _, f := range declared {
		if v, ok := fields[f.Key]; ok {
			narrowed[f.Key] = v
		}
	}
	return AccountFingerprint(narrowed)
}
