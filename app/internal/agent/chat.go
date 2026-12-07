// Package agent 的对话式多轮引导（P0.1 改版核心）：用户把站点丢给 AI，AI 分轮引导
// （要什么凭据、生成草稿、试跑结论），草稿确认后由 server 层真实入库。
//
// 会话状态（契约值逐字一致：idle|running|waiting|ready|failed|accepted）：
//
//	idle   → (用户发了网址) running → (开场分析，需要凭据) waiting → (收到凭据) running → ready
//	running → (访问/分析失败) failed → (用户说「重试」) running → 重跑开场
//	running → (试跑失败) failed → (用户反馈重试，预算 2 次) running → …
//	ready  → (用户点「加入我的任务」) accepted
//	任何一步失败 → failed（消息里给人话 + 失败卡，error 字段放技术细节，绝不造假成功）
//
// 消息流人性化约定：
//   - 失败时 AI 文本只放人话 detail，另出一张 card{type:error, title, detail, technical}；
//     顶层 error 字段保留技术细节供前端折叠展示；
//   - progress/draft/card 不进 LLM 历史（避免进度条污染上下文）；
//   - 文本轮先落盘用户消息再调 LLM，LLM 失败用户消息也不丢；
//   - 所有会话 goroutine 入口 recover：一个会话崩了只结束这个会话，不杀进程。
//
// 凭据安全（与 explore 同级硬约束）：
//   - 凭据只存内存（json:"-"），绝不落盘、绝不下发、绝不进日志；
//   - 用户在文本里贴的凭据，LLM 只在当轮一次性看到（它要负责提取）；
//   - 存盘的用户消息只遮蔽凭据值本身（整串 Cookie /「密码：值」/ 超长 token），
//     其余文字原样显示 —— 普通消息（网址、中文长句、含 cookie 字样的提问）绝不隐藏；
//   - 后续轮次送 LLM 的历史由存盘消息构建，凭据值不会再次出现。
//
// 并发约定：同一时间只允许 1 个 running 会话（chatRunningID）；
// 流水线里「局部变量优先、结果持锁发布」，读方一律走 cloneChat 深拷贝。
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"renwutong/internal/ai"
	"renwutong/internal/model"
)

// 会话状态（API 契约字段值，逐字一致）。
const (
	// ChatStatusIdle 是纯对话态：没有在跑流水线，等用户说话（含「等用户发网址」）。
	ChatStatusIdle     = "idle"
	ChatStatusRunning  = "running"
	ChatStatusWaiting  = "waiting"
	ChatStatusReady    = "ready"
	ChatStatusFailed   = "failed"
	ChatStatusAccepted = "accepted"
)

// 会话阶段（stage 字段）：AI 后台流水线当前在做什么。idle = 没有在跑。
const (
	ChatStageIdle    = "idle"
	ChatStageAnalyze = "analyze"
	ChatStageProbe   = "probe"
	ChatStageDraft   = "draft"
	ChatStageVerify  = "verify"
)

// 消息角色与类型（API 契约字段值，逐字一致）。
const (
	ChatRoleAI   = "ai"
	ChatRoleUser = "user"

	ChatKindText     = "text"
	ChatKindProgress = "progress"
	ChatKindDraft    = "draft"
	ChatKindCard     = "card"
)

// 卡片类型（messages[].card.type，契约只有这两种）。
const (
	ChatCardAccepted = "accepted"
	ChatCardError    = "error"
)

const (
	// chatActionLabel 是入库按钮在对话里的统一叫法。
	chatActionLabel = "加入我的任务"
	// chatTitleLimit 会话列表标题长度上限（字符）。
	chatTitleLimit = 30
)

const (
	// chatTimeout 单轮流水线总时长上限（访问+分析+探测+草稿+试跑）。
	chatTimeout = 12 * time.Minute
	// chatHistoryLimit 每轮送 LLM 的历史消息条数上限。
	chatHistoryLimit = 20
	// chatRetryBudget 每个会话的重试预算：用户反馈驱动的草稿重试上限。
	chatRetryBudget = 2
	// chatTextLimit 单条用户输入存盘上限（字符）。
	chatTextLimit = 4000
)

// ChatCard 是消息里的结构化卡片。两种形态（契约逐字一致）：
//   - {type:"accepted", taskId, ruleId}：规则已入库、任务已创建；
//   - {type:"error", title, detail, technical}：失败卡，title/detail 给人看，
//     technical 是技术细节（前端折叠展示）。
type ChatCard struct {
	Type      string `json:"type"`
	Title     string `json:"title,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Technical string `json:"technical,omitempty"`
	TaskID    int64  `json:"taskId,omitempty"`
	RuleID    string `json:"ruleId,omitempty"`
}

// ChatMessage 是会话里的一条消息。HasCreds 不下发：它只是历史构建的脱敏标记。
type ChatMessage struct {
	Role string `json:"role"` // ai | user
	Kind string `json:"kind"` // text | progress | draft | card
	Text string `json:"text"`
	Step string `json:"step,omitempty"` // progress 消息对应的步骤名（中文）
	// Draft 仅 kind=draft 时有值：草稿卡片（yaml/lint/trial）。
	Draft *Draft `json:"draft,omitempty"`
	// Card 仅 kind=card 时有值：accepted / error 两种。
	Card *ChatCard `json:"card,omitempty"`
	// HasCreds 标记「这条消息已脱敏」。构建 LLM 历史时替换成统一占位符。
	HasCreds bool  `json:"-"`
	At       int64 `json:"at"`
}

// ChatSession 是一个对话式接入会话。
// Credentials 与 Jar 只在内存（json:"-"）：值绝不落盘、绝不下发。
type ChatSession struct {
	ID string `json:"id"`
	// URL 可空：用户开场没给网址时为空，后续消息里出现网址再补上并启动探索。
	URL      string        `json:"url"`
	Note     string        `json:"note,omitempty"` // 用户第一句话（脱敏后），草稿生成的补充说明
	Status   string        `json:"status"`
	Stage    string        `json:"stage"`
	Error    string        `json:"error,omitempty"`
	Messages []ChatMessage `json:"messages"`
	// Draft 是最近一份草稿（无论试跑成败）。accept 入库由它的 Trial 结论把关。
	Draft *Draft `json:"draft,omitempty"`
	// TaskID / RuleID 是 accept 成功后的入库结果。
	TaskID int64  `json:"taskId,omitempty"`
	RuleID string `json:"ruleId,omitempty"`
	// Analysis / Probes 落盘保存：重试时复用分析结论与探测摘要，不再重复联网。
	Analysis *Analysis     `json:"analysis,omitempty"`
	Probes   []ProbeResult `json:"probes,omitempty"`
	// RetryBudget 剩余重试次数（初始 chatRetryBudget，随消耗递减）。
	RetryBudget int   `json:"retryBudget"`
	CreatedAt   int64 `json:"createdAt"`
	UpdatedAt   int64 `json:"updatedAt"`

	// Thinking 是这一轮 LLM 调用正在输出的片段（思考链或正文尾部）。仅内存：不落盘，
	// 由 server 层的 chatView 单独下发——推理模型一次思考动辄一两分钟，
	// 没有它用户只看到一句「正在分析」，会以为卡死了。
	Thinking string `json:"-"`

	Credentials map[string]string `json:"-"`
	Jar         http.CookieJar    `json:"-"`
}

// ChatStartRequest 是 POST /api/agent/chat 的入参：text 是用户丢的任意文本
// （含 URL，也可能夹带其他话，也可能只是一句闲聊），站点地址从里面提取。
type ChatStartRequest struct {
	Text string `json:"text"`
}

// ChatReplyRequest 是 POST /api/agent/chat/:id/reply 的入参。
// credentials 结构化字段优先；text 里贴的 cookie 由 LLM 提取兜底。
// credentials 支持 {value:"整串"}：值含 ; 或 = 视为整串 Cookie 头。
type ChatReplyRequest struct {
	Text        string            `json:"text"`
	Credentials map[string]string `json:"credentials"`
}

// chatTurn 是对话轮 LLM 输出的结构（chatSystemPrompt 约定）。
type chatTurn struct {
	Reply string `json:"reply"`
	// Retry 为 true 表示模型判断用户在反馈草稿问题，需要重试生成。
	Retry bool `json:"retry"`
	// Reopen 为 true 表示模型判断用户想重试「访问/分析站点」这一步（开场失败后）。
	Reopen bool `json:"reopen"`
	// Feedback 是 retry 时给草稿生成器的修正要点。
	Feedback string `json:"feedback,omitempty"`
	// Credentials 是模型从用户文本里提取出的凭据键值（兜底通道）。
	// 用户主动贴的值本来就要送进当轮上下文，不违反凭据硬约束。
	Credentials map[string]string `json:"credentials,omitempty"`
	// NeedCreds 是模型认为还缺的凭据字段名（提示话术参考）。
	NeedCreds []string `json:"needCredentials,omitempty"`
}

// ParseChatTurn 宽松解析对话轮输出：容忍围栏与前后杂质。
func ParseChatTurn(raw string) (chatTurn, error) {
	s := ai.ExtractJSON(raw)
	if s == "" {
		return chatTurn{}, errors.New("响应里没有 JSON 对象")
	}
	var t chatTurn
	if err := json.Unmarshal([]byte(s), &t); err != nil {
		return chatTurn{}, fmt.Errorf("JSON 解析失败: %w", err)
	}
	return t, nil
}

// ---------------------------------------------------------------------------
// Service 扩展：发起 / 回复 / 读取 / 入库回写 / 投稿 / 删除
// ---------------------------------------------------------------------------

// StartChat 创建一个会话。text 里有 URL → 立即开跑「访问站点+分析页面」首轮；
// 没有 URL → 进对话轮（AI 自我介绍并请用户发网址），轮末落 idle 等用户。
// 与 explore.Start 同样的并发闸门模式：单并发，第二个 409（ErrChatBusy）。
func (s *Service) StartChat(_ context.Context, req ChatStartRequest) (string, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return "", fmt.Errorf("请描述要接入的站点（把网址发给我）")
	}
	u := extractSiteURL(text)
	set, err := s.prov.AISettings()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(set.BaseURL) == "" || strings.TrimSpace(set.APIKey) == "" ||
		strings.TrimSpace(set.Model) == "" {
		return "", ErrNoSettings
	}

	s.mu.Lock()
	if s.chatRunningID != "" {
		s.mu.Unlock()
		return "", ErrChatBusy
	}
	now := s.now()
	jar, _ := cookiejar.New(nil)
	sess := &ChatSession{
		ID:          newRunID(now),
		URL:         u,
		Note:        maskedUserText(truncateRunes(text, chatTextLimit), nil), // 凭据值从建会话起就不进 Note/磁盘
		Status:      ChatStatusRunning,
		Stage:       ChatStageAnalyze,
		Messages:    []ChatMessage{},
		RetryBudget: chatRetryBudget,
		CreatedAt:   now.Unix(),
		UpdatedAt:   now.Unix(),
		Jar:         jar,
	}
	// 用户首句先落盘（用户立刻能看到自己发的）：有网址时它同时是分析环节的补充说明。
	// 只遮蔽凭据值（按形态），其余原样。
	rawText := truncateRunes(text, chatTextLimit)
	stored := maskedUserText(rawText, nil)
	if u == "" {
		sess.Stage = ChatStageIdle
	}
	sess.Messages = append(sess.Messages, ChatMessage{
		Role: ChatRoleUser, Kind: ChatKindText, Text: stored,
		HasCreds: stored != rawText, At: now.Unix(),
	})
	s.chats[sess.ID] = sess
	s.chatRunningID = sess.ID
	s.persistChatLocked(sess)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), chatTimeout)
	go func() {
		defer cancel()
		defer s.chatRecover(sess)
		if u != "" {
			s.chatOpen(ctx, sess, set)
			return
		}
		s.chatActionTurn(ctx, sess, set, rawText, ChatStatusIdle, 0)
	}()
	return sess.ID, nil
}

// ReplyChat 处理用户的一轮回复：结构化凭据走探测→草稿→试跑流水线，
// 纯文本走 LLM 对话轮（它可以提取凭据、补网址、请求重试/重开、或只是回答问题）。
func (s *Service) ReplyChat(_ context.Context, id string, req ChatReplyRequest) error {
	text := strings.TrimSpace(req.Text)
	creds := normalizeCreds(req.Credentials)
	if text == "" && len(creds) == 0 {
		return fmt.Errorf("请输入内容或提供凭据")
	}
	// AI 设置在锁外读：keyring 解密可能慢，别占着全局锁。
	set, err := s.prov.AISettings()
	if err != nil {
		return err
	}
	if strings.TrimSpace(set.BaseURL) == "" || strings.TrimSpace(set.APIKey) == "" ||
		strings.TrimSpace(set.Model) == "" {
		return ErrNoSettings
	}

	s.mu.Lock()
	sess, ok := s.chats[id]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if sess.Status == ChatStatusAccepted {
		s.mu.Unlock()
		return fmt.Errorf("该会话已加入任务，如需重新接入请开新会话")
	}
	if s.chatRunningID != "" {
		s.mu.Unlock()
		return ErrChatBusy
	}
	now := s.now()
	// prevStatus 是这一轮开始前的状态：对外一律置 running（本轮在处理中），
	// 轮内用 prevStatus 判断能否重试/重开、轮结束恢复到它。
	prevStatus := sess.Status
	withCreds := false
	userMsgIdx := -1
	if len(creds) > 0 {
		// 结构化凭据：直接合并进会话（值只进内存），用户消息以脱敏形式存盘。
		// 凭据路径直接进流水线，状态在这里置 running。
		if sess.Credentials == nil {
			sess.Credentials = map[string]string{}
		}
		names := make([]string, 0, len(creds))
		for k, v := range creds {
			sess.Credentials[k] = v
			names = append(names, k)
		}
		sortStrings(names)
		// 用户气泡里凭据值不出现：只发了凭据的记「已提供凭据：…」；
		// 同时带了文字的，文字原样保留、只遮蔽其中的凭据值。
		shown := maskedUserText(strings.TrimSpace(req.Text), creds)
		if shown == "" {
			shown = "[已提供凭据：" + strings.Join(names, "、") + "（值已隐藏）]"
		}
		sess.Messages = append(sess.Messages, ChatMessage{
			Role: ChatRoleUser, Kind: ChatKindText,
			Text: shown, HasCreds: true, At: now.Unix(),
		})
		sess.Stage = ChatStageProbe
		withCreds = true
	} else {
		// 文本轮：用户消息先落盘（只遮蔽凭据值），再进 goroutine 调 LLM。
		rawText := truncateRunes(text, chatTextLimit)
		stored := maskedUserText(rawText, nil)
		userMsgIdx = len(sess.Messages)
		sess.Messages = append(sess.Messages, ChatMessage{
			Role: ChatRoleUser, Kind: ChatKindText, Text: stored,
			HasCreds: stored != rawText, At: now.Unix(),
		})
		sess.Stage = ChatStageIdle
	}
	sess.Status = ChatStatusRunning
	sess.Error = ""
	s.chatRunningID = sess.ID
	s.persistChatLocked(sess)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), chatTimeout)
	go func() {
		defer cancel()
		defer s.chatRecover(sess)
		if withCreds {
			s.chatPipeline(ctx, sess, set, "")
			return
		}
		s.chatActionTurn(ctx, sess, set, truncateRunes(text, chatTextLimit), prevStatus, userMsgIdx)
	}()
	return nil
}

// Chat 读取会话快照（深拷贝；凭据绝不带出去）。
func (s *Service) Chat(id string) (*ChatSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chats[id]
	if !ok {
		return nil, false
	}
	return cloneChat(c), true
}

// ChatRunningID 返回当前运行中会话的 ID；没有在跑的返回空串。
// 409 响应体用它（契约字段名 id，前端据此续接展示）。
func (s *Service) ChatRunningID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chatRunningID
}

// DeleteChat 见 chat_delete.go（be-sys 并行交付：内存项 + 磁盘文件一并删除）。

// AcceptChat 校验会话可入库并乐观置 accepted。
// server 层随后写 user_rules、建任务；任一步失败用 ChatAcceptRollback 回滚。
func (s *Service) AcceptChat(id string) (*ChatSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chats[id]
	if !ok {
		return nil, ErrNotFound
	}
	if c.Status == ChatStatusAccepted {
		return nil, fmt.Errorf("该会话已加入任务")
	}
	if c.Status == ChatStatusRunning {
		return nil, fmt.Errorf("会话正在处理中，请等这一轮结束后再确认")
	}
	if c.Draft == nil {
		return nil, fmt.Errorf("该会话还没有规则草稿")
	}
	if c.Draft.Trial.Status != model.StatusSuccess && c.Draft.Trial.Status != model.StatusAlready {
		return nil, fmt.Errorf("草稿试跑未通过（%s），不能入库", trialLabel(c.Draft.Trial.Status))
	}
	c.Status = ChatStatusAccepted
	c.Error = ""
	c.Stage = ChatStageIdle
	s.persistChatLocked(c)
	return cloneChat(c), nil
}

// MarkChatAccepted 把入库结果写回会话（任务 ID + 规则 ID）。
// 只出一张 accepted 卡（规则 ID 只在 card 结构里，文案不给用户看内部 ID），
// 不再追加重复的 text 消息。
func (s *Service) MarkChatAccepted(id string, taskID int64, ruleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chats[id]
	if !ok {
		return ErrNotFound
	}
	c.TaskID = taskID
	c.RuleID = ruleID
	c.Messages = append(c.Messages, ChatMessage{
		Role: ChatRoleAI, Kind: ChatKindCard,
		Text: fmt.Sprintf("已加入「我的任务」，并创建了每日任务 #%d（每天自动执行，窗口 08:00-22:00）。到「任务」页就能看到它。", taskID),
		Card: &ChatCard{Type: ChatCardAccepted, TaskID: taskID, RuleID: ruleID},
		At:   s.now().Unix(),
	})
	s.persistChatLocked(c)
	return nil
}

// ChatAcceptRollback 入库失败时把会话回滚到 ready，并如实告诉用户原因。
// 凭据刻意保留（还在内存里）：用户可以直接再点一次入库。
func (s *Service) ChatAcceptRollback(id, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chats[id]
	if !ok {
		return ErrNotFound
	}
	c.Status = ChatStatusReady
	c.TaskID = 0
	c.RuleID = ""
	c.Messages = append(c.Messages, ChatMessage{
		Role: ChatRoleAI, Kind: ChatKindText,
		Text: "加入任务失败：" + reason + "。草稿还在，可以直接再试一次。",
		At:   s.now().Unix(),
	})
	s.persistChatLocked(c)
	return nil
}

// PeekCredentials 拷贝一份会话凭据（不清空）。server 层 accept 时用它建任务；
// 明文只在内存与加密写库之间短暂存在。
func (s *Service) PeekCredentials(id string) (map[string]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chats[id]
	if !ok || len(c.Credentials) == 0 {
		return nil, false
	}
	out := make(map[string]string, len(c.Credentials))
	for k, v := range c.Credentials {
		out[k] = v
	}
	return out, true
}

// ClearCredentials 清空会话凭据（accept 成功后调用）。
// 值的生命周期到此为止：库里只有密文，内存里不再保留。
func (s *Service) ClearCredentials(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.chats[id]; ok {
		c.Credentials = nil
	}
}

// normalizeCreds 复制并清洗一份凭据：去空键空值、修剪空白，并识别整串 Cookie。
//
// 前端「凭据」输入框提交的是 {value:"整串"}。值含 ; 或 = 就是整串 Cookie 头
// （"a=1; b=2"），键名归一成 cookie；否则当单值保留原键名（挂成 cookie 名值对）。
// 其他非 cookie 类键（authorization / x-* 除外）的值里出现 ; 也按整串 Cookie 处理 ——
// 以前这种值会落进 default 分支拼成 "value=整串"，整串被当成一个 cookie 名值对，
// 登录态必失效。
func normalizeCreds(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range in {
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if k == "" || v == "" {
			continue
		}
		switch {
		case k == "value" && looksLikeCookieHeader(v):
			k = "cookie"
		case k == "cookies" || k == "cookie_str":
			k = "cookie"
		case k != "cookie" && k != "authorization" && k != "value" &&
			!strings.HasPrefix(k, "x-") && !strings.HasPrefix(k, "x_") && strings.Contains(v, ";"):
			k = "cookie"
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sortStrings 原地排序（chat.go 里的小工具，避免到处引 sort）。
func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// extractSiteURL 从任意文本里提取站点地址：http(s):// 开头的优先，
// 其次 www.xxx 形式（补 https://）。找不到返回空串。
// 中文输入常常不加空格（「帮我打开https://x.com然后每天签到」），所以不按「整个词
// 以协议头开头」判断，而是在每个词里找协议头的位置，再把后面紧跟的中文和句末标点
// 截掉 —— 否则要么找不到网址，要么把半句话当成网址去访问。
func extractSiteURL(text string) string {
	fields := urlFields(text)
	for _, f := range fields {
		low := strings.ToLower(f)
		for _, p := range []string{"http://", "https://"} {
			if i := strings.Index(low, p); i >= 0 {
				return cutURLTail(f[i:])
			}
		}
	}
	for _, f := range fields {
		low := strings.ToLower(f)
		i := strings.Index(low, "www.")
		// www. 前面只能是词首或中文：紧跟在英文/数字后面的不算（如 awww.x.com）。
		if i >= 0 && (i == 0 || f[i-1] > 0x7e) && strings.Contains(low[i+4:], ".") {
			return "https://" + cutURLTail(f[i:])
		}
	}
	return ""
}

// urlFields 按空白和中文顿逗号切词，并去掉词两侧的引号、括号和句末标点。
func urlFields(text string) []string {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '，' || r == '、' || r == '　'
	})
	for i, f := range fields {
		fields[i] = strings.Trim(f, "\"'“”()（）<>「」『』【】《》，。；！？,.;!?")
	}
	return fields
}

// cutURLTail 截掉网址末尾紧跟的中文/全角字符和句末标点。
func cutURLTail(u string) string {
	if i := strings.IndexFunc(u, func(r rune) bool { return r > 0x7e }); i > 0 {
		u = u[:i]
	}
	return strings.TrimRight(u, "\"',.;!?")
}

// ---------------------------------------------------------------------------
// 首轮：访问站点 + 分析页面 + 开场引导
// ---------------------------------------------------------------------------

// chatOpen 是会话的探索开场（首次与「重试」重开共用）：访问 + 分析 → 开场消息 →
// 需要凭据且用户没给则 waiting 等用户，否则直接进探测→草稿流水线。
// 任何一步失败都经 humanizeError 落人话 + 失败卡。
func (s *Service) chatOpen(ctx context.Context, sess *ChatSession, set AISettings) {
	llm := s.factory(set)
	s.ensureJar(sess)
	s.mu.Lock()
	sess.Stage = ChatStageAnalyze
	s.persistChatLocked(sess)
	s.mu.Unlock()
	mainHost := mainDomain(sess.URL)
	allowed := []string{mainHost}

	s.chatProgress(sess, ChatStageAnalyze, StepVisit, "正在访问站点…")
	home, err := fetchPage(ctx, s.nc, sess.URL, allowed, sess.Jar, nil)
	if err != nil {
		s.chatFail(sess, fmt.Errorf("访问站点失败: %w", err),
			"你可以说「重试」，或换个网址再试。")
		return
	}
	s.chatProgress(sess, ChatStageAnalyze, StepAnalyze, fmt.Sprintf("已访问站点（HTTP %d），AI 正在分析页面结构…", home.status))
	an, aerr := s.analyzePageObserved(ctx, llm, tmpRun(sess), home.body, s.thinkingObserver(sess))
	s.setThinking(sess, "")
	if aerr != nil {
		s.chatFail(sess, fmt.Errorf("AI 分析失败: %w", aerr),
			"你可以说「重试」，或换个网址再试。")
		return
	}
	// 分析结果持锁发布。首句与 Note 在建会话时已遮蔽凭据值；这里再过一遍是为兼容
	// 旧版本落盘的会话（当时首句在开场结束前是原文），对已脱敏的文本是幂等的。
	s.mu.Lock()
	rawNote := sess.Note
	censored := maskedUserText(rawNote, nil)
	userMasked := censored != rawNote
	sess.Analysis = &an
	sess.Note = censored
	for i := range sess.Messages {
		if sess.Messages[i].Role == ChatRoleUser && sess.Messages[i].Kind == ChatKindText &&
			sess.Messages[i].Text == rawNote {
			sess.Messages[i].Text = censored
			sess.Messages[i].HasCreds = userMasked
		}
	}
	hasCreds := len(sess.Credentials) > 0
	s.persistChatLocked(sess)
	s.mu.Unlock()

	var intro strings.Builder
	intro.WriteString("看完了。这个站叫「" + firstNonEmpty(an.SiteName, "未知站点") + "」")
	if an.SiteDesc != "" {
		intro.WriteString("，" + an.SiteDesc)
	}
	intro.WriteString("。\n")
	if len(an.SigninHints) > 0 {
		intro.WriteString(fmt.Sprintf("我找到了 %d 个可能的任务入口（签到/打卡类）。\n\n", len(an.SigninHints)))
	}
	if len(an.FieldsNeeded) > 0 {
		intro.WriteString("要完成打卡，我需要你的登录凭据：\n")
		for _, f := range an.FieldsNeeded {
			label := firstNonEmpty(f.Label, f.Key)
			line := "· " + label + "：" + firstNonEmpty(f.Why, "任务接口需要")
			if label != f.Key {
				line += "（字段名 " + f.Key + "）"
			}
			intro.WriteString(line + "\n")
		}
		if !hasCreds {
			intro.WriteString("\n直接把值贴出来回复我就行；凭据只保存在本机，不会出现在聊天记录里。")
			s.chatAppend(sess, ChatRoleAI, ChatKindText, intro.String())
			s.chatEndRound(sess, ChatStatusWaiting, "")
			return
		}
		intro.WriteString("\n你已经提供了凭据，我直接开始生成规则草稿。")
		s.chatAppend(sess, ChatRoleAI, ChatKindText, intro.String())
		s.chatPipeline(ctx, sess, set, "")
		return
	}
	intro.WriteString("看起来这个站不需要凭据，我直接开始生成规则草稿。")
	s.chatAppend(sess, ChatRoleAI, ChatKindText, intro.String())
	s.chatPipeline(ctx, sess, set, "")
}

// ---------------------------------------------------------------------------
// 流水线：探测 → 草稿 → 验证（开场与重试共用）
// ---------------------------------------------------------------------------

// chatPipeline 是探测→草稿→试跑的公共后半段。feedback 非空表示用户反馈驱动的重试。
//
// Analysis nil 守卫：会话可能是重启恢复/开场失败后直接送来凭据的，分析结果缺失时
// 先重跑 chatOpen（它会自己决定 waiting / 失败 / 继续流水线），绝不对 nil 解引用。
func (s *Service) chatPipeline(ctx context.Context, sess *ChatSession, set AISettings, feedback string) {
	llm := s.factory(set)
	s.mu.Lock()
	an := sess.Analysis
	creds := len(sess.Credentials)
	s.mu.Unlock()
	if an == nil {
		s.chatOpen(ctx, sess, set)
		// chatOpen 成功且无需等凭据时它自己已经跑完整条流水线并释放并发位；
		// 仍在 running 才是「分析有了、等这里接着跑」的情况。
		if s.ChatRunningID() != sess.ID {
			return
		}
		s.mu.Lock()
		an = sess.Analysis
		creds = len(sess.Credentials)
		s.mu.Unlock()
		if an == nil {
			// 理论上到不了这里（chatOpen 失败会 chatFail 并释放并发位）；
			// 真到了就按人话收尾，绝不空指针。
			s.chatFail(sess, errors.New("站点分析结果缺失，无法继续生成草稿"), "你可以说「重试」。")
			return
		}
		if len(an.FieldsNeeded) > 0 && creds == 0 {
			s.chatEndRound(sess, ChatStatusWaiting, "")
			return
		}
	}
	s.ensureJar(sess)
	mainHost := mainDomain(sess.URL)
	allowed := []string{mainHost}

	// 1. 探测接口（带凭据；上一轮结果不复用——凭据或站点状态可能已变化）。
	s.chatProgress(sess, ChatStageProbe, StepProbe, "正在探测任务接口…")
	probes := s.probeHints(ctx, tmpRun(sess), allowed, sess.Jar, an.SigninHints)
	s.mu.Lock()
	sess.Probes = probes
	s.persistChatLocked(sess)
	s.mu.Unlock()
	okN := 0
	for _, p := range probes {
		if p.Err == "" && p.Skipped == "" {
			okN++
		}
	}
	s.chatProgress(sess, ChatStageProbe, StepProbe,
		fmt.Sprintf("探测了 %d 个入口，%d 个响应正常。", len(probes), okN))

	// 2. 生成规则草稿。
	s.chatProgress(sess, ChatStageDraft, StepDraft, "AI 正在生成规则草稿…")
	yamlText, err := s.draftCoreObserved(ctx, llm, tmpRun(sess), an, probes, feedback, s.thinkingObserver(sess))
	s.setThinking(sess, "")
	if err != nil {
		s.chatFail(sess, fmt.Errorf("AI 生成规则失败: %w", err),
			"直接回复哪里不对（或站点实际返回了什么），我来修正，还剩 "+
				strconv.Itoa(sess.RetryBudget)+" 次重试机会。")
		return
	}

	// 3. 验证草稿：语法/lint → 真带凭据试跑。
	s.chatProgress(sess, ChatStageVerify, StepVerify, "正在做语法检查与真实试跑…")
	draft := s.verifyDraftIn(ctx, sess.Credentials, filepath.Join(s.chatsDir, sess.ID), yamlText, mainHost)
	s.chatDraftCard(sess, draft)

	if draft.Trial.Status == model.StatusSuccess || draft.Trial.Status == model.StatusAlready {
		s.chatSetDraft(sess, draft, ChatStatusReady, "")
		s.chatAppend(sess, ChatRoleAI, ChatKindText,
			"试跑结论：✅ "+trialLabel(draft.Trial.Status)+
				checkPart(draft.Trial)+
				"\n\n确认没问题就点「"+chatActionLabel+"」，我会把它存成你自己的规则并创建每日任务；有问题直接回复哪里不对，我来改。")
	} else {
		s.chatSetDraft(sess, draft, ChatStatusFailed, "")
		s.chatAppend(sess, ChatRoleAI, ChatKindText,
			"试跑结论：❌ "+trialLabel(draft.Trial.Status)+
				checkPart(draft.Trial)+
				"\n\n草稿没有通过，我不会把它标成可用。直接回复哪里不对（或站点实际返回了什么），我来修正（还剩 "+
				strconv.Itoa(sess.RetryBudget)+" 次重试机会）。")
	}
	s.chatRelease(sess)
}

// checkPart 把试跑详情拼进结论文案（空结果给空串）。
func checkPart(t Trial) string {
	if t.CheckResult == "" && t.Detail == "" {
		return ""
	}
	part := t.CheckResult
	if t.Detail != "" {
		part = strings.TrimSpace(part + " " + t.Detail)
	}
	return "（" + part + "）"
}

// ---------------------------------------------------------------------------
// 对话轮：纯文本输入的处理
// ---------------------------------------------------------------------------

// chatActionTurn 处理用户的一轮文本：送最近历史给 LLM，按它的动作分派
// （补网址 → 开场 / 提取凭据 → 流水线 / 重开开场 / 重试草稿 / 纯回复）。
//
// 调用方已把用户消息落盘在 Messages[userMsgIdx]（先落盘再调 LLM，LLM 失败用户消息
// 也不丢）；本轮 LLM 原文临时拼进上下文（它要看到原文才能提取凭据），返回后
// 再按解析结果把那条消息脱敏回写 —— 凭据值绝不进会话历史。
// prevStatus 是本轮开始前的会话状态：重试判断与轮末恢复都以它为准。
func (s *Service) chatActionTurn(ctx context.Context, sess *ChatSession, set AISettings,
	userText, prevStatus string, userMsgIdx int) {
	llm := s.factory(set)
	// 会话还没网址且这句话里有 → 补上并启动探索（不依赖模型是否配合）。
	pendingURL := ""
	if s.chatURLOf(sess) == "" {
		pendingURL = extractSiteURL(userText)
	}
	history := s.chatHistoryForLLM(sess, userMsgIdx)
	history = append(history, ai.Message{Role: ChatRoleUser, Content: userText})

	raw, err := ai.ChatJSONObserved(ctx, llm, ai.ChatRequest{
		System:      chatSystemPrompt(sess, pendingURL),
		Messages:    history,
		Temperature: 0.3,
		MaxTokens:   2000,
	}, func(raw string) error {
		_, perr := ParseChatTurn(raw)
		return perr
	}, s.thinkingObserver(sess))
	s.setThinking(sess, "")
	var turn chatTurn
	if err == nil {
		turn, _ = ParseChatTurn(raw)
	}
	reply := strings.TrimSpace(turn.Reply)
	if reply == "" && err == nil {
		reply = "好的。"
	}

	// 凭据提取：LLM 返回的凭据 + 文本脱敏判定。
	extracted := normalizeCreds(turn.Credentials)
	credNames := credentialNames(extracted)

	s.mu.Lock()
	if userMsgIdx >= 0 && userMsgIdx < len(sess.Messages) {
		// 落盘版本 = 按形态遮蔽 + 模型提取出的凭据值一并遮蔽（比预落盘版本只会更严）。
		final := maskedUserText(userText, extracted)
		sess.Messages[userMsgIdx].Text = final
		sess.Messages[userMsgIdx].HasCreds = final != userText
	}
	if err == nil {
		sess.Messages = append(sess.Messages, ChatMessage{
			Role: ChatRoleAI, Kind: ChatKindText, Text: reply, At: s.now().Unix(),
		})
	}
	if len(extracted) > 0 {
		if sess.Credentials == nil {
			sess.Credentials = map[string]string{}
		}
		for k, v := range extracted {
			sess.Credentials[k] = v
		}
	}
	if pendingURL != "" {
		sess.URL = pendingURL
		sess.Stage = ChatStageAnalyze
		// 这句话往往就是用户对站点的真实描述，补进 Note 给分析环节当说明。
		sess.Note = truncateRunes(strings.TrimSpace(sess.Note+"\n"+
			maskedUserText(userText, extracted)), chatTextLimit)
	}
	s.persistChatLocked(sess)
	s.mu.Unlock()

	if err != nil {
		// 网络故障或两次解析都失败：人话 + 失败卡；有网址要开就照常开。
		s.chatAppendError(sess, err, "你可以再发一次，或稍后说「重试」。")
		if pendingURL != "" {
			s.chatOpen(ctx, sess, set)
			return
		}
		s.chatEndRound(sess, prevStatus, "")
		return
	}
	if len(extracted) > 0 && s.chatURLOf(sess) != "" {
		// 用户文本里贴了凭据且模型提取成功 → 直接进流水线（Analysis nil 由它守卫）。
		s.chatAppend(sess, ChatRoleAI, ChatKindProgress,
			"收到凭据（"+strings.Join(credNames, "、")+"），开始探测与生成草稿…")
		s.chatPipeline(ctx, sess, set, "")
		return
	}
	if pendingURL != "" {
		s.chatProgress(sess, ChatStageAnalyze, StepVisit, "收到网址，我先去看看这个站…")
		s.chatOpen(ctx, sess, set)
		return
	}

	// 重开开场：访问/分析失败后用户说「重试」。模型置 reopen=true 即重开；
	// 分析结果缺失时用户明说「重试/继续/再试」也兜底重开（模型漏判不再让用户卡死）。
	s.mu.Lock()
	analysisNil := sess.Analysis == nil
	s.mu.Unlock()
	if s.chatURLOf(sess) != "" && (turn.Reopen || (analysisNil && wantsReopen(userText))) &&
		prevStatus != ChatStatusRunning {
		s.mu.Lock()
		sess.Stage = ChatStageAnalyze
		s.persistChatLocked(sess)
		s.mu.Unlock()
		s.chatProgress(sess, ChatStageAnalyze, StepVisit, "好，我重新访问站点…")
		s.chatOpen(ctx, sess, set)
		return
	}

	// 重试草稿：模型请求重试且预算未耗尽、本轮开始前不在处理中。
	if turn.Retry && sess.RetryBudget > 0 &&
		(prevStatus == ChatStatusFailed || prevStatus == ChatStatusReady || prevStatus == ChatStatusWaiting) {
		feedback := strings.TrimSpace(turn.Feedback)
		if feedback == "" {
			feedback = userText
		}
		if s.chatConsumeRetry(sess) {
			s.chatAppend(sess, ChatRoleAI, ChatKindProgress,
				"收到，按你的反馈重新生成草稿…")
			s.chatPipeline(ctx, sess, set, feedback)
			return
		}
	}
	if prevStatus == ChatStatusRunning || prevStatus == "" {
		prevStatus = ChatStatusIdle
	}
	s.chatEndRound(sess, prevStatus, "")
}

// wantsReopen 判断用户这句话是不是在要求重试开场（「继续」「重试」「再试一次」之类）。
func wantsReopen(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	for _, kw := range []string{"重试", "再试", "继续", "接着", "retry", "again", "go on"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// chatConsumeRetry 消耗一次重试预算并把会话置回运行态。预算耗尽返回 false。
func (s *Service) chatConsumeRetry(sess *ChatSession) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess.RetryBudget <= 0 {
		return false
	}
	sess.RetryBudget--
	sess.Status = ChatStatusRunning
	sess.Error = ""
	sess.Stage = ChatStageProbe
	s.persistChatLocked(sess)
	return true
}

// ---------------------------------------------------------------------------
// LLM 上下文构建
// ---------------------------------------------------------------------------

// chatHistoryForLLM 构建送 LLM 的最近历史（最多 chatHistoryLimit 条）。硬约束：
//   - 带凭据的用户消息：整句只是凭据的（「[已提供凭据：…]」）替换成统一占位符；
//     其余已遮蔽凭据值的文本原样送（网址、说明这些上下文对后续轮次有用，值不在里面）；
//   - 只送 kind=text 的消息：progress / draft / card 是给用户看的过程事件，
//     不进上下文（进度条把对话切碎、草稿 YAML 挤爆上下文都是历史问题）；
//   - skipIdx 是本轮用户消息已落盘的下标：它由调用方原文临时拼进去，这里跳过。
func (s *Service) chatHistoryForLLM(sess *ChatSession, skipIdx int) []ai.Message {
	s.mu.Lock()
	msgs := make([]ChatMessage, 0, len(sess.Messages))
	for i, m := range sess.Messages {
		if i == skipIdx || m.Kind != ChatKindText {
			continue
		}
		msgs = append(msgs, m)
	}
	s.mu.Unlock()
	if len(msgs) > chatHistoryLimit {
		msgs = msgs[len(msgs)-chatHistoryLimit:]
	}
	out := make([]ai.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.HasCreds && strings.HasPrefix(m.Text, chatCredNotePrefix) {
			out = append(out, ai.Message{Role: m.Role, Content: "[用户已提供凭据，值保密]"})
			continue
		}
		out = append(out, ai.Message{Role: m.Role, Content: m.Text})
	}
	return out
}

// chatSystemPrompt 是对话轮的系统提示：动作约定 + 会话上下文（状态/探测摘要/最近错误）。
// pendingURL 非空表示本轮消息里出现了网址、系统会自动开始探索，模型只需简短回应。
func chatSystemPrompt(sess *ChatSession, pendingURL string) string {
	var sb strings.Builder
	sb.WriteString(`你是任务通的接入助手，正在聊天里帮用户把一个站点接入自动打卡（每日签到、积分领取等）。语气像正常聊天：简短、口语化、不堆列表，中文回答。
你能做的动作：
1. 回答用户的问题、解释草稿结论；
2. 用户贴了凭据（Cookie/Token 等键值）时，把它整理进 credentials 字段返回；
3. 用户指出草稿有问题时，置 retry=true 并用 feedback 概括要修正什么；
4. 访问站点/分析页面失败后，用户说「继续」「重试」「再试」时，置 reopen=true 让我重新访问站点；
5. 用户还没给网址时，用一两句话介绍你能做什么（把站点接成每日自动任务），并请用户发一个网址，给个示例：「帮我打开 xxx.com，然后做每日积分领取」。这时不要编造任何站点分析结论。

只输出一个 JSON 对象，不要围栏、不要解释文字、不要输出思考过程：
{"reply": "给用户看的中文回复（必填）", "retry": false, "reopen": false, "feedback": "retry=true 时给生成器的修正要点", "credentials": {"字段名": "值"}, "needCredentials": ["还缺的凭据字段名"]}

规则：
- reply 必须有值，一两句话即可；retry 只在用户明确反馈草稿问题时才为 true；reopen 只在用户想重试访问/分析站点时才为 true。
- 用户贴的凭据要完整整理进 credentials（键名用小写英文，如 cookie；整串 Cookie 头键名用 cookie）；整理不出来就在 reply 里教用户怎么贴。
- 绝不编造凭据值；绝不主动复述用户贴过的凭据内容。
- 绝不输出规则 YAML —— 草稿由专门的生成环节产出。
- 提到入库按钮时叫「` + chatActionLabel + `」；失败后不要说「回复继续让我再试」，改成「你可以说「重试」，或换个网址」。
`)
	sb.WriteString("\n当前会话上下文：\n")
	if sess.URL != "" {
		sb.WriteString("站点地址：" + sess.URL + "\n")
	} else {
		sb.WriteString("站点地址：（用户还没给网址）\n")
	}
	if pendingURL != "" {
		sb.WriteString("用户这句话里给了网址 " + pendingURL + "，系统会自动开始访问和分析，你只需简短回应。\n")
	}
	if sess.Analysis != nil {
		sb.WriteString("站点识别名：" + firstNonEmpty(sess.Analysis.SiteName, "未知") + "\n")
	}
	if names := credentialNames(sess.Credentials); len(names) > 0 {
		sb.WriteString("用户已提供凭据字段：" + strings.Join(names, ", ") + "（值保密）\n")
	}
	if sum := chatProbeSummary(sess.Probes); sum != "" {
		sb.WriteString("最近探测摘要：\n" + sum + "\n")
	}
	if sess.Draft != nil {
		sb.WriteString("最近草稿试跑结论：" + trialLabel(sess.Draft.Trial.Status))
		if sess.Draft.Trial.CheckResult != "" {
			sb.WriteString("（" + sess.Draft.Trial.CheckResult + "）")
		}
		sb.WriteString("\n")
	}
	if sess.Status == ChatStatusFailed && sess.Error != "" {
		if sess.Analysis == nil {
			sb.WriteString("最近一次失败：站点访问或分析没成功（" + shortMsg(sess.Error) + "）。用户说重试就 reopen=true。\n")
		} else {
			sb.WriteString("最近一次失败：" + shortMsg(sess.Error) + "\n")
		}
	}
	if sess.RetryBudget <= 0 {
		sb.WriteString("重试预算已用完：本轮不能 retry，只能解释或建议用户开新会话。\n")
	}
	return sb.String()
}

// chatProbeSummary 把探测结果压成给 LLM 的短摘要（每条一行，含响应摘要）。
func chatProbeSummary(probes []ProbeResult) string {
	var sb strings.Builder
	okN := 0
	for _, p := range probes {
		switch {
		case p.Skipped != "":
			sb.WriteString("- 跳过 " + p.URL + "：" + p.Skipped + "\n")
		case p.Err != "":
			sb.WriteString("- 失败 " + p.Method + " " + p.URL + "：" + p.Err + "\n")
		default:
			okN++
			sb.WriteString(fmt.Sprintf("- %s %s → HTTP %d\n", p.Method, p.URL, p.Status))
			if p.Snippet != "" {
				sb.WriteString("  " + p.Snippet + "\n")
			}
		}
	}
	if okN == 0 && len(probes) > 0 {
		sb.WriteString("- 注意：没有任何入口响应正常。\n")
	}
	return sb.String()
}

// ---------------------------------------------------------------------------
// 状态变更 helper（全部持锁 + 落盘；流水线 goroutine 只经它们改会话）
// ---------------------------------------------------------------------------

// chatRecover 是所有会话 goroutine 的兜底：panic 转成这个会话的失败，
// 绝不让一个会话的 bug 带崩整个进程。调用方 defer 它。
func (s *Service) chatRecover(sess *ChatSession) {
	if r := recover(); r != nil {
		s.chatFail(sess, fmt.Errorf("内部错误: %v", r), "你可以说「重试」。")
	}
}

// chatURLOf 锁内读会话网址。
func (s *Service) chatURLOf(sess *ChatSession) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sess.URL
}

// ensureJar 保证会话有 cookie jar：重启恢复的会话 Jar 为 nil，重跑前必须重建。
func (s *Service) ensureJar(sess *ChatSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess.Jar == nil {
		sess.Jar, _ = cookiejar.New(nil)
	}
}

// chatAppend 追加一条消息并落盘。
func (s *Service) chatAppend(sess *ChatSession, role, kind, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.Messages = append(sess.Messages, ChatMessage{
		Role: role, Kind: kind, Text: text, At: s.now().Unix(),
	})
	s.persistChatLocked(sess)
}

// chatProgress 追加一条进度消息（带阶段与步骤名）并落盘。
func (s *Service) chatProgress(sess *ChatSession, stage, step, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.Stage = stage
	sess.Messages = append(sess.Messages, ChatMessage{
		Role: ChatRoleAI, Kind: ChatKindProgress, Text: text, Step: step, At: s.now().Unix(),
	})
	s.persistChatLocked(sess)
}

// chatThinkingRunes 下发的思考片段上限：只保留最新的一段，前端滚动显示。
const chatThinkingRunes = 600

// setThinking 记录当前 LLM 调用已输出的片段尾部（仅内存，不落盘）；空串表示没有在输出的内容。
func (s *Service) setThinking(sess *ChatSession, text string) {
	s.mu.Lock()
	sess.Thinking = tailRunes(text, chatThinkingRunes)
	s.mu.Unlock()
}

// tailRunes 取字符串最后 n 个 rune。
func tailRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

// thinkingObserver 给流式 LLM 调用用的回调：把思考链 / 正文片段累积起来，节流（250ms）
// 写进会话的 Thinking，前端轮询时就能看到「AI 正在想什么」。LLM 调用结束后由调用方清空。
// 节流按真实时间而不是 s.now()：测试里时钟可能是固定的。
func (s *Service) thinkingObserver(sess *ChatSession) ai.DeltaObserver {
	var last time.Time
	acc := ""
	return func(reasoning, content string) {
		if reasoning != "" {
			acc += reasoning
		} else if content != "" {
			acc += content
		} else {
			return
		}
		now := time.Now()
		if !last.IsZero() && now.Sub(last) < 250*time.Millisecond {
			return
		}
		last = now
		s.setThinking(sess, acc)
	}
}

// chatDraftCard 追加草稿卡片消息并落盘（无论试跑成败，用户都能看到草稿）。
func (s *Service) chatDraftCard(sess *ChatSession, d *Draft) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.Messages = append(sess.Messages, ChatMessage{
		Role: ChatRoleAI, Kind: ChatKindDraft, Text: "规则草稿", Draft: d, At: s.now().Unix(),
	})
	s.persistChatLocked(sess)
}

// chatSetDraft 发布草稿与最终状态（ready/failed）。
func (s *Service) chatSetDraft(sess *ChatSession, d *Draft, status, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.Draft = d
	sess.Status = status
	sess.Error = errMsg
	s.persistChatLocked(sess)
}

// errorMessages 构造失败时的两条消息：人话 text + error 卡。
// hint 非空时接在 detail 后面（给用户下一步建议）。
func errorMessages(err error, hint string, at int64) []ChatMessage {
	title, detail, technical := humanizeError(err)
	if strings.TrimSpace(hint) != "" {
		detail = strings.TrimSpace(detail + "\n" + hint)
	}
	return []ChatMessage{
		{Role: ChatRoleAI, Kind: ChatKindText, Text: detail, At: at},
		{
			Role: ChatRoleAI, Kind: ChatKindCard, Text: title,
			Card: &ChatCard{Type: ChatCardError, Title: title, Detail: detail, Technical: technical},
			At:   at,
		},
	}
}

// chatAppendError 追加人话 text + error 卡（不改会话状态与并发位）。
func (s *Service) chatAppendError(sess *ChatSession, err error, hint string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.Messages = append(sess.Messages, errorMessages(err, hint, s.now().Unix())...)
	s.persistChatLocked(sess)
}

// chatFail 以失败结束当前一轮：状态 failed、人话 text + error 卡、顶层 error 放技术细节、
// 清并发位。hint 非空时接在人话后面（如剩余重试次数）。
func (s *Service) chatFail(sess *ChatSession, err error, hint string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	msgs := errorMessages(err, hint, s.now().Unix())
	sess.Status = ChatStatusFailed
	sess.Error = msgs[1].Card.Technical
	sess.Stage = ChatStageIdle
	sess.Thinking = ""
	sess.Messages = append(sess.Messages, msgs...)
	if s.chatRunningID == sess.ID {
		s.chatRunningID = ""
	}
	s.persistChatLocked(sess)
}

// chatEndRound 正常结束当前一轮（不改状态结论，只清阶段与并发位）。
func (s *Service) chatEndRound(sess *ChatSession, status, errMsg string) {
	s.mu.Lock()
	if status != "" {
		sess.Status = status
	}
	if errMsg != "" {
		sess.Error = errMsg
	}
	sess.Stage = ChatStageIdle
	sess.Thinking = ""
	if s.chatRunningID == sess.ID {
		s.chatRunningID = ""
	}
	s.persistChatLocked(sess)
	s.mu.Unlock()
}

// chatRelease 流水线正常收尾：清阶段与并发位（状态已由 chatSetDraft 定好）。
func (s *Service) chatRelease(sess *ChatSession) {
	s.mu.Lock()
	sess.Stage = ChatStageIdle
	sess.Thinking = ""
	if s.chatRunningID == sess.ID {
		s.chatRunningID = ""
	}
	s.persistChatLocked(sess)
	s.mu.Unlock()
}

// persistChatLocked 把会话落盘（Credentials/Jar 带 json:"-"，密文都不会出现）。
func (s *Service) persistChatLocked(sess *ChatSession) {
	sess.UpdatedAt = s.now().Unix()
	if err := os.MkdirAll(s.chatsDir, 0o700); err != nil {
		return
	}
	b, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(s.chatsDir, sess.ID+".json"), b, 0o600)
}

// recoverChats 启动恢复：还挂着 running 的会话按进度改判 ——
// 分析已产出（探测阶段中断）→ waiting 等用户「继续」；否则 failed（说「重试」可重开）。
// 凭据与 cookie jar 都不在盘上，一律清空（jar 在重跑前由 ensureJar 重建）。
func (s *Service) recoverChats() {
	entries, err := os.ReadDir(s.chatsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.chatsDir, e.Name()))
		if err != nil {
			continue
		}
		var sess ChatSession
		if err := json.Unmarshal(b, &sess); err != nil || sess.ID == "" {
			continue
		}
		if sess.Messages == nil {
			sess.Messages = []ChatMessage{}
		}
		if sess.Probes == nil {
			sess.Probes = []ProbeResult{}
		}
		sess.Jar = nil
		sess.Credentials = nil
		if sess.Status == ChatStatusRunning {
			if sess.Analysis != nil {
				sess.Status = ChatStatusWaiting
				sess.Error = ""
				sess.Messages = append(sess.Messages, ChatMessage{
					Role: ChatRoleAI, Kind: ChatKindText,
					Text: "程序重启过，上一轮中断了。回复「继续」我接着做。",
					At:   time.Now().Unix(),
				})
			} else {
				sess.Status = ChatStatusFailed
				sess.Error = "进程重启，会话中断"
				sess.Messages = append(sess.Messages, ChatMessage{
					Role: ChatRoleAI, Kind: ChatKindText,
					Text: "程序重启过，上一轮中断了。回复「重试」我重新开始，或换个网址再试。",
					At:   time.Now().Unix(),
				})
			}
		}
		sess.Stage = ChatStageIdle
		s.chats[sess.ID] = &sess
	}
}

// cloneChat 深拷贝会话（Credentials/Jar 不带出去）。
func cloneChat(c *ChatSession) *ChatSession {
	cp := *c
	cp.Messages = append([]ChatMessage(nil), c.Messages...)
	if cp.Messages == nil {
		cp.Messages = []ChatMessage{}
	}
	for i := range cp.Messages {
		if cp.Messages[i].Draft != nil {
			d := *cp.Messages[i].Draft
			d.Lint = append([]LintItem(nil), cp.Messages[i].Draft.Lint...)
			if d.Lint == nil {
				d.Lint = []LintItem{}
			}
			cp.Messages[i].Draft = &d
		}
		if cp.Messages[i].Card != nil {
			card := *cp.Messages[i].Card
			cp.Messages[i].Card = &card
		}
	}
	cp.Probes = append([]ProbeResult(nil), c.Probes...)
	if cp.Probes == nil {
		cp.Probes = []ProbeResult{}
	}
	if c.Analysis != nil {
		a := *c.Analysis
		cp.Analysis = &a
	}
	if c.Draft != nil {
		d := *c.Draft
		d.Lint = append([]LintItem(nil), c.Draft.Lint...)
		if d.Lint == nil {
			d.Lint = []LintItem{}
		}
		cp.Draft = &d
	}
	cp.Credentials = nil
	cp.Jar = nil
	return &cp
}

// tmpRun 为复用 explore 的 core 函数构造轻量视图：core 只依赖 URL/Note/Credentials。
func tmpRun(sess *ChatSession) *Run {
	return &Run{URL: sess.URL, Note: sess.Note, Credentials: sess.Credentials}
}

// chatCredNotePrefix 是「整句只是凭据」的用户消息前缀（前端只发 credentials 时落的文本）。
const chatCredNotePrefix = "[已提供凭据："

// credHidden 是凭据值在会话历史里的占位符：用户气泡里看到的就是它，其余文字原样保留。
const credHidden = "[凭据已隐藏]"

// 凭据形态判定。
//
// 原则（2026-12-07 用户定）：普通消息绝不隐藏 —— 网址、中文长句、带 cookie 字样的提问
// 都不是凭据，用户发了什么就显示什么；只有凭据值本身（整串 Cookie、「密码：值」、
// 超长 token）不进会话历史、不进 LLM 上下文。
// 旧判定「≥24 个连续非空白字符即凭据」对没有空格的中文句子必然误判
// （「网址 + 中文说明」整句被换成「含疑似凭据」），已废弃。
var (
	// credURLRe 匹配网址：带协议头 / www. 开头，或前面是空白、括号、后面带路径的
	// 无协议域名（bbs.xxx.com/forum-1-1.html）。网址没有空格、长度经常超过阈值，
	// 但它是用户要我访问的地址 —— 判定前用哨兵把它摘出来，判完放回。
	// 不带路径的裸域名不在这里处理（否则 JWT 这种带点的长串会被当成域名），
	// 由 credDomainRe 在不透明长串判定里放行。
	credURLRe = regexp.MustCompile(`(?i)(?:https?://|www\.)[^\s\x00<>"'（）【】《》，。；！？、“”‘’]+` +
		`|(^|[\s(（「【"'“‘])(?:[a-z0-9-]{1,63}\.)+[a-z]{2,24}/[^\s\x00<>"'（）【】《》，。；！？、“”‘’]*`)
	// credDomainRe 匹配一个整体就是域名的串（裸域名不是凭据）。
	credDomainRe = regexp.MustCompile(`^(?i:(?:[a-z0-9-]{1,63}\.)+[a-z]{2,24})$`)
	// credHeadedRe 匹配标头形凭据：cookie / 密码 / 账号 / token 等关键字后紧跟冒号或等号，
	// 值是从那里到行尾（或第一个中文字符）的 ASCII 起头的串。两个捕获组：
	// 1 关键字、2 分隔符（都保留），值紧随其后（遮蔽）。
	credHeadedRe = regexp.MustCompile(`(?i)(cookie|cookies|password|passwd|pwd|token|secret|` +
		`authorization|api[_-]?key|username|user[_-]?name|account|login|email|` +
		`密码|口令|令牌|密钥|账号|帐号|用户名|邮箱)(\s*[:=：]\s*)` +
		`[A-Za-z0-9._~!#$&*+,;=:%@/?'|\-]{4,}[^\r\n\x00\p{Han}，。；：！？、“”‘’]*`)
	// credKVChainRe 匹配键值对串 k=v; k2=v2（Cookie / 账号密码的典型形态，至少两段）。
	credKVChainRe = regexp.MustCompile(`[^\s\x00;=,，:："']{1,64}=[^\s\x00;,\r\n]{3,512}` +
		`(?:;[^\S\x00\r\n]*[^\s\x00;=,，:："']{1,64}=[^\s\x00;,\r\n]{1,512})+`)
	// credOpaqueRe 匹配不透明长串（≥32 位 Base64 / Hex / JWT 形态）。
	credOpaqueRe = regexp.MustCompile(`[A-Za-z0-9._+/=-]{32,}`)
)

// maskedUserText 把用户原文里的凭据值遮蔽成 credHidden，其余文字原样保留。
// creds 是已识别的凭据（结构化的或模型提取的，可 nil）：它们的值在原文里出现也一并遮掉。
func maskedUserText(text string, creds map[string]string) string {
	shielded, urls := shieldURLs(text)
	out := maskHeadedCreds(shielded)
	out = credKVChainRe.ReplaceAllString(out, credHidden)
	out = credOpaqueRe.ReplaceAllStringFunc(out, func(m string) string {
		// 短的裸域名（带数字的长子域名）不是 token，放行。
		if len(m) < 48 && credDomainRe.MatchString(m) {
			return m
		}
		if hasLetterAndDigit(m) {
			return credHidden
		}
		return m
	})
	for _, v := range creds {
		if credValueMaskable(v) {
			out = strings.ReplaceAll(out, v, credHidden)
		}
	}
	return restoreURLs(out, urls)
}

// shieldURLs 把网址换成哨兵（\x00序号\x00），判完凭据形态后由 restoreURLs 放回。
func shieldURLs(text string) (string, []string) {
	locs := credURLRe.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return text, nil
	}
	var b strings.Builder
	var urls []string
	last := 0
	for _, loc := range locs {
		start := loc[0]
		if len(loc) >= 4 && loc[2] >= 0 {
			start = loc[3] // 无协议分支：前导的空白/括号不属于网址
		}
		b.WriteString(text[last:start])
		urls = append(urls, text[start:loc[1]])
		b.WriteString("\x00" + strconv.Itoa(len(urls)-1) + "\x00")
		last = loc[1]
	}
	b.WriteString(text[last:])
	return b.String(), urls
}

// restoreURLs 是 shieldURLs 的逆操作。
func restoreURLs(text string, urls []string) string {
	for i, u := range urls {
		text = strings.ReplaceAll(text, "\x00"+strconv.Itoa(i)+"\x00", u)
	}
	return text
}

// maskHeadedCreds 遮蔽「cookie: 值」这类标头形凭据的值；关键字、分隔符和值末尾的空白保留。
func maskHeadedCreds(text string) string {
	locs := credHeadedRe.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		vStart, vEnd := loc[5], loc[1] // 值从第 2 组（分隔符）之后开始
		trimEnd := vEnd
		for trimEnd > vStart && (text[trimEnd-1] == ' ' || text[trimEnd-1] == '\t') {
			trimEnd--
		}
		b.WriteString(text[last:vStart])
		b.WriteString(credHidden)
		b.WriteString(text[trimEnd:vEnd])
		last = vEnd
	}
	b.WriteString(text[last:])
	return b.String()
}

// hasLetterAndDigit：不透明长串必须同时含字母和数字才算 token（纯字母的长单词、
// 纯数字的长编号不是）。
func hasLetterAndDigit(s string) bool {
	var letter, digit bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			letter = true
		}
	}
	return letter && digit
}

// credValueMaskable 判断已识别的凭据值要不要在原文里做精确替换：
// 含 = 或 ; 的（Cookie 形态）或 ≥6 位的 ASCII 串才遮；太短的、像一句中文的
// （模型幻觉出的「凭据」）不动，免得把用户的正常句子抠掉一块。
func credValueMaskable(v string) bool {
	if len([]rune(v)) < 4 {
		return false
	}
	if strings.ContainsAny(v, "=;") {
		return true
	}
	for i := 0; i < len(v); i++ {
		if v[i] > unicode.MaxASCII {
			return false
		}
	}
	return len([]rune(v)) >= 6
}
