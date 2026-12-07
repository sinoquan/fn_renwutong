package ai

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// sseServer 起一个回固定 SSE 文本的服务端，返回客户端与请求计数。
func sseServer(t *testing.T, contentType, body string) (*OpenAICompat, *int, *http.Header) {
	t.Helper()
	n := 0
	var hdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		hdr = r.Header.Clone()
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return NewOpenAICompat(srv.URL+"/v1", "sk-x", "m"), &n, &hdr
}

func collect() (func(string, string), *strings.Builder, *strings.Builder) {
	var r, c strings.Builder
	return func(reasoning, content string) {
		r.WriteString(reasoning)
		c.WriteString(content)
	}, &r, &c
}

func TestChatStreamReasoningFieldThenContent(t *testing.T) {
	body := "event: message\n" +
		`data: {"choices":[{"delta":{"reasoning_content":"先看页面…"}}]}` + "\n\n" +
		`: keep-alive 注释行要跳过` + "\n" +
		`data: {"choices":[{"delta":{"reasoning_content":"再找签到入口"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":"{\"site\":"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":"\"x\"}"}}]}` + "\n\n" +
		"data: [DONE]\n\n" +
		`data: {"choices":[{"delta":{"content":"不该被读到"}}]}` + "\n\n"
	cli, n, hdr := sseServer(t, "text/event-stream; charset=utf-8", body)
	on, rp, cp := collect()
	out, err := cli.ChatStream(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, on)
	if err != nil {
		t.Fatalf("ChatStream err = %v", err)
	}
	if out != `{"site":"x"}` {
		t.Fatalf("返回正文 = %q", out)
	}
	if rp.String() != "先看页面…再找签到入口" {
		t.Fatalf("思考链 = %q", rp.String())
	}
	if cp.String() != `{"site":"x"}` {
		t.Fatalf("正文片段 = %q", cp.String())
	}
	if *n != 1 {
		t.Fatalf("应只请求一次，got %d", *n)
	}
	if hdr.Get("Authorization") != "Bearer sk-x" || hdr.Get("Accept") != "text/event-stream" {
		t.Fatalf("请求头不对：%v", hdr)
	}
}

func TestChatStreamThinkTagSplitAcrossChunks(t *testing.T) {
	// <think> 与 </think> 都被切在两片之间，必须靠暂存尾巴正确拼回。
	chunks := []string{"ab<thi", "nk>我在想这个站", "怎么签到</thi", "nk>{\"ok\":1}"}
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString(`data: {"choices":[{"delta":{"content":"` + strings.ReplaceAll(c, `"`, `\"`) + `"}}]}` + "\n\n")
	}
	cli, _, _ := sseServer(t, "text/event-stream", b.String())
	on, rp, cp := collect()
	out, err := cli.ChatStream(context.Background(), ChatRequest{}, on)
	if err != nil {
		t.Fatalf("ChatStream err = %v", err)
	}
	if rp.String() != "我在想这个站怎么签到" {
		t.Fatalf("思考链 = %q", rp.String())
	}
	if cp.String() != `ab{"ok":1}` {
		t.Fatalf("正文 = %q", cp.String())
	}
	if out != `ab{"ok":1}` {
		t.Fatalf("返回 = %q", out)
	}
}

func TestChatStreamGatewayReasoningAlias(t *testing.T) {
	body := `data: {"choices":[{"delta":{"reasoning":"用 reasoning 字段的网关"}}]}` + "\n\n" +
		`data: {"choices":[{"message":{"content":"答案"}}]}` + "\n\n"
	cli, _, _ := sseServer(t, "text/event-stream", body)
	on, rp, cp := collect()
	out, err := cli.ChatStream(context.Background(), ChatRequest{}, on)
	if err != nil {
		t.Fatalf("ChatStream err = %v", err)
	}
	if rp.String() != "用 reasoning 字段的网关" || cp.String() != "答案" || out != "答案" {
		t.Fatalf("reasoning=%q content=%q out=%q", rp.String(), cp.String(), out)
	}
}

func TestChatStreamBadChunkSkippedAndErrorRaised(t *testing.T) {
	cli, _, _ := sseServer(t, "text/event-stream",
		"data: 不是json\n\n"+
			`data: {"choices":[{"delta":{"content":"先来一片"}}]}`+"\n\n"+
			`data: {"error":{"message":"余额不足"}}`+"\n\n")
	on, _, cp := collect()
	_, err := cli.ChatStream(context.Background(), ChatRequest{}, on)
	if err == nil || !strings.Contains(err.Error(), "余额不足") {
		t.Fatalf("流内报错应使调用失败，got err=%v", err)
	}
	if cp.String() != "先来一片" {
		t.Fatalf("坏片之前的正文应已回调：%q", cp.String())
	}
}

func TestChatStreamOnlyReasoningReturnsReasoning(t *testing.T) {
	cli, _, _ := sseServer(t, "text/event-stream",
		`data: {"choices":[{"delta":{"reasoning_content":"只有思考没有答案"}}]}`+"\n\n")
	on, _, _ := collect()
	out, err := cli.ChatStream(context.Background(), ChatRequest{}, on)
	if err != nil || out != "只有思考没有答案" {
		t.Fatalf("正文为空应返回思考链：out=%q err=%v", out, err)
	}
}

func TestChatStreamFallsBackWhenServerIgnoresStream(t *testing.T) {
	cli, _, _ := sseServer(t, "application/json",
		`{"choices":[{"message":{"content":"<think>想一想</think>{\"a\":1}","reasoning_content":""}}]}`)
	on, rp, cp := collect()
	out, err := cli.ChatStream(context.Background(), ChatRequest{}, on)
	if err != nil {
		t.Fatalf("ChatStream err = %v", err)
	}
	if rp.String() != "想一想" || cp.String() != `{"a":1}` || out != `{"a":1}` {
		t.Fatalf("回退解析不对：r=%q c=%q out=%q", rp.String(), cp.String(), out)
	}
}

func TestChatStreamHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
	}))
	t.Cleanup(srv.Close)
	cli := NewOpenAICompat(srv.URL, "sk-bad", "m")
	if _, err := cli.ChatStream(context.Background(), ChatRequest{}, nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("401 应报错并带状态码，got %v", err)
	}
}

type plainClient struct{ raw string }

func (p plainClient) Chat(ctx context.Context, req ChatRequest) (string, error) { return p.raw, nil }

func TestChatObservedPlainClientEmitsOnce(t *testing.T) {
	on, rp, cp := collect()
	out, err := ChatObserved(context.Background(), plainClient{"<think>嗯</think>正文"}, ChatRequest{}, on)
	if err != nil || out != "<think>嗯</think>正文" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if rp.String() != "嗯" || cp.String() != "正文" {
		t.Fatalf("普通客户端应把完整输出拆成思考/正文各回调一次：r=%q c=%q", rp.String(), cp.String())
	}
}

type failingClient struct{}

func (failingClient) Chat(ctx context.Context, req ChatRequest) (string, error) {
	return "", errors.New("挂了")
}

func TestChatObservedNilObserverIsPlainChat(t *testing.T) {
	if _, err := ChatObserved(context.Background(), failingClient{}, ChatRequest{}, nil); err == nil {
		t.Fatal("nil 观察者应原样透传 Chat 的错误")
	}
}

func TestSplitThink(t *testing.T) {
	cases := []struct{ in, r, c string }{
		{"<think>a</think>b", "a", "b"},
		{"x<think>a</think>y<think>b</think>z", "ab", "xyz"},
		{"<think>没闭合", "没闭合", ""},
		{"没有标签", "", "没有标签"},
		{"", "", ""},
	}
	for _, c := range cases {
		r, out := SplitThink(c.in)
		if r != c.r || out != c.c {
			t.Errorf("SplitThink(%q) = (%q, %q), want (%q, %q)", c.in, r, out, c.r, c.c)
		}
	}
}

func TestListModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("models 路径 = %s, want /v1/models", r.URL.Path)
		}
		if r.Method != http.MethodGet {
			t.Errorf("method = %s", r.Method)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"b-model"},{"id":"a-model"},{"id":"b-model"},{"id":" "},
			{"id":"c-model","owned_by":"x"}],"models":[{"name":"d-model"}]}`))
	}))
	t.Cleanup(srv.Close)
	got, err := NewOpenAICompat(srv.URL, "k", "").ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels err = %v", err)
	}
	if strings.Join(got, ",") != "a-model,b-model,c-model,d-model" {
		t.Fatalf("models = %v（应去重、排序、两种字段都认）", got)
	}
	// 用户把 Base URL 填到 /chat/completions 也要能推出 /models
	if u := NewOpenAICompat(srv.URL+"/v1/chat/completions", "k", "").modelsURL(); u != srv.URL+"/v1/models" {
		t.Fatalf("modelsURL = %s", u)
	}
}

func TestListModelsErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"404 不支持", http.StatusNotFound, "", "不支持列出模型"},
		{"405 不支持", http.StatusMethodNotAllowed, "", "不支持列出模型"},
		{"401", http.StatusUnauthorized, `{"error":{"message":"bad key"}}`, "401"},
		{"非 JSON", http.StatusOK, "<html>", "不是合法 JSON"},
		{"空列表", http.StatusOK, `{"data":[]}`, "没有返回任何模型"},
		{"服务端报错", http.StatusOK, `{"error":{"message":"quota"}}`, "quota"},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		_, err := NewOpenAICompat(srv.URL, "k", "").ListModels(context.Background())
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want contains %q", c.name, err, c.want)
		}
	}
	if _, err := NewOpenAICompat("", "k", "").ListModels(context.Background()); err == nil {
		t.Error("空 Base URL 应报错")
	}
}
