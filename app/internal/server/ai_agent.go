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

// handleAITest 真发一次最小 chat 请求，测连通性并返回耗时。
// 无论成功失败都返回 200，由 ok 字段表达结果 —— 前端展示用，不算服务端错误。
func (s *Server) handleAITest(w http.ResponseWriter, r *http.Request) {
	set, err := s.aiProv.AISettings()
	if err == nil {
		switch {
		case strings.TrimSpace(set.BaseURL) == "":
			err = errors.New("未配置 Base URL")
		case strings.TrimSpace(set.APIKey) == "":
			err = errors.New("未配置 API Key")
		case strings.TrimSpace(set.Model) == "":
			err = errors.New("未配置模型名")
		}
	}
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "message": err.Error(), "latencyMs": 0})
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
			fail(w, 409, err.Error())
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
