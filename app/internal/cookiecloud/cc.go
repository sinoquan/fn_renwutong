package cookiecloud

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// CookieCloud 兼容服务端。
//
// 浏览器扩展在本地把 cookie 加密后上传，服务端只做「按 uuid 存一段密文」，
// 不解密、看不到明文，所以这里用文件存就够，不需要数据库。
// 协议与 easychen/CookieCloud 保持一致：POST /update、GET|POST /get/{uuid}。
type Server struct {
	dir string
	mu  sync.RWMutex
}

type blob struct {
	UUID       string `json:"uuid"`
	Encrypted  string `json:"encrypted"`
	CryptoType string `json:"crypto_type,omitempty"`
	UpdatedAt  int64  `json:"updated_at,omitempty"`
}

var uuidRe = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)

func New(dir string) *Server {
	_ = os.MkdirAll(dir, 0o700)
	return &Server{dir: dir}
}

func (s *Server) path(uuid string) string {
	return filepath.Join(s.dir, uuid+".json")
}

func cors(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET,POST,OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type,Authorization")
	h.Set("Access-Control-Max-Age", "86400")
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cors(w)
	if r.Method == "OPTIONS" {
		w.WriteHeader(204)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/cc")
	switch {
	case path == "" || path == "/":
		s.status(w, r)
	case path == "/update":
		s.update(w, r)
	case strings.HasPrefix(path, "/get/"):
		s.get(w, r, strings.TrimPrefix(path, "/get/"))
	default:
		writeJSON(w, 404, map[string]any{"error": "not found"})
	}
}

// update 接收扩展上传的密文。
func (s *Server) update(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeJSON(w, 405, map[string]any{"error": "method not allowed"})
		return
	}
	var b blob
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "read body failed"})
		return
	}
	// 扩展可能发 JSON，也可能发表单，两种都接
	if json.Unmarshal(body, &b) != nil {
		if err := r.ParseForm(); err != nil {
			writeJSON(w, 400, map[string]any{"error": "bad request"})
			return
		}
		b.UUID = r.FormValue("uuid")
		b.Encrypted = r.FormValue("encrypted")
		b.CryptoType = r.FormValue("crypto_type")
	}
	if b.UUID == "" || !uuidRe.MatchString(b.UUID) {
		writeJSON(w, 400, map[string]any{"error": "invalid uuid"})
		return
	}
	if b.Encrypted == "" {
		writeJSON(w, 400, map[string]any{"error": "encrypted is empty"})
		return
	}
	b.UpdatedAt = time.Now().Unix()

	data, _ := json.Marshal(b)
	s.mu.Lock()
	err = os.WriteFile(s.path(b.UUID), data, 0o600)
	s.mu.Unlock()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "save failed"})
		return
	}
	writeJSON(w, 200, map[string]any{"action": "done", "uuid": b.UUID})
}

// get 返回密文。注意：这里不解密，解密在客户端完成。
func (s *Server) get(w http.ResponseWriter, r *http.Request, uuid string) {
	if !uuidRe.MatchString(uuid) {
		writeJSON(w, 400, map[string]any{"error": "invalid uuid"})
		return
	}
	s.mu.RLock()
	data, err := os.ReadFile(s.path(uuid))
	s.mu.RUnlock()
	if err != nil {
		writeJSON(w, 404, map[string]any{"action": "error", "error": "not found"})
		return
	}
	var b blob
	if json.Unmarshal(data, &b) != nil {
		writeJSON(w, 500, map[string]any{"error": "corrupted"})
		return
	}
	// 带 password 参数时按官方行为也不在服务端解密，原样返回密文
	writeJSON(w, 200, map[string]any{
		"action": "done", "uuid": b.UUID, "encrypted": b.Encrypted,
		"crypto_type": b.CryptoType, "updated_at": b.UpdatedAt,
	})
}

// status 是一个给人看的页面，方便用户确认服务活着、已经同步了几个客户端。
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	entries, _ := os.ReadDir(s.dir)
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			n++
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>CookieCloud</title>
<style>body{font-family:-apple-system,"Microsoft YaHei",sans-serif;max-width:620px;margin:60px auto;padding:0 20px;color:#1f2329;line-height:1.8}
h1{font-size:18px;margin-bottom:6px}code{background:#f2f4f6;padding:2px 6px;border-radius:4px;font-size:13px}
.ok{color:#12b76a;font-weight:600}.muted{color:#878e98;font-size:13px}</style>
<h1>CookieCloud 服务运行中</h1>
<p class="ok">● 已接收 ` + itoa(n) + ` 个客户端的数据</p>
<p class="muted">服务只保存浏览器加密后的密文，无法解开，也看不到你的 Cookie 内容。</p>
<p>在浏览器扩展里把服务器地址填成：<br><code>` + htmlEscape(guessBase(r)) + `</code></p>
<p class="muted">扩展地址：https://github.com/easychen/CookieCloud/releases</p>`)
}

func guessBase(r *http.Request) string {
	host := r.Host
	return "http://" + host + "/cc"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
