package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"renwutong/internal/ruleslint"
	"renwutong/internal/sites"

	"gopkg.in/yaml.v3"
)

// lintDraft 对草稿做两类检查，输出带行号的 lint 清单：
//  1. 变量检查：复用 ruleslint（与规则库同一套标准，AI 写的规则没有豁免权）；
//     违规项通过在草稿里定位占位符原文得到行号。
//  2. 结构检查：id/allowedHosts/steps/check 这些「缺了就没法用」的骨架字段。
func lintDraft(yamlText, dir, mainHost string) []LintItem {
	items := []LintItem{}
	// 草稿写进目录，ruleslint 按目录扫描（它只认 .yaml 文件）。
	if err := os.MkdirAll(dir, 0o700); err == nil {
		if err := os.WriteFile(filepath.Join(dir, "draft.yaml"), []byte(yamlText), 0o600); err == nil {
			if vs, _, err := ruleslint.LintDir(dir); err == nil {
				lines := strings.Split(yamlText, "\n")
				for _, v := range vs {
					items = append(items, LintItem{
						Line:    findLine(lines, v.Raw),
						Message: lintMessage(v),
					})
				}
			}
		}
	}
	items = append(items, structuralChecks(yamlText, mainHost)...)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Line < items[j].Line })
	return items
}

// lintMessage 把 ruleslint 的违规翻成给人看的中文。
func lintMessage(v ruleslint.Violation) string {
	switch v.Kind {
	case "missing_var":
		return fmt.Sprintf("步骤 %q 的 %s 引用了未声明的变量 %s：需在 fields 里声明，或加 default() 兜底", v.Step, v.Where, v.Raw)
	case "unsupported_expr":
		return fmt.Sprintf("步骤 %q 的 %s 引用了引擎不支持的表达式 %s", v.Step, v.Where, v.Raw)
	case "needs_loop":
		return fmt.Sprintf("步骤 %q 的 %s 使用了数组下标 %s，引擎暂不支持循环取值", v.Step, v.Where, v.Raw)
	default:
		return fmt.Sprintf("步骤 %q 的 %s 变量 %s 有问题（%s）", v.Step, v.Where, v.Raw, v.Kind)
	}
}

// structuralChecks 做骨架检查。行号来自 yaml.Node；
// 语法解析失败的错误由 verifyDraft 单独报，这里不重复。
func structuralChecks(yamlText, mainHost string) []LintItem {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(yamlText), &root); err != nil {
		return nil
	}
	if len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return []LintItem{{Message: "顶层必须是键值映射（id: … / steps: …）"}}
	}
	top := root.Content[0]
	var items []LintItem
	add := func(line int, format string, a ...any) {
		items = append(items, LintItem{Line: line, Message: fmt.Sprintf(format, a...)})
	}

	idNode := mapValue(top, "id")
	if idNode == nil || strings.TrimSpace(idNode.Value) == "" {
		add(top.Line, "缺少 id，应为 qd-ai-<主域去点>")
	} else if !strings.HasPrefix(strings.TrimSpace(idNode.Value), "qd-ai-") {
		add(idNode.Line, "id 应以 qd-ai- 开头（当前 %s）", strings.TrimSpace(idNode.Value))
	}

	nameNode := mapValue(top, "name")
	if nameNode == nil || strings.TrimSpace(nameNode.Value) == "" {
		add(top.Line, "缺少 name（站点显示名）")
	}

	hostsNode := mapValue(top, "allowedHosts")
	if hostsNode == nil || len(hostsNode.Content) == 0 {
		add(top.Line, "缺少 allowedHosts（只写站点主域）")
	} else if mainHost != "" {
		found := false
		for _, c := range hostsNode.Content {
			h := strings.ToLower(strings.TrimSpace(c.Value))
			if h == mainHost || strings.HasSuffix(h, "."+mainHost) {
				found = true
				break
			}
		}
		if !found {
			add(hostsNode.Line, "allowedHosts 必须包含主域 %s", mainHost)
		}
	}

	// credDomains：AI 草稿一律不生成（system prompt 已明令禁止）。万一模型输出
	// 了，只容忍与主域一致的声明 —— 超出主域的声明会让「凭据只发站点主域」的
	// 硬约束在 AI 生成的规则上打开缺口，必须报错拦下。模板条目无法静态判定
	// 归属，同样按越界处理；公共库的合法多主域声明走人工审核，不经过 AI。
	if credNode := mapValue(top, "credDomains"); credNode != nil && len(credNode.Content) > 0 {
		mainBase := ""
		if mainHost != "" {
			mainBase = sites.BaseDomain(mainHost)
		}
		for _, c := range credNode.Content {
			d := strings.ToLower(strings.TrimSpace(c.Value))
			if d == "" {
				continue
			}
			if strings.Contains(d, "{{") || mainBase == "" || sites.BaseDomain(d) != mainBase {
				add(credNode.Line, "credDomains 越界：AI 草稿只允许声明主域 %s（声明了 %s）", mainHost, d)
			}
		}
	}

	stepsNode := mapValue(top, "steps")
	tasksNode := mapValue(top, "tasks")
	stepsEmpty := stepsNode == nil || len(stepsNode.Content) == 0
	tasksEmpty := tasksNode == nil || len(tasksNode.Content) == 0
	if stepsEmpty && tasksEmpty {
		add(top.Line, "缺少 steps（或 tasks），站点无法执行")
		return items
	}
	// tasks 风格的判定在各 task 内部，这里不再往下检查。
	if !tasksEmpty {
		return items
	}
	checkNode := mapValue(top, "check")
	if checkNode == nil {
		add(top.Line, "缺少 check：没有判定就无法区分成功与失败")
		return items
	}
	if checkNode.Kind != yaml.MappingNode {
		add(checkNode.Line, "check 必须是映射（success/already/notLogin/manual）")
		return items
	}
	succ := mapValue(checkNode, "success")
	if succ == nil || len(succ.Content) == 0 {
		add(checkNode.Line, "check.success 为空，任务会永远判失败")
	}
	return items
}

// mapValue 在映射节点里按键取值；不是映射或没有该键返回 nil。
func mapValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// findLine 在草稿里定位一段原文（占位符）第一次出现的行；找不到返回 0。
func findLine(lines []string, needle string) int {
	if needle == "" {
		return 0
	}
	for i, l := range lines {
		if strings.Contains(l, needle) {
			return i + 1
		}
	}
	return 0
}

// yamlLineRe 从 yaml.v3 的错误信息里抠行号（形如 "yaml: line 3: ..."）。
var yamlLineRe = regexp.MustCompile(`line (\d+)`)

// yamlErrLine 解析 yaml 错误里的行号；解析不出返回 0。
func yamlErrLine(err error) int {
	if err == nil {
		return 0
	}
	m := yamlLineRe.FindStringSubmatch(err.Error())
	if len(m) > 1 {
		if n, cerr := strconv.Atoi(m[1]); cerr == nil {
			return n
		}
	}
	return 0
}
