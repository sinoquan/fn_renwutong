package server

// 对话式接入（P0.1）的 HTTP 层：五个 chat 接口 + accept 的真实入库实现。
//
// accept 链路（与既有建任务路径共用同一套落库模式）：
//  1. agent.AcceptChat 校验草稿试跑结论并乐观置 accepted；
//  2. 草稿 YAML 写 user_rules/<id>.yaml → reloadRules 热加载（优先级最高，
//     覆盖同名内置/在线规则并打警告）；
//  3. 自动创建任务：默认任务规格、每天一次、窗口 08:00-22:00、启用；
//     凭据逐字段加密（AAD 绑 taskId，与 handleCreateTask 逐字同模式）；
//  4. 试跑 success/already → SetTaskVerified(true)；
//  5. 成功 MarkChatAccepted / 任一步失败 ChatAcceptRollback + 尽力恢复现场。
//
// 凭据安全：凭据经 agent.PeekCredentials 从内存读出，立即加密落库；
// accept 成功后 ClearCredentials —— 明文的生命周期就此结束。

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"renwutong/internal/agent"
	"renwutong/internal/model"
	"renwutong/internal/scheduler"
	"renwutong/internal/sites"

	"gopkg.in/yaml.v3"
)

// userRulesDirName 是用户 AI 生成规则的目录名（相对数据目录）。
// 加载优先级最高：user_rules > 数据目录 rules/ > 包内（cmd/main.go 与
// reloadRules 都按这个顺序注册，后注册覆盖先注册）。
const userRulesDirName = "user_rules"

// userRulesDir 返回 user_rules 目录的绝对路径。
func (s *Server) userRulesDir() string { return filepath.Join(s.dataDir, userRulesDirName) }

// chatView 是 GET /api/agent/chat/{id} 的响应体（契约字段名逐字一致）。
type chatView struct {
	ID        string              `json:"id"`
	URL       string              `json:"url"`
	Status    string              `json:"status"`
	Stage     string              `json:"stage"`
	Messages  []agent.ChatMessage `json:"messages"`
	Draft     *agent.Draft        `json:"draft,omitempty"`
	TaskID    int64               `json:"taskId,omitempty"`
	RuleID    string              `json:"ruleId,omitempty"`
	Error     string              `json:"error,omitempty"`
	CreatedAt int64               `json:"createdAt"`
	UpdatedAt int64               `json:"updatedAt"`
	// Thinking 是当前这一轮 LLM 正在输出的片段（思考链/正文尾部）；只在处理中有值，
	// 让用户看得到「AI 正在想什么」，而不是盯着一句话等两分钟。
	Thinking string `json:"thinking,omitempty"`
}

// toChatView 会话快照转响应体。
func toChatView(c *agent.ChatSession) chatView {
	return chatView{
		ID: c.ID, URL: c.URL, Status: c.Status, Stage: c.Stage,
		Messages: c.Messages, Draft: c.Draft,
		TaskID: c.TaskID, RuleID: c.RuleID, Error: c.Error,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
		Thinking: c.Thinking,
	}
}

// handleChatStart 创建会话。409 时响应体带运行中会话 id（契约：409=有会话在跑带 id；
// 附 runningId 同值字段，两种读取方式都成立）。
func (s *Server) handleChatStart(w http.ResponseWriter, r *http.Request) {
	var req agent.ChatStartRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	id, err := s.agentSvc.StartChat(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, agent.ErrChatBusy):
			writeJSON(w, 409, map[string]string{
				"error":     err.Error(),
				"id":        s.agentSvc.ChatRunningID(),
				"runningId": s.agentSvc.ChatRunningID(),
			})
		case errors.Is(err, agent.ErrNoSettings):
			fail(w, 400, err.Error())
		default:
			fail(w, 400, err.Error())
		}
		return
	}
	writeJSON(w, 200, map[string]string{"id": id})
}

// handleChatStatus 是前端轮询入口：全量消息历史 + 状态 + 草稿卡片。
func (s *Server) handleChatStatus(w http.ResponseWriter, r *http.Request) {
	c, ok := s.agentSvc.Chat(r.PathValue("id"))
	if !ok {
		fail(w, 404, "会话不存在")
		return
	}
	writeJSON(w, 200, toChatView(c))
}

// handleChatReply 用户回复：{text, credentials?}。409=正在处理中（带运行中会话 id）。
func (s *Server) handleChatReply(w http.ResponseWriter, r *http.Request) {
	var req agent.ChatReplyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	if err := s.agentSvc.ReplyChat(r.Context(), r.PathValue("id"), req); err != nil {
		switch {
		case errors.Is(err, agent.ErrChatBusy):
			writeJSON(w, 409, map[string]string{
				"error":     err.Error(),
				"id":        s.agentSvc.ChatRunningID(),
				"runningId": s.agentSvc.ChatRunningID(),
			})
		case errors.Is(err, agent.ErrNotFound):
			fail(w, 404, "会话不存在")
		default:
			fail(w, 400, err.Error())
		}
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleChatAccept 确认入库：草稿写 user_rules → 热加载 → 自动建任务 → {ok, taskId}。
func (s *Server) handleChatAccept(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// 可选 body {name}：任务名（账号名）。解析失败按空处理 —— 契约里它是可选的。
	var req struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	cp, err := s.agentSvc.AcceptChat(id)
	if err != nil {
		switch {
		case errors.Is(err, agent.ErrNotFound):
			fail(w, 404, "会话不存在")
		default:
			fail(w, 400, err.Error())
		}
		return
	}
	taskID, ruleID, aerr := s.acceptChatSession(cp, strings.TrimSpace(req.Name))
	if aerr != nil {
		// 入库失败必须回滚到 ready —— 乐观置位的 accepted 不能停在这里。
		_ = s.agentSvc.ChatAcceptRollback(id, shortErrMsg(aerr))
		fail(w, 500, "入库失败："+shortErrMsg(aerr))
		return
	}
	// 入库成功：凭据生命周期结束（内存清空），结果写回会话。
	s.agentSvc.ClearCredentials(id)
	_ = s.agentSvc.MarkChatAccepted(id, taskID, ruleID)
	writeJSON(w, 200, map[string]any{"ok": true, "taskId": taskID, "ruleId": ruleID})
}

// handleChatContribute 生成投稿包 markdown → {ok, content}。
func (s *Server) handleChatContribute(w http.ResponseWriter, r *http.Request) {
	content, err := s.agentSvc.ContributeChat(r.PathValue("id"))
	if err != nil {
		switch {
		case errors.Is(err, agent.ErrNotFound):
			fail(w, 404, "会话不存在")
		default:
			fail(w, 400, err.Error())
		}
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "content": content})
}

// handleChatList 会话列表（P0.2 多会话）：合并内存活跃会话与磁盘历史，
// UpdatedAt 倒序、最多 100 条。前端「AI 助手」的会话切换/历史回看入口。
// 路由 /api/agent/chat/list 是字面段，ServeMux 按特异度匹配，优先于 /{id}。
func (s *Server) handleChatList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"sessions": s.agentSvc.ListChatSummaries()})
}

// shortErrMsg 压缩错误文案（响应与消息里的可读短句）。
func shortErrMsg(err error) string {
	return strings.TrimSpace(shortMsgStr(err.Error()))
}

// shortMsgStr 截短一段错误文本（server 侧的轻量实现，避免依赖 agent 内部函数）。
func shortMsgStr(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return string(r)
}

// ---------------------------------------------------------------------------
// accept 真实入库
// ---------------------------------------------------------------------------

// acceptChatSession 把一条已确认的 AI 草稿真实入库，返回 (taskID, ruleID)。
// 任何失败都会尽力恢复现场（恢复被覆盖的旧规则文件 / 注销 / 重载），并返回 error。
func (s *Server) acceptChatSession(cp *agent.ChatSession, taskName string) (int64, string, error) {
	yamlText := strings.TrimSpace(cp.Draft.YAML)
	var pack sites.RulePack
	if err := yaml.Unmarshal([]byte(yamlText), &pack); err != nil {
		return 0, "", fmt.Errorf("草稿 YAML 解析失败: %w", err)
	}
	ruleID := strings.TrimSpace(pack.ID)
	if ruleID == "" {
		return 0, "", fmt.Errorf("草稿缺少规则 ID")
	}

	// ① 写 user_rules/<id>.yaml（0600）。同名文件覆盖 = 用户重新确认用新稿；
	// 旧内容先存下来，失败时恢复，绝不把用户规则库写坏一半。
	dir := s.userRulesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, "", fmt.Errorf("创建 user_rules 目录失败: %w", err)
	}
	path := filepath.Join(dir, ruleID+".yaml")
	var oldContent []byte
	hadOld := false
	if b, err := os.ReadFile(path); err == nil {
		oldContent = b
		hadOld = true
	} else if _, statErr := os.Stat(path); statErr == nil {
		// 读失败但文件存在：不覆盖 —— 宁可拒绝也不毁掉既有内容。
		return 0, "", fmt.Errorf("规则文件存在但无法读取，拒绝覆盖")
	}
	if err := os.WriteFile(path, []byte(yamlText), 0o600); err != nil {
		return 0, "", fmt.Errorf("写入规则文件失败: %w", err)
	}

	// 回滚动作：恢复旧文件（或删除新文件）→ 重新加载规则（恢复旧注册）。
	rollback := func() {
		if hadOld {
			_ = os.WriteFile(path, oldContent, 0o600)
		} else {
			_ = os.Remove(path)
		}
		s.reloadRules()
	}

	// ② 热加载：reloadRules 会按优先级注册 user_rules（并做任务绑定同步）。
	// 注册失败（草稿解析不出合法 RulePack）在这里暴露。
	s.reloadRules()
	site, ok := s.reg.Get(ruleID)
	if !ok {
		rollback()
		return 0, "", fmt.Errorf("规则热加载失败：%s 没有出现在注册表里", ruleID)
	}
	if info := site.Info(); info.Source != "user_ai" {
		// 理论上不可能（user_rules 里最后注册的一定是我们刚写的文件），
		// 出现即说明加载链有问题，如实拒绝而不是静默用错规则。
		rollback()
		return 0, "", fmt.Errorf("规则来源标记异常（%s），拒绝入库", info.Source)
	}

	// ③ 建任务（默认任务规格、每天一次、启用）。凭据从会话内存读出，逐字段加密。
	creds, _ := s.agentSvc.PeekCredentials(cp.ID)
	fields := map[string]string{}
	for k, v := range creds {
		if strings.TrimSpace(v) != "" {
			fields[k] = v
		}
	}
	// 草稿声明 required 的凭据必须有值，否则建出来的任务第一天就是 not_login。
	for _, f := range site.Fields() {
		if f.Required && strings.TrimSpace(fields[f.Key]) == "" {
			rollback()
			return 0, "", fmt.Errorf("缺少必需凭据「%s」，请先在聊天里提供", f.Label)
		}
	}
	specs := specsFor(site)
	spec, found := defaultSpecOf(specs, site)
	if !found {
		rollback()
		return 0, "", fmt.Errorf("草稿没有可执行的任务规格")
	}
	fp := siteFingerprint(site, fields)
	n, err := s.st.CountTaskBinding(pack.ID, fp, spec.Key, 0)
	if err != nil {
		rollback()
		return 0, "", fmt.Errorf("校验任务是否重复失败: %w", err)
	}
	if n > 0 {
		rollback()
		return 0, "", fmt.Errorf("该账号的「%s」任务已存在，不能重复创建", spec.Name)
	}
	win := sites.TaskTypeDefaultWindow(spec.Type)
	ws, we := win[0], win[1]
	runs := sites.TaskTypeDefaultRuns(spec.Type)
	next, day := scheduler.NextRunAt(ws, we, time.Now(), runs, 0)

	var taskID int64
	err = s.st.WithTx(func(tx *sql.Tx) error {
		id, err := s.st.CreateTaskTx(tx, pack.ID, taskName, spec.Key, spec.Type, fp,
			runs, false, "daily", ws, we, map[string]string{}, 0, "")
		if err != nil {
			return err
		}
		enc := map[string]string{}
		for fk, fv := range fields {
			// AAD 绑 taskId：与 handleCreateTask 完全同模式，任何一处走样
			// 都会造出「有任务行但凭据解不开」的半成品。
			e, encErr := s.key.Encrypt(id, fk, fv)
			if encErr != nil {
				return fmt.Errorf("凭据加密失败: %w", encErr)
			}
			enc[fk] = e
		}
		if len(enc) > 0 {
			if err := s.st.UpdateTaskFieldsTx(tx, id, enc); err != nil {
				return err
			}
		}
		if err := s.st.FinishRunTx(tx, id, "", "", next, day, 0); err != nil {
			return err
		}
		taskID = id
		return nil
	})
	if err != nil {
		rollback()
		return 0, "", err
	}
	// ④ 来源与验证标记。失败只记日志：任务已建成是事实，不因标记失败回滚。
	if err := s.st.SetTaskSource(taskID, "user_ai"); err != nil {
		slog.Warn("标记任务来源失败", "task", taskID, "err", err)
	}
	if cp.Draft.Trial.Status == model.StatusSuccess || cp.Draft.Trial.Status == model.StatusAlready {
		if err := s.st.SetTaskVerified(taskID, true); err != nil {
			slog.Warn("标记任务已验证失败", "task", taskID, "err", err)
		}
	}
	slog.Info("AI 规则已入库", "rule", ruleID, "task", taskID, "taskKey", spec.Key)
	return taskID, ruleID, nil
}

// defaultSpecOf 取默认任务规格：优先 defaultKey 对应项，否则第一条。
func defaultSpecOf(specs []model.TaskSpec, site sites.Site) (model.TaskSpec, bool) {
	if len(specs) == 0 {
		return model.TaskSpec{}, false
	}
	def := defaultKeyOf(site)
	for _, sp := range specs {
		if sp.Key == def {
			return sp, true
		}
	}
	return specs[0], true
}
