package ai

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeChat 按预设脚本依次返回（nil error = 正常返回文本）。
type fakeChat struct {
	resps []struct {
		text string
		err  error
	}
	calls   int
	lastReq ChatRequest
}

func (f *fakeChat) Chat(_ context.Context, req ChatRequest) (string, error) {
	f.calls++
	f.lastReq = req
	if f.calls > len(f.resps) {
		return "", errors.New("脚本耗尽")
	}
	r := f.resps[f.calls-1]
	return r.text, r.err
}

func TestChatJSONFirstTryOK(t *testing.T) {
	fc := &fakeChat{resps: []struct {
		text string
		err  error
	}{{text: `{"a":1}`}}}
	parse := func(raw string) error {
		if !strings.Contains(raw, `"a"`) {
			return errors.New("bad")
		}
		return nil
	}
	raw, err := ChatJSON(context.Background(), fc, ChatRequest{}, parse)
	if err != nil || fc.calls != 1 {
		t.Fatalf("err=%v calls=%d", err, fc.calls)
	}
	if raw != `{"a":1}` {
		t.Fatalf("raw=%q", raw)
	}
}

// 模型第一次输出纯文本（无 JSON），纠错重试后输出 JSON —— 必须成功且
// 第二次请求带上 assistant 原文 + 纠错指令。
func TestChatJSONRetryWithCorrection(t *testing.T) {
	fc := &fakeChat{resps: []struct {
		text string
		err  error
	}{{text: "好的，这个页面看起来是一个论坛。"}, {text: `{"ok":true}`}}}
	parse := func(raw string) error { return ParseJSONMapErr(raw) }
	raw, err := ChatJSON(context.Background(), fc, ChatRequest{}, parse)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if fc.calls != 2 {
		t.Fatalf("calls=%d", fc.calls)
	}
	if raw != `{"ok":true}` {
		t.Fatalf("raw=%q", raw)
	}
	// 校验纠错重试的消息结构
	msgs := fc.lastReq.Messages
	if len(msgs) != 2 {
		t.Fatalf("retry msgs=%d", len(msgs))
	}
	if msgs[0].Role != "assistant" || !strings.Contains(msgs[0].Content, "论坛") {
		t.Fatalf("assistant msg=%+v", msgs[0])
	}
	if msgs[1].Role != "user" || !strings.Contains(msgs[1].Content, "JSON") {
		t.Fatalf("correction msg=%+v", msgs[1])
	}
}

// 两次都是纯文本：错误必须带响应片段，且不 panic。
func TestChatJSONBothFailSnippet(t *testing.T) {
	fc := &fakeChat{resps: []struct {
		text string
		err  error
	}{{text: "我不会 JSON。"}, {text: "真的不会。"}}}
	_, err := ChatJSON(context.Background(), fc, ChatRequest{}, func(raw string) error {
		return ParseJSONMapErr(raw)
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "真的不会") {
		t.Fatalf("错误没带第二次响应片段: %v", err)
	}
}

// 网络错误也要重试一次（第二次成功）。
func TestChatJSONRetryOnNetworkError(t *testing.T) {
	fc := &fakeChat{resps: []struct {
		text string
		err  error
	}{{text: "", err: errors.New("连接超时")}, {text: `{"ok":1}`}}}
	raw, err := ChatJSON(context.Background(), fc, ChatRequest{}, func(raw string) error {
		return ParseJSONMapErr(raw)
	})
	if err != nil || raw != `{"ok":1}` {
		t.Fatalf("err=%v raw=%q", err, raw)
	}
	if fc.calls != 2 {
		t.Fatalf("calls=%d", fc.calls)
	}
}

// ParseJSONMapErr 是 ParseJSONMap 的只判错版本（测试与调用方共用逻辑）。
func ParseJSONMapErr(raw string) error {
	_, err := ParseJSONMap(raw)
	return err
}
