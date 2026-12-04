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

// credDomains 是 AI 草稿的禁区：超出主域的声明必须报错（否则「凭据只发站点
// 主域」的硬约束会在 AI 生成的规则上被打开缺口）。
func TestLintDraftCredDomainsBeyondMain(t *testing.T) {
	y := `id: qd-ai-examplecom
name: 示例
allowedHosts: [example.com]
credDomains:
  - evil.net
steps:
  - name: 签到
    url: https://example.com/sign
check:
  success: ["ok"]
`
	items := lintDraft(y, t.TempDir(), "example.com")
	found := false
	for _, it := range items {
		if strings.Contains(it.Message, "credDomains 越界") {
			found = true
			if it.Line <= 0 {
				t.Errorf("credDomains 违规缺行号: %+v", it)
			}
		}
	}
	if !found {
		t.Errorf("未发现 credDomains 越界: %+v", items)
	}
}

// 模板条目无法静态判定归属，同样按越界拦下（AI 草稿维持单一主域严格模式）。
func TestLintDraftCredDomainsTemplate(t *testing.T) {
	y := `id: qd-ai-examplecom
name: 示例
allowedHosts: [example.com]
credDomains: ["{{domain}}"]
steps:
  - name: 签到
    url: https://example.com/sign
check:
  success: ["ok"]
`
	items := lintDraft(y, t.TempDir(), "example.com")
	found := false
	for _, it := range items {
		if strings.Contains(it.Message, "credDomains 越界") {
			found = true
		}
	}
	if !found {
		t.Errorf("credDomains 模板条目应按越界报错: %+v", items)
	}
}

// 与主域一致的声明（公共库人工审核后的正常形态）不报 credDomains 相关错误。
func TestLintDraftCredDomainsSameMainOK(t *testing.T) {
	y := `id: qd-ai-examplecom
name: 示例
allowedHosts: [example.com]
credDomains: [example.com, www.example.com]
steps:
  - name: 签到
    url: https://example.com/sign
check:
  success: ["ok"]
`
	for _, it := range lintDraft(y, t.TempDir(), "example.com") {
		if strings.Contains(it.Message, "credDomains") {
			t.Errorf("与主域一致的 credDomains 不该报错: %+v", it)
		}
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
