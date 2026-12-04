package ruleslint

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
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

	// credDomains 是「凭据可发往的主域」的显式声明（凭据只发站点主域硬约束的
	// 声明通道，见 sites/credhost.go）。声明错了的后果是凭据被拦、任务归 manual，
	// 所以形状必须在写规则时就拦下：每项要么是 {{模板}}（运行时展开，放行，
	// 引擎侧还有形状兜底），要么必须长得像域名 —— 不含协议/路径/端口/通配符。
	for _, d := range pack.CredDomains {
		item := strings.TrimSpace(d)
		if item == "" || placeholderRe.MatchString(item) {
			continue
		}
		if !credDomainRe.MatchString(strings.ToLower(item)) {
			out = append(out, Violation{
				File: file, Task: "-", Step: "",
				Where: "credDomains", Var: item, Raw: item,
				Kind: "cred_domain_bad",
			})
		}
	}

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
		// captureHeaders 的 key 与 capture 一样是引擎写入的变量名，
		// 不收集会把规则里合法的 {{captcha}} 记成 missing_var。
		for name := range s.CaptureHeaders {
			if strings.TrimSpace(name) != "" {
				known[name] = true
			}
		}
		// each 步骤的 {{as}} 是引擎在展开时注入的循环变量，不在 fields/capture 里。
		// 不把它算已知会把 QD 规则里合法的 {{kw}} 记成 missing_var。
		// as 缺省为 "item"，与 internal/sites/expandEachSteps 保持一致。
		if strings.TrimSpace(s.Each) != "" {
			as := strings.TrimSpace(s.As)
			if as == "" {
				as = "item"
			}
			known[as] = true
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
				// 引擎已支持的表达式（internal/sites/expr.go）不算违规。
				if isEngineExpr(name) {
					continue
				}
				kind := "unsupported_expr"
				if isArrayIndexExpr(name) {
					// 数组索引 + 循环变量（author_uids[int(loop_index0)]）：
					// 需要引擎支持数组变量与循环，本期不做 → 单独分类，别混进普通错误里。
					kind = "needs_loop"
				} else if !strings.ContainsAny(name, "([:") {
					kind = "missing_var"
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

// engineFuncs 是 internal/sites/expr.go 已实现的表达式函数。
// lint 必须认识它们，否则"引擎已经支持了"的规则会一直留在违规清单里。
var engineFuncs = []string{"timestamp(", "multiply(", "md5(", "random("}

// isEngineExpr 判断这个占位符是引擎已经能算的表达式（不算违规）。
func isEngineExpr(expr string) bool {
	low := strings.ToLower(strings.TrimSpace(expr))
	for _, fn := range engineFuncs {
		if strings.HasPrefix(low, fn) {
			return true
		}
	}
	// x[a:b] / x[:b] / x[a:] —— 数字切片，expr.go 的 applySlice 支持
	if m := sliceExprRe.FindStringSubmatch(strings.TrimSpace(expr)); m != nil {
		return true
	}
	// 纯数字字面量
	if _, err := strconv.ParseFloat(strings.TrimSpace(expr), 64); err == nil {
		return true
	}
	return false
}

// sliceExprRe 匹配「变量 + 数字切片」，如 ts_us[:13]、token[0:35]。
var sliceExprRe = regexp.MustCompile(`^[A-Za-z_$][\w$.]*\s*\[\s*\d*\s*:\s*\d*\s*\]$`)

// credDomainRe 合法凭据域声明：普通域名（多段、字母数字连字符、TLD≥2 字母）
// 或 IPv4 字面量。端口/协议/路径/通配符都不在该有的形状里 —— credDomains 是
// eTLD+1 级别的声明，带端口或路径的条目只会说明规则写错了。
var credDomainRe = regexp.MustCompile(`^((?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}|\d{1,3}(?:\.\d{1,3}){3})$`)

// isArrayIndexExpr 判断是否是「数组下标」写法（下标不是数字切片），
// 例如 author_uids[int(loop_index0)]。这类需要数组变量 + 循环，引擎本期不支持。
func isArrayIndexExpr(expr string) bool {
	s := strings.TrimSpace(expr)
	if !strings.Contains(s, "[") || !strings.Contains(s, "]") {
		return false
	}
	// 数字切片不算数组索引（那种是引擎支持的）
	if sliceExprRe.MatchString(s) {
		return false
	}
	return true
}
