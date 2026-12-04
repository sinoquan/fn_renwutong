package agent

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLintDraftUndeclaredVar(t *testing.T) {
	y := `id: qd-ai-examplecom
name: 示例
allowedHosts: [example.com]
fields:
  - key: cookie
    label: Cookie
steps:
  - name: 签到
    url: https://example.com/sign?hash={{formhash}}
check:
  success: ["签到成功"]
`
	items := lintDraft(y, t.TempDir(), "example.com")
	found := false
	for _, it := range items {
		if strings.Contains(it.Message, "formhash") {
			found = true
			if it.Line <= 0 {
				t.Errorf("lint 行号缺失: %+v", it)
			}
		}
	}
	if !found {
		t.Errorf("未发现 formhash 违规: %+v", items)
	}
}

func TestLintDraftStructural(t *testing.T) {
	y := `name: 示例
steps:
  - name: 签到
    url: https://example.com/sign
`
	items := lintDraft(y, t.TempDir(), "example.com")
	msgs := ""
	for _, it := range items {
		msgs += it.Message + "\n"
	}
	for _, want := range []string{"id", "allowedHosts", "check"} {
		if !strings.Contains(msgs, want) {
			t.Errorf("缺少对 %s 的检查，items: %+v", want, items)
		}
	}
}

func TestLintDraftWrongIDPrefix(t *testing.T) {
	y := `id: my-rule
name: 示例
allowedHosts: [example.com]
steps:
  - name: 签到
    url: https://example.com/sign
check:
  success: ["ok"]
`
	items := lintDraft(y, t.TempDir(), "example.com")
	found := false
	for _, it := range items {
		if strings.Contains(it.Message, "qd-ai-") {
			found = true
		}
	}
	if !found {
		t.Errorf("未发现 id 前缀问题: %+v", items)
	}
}

func TestLintDraftWrongAllowedHosts(t *testing.T) {
	y := `id: qd-ai-examplecom
name: 示例
allowedHosts: [other.com]
steps:
  - name: 签到
    url: https://example.com/sign
check:
  success: ["ok"]
`
	items := lintDraft(y, t.TempDir(), "example.com")
	found := false
	for _, it := range items {
		if strings.Contains(it.Message, "example.com") && strings.Contains(it.Message, "allowedHosts") {
			found = true
		}
	}
	if !found {
		t.Errorf("未发现 allowedHosts 主域不符: %+v", items)
	}
}

func TestLintDraftClean(t *testing.T) {
	y := `id: qd-ai-examplecom
name: 示例
allowedHosts: [example.com]
fields:
  - key: cookie
    label: Cookie
steps:
  - name: 签到
    url: https://example.com/sign
check:
  success: ["签到成功"]
  notLogin: ["请先登录"]
`
	if items := lintDraft(y, t.TempDir(), "example.com"); len(items) != 0 {
		t.Errorf("干净的草稿不应有 lint 项: %+v", items)
	}
}

func TestYAMLErrLine(t *testing.T) {
	var v map[string]any
	// 「a: 1」下一行缩进不一致是真实模型会写出的语法错误，报错里带行号。
	err := yaml.Unmarshal([]byte("id: x\n  name: y\n"), &v)
	if err == nil {
		t.Fatal("want yaml error")
	}
	if got := yamlErrLine(err); got <= 0 {
		t.Errorf("行号解析失败: %v", err)
	}
	if yamlErrLine(nil) != 0 {
		t.Error("nil error 行号应为 0")
	}
}
