package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ExtractJSON 从模型输出里宽松提取 JSON：第一个 { 到最后一个 }。
// 模型经常无视「只输出 JSON」的指令，把内容包进 ```json 围栏或加前后解说，
// 严格对整段 json.Unmarshal 必然失败 —— 这里刻意容忍杂质。
func ExtractJSON(s string) string {
	i := strings.Index(s, "{")
	j := strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return ""
	}
	return s[i : j+1]
}

// ParseJSONMap 宽松解析成一个对象。
func ParseJSONMap(raw string) (map[string]any, error) {
	s := ExtractJSON(raw)
	if s == "" {
		return nil, errors.New("响应里没有 JSON 对象")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("JSON 解析失败: %w", err)
	}
	return m, nil
}

// ExtractYAML 从模型输出里提取规则 YAML。
// 依次尝试：```yaml 围栏 → 任意围栏里长得像规则的内容 → JSON 的 yaml 字段 → 全文。
// 全部失败就返回原文，让 yaml 解析器给出如实的错误 —— 绝不造假成功。
func ExtractYAML(raw string) string {
	blocks := fencedBlocks(raw)
	for _, b := range blocks {
		if b.lang == "yaml" || b.lang == "yml" {
			return strings.TrimSpace(b.body)
		}
	}
	for _, b := range blocks {
		if looksLikeRuleYAML(b.body) {
			return strings.TrimSpace(b.body)
		}
	}
	if m, err := ParseJSONMap(raw); err == nil {
		if v, ok := m["yaml"].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return strings.TrimSpace(raw)
}

// fenceBlock 一段 ``` 围栏的内容（lang 为 info string，已小写）。
type fenceBlock struct {
	lang string
	body string
}

// fencedBlocks 按出现顺序取出全部围栏。
func fencedBlocks(raw string) []fenceBlock {
	var out []fenceBlock
	rest := raw
	for {
		start := strings.Index(rest, "```")
		if start < 0 {
			return out
		}
		after := rest[start+3:]
		lineEnd := strings.IndexAny(after, "\r\n")
		if lineEnd < 0 {
			return out
		}
		lang := strings.ToLower(strings.TrimSpace(after[:lineEnd]))
		body := after[lineEnd+1:]
		end := strings.Index(body, "```")
		if end < 0 {
			return out
		}
		out = append(out, fenceBlock{lang: lang, body: body[:end]})
		rest = body[end+3:]
	}
}

// looksLikeRuleYAML 判断一段文本像不像规则包 YAML：有顶层 id: 键。
func looksLikeRuleYAML(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "id:") {
			return true
		}
	}
	return false
}
