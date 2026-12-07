// Package ai 是 LLM 接入层：任何 OpenAI 兼容的 chat/completions 端点
// （DeepSeek / Kimi / GLM / 各种中转站）都走同一个实现。
// 用户自填 Base URL + API Key + 模型名；本包不关心站点业务，也不落任何盘。
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// thinkTagRe 匹配 <think>…</think> 段（ DOTALL：思考链里有换行）。
var thinkTagRe = regexp.MustCompile(`(?s)<think>.*?</think>\s*`)

// thinkOpenRe 匹配未闭合的 <think>（模型把思考过程占满输出预算时常见）。
var thinkOpenRe = regexp.MustCompile(`(?s)<think>.*$`)

// StripThink 剥离推理型模型输出里的 <think>…</think> 思考段。
// 闭合的整段删除；未闭合的（<think> 之后到结尾全是思考）也一并删掉 ——
// 这类输出本就没有答案，留着只会污染 JSON/YAML 提取。
func StripThink(s string) string {
	if !strings.Contains(s, "<think>") {
		return s
	}
	s = thinkTagRe.ReplaceAllString(s, "")
	s = thinkOpenRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

// callTimeout 单次调用上限。一次探索要发多次 LLM 请求，
// 单次超时必须收敛，否则一次探索可能挂几十分钟。
const callTimeout = 120 * time.Second

// Message 一条对话消息。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatRequest 一次 chat completions 调用的入参。
type ChatRequest struct {
	System      string    // 系统提示，可空
	Messages    []Message // 对话消息（不含 system）
	Temperature float64
	MaxTokens   int // <=0 表示不传，用服务端默认
}

// Client 是 LLM 的最小抽象。测试用假实现替换，探索流程不感知具体供应商。
type Client interface {
	Chat(ctx context.Context, req ChatRequest) (string, error)
}

// OpenAICompat 是任何 OpenAI 兼容端点的客户端。
type OpenAICompat struct {
	baseURL string
	apiKey  string
	model   string
	hc      *http.Client
}

// NewOpenAICompat 构造客户端。baseURL 允许三种写法：
// https://api.deepseek.com、https://api.deepseek.com/v1、或完整到 /chat/completions。
func NewOpenAICompat(baseURL, apiKey, model string) *OpenAICompat {
	return &OpenAICompat{
		baseURL: normalizeBaseURL(baseURL),
		apiKey:  strings.TrimSpace(apiKey),
		model:   strings.TrimSpace(model),
		hc:      &http.Client{Timeout: callTimeout},
	}
}

// normalizeBaseURL 归一化用户填写的 Base URL，统一补全到 .../chat/completions。
func normalizeBaseURL(u string) string {
	u = strings.TrimSpace(u)
	u = strings.TrimSuffix(u, "/")
	switch {
	case u == "":
		return ""
	case strings.HasSuffix(u, "/chat/completions"):
		return u
	case strings.HasSuffix(u, "/v1"):
		return u + "/chat/completions"
	default:
		return u + "/v1/chat/completions"
	}
}

// chatPayload 是发出去的请求体（OpenAI 兼容格式）。
type chatPayload struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Temperature float64   `json:"temperature"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Stream      bool      `json:"stream"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
			// ReasoningContent 是推理型模型（DeepSeek-R1 类）的思考链字段。
			// 部分网关只填它、content 留空 —— 空回参会让上层全部判「无 JSON」。
			ReasoningContent string `json:"reasoning_content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// Chat 发起一次补全调用。错误信息带响应体摘要，便于用户看出
// 「余额不足 / 模型名写错」这类问题；API Key 只出现在请求头，
// 绝不出现在错误信息里。
func (c *OpenAICompat) Chat(ctx context.Context, req ChatRequest) (string, error) {
	if c.baseURL == "" {
		return "", errors.New("AI Base URL 未配置")
	}
	if c.model == "" {
		return "", errors.New("AI 模型名未配置")
	}
	msgs := make([]Message, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, Message{Role: "system", Content: req.System})
	}
	msgs = append(msgs, req.Messages...)
	payload, err := json.Marshal(chatPayload{
		Model: c.model, Messages: msgs,
		Temperature: req.Temperature, MaxTokens: req.MaxTokens,
	})
	if err != nil {
		return "", fmt.Errorf("请求构造失败: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("请求构造失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.hc.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("AI 请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("AI 服务返回 %d：%s", resp.StatusCode, bodySummary(body, 300))
	}
	var cr chatResponse
	if err := json.Unmarshal(body, &cr); err != nil {
		return "", fmt.Errorf("AI 响应不是合法 JSON：%s", bodySummary(body, 200))
	}
	if cr.Error != nil && cr.Error.Message != "" {
		return "", fmt.Errorf("AI 服务报错：%s", cr.Error.Message)
	}
	if len(cr.Choices) == 0 {
		return "", fmt.Errorf("AI 响应缺少 choices：%s", bodySummary(body, 200))
	}
	msg := cr.Choices[0].Message
	if strings.TrimSpace(msg.Content) == "" && strings.TrimSpace(msg.ReasoningContent) != "" {
		// content 空、思考链非空：推理型模型的答案大概率混在思考链尾部
		// （ExtractJSON/ExtractYAML 是宽松提取，能救回来）；救不回来时
		// 错误信息里的片段也让用户看到模型真实输出了什么。
		return StripThink(msg.ReasoningContent), nil
	}
	return StripThink(msg.Content), nil
}

// bodySummary 生成单行摘要并控制长度。只用于错误信息，apiKey 不在响应体里。
func bodySummary(b []byte, n int) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
