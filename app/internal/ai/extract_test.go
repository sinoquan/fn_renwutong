package ai

import (
	"strings"
	"testing"
)

func TestExtractJSON(t *testing.T) {
	cases := []struct{ in, want string }{
		{"{\"a\":1}", "{\"a\":1}"},
		{"```json\n{\"a\":1}\n```", "{\"a\":1}"},
		{"好的，这是结果：{\"a\":1} 请查收", "{\"a\":1}"},
		{"no json here", ""},
		{"prefix {\"a\":{\"b\":2}} suffix", "{\"a\":{\"b\":2}}"},
	}
	for _, c := range cases {
		if got := ExtractJSON(c.in); got != c.want {
			t.Errorf("ExtractJSON(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestParseJSONMap(t *testing.T) {
	m, err := ParseJSONMap("说明：```json\n{\"a\": \"b\"}\n```")
	if err != nil {
		t.Fatalf("ParseJSONMap err = %v", err)
	}
	if m["a"] != "b" {
		t.Errorf("a = %v", m["a"])
	}
	if _, err := ParseJSONMap("完全没有对象"); err == nil {
		t.Error("want error for no json")
	}
}

func TestExtractYAMLFenced(t *testing.T) {
	raw := "下面是规则：\n```yaml\nid: qd-ai-demo\nname: 示例\n```\n完毕"
	got := ExtractYAML(raw)
	if !strings.Contains(got, "id: qd-ai-demo") {
		t.Errorf("ExtractYAML = %q", got)
	}
	if strings.Contains(got, "```") || strings.Contains(got, "完毕") {
		t.Errorf("ExtractYAML 应剥掉围栏与杂质 = %q", got)
	}
}

func TestExtractYAMLAnyFence(t *testing.T) {
	raw := "```text\nid: qd-ai-demo\nallowedHosts: [demo.com]\n```"
	got := ExtractYAML(raw)
	if !strings.Contains(got, "qd-ai-demo") {
		t.Errorf("ExtractYAML = %q", got)
	}
}

func TestExtractYAMLFromJSONField(t *testing.T) {
	raw := `{"yaml": "id: qd-ai-demo\nname: x", "note": "ok"}`
	got := ExtractYAML(raw)
	if !strings.Contains(got, "id: qd-ai-demo") {
		t.Errorf("ExtractYAML = %q", got)
	}
}

func TestExtractYAMLPlainFallback(t *testing.T) {
	raw := "id: qd-ai-demo\nname: 示例"
	if got := ExtractYAML(raw); got != raw {
		t.Errorf("ExtractYAML = %q, want 原样", got)
	}
}
