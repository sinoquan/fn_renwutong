package ruleslint

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"renwutong/internal/sites"
)

// placeholderRe 与引擎里的 expand() 用同一套写法：{{name}} / {{name|filter}}。
var placeholderRe = regexp.MustCompile(`\{\{([^}]+)\}\}`)

// Violation 是一条 lint 结果：某文件某步骤引用了未声明的模板变量。
type Violation struct {
	File  string // 规则文件路径
	Task  string // 任务 key（站点级 steps 用 "-"）
	Step  string // 步骤名（可能为空）
	Where string // url / body / header:cookie / browser.header:xx
	Var   string // 未声明的变量名
	Raw   string // 原始占位符，如 {{token}}
	// Kind 便于分流处置：
	//   "missing_var"      —— 普通变量名，大概率是规则漏了 fields / capture
	//   "unsupported_expr" —— 录制工具产出的表达式（含 ( [ : 等），引擎的 expand()
	//                         根本不认，运行时静默变空串。这类要么给引擎加支持，要么改规则
	Kind string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s [task=%s step=%q %s] %s %q（原文 %s）",
		filepath.Base(v.File), v.Task, v.Step, v.Where, v.Kind, v.Var, v.Raw)
}

// LintDir 扫描一个目录下所有 yaml，返回违规清单（按文件+变量排序）。
//
// 只读、不改任何规则：这份结果先给人看，判断是规则写错还是 lint 太严。
func LintDir(dir string) ([]Violation, []string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var out []Violation
	var scanned []string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, err
		}
		var pack sites.RulePack
		if err := yaml.Unmarshal(raw, &pack); err != nil {
			// 格式坏的文件不归 lint 管（那是加载器会报的错），跳过。
			continue
		}
		scanned = append(scanned, p)
		out = append(out, lintPack(p, &pack)...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		if out[i].Var != out[j].Var {
			return out[i].Var < out[j].Var
		}
		return out[i].Step < out[j].Step
	})
	return out, scanned, nil
}

// lintPack 检查单个规则包。
func lintPack(file string, pack *sites.RulePack) []Violation {
	// 1) 合法的模板变量
	known := map[string]bool{
		// 引擎内建：runSteps 里 params["__base"] = baseURL
		"__base": true,
		// random(...) 是伪变量，由 expandRandom 处理（见 knownExpr）
	}
	for _, f := range pack.Fields {
		if strings.TrimSpace(f.Key) != "" {
			known[f.Key] = true
		}
	}

	var out []Violation

	if len(pack.Tasks) > 0 {
		for _, t := range pack.Tasks {
			out = append(out, lintSteps(file, t.Key, t.Steps, known)...)
		}
		return out
	}
	// 老规则：站点级 steps
	return append(out, lintSteps(file, "-", pack.Steps, known)...)
}

func lintSteps(file, taskKey string, steps []sites.StepSpec, baseKnown map[string]bool) []Violation {
	// capture 在同一任务内**全量**收集（引擎里 capture 是逐步生效的，但 lint 不做
	// 时序分析：把任务内所有 capture 都算已知，宁可漏报也不误报 —— 这份清单是给人看的）。
	known := make(map[string]bool, len(baseKnown)+8)
	for k := range baseKnown {
		known[k] = true
	}
	for _, s := range steps {
		for name := range s.Capture {
			if strings.TrimSpace(name) != "" {
				known[name] = true
			}
		}
	}

	var out []Violation
	for _, s := range steps {
		check := func(where, tmpl string) {
			for _, m := range placeholderRe.FindAllStringSubmatch(tmpl, -1) {
				expr := strings.TrimSpace(m[1])
				// 去掉 filter：{{formhash|urlencode}} → formhash
				parts := strings.Split(expr, "|")
				name := strings.TrimSpace(parts[0])
				if name == "" || strings.HasPrefix(name, "random(") {
					continue
				}
				// 带 default(...) 的占位符有兜底值，运行时有内容 → 不算违规。
				// 不排掉的话这批会是纯噪音（例如 {{ua|default('Mozilla/5.0 …')}}）。
				hasDefault := false
				for _, f := range parts[1:] {
					if strings.HasPrefix(strings.TrimSpace(f), "default(") {
						hasDefault = true
						break
					}
				}
				if hasDefault || known[name] {
					continue
				}
				kind := "missing_var"
				if strings.ContainsAny(name, "([:") {
					kind = "unsupported_expr"
				}
				out = append(out, Violation{
					File: file, Task: taskKey, Step: s.Name,
					Where: where, Var: name, Raw: m[0], Kind: kind,
				})
			}
		}
		check("url", s.URL)
		check("body", s.Body)
		for hk, hv := range s.Headers {
			check("header:"+hk, hv)
		}
		// 浏览器步骤的 headers 也走模板展开（BrowserSpec.Headers）
		if s.Browser != nil {
			for hk, hv := range s.Browser.Headers {
				check("browser.header:"+hk, hv)
			}
		}
	}
	return out
}
