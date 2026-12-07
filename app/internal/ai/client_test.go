package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeBaseURL(t *testing.T) {
	cases := map[string]string{
		"https://api.deepseek.com":                  "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com/":                 "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com/v1":               "https://api.deepseek.com/v1/chat/completions",
		"https://api.deepseek.com/v1/":              "https://api.deepseek.com/v1/chat/completions",
		"https://x.example.com/v1/chat/completions": "https://x.example.com/v1/chat/completions",
	}
	for in, want := range cases {
		if got := normalizeBaseURL(in); got != want {
			t.Errorf("normalizeBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChatSuccess(t *testing.T) {
	var gotPath, gotAuth, gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"你好"}}]}`)
	}))
	defer srv.Close()

	c := NewOpenAICompat(srv.URL, "sk-secret-key", "test-model")
	out, err := c.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Chat() err = %v", err)
	}
	if out != "你好" {
		t.Errorf("Chat() = %q, want 你好", out)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("path = %q, want /v1/chat/completions", gotPath)
	}
	if gotAuth != "Bearer sk-secret-key" {
		t.Errorf("auth = %q", gotAuth)
	}
	if gotModel != "test-model" {
		t.Errorf("model = %q", gotModel)
	}
}

func TestChatBaseURLWithV1(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	c := NewOpenAICompat(srv.URL+"/v1", "k", "m")
	if _, err := c.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}); err != nil {
		t.Fatalf("Chat() err = %v", err)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("path = %q, want /v1/chat/completions", gotPath)
	}
}

func TestChatErrorIncludesBodySummary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"invalid api key","type":"auth"}}`)
	}))
	defer srv.Close()
	c := NewOpenAICompat(srv.URL, "sk-never-leak", "m")
	_, err := c.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid api key") {
		t.Errorf("error should contain status and body summary, got: %v", err)
	}
	if strings.Contains(err.Error(), "sk-never-leak") {
		t.Errorf("error must never contain the api key: %v", err)
	}
}

// 推理型模型把 <think> 思考段混进 content / reasoning_content：返回前必须剥掉。
func TestThinkTagStripped(t *testing.T) {
	cases := map[string]string{
		"<think>先看看页面…</think>{\"a\":1}": `{"a":1}`,
		"<think>没闭合，后面全是思考 {\"a\":1}":    "",
		"前文<think>x</think>后文":           "前文后文",
		"没有 think 标签":                    "没有 think 标签",
		"<think>\n多行\n思考\n</think>\n答案":  "答案",
	}
	for in, want := range cases {
		if got := StripThink(in); got != want {
			t.Errorf("StripThink(%q) = %q, want %q", in, got, want)
		}
	}

	// content 路径与 reasoning_content 兜底路径都走剥离。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"<think>嗯</think>正文"}}]}`)
	}))
	defer srv.Close()
	c := NewOpenAICompat(srv.URL, "k", "m")
	out, err := c.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil || out != "正文" {
		t.Fatalf("content 路径未剥离 think：out=%q err=%v", out, err)
	}

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"","reasoning_content":"<think>思考中"}}]}`)
	}))
	defer srv2.Close()
	c2 := NewOpenAICompat(srv2.URL, "k", "m")
	out2, err := c2.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil || out2 != "" {
		t.Fatalf("reasoning_content 路径未剥离 think：out=%q err=%v", out2, err)
	}
}

func TestChatMissingConfig(t *testing.T) {
	c := NewOpenAICompat("https://example.com", "k", "  ")
	if _, err := c.Chat(context.Background(), ChatRequest{}); err == nil {
		t.Fatal("want error for empty model")
	}
	c2 := NewOpenAICompat("", "k", "m")
	if _, err := c2.Chat(context.Background(), ChatRequest{}); err == nil {
		t.Fatal("want error for empty baseURL")
	}
}
