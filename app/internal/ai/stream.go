package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Streamer 是支持流式输出的客户端。*OpenAICompat 实现它；Chat 的假实现可以不实现，
// ChatObserved 会自动退回普通调用。
type Streamer interface {
	ChatStream(ctx context.Context, req ChatRequest, onDelta func(reasoning, content string)) (string, error)
}

// DeltaObserver 是流式调用的观察回调：reasoning 是思考链片段、content 是正文片段，
// 同一次回调里至多一个非空。可为 nil。
type DeltaObserver func(reasoning, content string)

// streamTotalTimeout 是流式调用的总时长上限。非流式调用靠 http.Client.Timeout 兜底；
// 流式响应会持续有数据到达，推理模型思考几分钟是常态，所以按总时长限制，
// 否则长思考会在中途被掐断。
const streamTotalTimeout = 10 * time.Minute

// streamHTTPClient 流式请求专用：不设整体 Timeout（由 streamTotalTimeout 的 ctx 控制）。
// Transport 沿用默认值，代理等环境设置与非流式请求一致。
var streamHTTPClient = &http.Client{}

// ChatObserved 调模型并观察输出：client 支持流式且 onDelta 非 nil 时边收边回调；
// 否则做普通调用，结束后把完整输出按「思考 / 正文」拆开各回调一次。
// onDelta 为 nil 时就是 client.Chat。
func ChatObserved(ctx context.Context, client Client, req ChatRequest, onDelta DeltaObserver) (string, error) {
	if onDelta == nil {
		return client.Chat(ctx, req)
	}
	if st, ok := client.(Streamer); ok {
		return st.ChatStream(ctx, req, onDelta)
	}
	raw, err := client.Chat(ctx, req)
	if err != nil {
		return "", err
	}
	reasoning, content := SplitThink(raw)
	if reasoning != "" {
		onDelta(reasoning, "")
	}
	if content != "" {
		onDelta("", content)
	}
	return raw, nil
}

// ChatStream 发起一次流式补全：请求带 stream:true，按 SSE 逐片解析并回调 onDelta。
// 返回值与 Chat 同义（正文；正文为空而思考链非空时返回思考链），调用方无需区分。
//
// 兼容三种常见形态：
//   - delta.reasoning_content（DeepSeek-R1 / vLLM 等）或 delta.reasoning（少数网关）是思考链；
//   - 思考链混在 delta.content 的 <think>…</think> 里（标签可能被切在两片之间）；
//   - 服务端不支持 stream、仍回一个普通 JSON —— 退回一次性解析，回调只触发一次。
func (c *OpenAICompat) ChatStream(ctx context.Context, req ChatRequest, onDelta func(reasoning, content string)) (string, error) {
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
		Stream: true,
	})
	if err != nil {
		return "", fmt.Errorf("请求构造失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, streamTotalTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("请求构造失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := streamHTTPClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("AI 请求失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return "", fmt.Errorf("AI 服务返回 %d：%s", resp.StatusCode, bodySummary(body, 300))
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return readPlainStream(resp, onDelta)
	}
	return readSSE(resp, onDelta)
}

// streamChunk 是一片 SSE 数据（OpenAI 兼容格式）。
type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
		} `json:"delta"`
		// 个别网关流式响应也用 message 而不是 delta。
		Message struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// readSSE 逐行解析 SSE。单个坏片跳过（不拖垮整次调用）；服务端在流里报错则整次失败。
func readSSE(resp *http.Response, onDelta func(reasoning, content string)) (string, error) {
	var reasoning, content strings.Builder
	sp := &thinkSplitter{}
	emit := func(r, c string) {
		if r == "" && c == "" {
			return
		}
		reasoning.WriteString(r)
		content.WriteString(c)
		if onDelta != nil {
			onDelta(r, c)
		}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	var errMsg string
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue // event:/注释/空行一律跳过
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		if data == "" {
			continue
		}
		var ch streamChunk
		if json.Unmarshal([]byte(data), &ch) != nil {
			continue
		}
		if ch.Error != nil && ch.Error.Message != "" {
			errMsg = ch.Error.Message
			continue
		}
		if len(ch.Choices) == 0 {
			continue
		}
		d := ch.Choices[0].Delta
		if d.Content == "" && d.ReasoningContent == "" && d.Reasoning == "" {
			d = ch.Choices[0].Message
		}
		r, c := sp.push(d.Content)
		if d.ReasoningContent != "" {
			r = d.ReasoningContent + r
		} else if r == "" {
			r = d.Reasoning
		}
		emit(r, c)
	}
	if errMsg != "" {
		return "", fmt.Errorf("AI 服务报错：%s", errMsg)
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("AI 响应读取失败: %w", err)
	}
	r, c := sp.flush()
	emit(r, c)
	return pickResult(reasoning.String(), content.String()), nil
}

// readPlainStream 处理「请求了流式、服务端却回了普通 JSON」的情况。
func readPlainStream(resp *http.Response, onDelta func(reasoning, content string)) (string, error) {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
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
	r, c := SplitThink(msg.Content)
	if msg.ReasoningContent != "" {
		r = msg.ReasoningContent + r
	}
	if onDelta != nil {
		if r != "" {
			onDelta(r, "")
		}
		if c != "" {
			onDelta("", c)
		}
	}
	return pickResult(r, c), nil
}

// pickResult 与 Chat 的返回语义一致：优先正文；正文为空而思考链非空时返回思考链
// （推理模型的答案常混在思考链尾部，宽松的提取器还能救回来）。
func pickResult(reasoning, content string) string {
	if strings.TrimSpace(content) == "" && strings.TrimSpace(reasoning) != "" {
		return reasoning
	}
	return content
}

const (
	thinkOpenTag  = "<think>"
	thinkCloseTag = "</think>"
)

// thinkSplitter 把连续的正文片段按 <think>…</think> 拆成「思考」与「正文」。
// 标签可能被切在两片之间，疑似标签前缀的尾巴先暂存（hold），下一片到了再判。
type thinkSplitter struct {
	inThink bool
	hold    string
}

func (t *thinkSplitter) push(s string) (reasoning, content string) {
	text := t.hold + s
	t.hold = ""
	var r, c strings.Builder
	for text != "" {
		tag := thinkOpenTag
		if t.inThink {
			tag = thinkCloseTag
		}
		if i := strings.Index(text, tag); i >= 0 {
			seg, rest := text[:i], text[i+len(tag):]
			if t.inThink {
				r.WriteString(seg)
			} else {
				c.WriteString(seg)
			}
			t.inThink = !t.inThink
			text = rest
			continue
		}
		// 没有完整标签：结尾若是被切断的标签前缀就暂存，其余照常归类。
		if keep := partialTagLen(text, tag); keep > 0 {
			t.hold = text[len(text)-keep:]
			text = text[:len(text)-keep]
		}
		if t.inThink {
			r.WriteString(text)
		} else {
			c.WriteString(text)
		}
		text = ""
	}
	return r.String(), c.String()
}

// flush 结束时把暂存的尾巴放回它该在的一侧。
func (t *thinkSplitter) flush() (reasoning, content string) {
	if t.hold == "" {
		return "", ""
	}
	h := t.hold
	t.hold = ""
	if t.inThink {
		return h, ""
	}
	return "", h
}

// partialTagLen 返回 text 结尾里 tag 前缀的最大长度（不含完整标签本身，完整标签走 Index 分支）。
func partialTagLen(text, tag string) int {
	for k := len(tag) - 1; k > 0 && k <= len(text); k-- {
		if strings.HasSuffix(text, tag[:k]) {
			return k
		}
	}
	return 0
}

// SplitThink 把一段完整文本里的 <think>…</think> 拆成（思考，正文）。
func SplitThink(s string) (reasoning, content string) {
	sp := &thinkSplitter{}
	r, c := sp.push(s)
	r2, c2 := sp.flush()
	return r + r2, c + c2
}

// modelsURL 由已归一的 baseURL（…/chat/completions）推出 …/models。
func (c *OpenAICompat) modelsURL() string {
	return strings.TrimSuffix(c.baseURL, "/chat/completions") + "/models"
}

// ListModels 列出服务端可用的模型（OpenAI 兼容的 GET /models），去重后按字典序。
// 用于设置页的「获取模型」：用户不必去服务商文档里找模型名再手抄。
func (c *OpenAICompat) ListModels(ctx context.Context) ([]string, error) {
	if c.baseURL == "" {
		return nil, errors.New("AI Base URL 未配置")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.modelsURL(), nil)
	if err != nil {
		return nil, fmt.Errorf("请求构造失败: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return nil, errors.New("这个 AI 服务不支持列出模型，请手动填写模型名")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("AI 服务返回 %d：%s", resp.StatusCode, bodySummary(body, 200))
	}
	// 标准是 data:[{id}]；少数网关回 models:[{id|name}]，两种都认。
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, errors.New("模型列表不是合法 JSON，这个服务可能不兼容 OpenAI 接口")
	}
	if out.Error != nil && out.Error.Message != "" {
		return nil, fmt.Errorf("AI 服务报错：%s", out.Error.Message)
	}
	set := map[string]bool{}
	for _, m := range out.Data {
		if id := strings.TrimSpace(m.ID); id != "" {
			set[id] = true
		}
	}
	for _, m := range out.Models {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			id = strings.TrimSpace(m.Name)
		}
		if id != "" {
			set[id] = true
		}
	}
	if len(set) == 0 {
		return nil, errors.New("这个 AI 服务没有返回任何模型")
	}
	models := make([]string, 0, len(set))
	for id := range set {
		models = append(models, id)
	}
	sort.Strings(models)
	return models, nil
}
