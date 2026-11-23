package cookiecloud

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CookieCloud 的加密在浏览器端完成，格式与 CryptoJS/OpenSSL 兼容：
//   Base64("Salted__" + salt[8] + AES-256-CBC(明文))
//   key/iv 由 EVP_BytesToKey(MD5) 从 md5(uuid+"-"+password)[:16] 派生
// 这里按同样规则解密，取出 cookie_data，让任务能直接用最新 cookie。

func evpBytesToKey(password, salt []byte, keyLen, ivLen int) ([]byte, []byte) {
	var d, prev []byte
	for len(d) < keyLen+ivLen {
		h := md5.New()
		h.Write(prev)
		h.Write(password)
		h.Write(salt)
		prev = h.Sum(nil)
		d = append(d, prev...)
	}
	return d[:keyLen], d[keyLen : keyLen+ivLen]
}

// Decrypt 解出明文 JSON：{cookie_data:{域名:[{name,value},...]}, local_storage_data:{...}}
func Decrypt(uuid, password, encrypted string) (map[string]any, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encrypted))
	if err != nil {
		return nil, fmt.Errorf("密文不是合法 base64")
	}
	if len(raw) < 32 || string(raw[:8]) != "Salted__" {
		return nil, fmt.Errorf("密文格式不认识（缺少 Salted__ 头）")
	}
	salt := raw[8:16]
	body := raw[16:]

	sum := md5.Sum([]byte(uuid + "-" + password))
	key, iv := evpBytesToKey([]byte(hexString(sum[:])), salt, 32, 16)
	// CryptoJS 用的是 md5 的十六进制字符串前 16 位作为口令
	key, iv = evpBytesToKey([]byte(hexString(sum[:])[:16]), salt, 32, 16)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(body)%aes.BlockSize != 0 || len(body) == 0 {
		return nil, fmt.Errorf("密文长度异常")
	}
	out := make([]byte, len(body))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, body)
	// 去掉 PKCS7 填充
	if n := int(out[len(out)-1]); n > 0 && n <= aes.BlockSize && n <= len(out) {
		out = out[:len(out)-n]
	}
	var v map[string]any
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("解密后不是合法 JSON，可能密码不对")
	}
	return v, nil
}

func hexString(b []byte) string {
	const hexdigits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = hexdigits[v>>4]
		out[i*2+1] = hexdigits[v&0x0f]
	}
	return string(out)
}

// CookieFor 从本地已同步的密文里取出某个域名的 Cookie 字符串。
// 没同步过、域名不匹配、密码不对，都返回空串（调用方自行兜底）。
func CookieFor(dataDir, uuid, password, host string) string {
	b, err := os.ReadFile(filepath.Join(dataDir, "cookiecloud", uuid+".json"))
	if err != nil {
		return ""
	}
	var rec blob
	if json.Unmarshal(b, &rec) != nil || rec.Encrypted == "" {
		return ""
	}
	plain, err := Decrypt(uuid, password, rec.Encrypted)
	if err != nil {
		return ""
	}
	data, _ := plain["cookie_data"].(map[string]any)
	if len(data) == 0 {
		// 老版本格式：明文本身就是 {域名: [cookie]}
		data = plain
	}
	host = strings.ToLower(strings.TrimPrefix(host, "."))
	best := ""
	for domain := range data {
		dom := strings.ToLower(strings.TrimPrefix(domain, "."))
		if host == dom || strings.HasSuffix(host, "."+dom) {
			if len(dom) > len(best) {
				best = dom
			}
		}
	}
	if best == "" {
		return ""
	}
	list, _ := data[best].([]any)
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
	return strings.Join(parts, "; ")
}
