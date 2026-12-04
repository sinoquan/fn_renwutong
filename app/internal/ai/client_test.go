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
