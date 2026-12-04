package ruleslint

import (
	"os"
	"path/filepath"
	"testing"
)

// credDomains 形状检查：每项要么是 {{模板}}（运行时展开，放行），要么必须
// 长得像域名。声明错了的后果是凭据被拦、任务归 manual，写规则时就要看到。
func writeRule(t *testing.T, credDomainsBlock string) []Violation {
	t.Helper()
	dir := t.TempDir()
	y := "id: demo\nname: 示例\nallowedHosts: [example.com]\n" + credDomainsBlock +
		"\nsteps:\n  - name: 签到\n    url: https://example.com/sign\n" +
		"check:\n  success: [\"ok\"]\n"
	p := filepath.Join(dir, "demo.yaml")
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	viol, _, err := LintDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return viol
}

func hasCredViolation(vs []Violation, item string) bool {
	for _, v := range vs {
		if v.Kind == "cred_domain_bad" && v.Var == item {
			return true
		}
	}
	return false
}

func TestCredDomainsShape(t *testing.T) {
	cases := []struct {
		name string
		line string // YAML 里 credDomains 的条目行
		item string // 解析后的条目值（违规清单里应出现原文）
		bad  bool
	}{
		{"合法主域", "  - m-team.cc", "m-team.cc", false},
		{"多段后缀域名", "  - site.com.cn", "site.com.cn", false},
		{"IPv4 字面量", "  - 127.0.0.1", "127.0.0.1", false},
		{"模板放行", "  - \"{{domain|default('a.com')}}\"", "{{domain|default('a.com')}}", false},
		{"带协议", "  - 'https://evil.com'", "https://evil.com", true},
		{"带路径", "  - 'evil.com/path'", "evil.com/path", true},
		{"带端口", "  - 'evil.com:8080'", "evil.com:8080", true},
		{"通配符", "  - '*.example.com'", "*.example.com", true},
		{"以点开头", "  - '.example.com'", ".example.com", true},
		{"空段", "  - example..com", "example..com", true},
		{"含空白", "  - 'my host'", "my host", true},
		{"单标签", "  - localhost", "localhost", true},
		{"带@", "  - 'user@evil.com'", "user@evil.com", true},
	}
	for _, c := range cases {
		vs := writeRule(t, "credDomains:\n"+c.line)
		got := hasCredViolation(vs, c.item)
		if got != c.bad {
			t.Errorf("%s: credDomains 项 %q 期望违规=%v，实际违规=%v（%+v）", c.name, c.item, c.bad, got, vs)
		}
	}
}

func TestCredDomainsEmptyItemSkipped(t *testing.T) {
	// 空条目静默跳过（引擎侧同样丢弃），不算违规 —— 别为空行制造噪音。
	vs := writeRule(t, "credDomains:\n  - \"\"")
	if hasCredViolation(vs, "") {
		t.Errorf("空条目不该报违规: %+v", vs)
	}
}
