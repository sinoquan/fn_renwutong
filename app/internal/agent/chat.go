// Package agent 的对话式多轮引导（P0.1 改版核心）：用户把站点丢给 AI，AI 分轮引导
// （要什么凭据、生成草稿、试跑结论），草稿确认后由 server 层真实入库。
//
// 会话状态（契约值逐字一致：running|waiting|ready|failed|accepted）：
//
//	running → (开场分析，需要凭据) waiting → (收到凭据) running → ready
//	running → (试跑失败) failed → (用户反馈重试，预算 2 次) running → …
//	ready  → (用户确认入库) accepted
//	任何一步失败 → failed（消息里给中文原因，绝不造假成功）
//
// 凭据安全（与 explore 同级硬约束）：
//   - 凭据只存内存（json:"-"），绝不落盘、绝不下发、绝不进日志；
//   - 用户在文本里贴的凭据，LLM 只在当轮一次性看到（它要负责提取），
//     存盘的用户消息一律脱敏成「[已提供凭据：xxx（值已隐藏）]」；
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
	"strconv"
	"strings"
	"time"

	"renwutong/internal/ai"
	"renwutong/internal/model"
)

// 会话状态（API 契约字段值，逐字一致）。
const (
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

// ChatMessage 是会话里的一条消息。HasCreds 不下发：它只是历史构建的脱敏标记。
type ChatMessage struct {
	Role string `json:"role"` // ai | user
	Kind string `json:"kind"` // text | progress | draft | card
	Text string `json:"text"`
	Step string `json:"step,omitempty"` // progress 消息对应的步骤名（中文）
	// Draft 仅 kind=draft 时有值：草稿卡片（yaml/lint/trial）。
	Draft *Draft `json:"draft,omitempty"`
	// HasCreds 标记「这条消息已脱敏」。构建 LLM 历史时替换成统一占位符。
	HasCreds bool  `json:"-"`
	At       int64 `json:"at"`
}

// ChatSession 是一个对话式接入会话。
// Credentials 与 Jar 只在内存（json:"-"）：值绝不落盘、绝不下发。
type ChatSession struct {
	ID       string        `json:"id"`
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

	Credentials map[string]string `json:"-"`
	Jar         http.CookieJar    `json:"-"`
}

// ChatStartRequest 是 POST /api/agent/chat 的入参：text 是用户丢的任意文本
// （含 URL，也可能夹带其他话），站点地址从里面提取。
type ChatStartRequest struct {
	Text string `json:"text"`
}

// ChatReplyRequest 是 POST /api/agent/chat/:id/reply 的入参。
// credentials 结构化字段优先；text 里贴的 cookie 由 LLM 提取兜底。
type ChatReplyRequest struct {
	Text        string            `json:"text"`
	Credentials map[string]string `json:"credentials"`
}

// chatTurn 是对话轮 LLM 输出的结构（chatSystemPrompt 约定）。
type chatTurn struct {
	Reply string `json:"reply"`
	// Retry 为 true 表示模型判断用户在反馈草稿问题，需要重试生成。
	Retry bool `json:"retry"`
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
// Service 扩展：发起 / 回复 / 读取 / 入库回写 / 投稿
// ---------------------------------------------------------------------------

// StartChat 创建一个会话并立即开跑「访问站点+分析页面」首轮。
// 与 explore.Start 同样的并发闸门模式：单并发，第二个 409（ErrChatBusy）。
func (s *Service) StartChat(_ context.Context, req ChatStartRequest) (string, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return "", fmt.Errorf("请描述要接入的站点（把网址发给我）")
	}
	u := extractSiteURL(text)
	if u == "" {
		return "", fmt.Errorf("没看懂站点地址：请发一条以 http:// 或 https:// 开头的网址")
	}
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
		Note:        truncateRunes(text, chatTextLimit),
		Status:      ChatStatusRunning,
		Stage:       ChatStageAnalyze,
		Messages:    []ChatMessage{},
		RetryBudget: chatRetryBudget,
		CreatedAt:   now.Unix(),
		UpdatedAt:   now.Unix(),
		Jar:         jar,
	}
	// 用户首句先按原文暂存为 Note（可能含凭据）：开场跑完会做一次脱敏回写。
	sess.Messages = append(sess.Messages, ChatMessage{
		Role: ChatRoleUser, Kind: ChatKindText, Text: truncateRunes(text, chatTextLimit), At: now.Unix(),
	})
	s.chats[sess.ID] = sess
	s.chatRunningID = sess.ID
	s.persistChatLocked(sess)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), chatTimeout)
	go func() {
		defer cancel()
		s.chatOpen(ctx, sess, set)
	}()
	return sess.ID, nil
}

// ReplyChat 处理用户的一轮回复：结构化凭据走探测→草稿→试跑流水线，
// 纯文本走 LLM 对话轮（它可以提取凭据、请求重试、或只是回答问题）。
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
		return fmt.Errorf("该会话已确认入库，如需重新接入请开新会话")
	}
	if s.chatRunningID != "" {
		s.mu.Unlock()
		return ErrChatBusy
	}
	now := s.now()
	// prevStatus 是这一轮开始前的状态：对外一律置 running（本轮在处理中），
	// 轮内用 prevStatus 判断能否重试、轮结束恢复到它。
	prevStatus := sess.Status
	withCreds := false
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
		sess.Messages = append(sess.Messages, ChatMessage{
			Role: ChatRoleUser, Kind: ChatKindText,
			Text:     "[已提供凭据：" + strings.Join(names, "、") + "（值已隐藏）]",
			HasCreds: true, At: now.Unix(),
		})
		sess.Stage = ChatStageProbe
		withCreds = true
	}
	sess.Status = ChatStatusRunning
	sess.Error = ""
	s.chatRunningID = sess.ID
	s.persistChatLocked(sess)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), chatTimeout)
	go func() {
		defer cancel()
		if withCreds {
			s.chatPipeline(ctx, sess, set, "")
		} else {
			s.chatActionTurn(ctx, sess, set, truncateRunes(text, chatTextLimit), prevStatus)
		}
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
		return nil, fmt.Errorf("该会话已确认入库")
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

// MarkChatAccepted 把入库结果写回会话（任务 ID + 规则 ID），并给用户一条确认消息。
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
		Text: fmt.Sprintf("规则已入库（%s），并创建了每日任务 #%d，窗口 08:00-22:00。到「任务」页就能看到它。", ruleID, taskID),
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
		Text: "入库失败：" + reason + "。草稿还在，可以直接再试一次。",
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

// normalizeCreds 复制并清洗一份凭据：去空键空值、修剪空白。
func normalizeCreds(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range in {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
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

// extractSiteURL 从任意文本里提取站点地址：http(s):// 开头的词优先，
// 其次 www.xxx 形式（补 https://）。找不到返回空串。
func extractSiteURL(text string) string {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '，' || r == '、' || r == '　'
	})
	for _, f := range fields {
		f = strings.Trim(f, "\"'“”()（）<>，。；！？,.;!?")
		low := strings.ToLower(f)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			return f
		}
	}
	for _, f := range fields {
		f = strings.Trim(f, "\"'“”()（）<>，。；！？,.;!?")
		low := strings.ToLower(f)
		if strings.HasPrefix(low, "www.") && strings.Contains(low[4:], ".") {
			return "https://" + f
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// 首轮：访问站点 + 分析页面 + 开场引导
// ---------------------------------------------------------------------------

// chatOpen 是会话的第一轮：访问 + 分析 → 开场消息 → 需要凭据则 waiting 等用户，
// 不需要则直接进探测→草稿流水线。
func (s *Service) chatOpen(ctx context.Context, sess *ChatSession, set AISettings) {
	llm := s.factory(set)
	mainHost := mainDomain(sess.URL)
	allowed := []string{mainHost}

	s.chatProgress(sess, ChatStageAnalyze, StepVisit, "正在访问站点…")
	home, err := fetchPage(ctx, s.nc, sess.URL, allowed, sess.Jar, nil)
	if err != nil {
		s.chatFail(sess, "访问站点失败："+shortMsg(err.Error()),
			"这个地址现在打不开（"+shortMsg(err.Error())+"）。可以稍后回复「继续」让我再试，或确认一下地址是否正确。")
		return
	}
	s.chatProgress(sess, ChatStageAnalyze, StepAnalyze, fmt.Sprintf("已访问站点（HTTP %d），AI 正在分析页面结构…", home.status))
	an, aerr := s.analyzePage(ctx, llm, tmpRun(sess), home.body)
	if aerr != nil {
		s.chatFail(sess, "AI 分析失败："+shortMsg(aerr.Error()),
			"AI 没能分析这个页面（"+shortMsg(aerr.Error())+"）。可以稍后回复「继续」让我再试。")
		return
	}
	// 分析结果持锁发布；用户首句可能带凭据，这里顺带脱敏回写。
	uncensored := maskedUserText(sess.Note, nil)
	userMasked := uncensored != sess.Note
	s.mu.Lock()
	sess.Analysis = &an
	sess.Note = uncensored
	for i := range sess.Messages {
		if sess.Messages[i].Role == ChatRoleUser && sess.Messages[i].Kind == ChatKindText {
			sess.Messages[i].Text = uncensored
			sess.Messages[i].HasCreds = userMasked
		}
	}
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
		intro.WriteString("要完成打卡，我还需要你的登录凭据：\n")
		for _, f := range an.FieldsNeeded {
			label := firstNonEmpty(f.Label, f.Key)
			line := "· " + label + "：" + firstNonEmpty(f.Why, "任务接口需要")
			if label != f.Key {
				line += "（字段名 " + f.Key + "）"
			}
			intro.WriteString(line + "\n")
		}
		intro.WriteString("\n直接把值贴出来回复我就行；凭据只保存在本机，不会出现在聊天记录里。")
		s.chatAppend(sess, ChatRoleAI, ChatKindText, intro.String())
		s.chatEndRound(sess, ChatStatusWaiting, "")
		return
	}
	intro.WriteString("看起来这个站不需要凭据，我直接开始生成规则草稿。")
	s.chatAppend(sess, ChatRoleAI, ChatKindText, intro.String())
	s.chatPipeline(ctx, sess, set, "")
}

// ---------------------------------------------------------------------------
// 流水线：探测 → 草稿 → 验证（开场与重试共用）
// ---------------------------------------------------------------------------

// chatPipeline 是探测→草稿→试跑的公共后半段。调用方保证分析已就绪
// （会话凭据缺失时不要进这里）。feedback 非空表示用户反馈驱动的重试。
func (s *Service) chatPipeline(ctx context.Context, sess *ChatSession, set AISettings, feedback string) {
	llm := s.factory(set)
	mainHost := mainDomain(sess.URL)
	allowed := []string{mainHost}

	// 1. 探测接口（带凭据；上一轮结果不复用——凭据或站点状态可能已变化）。
	s.chatProgress(sess, ChatStageProbe, StepProbe, "正在探测任务接口…")
	probes := s.probeHints(ctx, tmpRun(sess), allowed, sess.Jar, sess.Analysis.SigninHints)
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
	yamlText, err := s.draftCore(ctx, llm, tmpRun(sess), sess.Analysis, probes, feedback)
	if err != nil {
		s.chatFail(sess, "AI 生成规则失败："+shortMsg(err.Error()),
			"草稿生成失败了（"+shortMsg(err.Error())+"）。可以回复一句哪里不满意，我还有 "+strconv.Itoa(sess.RetryBudget)+" 次重试机会。")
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
				"\n\n确认没问题就点「确认入库」，我会把它存成你自己的规则并创建每日任务；有问题直接回复哪里不对，我来改。")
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

// chatActionTurn 处理用户的一轮文本：送最近 20 条历史给 LLM，
// 按它的动作分派（提取凭据 / 重试草稿 / 纯回复）。
// prevStatus 是本轮开始前的会话状态：重试判断与轮末恢复都以它为准。
func (s *Service) chatActionTurn(ctx context.Context, sess *ChatSession, set AISettings,
	userText, prevStatus string) {
	llm := s.factory(set)
	// 本轮用户原文临时拼进上下文（LLM 要看到原文才能提取凭据）；
	// 存盘版本按解析结果脱敏 —— 凭据值绝不进会话历史。
	history := s.chatHistoryForLLM(sess)
	history = append(history, ai.Message{Role: ChatRoleUser, Content: userText})

	raw, err := llm.Chat(ctx, ai.ChatRequest{
		System:      chatSystemPrompt(sess),
		Messages:    history,
		Temperature: 0.3,
		MaxTokens:   1200,
	})
	if err != nil {
		// LLM 挂了不判死会话：如实回一句，用户可以再发。
		s.chatAppend(sess, ChatRoleAI, ChatKindText,
			"AI 暂时没连上（"+shortMsg(err.Error())+"）。请稍后再发一次。")
		s.chatEndRound(sess, prevStatus, "")
		return
	}
	turn, perr := ParseChatTurn(raw)
	reply := ""
	if perr != nil {
		// 解析失败：把原文裁剪后当回复兜底 —— 绝不静默吞掉模型的话。
		reply = truncateRunes(strings.TrimSpace(raw), 1200)
		if reply == "" {
			reply = "（AI 返回了无法解析的内容，请再发一次）"
		}
	} else {
		reply = strings.TrimSpace(turn.Reply)
		if reply == "" {
			reply = "好的。"
		}
	}

	// 凭据提取：LLM 返回的凭据 + 文本脱敏判定。
	extracted := normalizeCreds(turn.Credentials)
	masked := maskedUserText(userText, extracted)
	credNames := credentialNames(extracted)

	s.mu.Lock()
	sess.Messages = append(sess.Messages, ChatMessage{
		Role: ChatRoleUser, Kind: ChatKindText, Text: masked,
		HasCreds: len(extracted) > 0, At: s.now().Unix(),
	})
	sess.Messages = append(sess.Messages, ChatMessage{
		Role: ChatRoleAI, Kind: ChatKindText, Text: reply, At: s.now().Unix(),
	})
	if len(extracted) > 0 {
		if sess.Credentials == nil {
			sess.Credentials = map[string]string{}
		}
		for k, v := range extracted {
			sess.Credentials[k] = v
		}
		s.persistChatLocked(sess)
		s.mu.Unlock()
		// 用户文本里贴了凭据且模型提取成功 → 直接进流水线。
		s.chatAppend(sess, ChatRoleAI, ChatKindProgress,
			"收到凭据（"+strings.Join(credNames, "、")+"），开始探测与生成草稿…")
		s.chatPipeline(ctx, sess, set, "")
		return
	}
	s.persistChatLocked(sess)
	s.mu.Unlock()

	// 重试分派：模型请求重试且预算未耗尽、本轮开始前不在处理中。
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
	s.chatEndRound(sess, prevStatus, "")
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
//   - 带凭据的用户消息一律替换成占位符（凭据值绝不进 LLM 上下文）；
//   - 草稿卡片折叠成一行结论（YAML 太长会挤爆上下文）；
//   - 进度消息保留（模型需要知道后台做到哪一步了）。
func (s *Service) chatHistoryForLLM(sess *ChatSession) []ai.Message {
	s.mu.Lock()
	msgs := make([]ChatMessage, len(sess.Messages))
	copy(msgs, sess.Messages)
	s.mu.Unlock()
	if len(msgs) > chatHistoryLimit {
		msgs = msgs[len(msgs)-chatHistoryLimit:]
	}
	out := make([]ai.Message, 0, len(msgs))
	for _, m := range msgs {
		switch {
		case m.Kind == ChatKindDraft:
			out = append(out, ai.Message{Role: ChatRoleAI, Content: "[已生成规则草稿卡片（YAML+试跑结论），详见系统提示里的最新结论]"})
		case m.Kind == ChatKindCard:
			out = append(out, ai.Message{Role: ChatRoleAI, Content: m.Text})
		case m.HasCreds:
			out = append(out, ai.Message{Role: m.Role, Content: "[用户已提供凭据，值保密]"})
		default:
			out = append(out, ai.Message{Role: m.Role, Content: m.Text})
		}
	}
	return out
}

// chatSystemPrompt 是对话轮的系统提示：动作约定 + 会话上下文（状态/探测摘要）。
func chatSystemPrompt(sess *ChatSession) string {
	var sb strings.Builder
	sb.WriteString(`你是任务通的接入助手，正在聊天里帮用户把一个站点接入自动打卡。
你能做的动作：
1. 用中文简短回答用户的问题、解释草稿结论；
2. 用户贴了凭据（Cookie/Token 等键值）时，把它整理进 credentials 字段返回；
3. 用户指出草稿有问题时，置 retry=true 并用 feedback 概括要修正什么。

只输出一个 JSON 对象，不要围栏、不要解释文字：
{"reply": "给用户看的中文回复（必填）", "retry": false, "feedback": "retry=true 时给生成器的修正要点", "credentials": {"字段名": "值"}, "needCredentials": ["还缺的凭据字段名"]}

规则：
- reply 必须有值；retry 只在用户明确反馈草稿问题时才为 true。
- 用户贴的凭据要完整整理进 credentials（键名用小写英文，如 cookie）；整理不出来就在 reply 里教用户怎么贴。
- 绝不编造凭据值；绝不主动复述用户贴过的凭据内容。
- 绝不输出规则 YAML —— 草稿由专门的生成环节产出。
`)
	sb.WriteString("\n当前会话上下文：\n")
	sb.WriteString("站点地址：" + sess.URL + "\n")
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

// chatFail 以失败结束当前一轮：状态 failed、中文原因进消息、清并发位。
func (s *Service) chatFail(sess *ChatSession, logDetail, userText string) {
	s.mu.Lock()
	sess.Status = ChatStatusFailed
	sess.Error = logDetail
	sess.Stage = ChatStageIdle
	sess.Messages = append(sess.Messages, ChatMessage{
		Role: ChatRoleAI, Kind: ChatKindText, Text: userText, At: s.now().Unix(),
	})
	if s.chatRunningID == sess.ID {
		s.chatRunningID = ""
	}
	s.persistChatLocked(sess)
	s.mu.Unlock()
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
// 分析已产出（探测阶段中断）→ waiting 等用户「继续」；否则 failed。
// 凭据与 cookie jar 都不在盘上，一律清空。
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
			} else {
				sess.Status = ChatStatusFailed
				sess.Error = "进程重启，会话中断"
			}
			sess.Messages = append(sess.Messages, ChatMessage{
				Role: ChatRoleAI, Kind: ChatKindText,
				Text: "程序重启过，上一轮中断了。直接回复「继续」，我接着做。",
				At:   time.Now().Unix(),
			})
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

// maskedUserText 把用户原文里的凭据形态脱敏成占位文本。
// creds 是解析出的凭据（可 nil）：文本里只要长得像凭据（cookie 头/键值串/长 token）
// 就整段替换 —— 宁可多脱敏一段话，也不让凭据值进会话历史。
func maskedUserText(text string, creds map[string]string) string {
	names := credentialNames(creds)
	if len(names) == 0 {
		// 没有结构化凭据：文本形态可疑（含 cookie 字样或长连续 token）也脱敏。
		low := strings.ToLower(text)
		if strings.Contains(low, "cookie") || containsLongToken(text) {
			return "[用户消息含疑似凭据，已隐藏]"
		}
		return text
	}
	return "[已提供凭据：" + strings.Join(names, "、") + "（值已隐藏）]"
}

// containsLongToken 判断文本里是否有 ≥24 连续非空白字符（cookie/token 的典型形态）。
func containsLongToken(text string) bool {
	n := 0
	for _, r := range text {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			n = 0
			continue
		}
		n++
		if n >= 24 {
			return true
		}
	}
	return false
}
