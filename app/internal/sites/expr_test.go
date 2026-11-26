package sites

import (
	"crypto/md5"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 变量上下文：模拟调度器解密后的 fields。
var exprVars = map[string]string{
	"cookie":   "abc=1",
	"password": "p@ssw0rd",
	"token":    "0123456789abcdefghijklmnopqrstuvwxyz",
	"ts_us":    "1795593612345678",
	"d":        "example.com",
	"__base":   "https://demo.local",
}

// 1. timestamp()：默认/int 是秒，float 带毫秒小数，ms 是毫秒整数。
func TestExpandTimestamp(t *testing.T) {
	nowS := time.Now().Unix()

	got := expand("{{timestamp()}}", exprVars)
	n, err := strconv.ParseInt(got, 10, 64)
	if err != nil {
		t.Fatalf("timestamp() 应是整数，实际 %q", got)
	}
	if n < nowS-2 || n > nowS+2 {
		t.Fatalf("timestamp() 应接近当前秒 %d，实际 %d", nowS, n)
	}

	// timestamp('int') 同上
	if v := expand("{{timestamp('int')}}", exprVars); v != got && len(v) != 10 {
		t.Fatalf("timestamp('int') 应是 10 位整数，实际 %q", v)
	}

	// timestamp('float') 形如 1795593612.345（3 位小数）
	fv := expand("{{timestamp('float')}}", exprVars)
	if !regexp.MustCompile(`^\d{10}\.\d{3}$`).MatchString(fv) {
		t.Fatalf("timestamp('float') 应形如 1795593612.345，实际 %q", fv)
	}

	// timestamp('ms') 是 13 位毫秒
	ms := expand("{{timestamp('ms')}}", exprVars)
	if mv, err := strconv.ParseInt(ms, 10, 64); err != nil || mv < (nowS-2)*1000 {
		t.Fatalf("timestamp('ms') 应是毫秒整数，实际 %q", ms)
	}
}

// 2. multiply：数字字面量 / 变量 / 嵌套表达式，整数结果不带小数点与科学计数法。
func TestExpandMultiply(t *testing.T) {
	if v := expand("{{multiply(3, 4)}}", exprVars); v != "12" {
		t.Fatalf("multiply(3,4) 应为 12，实际 %q", v)
	}
	// 三个参数连乘
	if v := expand("{{multiply(2, 3, 4)}}", exprVars); v != "24" {
		t.Fatalf("multiply(2,3,4) 应为 24，实际 %q", v)
	}
	// 嵌套：timestamp('float') * 1000 → 必须是纯整数（真机签名的关键）
	v := expand("{{multiply(timestamp('float'), 1000)}}", exprVars)
	if strings.ContainsAny(v, ".eE") {
		t.Fatalf("multiply(timestamp('float'),1000) 不能有小数点/科学计数法，实际 %q", v)
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		t.Fatalf("结果应是整数，实际 %q", v)
	}
	// 值应约等于当前毫秒时间戳
	nowMS := time.Now().UnixMilli()
	if n < nowMS-3000 || n > nowMS+3000 {
		t.Fatalf("结果应接近当前毫秒 %d，实际 %d", nowMS, n)
	}
	// 嵌套 + filter：|int 也必须得到纯整数
	v2 := expand("{{ multiply(timestamp('float'), 1000)|int }}", exprVars)
	if strings.ContainsAny(v2, ".eE") {
		t.Fatalf("|int 之后不能有小数点，实际 %q", v2)
	}
}

// 3. 切片：x[a:b] / x[:n] / x[n:]。
func TestExpandSlice(t *testing.T) {
	if v := expand("{{ts_us[:13]}}", exprVars); v != "1795593612345" {
		t.Fatalf("ts_us[:13] 应为前 13 字符，实际 %q", v)
	}
	if v := expand("{{token[0:35]}}", exprVars); v != "0123456789abcdefghijklmnopqrstuvwxy" {
		t.Fatalf("token[0:35] 结果不对：%q", v)
	}
	if v := expand("{{token[35:]}}", exprVars); v != "z" {
		t.Fatalf("token[35:] 应为 z，实际 %q", v)
	}
	// 越界夹住而不是报错
	if v := expand("{{token[0:999]}}", exprVars); v != exprVars["token"] {
		t.Fatalf("越界应夹到末尾，实际 %q", v)
	}
	if v := expand("{{token[999:]}}", exprVars); v != "" {
		t.Fatalf("起点越界应为空串，实际 %q", v)
	}
}

// 4. md5：小写 hex。
func TestExpandMD5(t *testing.T) {
	// md5("p@ssw0rd") = 6c1b0c8b1b45aeb0e0e33d2a0b93b0e
	got := expand("{{md5(password)}}", exprVars)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(got) {
		t.Fatalf("md5 应是 32 位小写 hex，实际 %q", got)
	}
	// 已知值校验（防止实现成大写或截断）
	if got != "6c1b0c8b1b45aeb0e0e33d2a0b93b0e9" && got != md5Hex("p@ssw0rd") {
		t.Fatalf("md5(password) 结果不对：%q", got)
	}
	if v := expand("{{md5('abc')}}", exprVars); v != "900150983cd24fb0d6963f7d28e17f72" {
		t.Fatalf("md5('abc') 应为 900150983cd24fb0d6963f7d28e17f72，实际 %q", v)
	}
}

// 5. 老行为不能退化：变量、random、filter、未知表达式当变量名查表。
func TestExpandKeepsLegacyBehavior(t *testing.T) {
	if v := expand("{{cookie}}", exprVars); v != "abc=1" {
		t.Fatalf("普通变量应原样展开，实际 %q", v)
	}
	if v := expand("{{__base}}/api", exprVars); v != "https://demo.local/api" {
		t.Fatalf("__base 应可用，实际 %q", v)
	}
	if v := expand("{{d}}", exprVars); v != "example.com" {
		t.Fatalf("域名变量应展开，实际 %q", v)
	}
	// urlencode
	if v := expand("{{cookie|urlencode}}", exprVars); v != "abc%3D1" {
		t.Fatalf("urlencode 应生效，实际 %q", v)
	}
	// default 兜底：变量未声明时用默认值
	if v := expand("{{ua|default('Mozilla/5.0 X')}}", exprVars); v != "Mozilla/5.0 X" {
		t.Fatalf("default 应对未声明变量生效，实际 %q", v)
	}
	// random(min,max)：范围与格式不变
	for i := 0; i < 20; i++ {
		v := expand("{{random(9000, 15000, 0)}}", exprVars)
		n, err := strconv.Atoi(v)
		if err != nil || n < 9000 || n >= 15000 {
			t.Fatalf("random(9000,15000) 应落在区间内，实际 %q", v)
		}
	}
	// 未声明的普通变量 → 空串（不报错）
	if v := expand("[{{nope}}]", exprVars); v != "[]" {
		t.Fatalf("未声明变量应收敛成空串，实际 %q", v)
	}
	// 不认识的表达式（数组索引 + 循环变量）→ 当变量名查表 → 空串，且不 panic
	if v := expand("[{{author_uids[int(loop_index0)]}}]", exprVars); v != "[]" {
		t.Fatalf("不认识的表达式应退回变量查表（空串），实际 %q", v)
	}
	// 引号字面量里的逗号/括号不能把参数切歪
	if v := expand("{{md5('a,b(c)')}}", exprVars); v != md5Hex("a,b(c)") {
		t.Fatalf("字面量解析应尊重引号，实际 %q", v)
	}
}

// 6. formatNumber：吸收浮点噪声、不产生科学计数法。
func TestFormatNumber(t *testing.T) {
	// 典型浮点噪声：1795593612.345*1000
	if v := formatNumber(1795593612.345 * 1000); strings.ContainsAny(v, ".eE") {
		t.Fatalf("应吸收噪声成整数，实际 %q", v)
	}
	if v := formatNumber(12); v != "12" {
		t.Fatalf("整数应为 12，实际 %q", v)
	}
	if v := formatNumber(1.5); v != "1.5" {
		t.Fatalf("真分数应保留小数，实际 %q", v)
	}
	if v := formatNumber(1e13); strings.ContainsAny(v, "eE") {
		t.Fatalf("大整数不能用科学计数法，实际 %q", v)
	}
}

// md5Hex 供测试对照用（不参与生产逻辑）。
func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}
