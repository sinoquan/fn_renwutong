package sites

import (
	"crypto/md5"
	"encoding/hex"
	"math"
	"strconv"
	"strings"
	"time"
)

// 本文件实现模板表达式的求值：把 {{...}} 里的内容算成一个字符串。
//
// 背景：规则里有两种来源的写法 ——
//  1. 我们自己的规则：只写变量名，或 random(a,b,x)
//  2. PT-depiler 录制生成的规则：会写出 timestamp('float')、multiply(x, 1000)、
//     ts_us[:13]、md5(password) 这类表达式
//
// 第 2 类以前被整段当成"变量名"去查表 → 静默变成空串，站点签名/时间戳参数
// 全部失效。这个文件把它们实现掉。
//
// **唯一的失败语义**：不认识就返回 ok=false，调用方退回"当变量名查表"的老行为。
// 绝不 panic、绝不中断执行 —— 一条规则写错不该让整次执行崩掉。

// evalExpr 计算一个表达式（调用方已剥离 |filter 部分）。
// ok=false 表示不认识，调用方必须退回 p[expr]。
func evalExpr(expr string, vars map[string]string) (string, bool) {
	p := &exprParser{s: expr, vars: vars}
	v, ok := p.parseValue()
	if !ok {
		return "", false
	}
	p.skipSpaces()
	if p.i != len(p.s) {
		// 还有剩余字符（例如数组索引表达式）→ 不认识
		return "", false
	}
	return v, true
}

type exprParser struct {
	s    string
	i    int
	vars map[string]string
}

func (p *exprParser) skipSpaces() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

func (p *exprParser) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

// parseValue 解析「一个值 + 若干后缀切片」。
func (p *exprParser) parseValue() (string, bool) {
	v, ok := p.parsePrimary()
	if !ok {
		return "", false
	}
	for {
		p.skipSpaces()
		if p.peek() != '[' {
			return v, true
		}
		start := p.i + 1
		end := strings.IndexByte(p.s[start:], ']')
		if end < 0 {
			return "", false
		}
		inner := p.s[start : start+end]
		p.i = start + end + 1
		nv, ok := applySlice(v, inner)
		if !ok {
			return "", false
		}
		v = nv
	}
}

func (p *exprParser) parsePrimary() (string, bool) {
	p.skipSpaces()
	if p.i >= len(p.s) {
		return "", false
	}
	c := p.s[p.i]

	// 字符串字面量：'x' / "x"（支持反斜杠转义）
	if c == '\'' || c == '"' {
		quote := c
		p.i++
		var sb strings.Builder
		for p.i < len(p.s) && p.s[p.i] != quote {
			if p.s[p.i] == '\\' && p.i+1 < len(p.s) {
				p.i++
			}
			sb.WriteByte(p.s[p.i])
			p.i++
		}
		if p.i >= len(p.s) {
			return "", false
		}
		p.i++
		return sb.String(), true
	}

	// 数字字面量（含负号与小数）
	if isDigit(c) || (c == '-' && p.i+1 < len(p.s) && isDigit(p.s[p.i+1])) {
		start := p.i
		p.i++
		for p.i < len(p.s) && (isDigit(p.s[p.i]) || p.s[p.i] == '.') {
			p.i++
		}
		return p.s[start:p.i], true
	}

	// 标识符 → 变量 或 函数调用
	start := p.i
	for p.i < len(p.s) && isIdentByte(p.s[p.i]) {
		p.i++
	}
	if p.i == start {
		return "", false
	}
	name := p.s[start:p.i]
	p.skipSpaces()
	if p.peek() == '(' {
		args, ok := p.parseArgs()
		if !ok {
			return "", false
		}
		return callExprFunc(name, args)
	}
	// 变量查表：未声明就是空串（与老行为一致，不报错）
	return p.vars[name], true
}

// parseArgs 解析括号里的参数列表（支持嵌套调用与字符串字面量）。
func (p *exprParser) parseArgs() ([]string, bool) {
	p.i++ // 跳过 (
	var out []string
	p.skipSpaces()
	if p.peek() == ')' {
		p.i++
		return out, true
	}
	for {
		v, ok := p.parseValue()
		if !ok {
			return nil, false
		}
		out = append(out, v)
		p.skipSpaces()
		switch p.peek() {
		case ',':
			p.i++
		case ')':
			p.i++
			return out, true
		default:
			return nil, false
		}
	}
}

// callExprFunc 分派函数调用。参数已经递归求值成字符串。
func callExprFunc(name string, args []string) (string, bool) {
	switch strings.ToLower(name) {
	case "timestamp":
		return evalTimestamp(args), true
	case "multiply":
		return evalMultiply(args)
	case "md5":
		if len(args) != 1 {
			return "", false
		}
		sum := md5.Sum([]byte(args[0]))
		return hex.EncodeToString(sum[:]), true
	case "random":
		// 复用老实现，保证 random 的行为与以前逐字一致
		return expandRandom("random(" + strings.Join(args, ",") + ")"), true
	}
	return "", false
}

// evalTimestamp 支持 timestamp() / timestamp('int') / timestamp('float') / timestamp('ms')。
func evalTimestamp(args []string) string {
	now := time.Now()
	mode := ""
	if len(args) > 0 {
		mode = strings.ToLower(strings.Trim(args[0], `"' `))
	}
	switch mode {
	case "", "int", "s":
		return strconv.FormatInt(now.Unix(), 10)
	case "float":
		// 秒 + 毫秒小数，固定 3 位：1795593612.345
		// 用 UnixNano/1e9 而不是 float64(Unix()) 是为了保住毫秒精度。
		return strconv.FormatFloat(float64(now.UnixNano())/1e9, 'f', 3, 64)
	case "ms":
		return strconv.FormatInt(now.UnixNano()/int64(time.Millisecond), 10)
	}
	return ""
}

// evalMultiply 连乘（支持 2 个及以上参数）。
func evalMultiply(args []string) (string, bool) {
	if len(args) < 2 {
		return "", false
	}
	r := 1.0
	for _, a := range args {
		f, err := strconv.ParseFloat(strings.TrimSpace(a), 64)
		if err != nil {
			return "", false
		}
		r *= f
	}
	return formatNumber(r), true
}

// formatNumber 把数值格式化成规则要的字符串形态。
//
// 两条硬要求（站点签名会因为格式不同而对不上）：
//  1. 整数必须是纯整数：不能出现 1.79e+12 这种科学计数法，也不能有 ".000000"
//  2. 浮点噪声要吸收掉：timestamp('float')*1000 在 float64 下可能算出
//     1795593612345.0000000002，必须当成 1795593612345
func formatNumber(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return ""
	}
	// 相对容差吸收浮点误差：|f - round(f)| 小于 max(1e-9, |f|*1e-12) 就当整数。
	// 真正的分数（如 1.5）差 0.5，远大于容差，不会被误取整。
	r := math.Round(f)
	tol := math.Max(1e-9, math.Abs(f)*1e-12)
	if math.Abs(f-r) <= tol && math.Abs(r) < 1e18 {
		return strconv.FormatInt(int64(r), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// applySlice 处理 x[a:b] / x[:b] / x[a:]（按 rune 切，避免把中文切成半个字符）。
func applySlice(v, inner string) (string, bool) {
	parts := strings.Split(inner, ":")
	if len(parts) != 2 {
		return "", false
	}
	runes := []rune(v)
	lo, hi := 0, len(runes)
	if s := strings.TrimSpace(parts[0]); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return "", false
		}
		lo = n
	}
	if s := strings.TrimSpace(parts[1]); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return "", false
		}
		hi = n
	}
	// 越界一律夹住而不是报错：规则里的切片边界常写死，
	// 上游返回的内容长短不一，越界就取到端点最符合意图。
	if lo < 0 {
		lo = 0
	}
	if hi > len(runes) {
		hi = len(runes)
	}
	if lo > hi {
		lo = hi
	}
	return string(runes[lo:hi]), true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isIdentByte(c byte) bool {
	return c == '_' || c == '$' || c == '.' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || isDigit(c)
}
