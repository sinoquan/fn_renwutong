package sites

import (
	"fmt"
	"regexp"
	"strings"
)

// 本文件实现「按列表重复执行一步」（each），v2.0.181 起提供，严格 opt-in。
//
// 背景：百度贴吧签到是按「吧」逐个签的，每个账号关注的吧还不一样。
// 把十几个吧硬编码成十几个 step 会把私人数据写进公共规则库，不能接受；
// 规则改为让用户填一个吧名列表（fields 里的 textarea），引擎负责把某一步按列表展开。
//
// 为什么在 runSteps 里做展开、而不是加载期做：
//  1. 列表来自本次执行的参数 p，加载期拿不到；
//  2. 展开结果只对本次执行有效，不能写回加载期解析好的 resolvedTask（并发只读）；
//  3. 展开后的副本走的是**同一段**请求/展开/capture/judgeAll 代码，
//     不引入第二条执行路径 —— 这是老规则零回归的唯一保证。

// maxEachItems 是单个 each 步骤最多展开的份数。
// 贴吧类站点一次签几十个吧已经很多，50 是防误填（整页文本粘进 textarea）的保险丝。
const maxEachItems = 50

// isEachSeparator 判断 r 是不是列表分隔符。
// 六种：换行、制表符、英文逗号/分号、中文逗号/分号。
// 把 \r 一并算进来，Windows 的 \r\n 不会在切分后留下尾巴。
func isEachSeparator(r rune) bool {
	switch r {
	case '\n', '\r', '\t', ',', ';', '，', '；':
		return true
	default:
		return false
	}
}

// splitEachList 把一段原始文本切成列表：
// 按分隔符切 → 逐项 TrimSpace → 丢空项 → 去重且保序 → 最多 50 项（超出截断）。
//
// 用 FieldsFunc 而不是先 Replacer 再 Split：它会把连续分隔符当成一个、
// 直接丢掉空段，去重保序的循环里就不用再处理 ",,," 这种噪音。
func splitEachList(raw string) []string {
	out := make([]string, 0, 8)
	seen := make(map[string]bool, 8)
	for _, seg := range strings.FieldsFunc(raw, isEachSeparator) {
		item := strings.TrimSpace(seg)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
		if len(out) >= maxEachItems {
			break
		}
	}
	return out
}

// eachVarRe 构造「精确匹配 {{as...}} 整个占位符」的正则。
//
// 捕获组 1 是过滤器链（含前导 |，例如 "|urlencode"）；没有过滤器时为空。
// 结尾的 `\}\}` 吃掉两个右花括号。替换时把变量名换成内部变量名，
// 过滤器链和结尾原样拼回去 —— expand() 因此仍能按 | 依次应用过滤器。
//
// 为什么不只替换「{{ + as」这个前缀：kw 是 keyword / kw2 等名字的前缀，
// 前缀式替换会把 {{keyword}} 误伤成 {{__each_0_0eyword}}。这里要求 as 之后
// 必须紧跟 |、空白或 }}，与 placeholderRe 的边界一致，所以 {{tbs}}、
// {{cookie}}、{{keyword}} 一个都不会被碰到。
func eachVarRe(as string) *regexp.Regexp {
	return regexp.MustCompile(`\{\{\s*` + regexp.QuoteMeta(as) + `\s*([|][^{}]*)?\}\}`)
}

// expandEachSteps 把 steps 中声明了 each 的步骤按 p[Each] 列表展开成 N 份。
//
// 契约：
//   - 不带 each 的步骤原样保留（值拷贝；返回值一定是新 slice，从不改原 step 的字段）；
//   - 带 each 的步骤按列表逐项生成副本，列表为空则展开成 0 份（不执行）；
//   - 每项写入一个本次唯一的内部变量 p["__each_<stepIndex>_<i>"]，
//     并把副本 URL / Body / Headers 的所有 value 中 {{As}} / {{ As }} /
//     {{As|urlencode}} 这类占位符的**变量名部分**改写成该内部变量，
//     | 过滤器链与结尾 }} 原样保留；
//   - 副本 Name 改成 "<原名> · <该项>"，Each/As 清空，防止二次展开；
//     每个副本（含第一份）都带上原 step 的 EachDelayMs，由 runSteps 统一做间隔；
//   - 副本 Headers 必须是新 map，绝不写回原 step 的 Headers
//     （否则同一张 map 会被最后一次展开覆盖）。
//
// p 由调用方（runSteps）保证是可写的非 nil map：内部变量必须写进同一张表，
// 后续 expand() 才查得到。函数不会复制 p。nil 时读 p[Each] 得空列表，
// 展开成 0 份，不会写入、不会 panic。
func expandEachSteps(steps []StepSpec, p map[string]string) []StepSpec {
	out := make([]StepSpec, 0, len(steps))
	for idx, step := range steps {
		eachKey := strings.TrimSpace(step.Each)
		if eachKey == "" {
			// opt-in 的关键路径：现有规则全部走这里，只做值拷贝。
			out = append(out, step)
			continue
		}

		as := strings.TrimSpace(step.As)
		if as == "" {
			as = "item"
		}
		items := splitEachList(p[eachKey])
		re := eachVarRe(as)

		for i, item := range items {
			// 内部变量名带上原步骤下标与项下标，保证「同一次展开内」全局唯一：
			// 两个 each 步骤不会撞名，同一步的 N 份也各自指向自己的值。
			internalVar := fmt.Sprintf("__each_%d_%d", idx, i)
			p[internalVar] = item

			// ${1} 用显式组名边界：后面紧跟 "}}"，比 $1 更不容易读错。
			repl := "{{" + internalVar + "${1}}}"
			replace := func(s string) string {
				return re.ReplaceAllString(s, repl)
			}

			clone := step
			clone.URL = replace(step.URL)
			clone.Body = replace(step.Body)
			if step.Headers != nil {
				clone.Headers = make(map[string]string, len(step.Headers))
				for k, v := range step.Headers {
					clone.Headers[k] = replace(v)
				}
			}
			clone.Name = step.Name + " · " + item
			clone.Each = ""
			clone.As = ""
			// 副本保留原 step 声明的间隔，由 runSteps 在发出前 sleep。
			clone.EachDelayMs = step.EachDelayMs
			out = append(out, clone)
		}
	}
	return out
}
