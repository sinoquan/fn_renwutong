package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"renwutong/internal/agent"
	"renwutong/internal/ai"
	"renwutong/internal/crypto"
	"renwutong/internal/store"
)

// aiSettingsProvider 把设置表 + keyring 适配成 agent.SettingsProvider。
//
// 凭据安全：API Key 沿用现有 keyring 的字段级加密落盘（AAD 绑定 task=0、
// 字段名 aiApiKey），永不明文落盘；GET 接口只回传 hasKey 布尔位，绝不回传明文。
type aiSettingsProvider struct {
	st  *store.Store
	key *crypto.Keyring
}

// aiAPIKeyField 是 API Key 在 keyring 里的字段名（AAD 的一部分）。
const aiAPIKeyField = "aiApiKey"

// AISettings 读出 AI 接入配置。key 解密失败不算致命：返回已读到的部分 + 错误，
// 由调用方决定怎么提示（测试接口照常能给用户一句人话）。
func (p aiSettingsProvider) AISettings() (agent.AISettings, error) {
	s := agent.AISettings{
		BaseURL: strings.TrimSpace(p.st.GetSetting("aiBaseUrl", "")),
		Model:   strings.TrimSpace(p.st.GetSetting("aiModel", "")),
	}
	enc := p.st.GetSetting("aiApiKeyEnc", "")
	if enc == "" {
		return s, nil
	}
	k, err := p.key.Decrypt(0, aiAPIKeyField, enc)
	if err != nil {
		return s, errors.New("AI API Key 解密失败，请到设置里重新保存一次")
	}
	s.APIKey = k
	return s, nil
}

// handleGetAISettings 返回 AI 接入配置。key 永不回传明文，只回传 hasKey。
func (s *Server) handleGetAISettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"baseUrl": strings.TrimSpace(s.st.GetSetting("aiBaseUrl", "")),
		"model":   strings.TrimSpace(s.st.GetSetting("aiModel", "")),
		"hasKey":  s.st.GetSetting("aiApiKeyEnc", "") != "",
	})
}

// handlePutAISettings 保存 AI 接入配置。apiKey 空串 = 不修改已存值。
func (s *Server) handlePutAISettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BaseURL string `json:"baseUrl"`
		APIKey  string `json:"apiKey"`
		Model   string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	if v := strings.TrimSpace(req.BaseURL); v != "" {
		if err := s.st.SetSetting("aiBaseUrl", v); err != nil {
			fail(w, 500, "保存失败："+err.Error())
			return
		}
	}
	if v := strings.TrimSpace(req.Model); v != "" {
		if err := s.st.SetSetting("aiModel", v); err != nil {
			fail(w, 500, "保存失败："+err.Error())
			return
		}
	}
	if v := strings.TrimSpace(req.APIKey); v != "" {
		enc, err := s.key.Encrypt(0, aiAPIKeyField, v)
		if err != nil {
			fail(w, 500, "API Key 加密失败")
			return
		}
		if err := s.st.SetSetting("aiApiKeyEnc", enc); err != nil {
			fail(w, 500, "保存失败："+err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// missingAIField 返回第一个缺失配置的提示；配置齐全返回空串。
func missingAIField(set agent.AISettings) string {
	switch {
	case strings.TrimSpace(set.BaseURL) == "":
		return "未配置 Base URL"
	case strings.TrimSpace(set.APIKey) == "":
		return "未配置 API Key"
	case strings.TrimSpace(set.Model) == "":
		return "未配置模型名"
	}
	return ""
}

// handleAITest 真发一次最小 chat 请求，测连通性并返回耗时。
//
// 请求体可携带**未保存**的草稿配置（{baseUrl, apiKey, model}，可全空）：
//   - 非空字段覆盖已存配置，只用于本次测试调用，不落盘；
//   - apiKey 空串 = 沿用已存 key（与 PUT 的「空串=不修改」语义一致）。
//
// 这样用户在设置页填完表单、还没点保存就能直接「测试连接」，
// 不会拿旧配置/空配置测出误导性的「未配置 Base URL」。
// 无论成功失败都返回 200，由 ok 字段表达结果 —— 前端展示用，不算服务端错误。
func (s *Server) handleAITest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BaseURL string `json:"baseUrl"`
		APIKey  string `json:"apiKey"`
		Model   string `json:"model"`
	}
	// body 解析失败按全空处理：测试接口要宽容，不能因为格式问题误报配置错误。
	_ = json.NewDecoder(r.Body).Decode(&req)

	set, serr := s.aiProv.AISettings()
	bodyProvided := strings.TrimSpace(req.BaseURL) != "" ||
		strings.TrimSpace(req.APIKey) != "" || strings.TrimSpace(req.Model) != ""
	if serr != nil && !bodyProvided {
		// 已存 key 解不开且 body 也没给东西，只能原样告知解密问题。
		writeJSON(w, 200, map[string]any{"ok": false, "message": serr.Error(), "latencyMs": 0})
		return
	}
	if serr != nil {
		// 已存配置不可用：本次完全依赖 body 里给的值。
		set = agent.AISettings{}
	}
	// 非空字段覆盖本次测试配置；刻意不写库。
	if v := strings.TrimSpace(req.BaseURL); v != "" {
		set.BaseURL = v
	}
	if v := strings.TrimSpace(req.APIKey); v != "" {
		set.APIKey = v
	}
	if v := strings.TrimSpace(req.Model); v != "" {
		set.Model = v
	}
	if msg := missingAIField(set); msg != "" {
		writeJSON(w, 200, map[string]any{"ok": false, "message": msg, "latencyMs": 0})
		return
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 130*time.Second)
	defer cancel()
	cli := ai.NewOpenAICompat(set.BaseURL, set.APIKey, set.Model)
	_, cerr := cli.Chat(ctx, ai.ChatRequest{
		Messages:    []ai.Message{{Role: "user", Content: "回复两个字：成功"}},
		Temperature: 0,
		MaxTokens:   8,
	})
	latency := time.Since(start).Milliseconds()
	if cerr != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "message": cerr.Error(), "latencyMs": latency})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "连接成功", "latencyMs": latency})
}

// handleAIModels 列出 AI 服务上可用的模型，供设置页直接点选（不必去服务商文档里
// 找模型名再手抄）。入参 {baseUrl, apiKey} 可空：非空字段只用于本次请求、不落盘，
// apiKey 空串 = 沿用已存 key（与 handleAITest 同一套语义）。
// 成功 {ok:true, models:[…]}；失败 {ok:false, message}，HTTP 仍为 200（与 /test 一致）。
func (s *Server) handleAIModels(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BaseURL string `json:"baseUrl"`
		APIKey  string `json:"apiKey"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	set, serr := s.aiProv.AISettings()
	bodyProvided := strings.TrimSpace(req.BaseURL) != "" || strings.TrimSpace(req.APIKey) != ""
	if serr != nil && !bodyProvided {
		writeJSON(w, 200, map[string]any{"ok": false, "message": serr.Error(), "models": []string{}})
		return
	}
	if serr != nil {
		set = agent.AISettings{}
	}
	if v := strings.TrimSpace(req.BaseURL); v != "" {
		set.BaseURL = v
	}
	if v := strings.TrimSpace(req.APIKey); v != "" {
		set.APIKey = v
	}
	if strings.TrimSpace(set.BaseURL) == "" {
		writeJSON(w, 200, map[string]any{"ok": false, "message": "未配置 Base URL", "models": []string{}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	models, merr := ai.NewOpenAICompat(set.BaseURL, set.APIKey, "").ListModels(ctx)
	if merr != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "message": merr.Error(), "models": []string{}})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "models": models})
}

// agentRunView 是 GET /api/agent/explore/{id} 的响应体，
// 字段与前端契约逐字一致（id/url 是补充信息，前端可选用）。
type agentRunView struct {
	ID     string       `json:"id"`
	URL    string       `json:"url"`
	Status string       `json:"status"`
	Steps  []agent.Step `json:"steps"`
	Draft  *agent.Draft `json:"draft,omitempty"`
	Error  string       `json:"error,omitempty"`
}

// handleAgentExplore 发起一次探索。已有任务在跑返回 409。
func (s *Server) handleAgentExplore(w http.ResponseWriter, r *http.Request) {
	var req agent.StartRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	id, err := s.agentSvc.Start(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, agent.ErrBusy):
			// 409 带回运行中任务的 id：前端用它渲染「查看进行中的任务」入口。
			writeJSON(w, 409, map[string]string{"error": err.Error(), "id": s.agentSvc.RunningID()})
		case errors.Is(err, agent.ErrNoSettings):
			fail(w, 400, err.Error())
		default:
			fail(w, 400, err.Error())
		}
		return
	}
	writeJSON(w, 200, map[string]string{"id": id})
}

// handleAgentExploreStatus 是前端轮询入口：读内存态 + 草稿与试跑结论。
func (s *Server) handleAgentExploreStatus(w http.ResponseWriter, r *http.Request) {
	run, ok := s.agentSvc.Get(r.PathValue("id"))
	if !ok {
		fail(w, 404, "探索任务不存在")
		return
	}
	writeJSON(w, 200, agentRunView{
		ID: run.ID, URL: run.URL, Status: run.Status,
		Steps: run.Steps, Draft: run.Draft, Error: run.Error,
	})
}

// handleAgentAccept P0 先返回 501（契约预留）。
func (s *Server) handleAgentAccept(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.agentSvc.Get(r.PathValue("id")); !ok {
		fail(w, 404, "探索任务不存在")
		return
	}
	fail(w, 501, agent.ErrAcceptNotSupported.Error())
}
