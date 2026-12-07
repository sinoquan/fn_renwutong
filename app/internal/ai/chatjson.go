package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ChatJSON 调模型并解析为 JSON 对象；任何失败（网络错误或解析失败）
// 都会重试一次 —— 解析失败时把模型上一次的输出作为 assistant 消息、
// 追加纠错指令（模型无视指令时原样重发等于重复失败，纠错回话是唯一
// 可能改变它行为的重试），网络错误则附「请重新回答」重试。
// parse 由调用方提供（不同步骤有不同的目标结构），解析两次都失败时
// 错误信息带响应片段（截断），便于用户诊断模型质量。
func ChatJSON(ctx context.Context, client Client, req ChatRequest,
	parse func(raw string) error) (string, error) {
	return ChatJSONObserved(ctx, client, req, parse, nil)
}

// ChatJSONObserved 与 ChatJSON 相同，另外把模型输出过程通过 onDelta 回调出去
// （思考链 / 正文片段），供界面实时显示「AI 正在想什么」。onDelta 可为 nil。
func ChatJSONObserved(ctx context.Context, client Client, req ChatRequest,
	parse func(raw string) error, onDelta DeltaObserver) (string, error) {

	correction := "你上一条回复不是要求的 JSON 对象。请严格只输出一个 JSON 对象：" +
		"以 { 开头、} 结尾，不要任何解释文字，不要 markdown 代码围栏，不要输出思考过程。"

	raw, err := ChatObserved(ctx, client, req, onDelta)
	if err == nil {
		if perr := parse(raw); perr == nil {
			return raw, nil
		} else {
			err = fmt.Errorf("AI 返回无法解析：%v", perr)
		}
	}

	msgs := make([]Message, 0, len(req.Messages)+2)
	msgs = append(msgs, req.Messages...)
	if raw != "" {
		msgs = append(msgs, Message{Role: "assistant", Content: raw})
	}
	msgs = append(msgs, Message{Role: "user", Content: correction})
	retry := req
	retry.Messages = msgs

	raw2, err2 := ChatObserved(ctx, client, retry, onDelta)
	if err2 != nil {
		return "", fmt.Errorf("%v（重试也失败：%v）", err, err2)
	}
	if perr2 := parse(raw2); perr2 != nil {
		if strings.TrimSpace(raw2) == "" {
			// 空响应是模型/服务的硬伤：思考链占满输出预算或对话模板不兼容，
			// 换个说法重试也一样，如实告诉用户换模型。
			return "", errors.New("AI 返回了空内容：当前模型可能把思考过程占满了输出，" +
				"或对话模板不兼容 —— 建议在设置里换一个指令遵循更好的模型再试")
		}
		first := snippet(raw)
		if first != "" {
			return "", fmt.Errorf("AI 返回无法解析：%v（第一次响应开头：%s；纠错后响应开头：%s）", perr2, first, snippet(raw2))
		}
		return "", fmt.Errorf("AI 返回无法解析：%v（响应开头：%s）", perr2, snippet(raw2))
	}
	return raw2, nil
}

// snippet 取响应开头片段用于诊断，压掉换行避免日志混乱。
func snippet(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	const max = 120
	r := []rune(s)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}
