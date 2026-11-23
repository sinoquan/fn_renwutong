package server

import (
	"encoding/json"
	"net/http"

	"renwutong/internal/notify"
)

// channelMeta 是给前端渲染配置表单用的静态描述。
// 放在后端而不是前端硬编码：新增一个渠道只改这里，前端自动多一张卡片。
type channelMeta struct {
	Type     string        `json:"type"`
	Label    string        `json:"label"`
	Hint     string        `json:"hint"`     // 一句话说明这个渠道是什么
	Tutorial string        `json:"tutorial"` // 配置步骤，前端折叠展示
	Fields   []channelField `json:"fields"`
}

type channelField struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Placeholder string `json:"placeholder"`
	Secret   bool   `json:"secret"`
	Required bool   `json:"required"`
	Help     string `json:"help"`
}

func channelMetas() []channelMeta {
	return []channelMeta{
		{
			Type: "wecom", Label: "企业微信群机器人",
			Hint:     "发到企业微信群里，国内最省事的渠道，不需要服务器。",
			Tutorial: "企业微信群 → 右上角「…」→ 群机器人 → 添加 → 复制 Webhook 地址，整条粘进来即可。",
			Fields: []channelField{
				{Key: "webhook", Label: "Webhook 地址", Placeholder: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…", Secret: true, Required: true},
			},
		},
		{
			Type: "dingtalk", Label: "钉钉群机器人",
			Hint:     "发到钉钉群。机器人如开启了「加签」，本项目暂不支持签名，请选自定义关键词模式。",
			Tutorial: "钉钉群 → 群设置 → 智能群助手 → 添加机器人 → 自定义 → 复制 access_token（地址里 token= 后面那段）。",
			Fields: []channelField{
				{Key: "token", Label: "access_token", Placeholder: "一长串字符", Secret: true, Required: true},
			},
		},
		{
			Type: "feishu", Label: "飞书群机器人",
			Hint:     "发到飞书群。",
			Tutorial: "飞书群 → 设置 → 群机器人 → 添加 → 自定义机器人 → 复制 Webhook 地址（可直接粘整条）。",
			Fields: []channelField{
				{Key: "token", Label: "Webhook 地址或 token", Placeholder: "https://open.feishu.cn/open-apis/bot/v2/hook/…", Secret: true, Required: true},
			},
		},
		{
			Type: "telegram", Label: "Telegram",
			Hint:     "推送到 Telegram，海外最稳。",
			Tutorial: "找 @BotFather 建机器人拿 token；再找 @userinfobot 拿自己的 chat_id（群则是负数）。",
			Fields: []channelField{
				{Key: "token", Label: "Bot Token", Placeholder: "123456:ABC-DEF…", Secret: true, Required: true},
				{Key: "chat_id", Label: "Chat ID", Placeholder: "123456789 或 -100…", Required: true},
			},
		},
		{
			Type: "bark", Label: "Bark（iOS）",
			Hint:     "推到 iPhone 通知中心，需要装 Bark App。",
			Tutorial: "App 首页有一串 Device Key，复制即可。自建服务可在「服务器」里填自己的地址。",
			Fields: []channelField{
				{Key: "key", Label: "Device Key", Placeholder: "abcDEF123…", Secret: true, Required: true},
				{Key: "server", Label: "服务器（可空）", Placeholder: "https://api.day.app"},
			},
		},
		{
			Type: "serverchan", Label: "Server 酱",
			Hint:     "推到微信服务号，国内方便。",
			Tutorial: "登录 sct.ftqq.com → SendKey → 复制。免费版每天有额度限制。",
			Fields: []channelField{
				{Key: "sendkey", Label: "SendKey", Placeholder: "SCT…", Secret: true, Required: true},
			},
		},
		{
			Type: "smtp", Label: "邮件",
			Hint:     "发到邮箱。适合当兜底渠道，缺点是手机上不够即时。",
			Tutorial: "填发件邮箱的 SMTP 地址与「授权码」（不是登录密码）。QQ 邮箱：smtp.qq.com / 465；163：smtp.163.com / 465。",
			Fields: []channelField{
				{Key: "host", Label: "SMTP 服务器", Placeholder: "smtp.qq.com", Required: true},
				{Key: "port", Label: "端口", Placeholder: "465", Help: "465 走 SSL，587/25 走 STARTTLS"},
				{Key: "from", Label: "发件邮箱", Placeholder: "me@qq.com", Required: true},
				{Key: "pass", Label: "授权码", Placeholder: "邮箱里生成的授权码", Secret: true, Required: true},
				{Key: "to", Label: "收件邮箱", Placeholder: "me@qq.com", Required: true},
			},
		},
		{
			Type: "webhook", Label: "通用 Webhook",
			Hint:     "自己写个接口收 JSON，接自动化或自建机器人。",
			Tutorial: "会 POST 一段 JSON：{app,event,title,text,time}。可以接 n8n、Node-RED、自建服务。",
			Fields: []channelField{
				{Key: "url", Label: "地址", Placeholder: "https://example.com/hook", Required: true},
			},
		},
	}
}

// notifyMgr 每次现建一个：它只是包了一层 settings 读写，没有状态需要复用。
func (s *Server) notifyMgr() *notify.Manager { return notify.NewManager(s.st) }

// handleNotifyGet 返回渠道、全局设置，以及前端渲染表单需要的元信息。
func (s *Server) handleNotifyGet(w http.ResponseWriter, r *http.Request) {
	m := s.notifyMgr()
	chs := m.LoadChannels()
	if chs == nil {
		chs = []notify.Channel{}
	}
	writeJSON(w, 200, map[string]any{
		"channels": chs,
		"settings": m.LoadSettings(),
		"metas":    channelMetas(),
		"events": []map[string]string{
			{"key": notify.EventFailed, "label": "执行失败", "hint": "网络错误、站点返回异常等"},
			{"key": notify.EventNotLogin, "label": "凭据失效", "hint": "Cookie 过期，需要你重填"},
			{"key": notify.EventManual, "label": "需要人工处理", "hint": "滑块、验证码、Cloudflare 拦截"},
			{"key": notify.EventCred, "label": "凭据无法解开", "hint": "密钥文件变了，数据解不开"},
			{"key": notify.EventRecovered, "label": "恢复正常", "hint": "之前失败的任务又跑通了"},
			{"key": notify.EventDigest, "label": "每日汇总", "hint": "固定时间推一次昨天的整体情况"},
		},
	})
}

// handleNotifyPut 保存渠道与设置。整体覆盖，前端一次提交全量。
func (s *Server) handleNotifyPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Channels []notify.Channel `json:"channels"`
		Settings notify.Settings  `json:"settings"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	for i := range req.Channels {
		if req.Channels[i].ID == "" {
			req.Channels[i].ID = notify.NewChannel()
		}
		if req.Channels[i].Verbosity == "" {
			req.Channels[i].Verbosity = "standard"
		}
	}
	m := s.notifyMgr()
	if err := m.SaveChannels(req.Channels); err != nil {
		fail(w, 500, "保存失败："+err.Error())
		return
	}
	if err := m.SaveSettings(req.Settings); err != nil {
		fail(w, 500, "保存失败："+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// handleNotifyTest 立刻给指定渠道发一条测试消息。
// 和正式通知共用同一个 Send，所以"测试能到"基本等于"正式能到"。
func (s *Server) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Channel notify.Channel `json:"channel"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	if req.Channel.Type == "" {
		fail(w, 400, "请先选择渠道类型")
		return
	}
	if err := s.notifyMgr().Test(r.Context(), req.Channel); err != nil {
		fail(w, 400, "发送失败："+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
