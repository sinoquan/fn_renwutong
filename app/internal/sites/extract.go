package sites

import (
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"renwutong/internal/model"
)

// stepResp 保留每一步响应的原始素材，供 result[] 抽取按 step 取。
// Body 是原始字节内容（未压缩后的），Header 保留完整响应头。
type stepResp struct {
	Name   string
	Body   string
	Header http.Header
	URL    string
	Code   int
	// Data 是 sidecar 脚本显式产出的结构化值（`result.data`）。
	// **只作 result[] 抽取的补充来源，绝不参与成功判定** —— 判定仍只看 Body 里的关键词。
	Data map[string]string
}

// extractor 四路抽取器的统一接口。
// 返回 (数值, 是否解析成数字, 展示文本, 原始匹配文本, 是否取到)。
// ok==false 时调用方必须整条不写 —— 绝不写 0 或空串（C7② 硬要求）。
type extractor interface {
	extract(resps []stepResp) (num float64, hasNum bool, text, raw string, ok bool)
}

// resolvedResult 已编译好的一条结果字段规格。
type resolvedResult struct {
	Spec RuleResult
	ex   extractor
}

// extract 执行抽取并整理成模型值。ok==false 表示这次没取到。
func (rr resolvedResult) extract(resps []stepResp) (model.ResultValue, bool) {
	num, hasNum, text, raw, ok := rr.ex.extract(resps)
	if !ok {
		return model.ResultValue{}, false
	}
	if strings.TrimSpace(raw) == "" {
		raw = text
	}
	return model.ResultValue{Key: rr.Spec.Key, Num: num, HasNum: hasNum, Text: text, Raw: raw}, true
}

// extractAll 按声明顺序抽取，取不到的项直接不产生。
func extractAll(results []resolvedResult, resps []stepResp) []model.ResultValue {
	if len(results) == 0 || len(resps) == 0 {
		return nil
	}
	out := make([]model.ResultValue, 0, len(results))
	for _, rr := range results {
		if v, ok := rr.extract(resps); ok {
			out = append(out, v)
		}
	}
	return out
}

func pickStep(resps []stepResp, step int) (stepResp, bool) {
	if step < 0 || step >= len(resps) {
		return stepResp{}, false
	}
	return resps[step], true
}

// bodyExtractor 从响应正文里抓。先匹配 raw body，不中再匹配纯文本正文——
// 与 judgeAll 的双跑策略一致，否则被标签/实体夹断的数字抽不到。
type bodyExtractor struct {
	step int
	re   *regexp.Regexp
}

func (e bodyExtractor) extract(resps []stepResp) (float64, bool, string, string, bool) {
	r, ok := pickStep(resps, e.step)
	if !ok {
		return 0, false, "", "", false
	}
	for _, cand := range []string{r.Body, htmlToText(r.Body)} {
		if cand == "" {
			continue
		}
		m := e.re.FindStringSubmatch(cand)
		if len(m) < 2 {
			continue
		}
		raw := strings.TrimSpace(m[1])
		num, hasNum := parseNumber(raw)
		return num, hasNum, strings.TrimSpace(normalizeText(raw)), raw, true
	}
	return 0, false, "", "", false
}

// headerExtractor 从响应头里抓。有 pattern 就跑正则取 group1，没有则整值。
type headerExtractor struct {
	step int
	name string
	re   *regexp.Regexp
}

func (e headerExtractor) extract(resps []stepResp) (float64, bool, string, string, bool) {
	r, ok := pickStep(resps, e.step)
	if !ok || r.Header == nil {
		return 0, false, "", "", false
	}
	v := strings.TrimSpace(r.Header.Get(e.name))
	if v == "" {
		return 0, false, "", "", false
	}
	if e.re != nil {
		m := e.re.FindStringSubmatch(v)
		if len(m) < 2 {
			return 0, false, "", "", false
		}
		v = strings.TrimSpace(m[1])
	}
	if v == "" {
		return 0, false, "", "", false
	}
	num, hasNum := parseNumber(v)
	return num, hasNum, normalizeText(v), v, true
}

// urlExtractor 对第 step 步的最终 URL（跟随重定向之后）跑正则。
type urlExtractor struct {
	step int
	re   *regexp.Regexp
}

func (e urlExtractor) extract(resps []stepResp) (float64, bool, string, string, bool) {
	r, ok := pickStep(resps, e.step)
	if !ok || r.URL == "" {
		return 0, false, "", "", false
	}
	m := e.re.FindStringSubmatch(r.URL)
	if len(m) < 2 {
		return 0, false, "", "", false
	}
	raw := strings.TrimSpace(m[1])
	if raw == "" {
		return 0, false, "", "", false
	}
	num, hasNum := parseNumber(raw)
	return num, hasNum, normalizeText(raw), raw, true
}

// jsonExtractor 手写点路径取值，不引入 JSONPath 库（PRD 明确）。
// data.list.0.amount 这种路径里，纯数字段当数组下标。
type jsonExtractor struct {
	step int
	path []string
}

func (e jsonExtractor) extract(resps []stepResp) (float64, bool, string, string, bool) {
	r, ok := pickStep(resps, e.step)
	if !ok || strings.TrimSpace(r.Body) == "" {
		return 0, false, "", "", false
	}
	var root any
	if err := json.Unmarshal([]byte(r.Body), &root); err != nil {
		return 0, false, "", "", false
	}
	cur := root
	for _, seg := range e.path {
		switch node := cur.(type) {
		case map[string]any:
			v, ok := node[seg]
			if !ok {
				return 0, false, "", "", false
			}
			cur = v
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return 0, false, "", "", false
			}
			cur = node[idx]
		default:
			return 0, false, "", "", false
		}
	}
	raw := jsonLeafString(cur)
	if strings.TrimSpace(raw) == "" {
		return 0, false, "", "", false
	}
	num, hasNum := parseNumber(raw)
	return num, hasNum, normalizeText(raw), raw, true
}

// jsonLeafString 把 JSON 叶子值转成展示字符串。
// 整数型 float64 必须按整数打印，否则 1234 会变成 1234.000000。
func jsonLeafString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

var thousandsRe = regexp.MustCompile(`^([+-]?\d{1,3}(,\d{3})+)(\.\d+)?$`)

// parseNumber 把抓到的原文清洗成数值。解析不出来就返回 ok=false，
// 调用方会把它当"没取到"，绝不会退化成 0。
//
//	1,234 → 1234     1.2万 → 12000     +12 → 12     12GB → false
func parseNumber(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	s = strings.ReplaceAll(s, "\u3000", " ")
	s = strings.ReplaceAll(s, " ", "")
	// 去掉前置正号，保留负号
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	// 千分位逗号
	if thousandsRe.MatchString(s) {
		s = strings.ReplaceAll(s, ",", "")
	}
	// 末尾单位：万/w/W ×1e4，亿 ×1e8，k/K ×1e3
	mult := 1.0
	units := []struct {
		suffix string
		mult   float64
	}{
		{"亿", 1e8},
		{"万", 1e4},
		{"w", 1e4},
		{"W", 1e4},
		{"k", 1e3},
		{"K", 1e3},
	}
	for _, u := range units {
		if !strings.HasSuffix(s, u.suffix) {
			continue
		}
		body := strings.TrimSuffix(s, u.suffix)
		if body == "" {
			continue
		}
		if _, err := strconv.ParseFloat(body, 64); err != nil {
			continue
		}
		s = body
		mult = u.mult
		break
	}
	// 尾部百分号（type=percent 时常见）
	s = strings.TrimSuffix(s, "%")
	s = strings.TrimSuffix(s, "％")
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return n * mult, true
}

var multiSpaceRe = regexp.MustCompile(`\s+`)

// normalizeText 只压空白，不裁剪内容本身——展示文本要忠实于页面。
func normalizeText(s string) string {
	return multiSpaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
}
