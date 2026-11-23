// Package notify 负责把「任务出事」这件事推给人的手机。
//
// 设计取舍（每一条都是为了让通知**能用**而不是**能用得上瘾**）：
//   - 默认什么都不推：必须用户自己加渠道并勾选事件，避免装完就被打扰；
//   - 同一任务的同一类事件在 6 小时内只推一次：任务每个时间窗都可能失败一次，
//     一天推十遍同样的"凭据失效"，用户第一件事就是关掉通知；
//   - 每小时总量限流：站点批量改版时一次失败几十条，限流比逐条推有用；
//   - 静默时段：默认 23:00-07:00 不推（日报除外），半夜手机响一次用户就会删掉这个功能；
//   - 内容分两档：简短只给一行结论，标准带站点/任务/原因，日报永远单独一套格式。
package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 事件类型。和 UI 上的勾选项一一对应。
const (
	EventFailed    = "failed"    // 任务执行失败（网络/站点异常）
	EventNotLogin  = "notlogin"  // 凭据失效，必须人工重填
	EventManual    = "manual"    // 需要人工（滑块/验证码/CF）
	EventCred      = "cred"      // 凭据解不开
	EventRecovered = "recovered" // 从失败恢复成功
	EventDigest    = "digest"    // 每日汇总
)

// EventLabel 用于消息标题与 UI。
var EventLabel = map[string]string{
	EventFailed:    "执行失败",
	EventNotLogin:  "凭据失效",
	EventManual:    "需要人工处理",
	EventCred:      "凭据无法解开",
	EventRecovered: "已恢复正常",
	EventDigest:    "每日汇总",
}

// Channel 一个通知渠道实例。同一类型可以加多个（比如两个企业微信群）。
type Channel struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	Name      string            `json:"name"`
	Enabled   bool              `json:"enabled"`
	Config    map[string]string `json:"config"`
	Events    []string          `json:"events"`
	Verbosity string            `json:"verbosity"` // brief | standard
}

// Settings 全局通知开关。
type Settings struct {
	QuietStart   string `json:"quietStart"`
	QuietEnd     string `json:"quietEnd"`
	DailyEnabled bool   `json:"dailyEnabled"`
	DailyTime    string `json:"dailyTime"`
	MaxPerHour   int    `json:"maxPerHour"`
}

// DefaultSettings 默认值：不推日报、静默 23-7、每小时 20 条。
func DefaultSettings() Settings {
	return Settings{QuietStart: "23:00", QuietEnd: "07:00", DailyTime: "09:00", MaxPerHour: 20}
}

// Message 一条待发送的消息，已按渠道格式无关的方式描述内容。
type Message struct {
	Event string   `json:"event"`
	Title string   `json:"title"`
	Brief string   `json:"brief"`  // 一行结论
	Lines []string `json:"lines"`  // 标准档：逐条明细
}

// Body 按渠道的详略档位组装正文。
func (m Message) Body(verbosity string) string {
	if verbosity == "brief" || len(m.Lines) == 0 {
		return m.Brief
	}
	return m.Brief + "\n\n" + strings.Join(m.Lines, "\n")
}

// ---------------------------------------------------------------------------
// 发送器
// ---------------------------------------------------------------------------

// Send 把一条消息发到某个渠道。任何网络错误都原样返回，由调用方记日志。
func Send(ctx context.Context, ch Channel, msg Message) error {
	text := msg.Body(ch.Verbosity)
	switch ch.Type {
	case "wecom":
		key := firstNonEmpty(ch.Config["webhook"], ch.Config["key"])
		if key == "" {
			return fmt.Errorf("缺少 Webhook Key")
		}
		if !strings.HasPrefix(key, "http") {
			key = "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + url.QueryEscape(key)
		}
		return postJSON(ctx, key, map[string]any{
			"msgtype":  "markdown",
			"markdown": map[string]string{"content": "**" + msg.Title + "**\n" + text},
		})

	case "dingtalk":
		token := ch.Config["token"]
		if token == "" {
			return fmt.Errorf("缺少 access_token")
		}
		return postJSON(ctx, "https://oapi.dingtalk.com/robot/send?access_token="+url.QueryEscape(token),
			map[string]any{
				"msgtype":  "markdown",
				"markdown": map[string]string{"title": msg.Title, "text": "### " + msg.Title + "\n\n" + text},
			})

	case "feishu":
		token := ch.Config["token"]
		if token == "" {
			return fmt.Errorf("缺少 Webhook 地址里的 token")
		}
		if strings.HasPrefix(token, "http") {
			return postJSON(ctx, token, map[string]any{
				"msg_type": "text", "content": map[string]string{"text": msg.Title + "\n" + text}})
		}
		return postJSON(ctx, "https://open.feishu.cn/open-apis/bot/v2/hook/"+token,
			map[string]any{"msg_type": "text", "content": map[string]string{"text": msg.Title + "\n" + text}})

	case "telegram":
		token, chat := ch.Config["token"], ch.Config["chat_id"]
		if token == "" || chat == "" {
			return fmt.Errorf("缺少 token 或 chat_id")
		}
		return postJSON(ctx, "https://api.telegram.org/bot"+token+"/sendMessage", map[string]any{
			"chat_id": chat, "text": "<b>" + escapeHTML(msg.Title) + "</b>\n" + escapeHTML(text),
			"parse_mode": "HTML", "disable_web_page_preview": true,
		})

	case "bark":
		key := ch.Config["key"]
		if key == "" {
			return fmt.Errorf("缺少 Device Key")
		}
		server := firstNonEmpty(ch.Config["server"], "https://api.day.app")
		u := strings.TrimRight(server, "/") + "/" + url.PathEscape(key) + "/" +
			url.PathEscape(msg.Title) + "/" + url.PathEscape(text)
		return doReq(ctx, "GET", u, nil, "")

	case "serverchan":
		sk := ch.Config["sendkey"]
		if sk == "" {
			return fmt.Errorf("缺少 SendKey")
		}
		return postForm(ctx, "https://sctapi.ftqq.com/"+sk+".send", map[string]string{
			"title": msg.Title, "desp": text})

	case "webhook":
		u := ch.Config["url"]
		if u == "" {
			return fmt.Errorf("缺少地址")
		}
		return postJSON(ctx, u, map[string]any{
			"app": "renwutong", "event": msg.Event, "title": msg.Title,
			"text": text, "time": time.Now().Format("2006-01-02 15:04:05"),
		})

	case "smtp":
		return sendMail(ch.Config, msg.Title, text)
	}
	return fmt.Errorf("不支持的通知类型：%s", ch.Type)
}

func sendMail(c map[string]string, subject, body string) error {
	host, port := c["host"], firstNonEmpty(c["port"], "465")
	from, to := c["from"], c["to"]
	if host == "" || from == "" || to == "" {
		return fmt.Errorf("缺少 SMTP 服务器 / 发件人 / 收件人")
	}
	auth := smtp.PlainAuth("", from, c["pass"], host)
	msg := []byte("From: " + from + "\r\nTo: " + to + "\r\nSubject: " + mimeHeader(subject) +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n" + body)

	addr := net.JoinHostPort(host, port)
	// 465 是隐式 TLS；587/25 走 STARTTLS，交给 smtp.SendMail。
	if port == "465" {
		conn, err := tlsDial(addr)
		if err != nil {
			return err
		}
		cl, err := smtp.NewClient(conn, host)
		if err != nil {
			return err
		}
		defer cl.Close()
		if err := cl.Auth(auth); err != nil {
			return err
		}
		if err := cl.Mail(from); err != nil {
			return err
		}
		if err := cl.Rcpt(to); err != nil {
			return err
		}
		w, err := cl.Data()
		if err != nil {
			return err
		}
		if _, err := w.Write(msg); err != nil {
			return err
		}
		_ = w.Close()
		return cl.Quit()
	}
	return smtp.SendMail(addr, auth, from, []string{to}, msg)
}

func mimeHeader(s string) string {
	// 简单做 RFC2047 编码，避免中文主题在部分客户端乱码
	return "=?UTF-8?B?" + b64(s) + "?="
}

func b64(s string) string {
	const table = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var b strings.Builder
	data := []byte(s)
	for i := 0; i < len(data); i += 3 {
		var n uint32
		k := 0
		for j := 0; j < 3; j++ {
			n <<= 8
			if i+j < len(data) {
				n |= uint32(data[i+j])
				k++
			}
		}
		for j := 0; j < 4; j++ {
			if j <= k {
				b.WriteByte(table[(n>>uint(18-6*j))&0x3F])
			} else {
				b.WriteByte('=')
			}
		}
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// HTTP 小工具
// ---------------------------------------------------------------------------

var httpClient = &http.Client{Timeout: 15 * time.Second}

func postJSON(ctx context.Context, u string, body any) error {
	b, _ := json.Marshal(body)
	return doReq(ctx, "POST", u, b, "application/json")
}

func postForm(ctx context.Context, u string, form map[string]string) error {
	v := url.Values{}
	for k, s := range form {
		v.Set(k, s)
	}
	return doReq(ctx, "POST", u, []byte(v.Encode()), "application/x-www-form-urlencoded")
}

func doReq(ctx context.Context, method, u string, body []byte, ctype string) error {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, r)
	if err != nil {
		return err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d：%s", resp.StatusCode, strings.TrimSpace(string(got)))
	}
	// 企业微信/钉钉/飞书都返回 200 + 业务错误码，必须看 body
	low := strings.ToLower(string(got))
	for _, bad := range []string{`"errcode":4`, `"errcode":8`, `"errcode":9`, `"errcode":6`, `"code":10`} {
		if strings.Contains(strings.ReplaceAll(low, " ", ""), bad) {
			return fmt.Errorf("接口返回错误：%s", strings.TrimSpace(string(got))[:200])
		}
	}
	return nil
}

func escapeHTML(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// tlsDial 用于 465 端口的隐式 TLS 连接（smtp.SendMail 不支持隐式 TLS）。
func tlsDial(addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 12 * time.Second}
	return tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: strings.Split(addr, ":")[0]})
}

// ---------------------------------------------------------------------------
// 简单并发闸门：批量推送时不要一次打满 20 个请求
// ---------------------------------------------------------------------------

// SendAll 并发发送，最多 4 个并发，返回失败明细。
func SendAll(ctx context.Context, chs []Channel, msg Message) map[string]string {
	fails := map[string]string{}
	var mu sync.Mutex
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, ch := range chs {
		wg.Add(1)
		go func(ch Channel) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			c, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			if err := Send(c, ch, msg); err != nil {
				mu.Lock()
				fails[ch.ID] = err.Error()
				mu.Unlock()
			}
		}(ch)
	}
	wg.Wait()
	return fails
}

// InQuietHours 判断现在是否处于静默时段。支持跨零点（23:00-07:00）。
func InQuietHours(start, end string, now time.Time) bool {
	s, e := parseHM(start), parseHM(end)
	if s < 0 || e < 0 || s == e {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if s < e {
		return cur >= s && cur < e
	}
	return cur >= s || cur < e
}

func parseHM(s string) int {
	p := strings.Split(strings.TrimSpace(s), ":")
	if len(p) != 2 {
		return -1
	}
	h, err1 := strconv.Atoi(p[0])
	m, err2 := strconv.Atoi(p[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return -1
	}
	return h*60 + m
}
