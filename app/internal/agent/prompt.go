package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"renwutong/internal/ai"
)

// SigninHint 是分析步骤产出的一个候选任务入口。
type SigninHint struct {
	Type   string `json:"type"` // api | page
	URL    string `json:"url"`
	Method string `json:"method,omitempty"`
	Note   string `json:"note,omitempty"`
}

// FieldNeeded 是分析步骤认为完成任务需要的凭据。
type FieldNeeded struct {
	Key   string `json:"key"`
	Label string `json:"label,omitempty"`
	Why   string `json:"why,omitempty"`
}

// Analysis 是步骤2（分析页面）的产出。
type Analysis struct {
	SiteName     string        `json:"siteName"`
	SiteDesc     string        `json:"siteDesc"`
	SigninHints  []SigninHint  `json:"signinHints"`
	FieldsNeeded []FieldNeeded `json:"fieldsNeeded"`
}

// ParseAnalysis 宽松解析分析步骤的模型输出：容忍围栏与前后杂质，
// 过滤掉没有地址的 hint，type 只保留 api/page 两种。
func ParseAnalysis(raw string) (Analysis, error) {
	s := ai.ExtractJSON(raw)
	if s == "" {
		return Analysis{}, errors.New("响应里没有 JSON 对象")
	}
	var a Analysis
	if err := json.Unmarshal([]byte(s), &a); err != nil {
		return Analysis{}, fmt.Errorf("JSON 解析失败: %w", err)
	}
	hints := make([]SigninHint, 0, len(a.SigninHints))
	for _, h := range a.SigninHints {
		if strings.TrimSpace(h.URL) == "" {
			continue
		}
		t := strings.ToLower(strings.TrimSpace(h.Type))
		if t != "api" && t != "page" {
			t = "page"
		}
		h.Type = t
		hints = append(hints, h)
	}
	a.SigninHints = hints
	if a.FieldsNeeded == nil {
		a.FieldsNeeded = []FieldNeeded{}
	}
	return a, nil
}

// analyzeHTMLLimit 喂给 LLM 的 HTML 上限（字符，按字符截避免截出半个中文字）。
const analyzeHTMLLimit = 40000

// analyzeSystemPrompt 是步骤2 的系统提示。
func analyzeSystemPrompt() string {
	return `你是一个站点任务的调研助手。用户给你一个站点的 HTML（可能被截断）和补充说明，
你要找出这个站点「每日任务 / 签到 / 打卡 / 保活」功能相关的信息。

只输出一个 JSON 对象，不要 markdown 围栏，不要任何解释文字。结构如下：
{
  "siteName": "站点名称",
  "siteDesc": "一句话站点简介",
  "signinHints": [
    {"type": "api", "url": "地址（相对站点根或完整 URL）", "method": "GET 或 POST", "note": "判断依据"},
    {"type": "page", "url": "地址", "method": "GET", "note": "判断依据"}
  ],
  "fieldsNeeded": [
    {"key": "cookie", "label": "Cookie", "why": "接口需要登录态"}
  ]
}

要求：
1. signinHints 最多 8 条，按可能性从高到低排序；url 优先用 HTML 里真实出现过的链接或接口路径，绝不编造不存在的路径。
2. 分得清的接口给 type=api，只是页面的给 type=page。
3. fieldsNeeded 列出完成动作通常需要的凭据（cookie / token / 账号密码），key 用英文小写。
4. HTML 里完全看不出入口时，可以给出常见约定路径（如 /sign、/attendance.php、/plugin.php?id=xxx:sign），并在 note 里注明「猜测，未在页面中出现」。`
}

// analyzeUserPrompt 是步骤2 的用户消息。
func analyzeUserPrompt(siteURL, note, html string) string {
	var sb strings.Builder
	sb.WriteString("站点地址：" + siteURL + "\n")
	if strings.TrimSpace(note) != "" {
		sb.WriteString("用户补充说明：" + strings.TrimSpace(note) + "\n")
	} else {
		sb.WriteString("用户补充说明：（无）\n")
	}
	sb.WriteString("\n页面 HTML（可能被截断）：\n")
	sb.WriteString(truncateRunes(html, analyzeHTMLLimit))
	sb.WriteString("\n\n请按系统提示约定的结构，只输出 JSON。")
	return sb.String()
}

// draftSystemPrompt 是步骤4 的系统提示：写清 RulePack schema 与历史踩坑。
func draftSystemPrompt() string {
	return `你是任务通的规则包作者。根据站点分析与探测结果，写出一份完整、可直接执行的规则 YAML。

## 字段 schema（全部小驼峰，引擎按此解析）
id: 规则 ID。必须用 qd-ai-<主域去点>，例如主域 example.com → qd-ai-examplecom。
name: 站点显示名（中文）。
category: 可选，pt/community/ai/airport/other 之一。
summary: 一句话简介。
version: "1.0.0"
updatedAt: 今天，格式 2006-01-02（用户消息里会给）。
allowedHosts: 只写站点主域一个元素，例如 [example.com]。不要列一堆子域。
credDomains: 【禁止生成】不要输出这个字段 —— 用户凭据只允许发往站点主域，
  声明了主域之外的凭据域会被引擎直接拒绝；站点确需多主域走公共库人工审核。
fields: 站点需要的凭据声明（数组），例如：
  - key: cookie
    label: Cookie
    type: textarea
    required: true
    help: 从浏览器复制的登录 Cookie
  步骤里用 {{key}} 引用；所有 {{变量}} 必须在 fields（或 capture）里声明过。
steps: 执行步骤（数组）。每步可用字段：
  name: 步骤名（中文，如「打开签到页」）
  method: GET / POST（缺省 GET）
  url: 完整 URL 或相对路径
  headers: 请求头映射，如 {Cookie: "{{cookie}}"}
  body: POST 请求体
  capture: {变量名: "带一个捕获组的正则"}，从响应抠令牌供后续步骤 {{变量}} 使用
  不要写 transport: browser / sidecar —— 本版本只支持 HTTP，写了会直接失败。
check: 结果判定，每个键是字符串数组：
  success: 命中即「执行成功」，至少写 1 条
  already: 命中即「今日已完成」
  notLogin: 命中即「凭据已失效」
  manual: 命中即「需要人工」（站点要求先完成前置任务时用）
  项的写法是 "contains:关键词" 或 "regex:正则"；只写关键词等价于 contains。
reward: 可选。当天奖励文案的正则（Go 语法，必须恰好 1 个捕获组），
  例如 ['获得(\d+) 积分']。该站不适合提取奖励时写 reward: []（明确禁止提取），
  不要什么都不写，让页面上的积分总数被误当成当天奖励。
tasks: 可选。一个站点有多条任务时改用 tasks[]，每条含 key/name/type/steps/check；
  type 只能是 checkin/login/reward/game/coupon/keepalive/custom。

## 历史踩坑（真实发生过，务必遵守）
1. check 的 contains 是【精确子串】匹配：必须原样复制探测响应里的文案，不要意译、不要加省略号。
2. YAML 裸标量里含「冒号+空格」必须加引号。body: "msg: 签到成功" 才对，body: msg: 签到成功 是语法错误。
3. 含中文标点、#、{、}、[、]、&、*、!、|、> 的值一律用双引号包起来。
4. 正则里有反斜杠时用单引号包裹避免转义问题：capture: {'name="token" value="([^"]+)"'}。
5. allowedHosts 与 steps 里 url 的域名必须一致，否则请求会被白名单拦下。
6. 探测响应里的登录提示（「请先登录」等）要写进 notLogin，凭据失效时用户才能看懂原因。

## 输出
只输出规则 YAML 本体，放在 ` + "```yaml" + ` 围栏里，不要任何解释文字。`
}

// draftUserPrompt 是步骤4 的用户消息。凭据只给字段名，绝不把值发给 LLM。
func draftUserPrompt(run *Run, an *Analysis, probes []ProbeResult, today string) string {
	var sb strings.Builder
	mainHost := mainDomain(run.URL)
	sb.WriteString("站点地址：" + run.URL + "\n")
	sb.WriteString("站点主域（allowedHosts 只允许它）：" + mainHost + "\n")
	sb.WriteString("规则 id 必须是：" + ruleIDForHost(mainHost) + "\n")
	sb.WriteString("今天日期（updatedAt 用）：" + today + "\n")
	if run.Note != "" {
		sb.WriteString("用户补充说明：" + run.Note + "\n")
	}
	if names := credentialNames(run.Credentials); len(names) > 0 {
		sb.WriteString("用户提供的凭据字段（值保密，规则里用 {{字段名}} 引用）：" + strings.Join(names, ", ") + "\n")
	} else {
		sb.WriteString("用户没有提供任何凭据。\n")
	}
	sb.WriteString("\n## 站点分析（步骤2 的 JSON）\n")
	if b, err := json.MarshalIndent(an, "", "  "); err == nil {
		sb.WriteString("```json\n" + string(b) + "\n```\n")
	}
	sb.WriteString("\n## 探测结果（POST 探测都没带请求体，报错可能只是缺参数）\n")
	if len(probes) == 0 {
		sb.WriteString("（没有可探测的入口）\n")
	}
	okN := 0
	for _, p := range probes {
		sb.WriteString("- [" + p.Method + " " + p.HintType + "] ")
		switch {
		case p.Skipped != "":
			sb.WriteString("跳过：" + p.Skipped + " · " + p.URL + "\n")
		case p.Err != "":
			sb.WriteString("失败：" + p.Err + " · " + p.URL + "\n")
		default:
			okN++
			sb.WriteString(fmt.Sprintf("HTTP %d · %s\n", p.Status, p.URL))
			if p.Snippet != "" {
				sb.WriteString("  响应摘要：" + p.Snippet + "\n")
			}
		}
	}
	if okN == 0 {
		sb.WriteString("\n注意：没有探测成功的接口。请保守生成（例如只做保活/访问类规则），不要编造接口。\n")
	}
	sb.WriteString("\n请按系统提示的 schema 输出规则 YAML。")
	return sb.String()
}

// credentialNames 只回传凭据字段名（排序后），值绝不进 prompt。
func credentialNames(creds map[string]string) []string {
	if len(creds) == 0 {
		return nil
	}
	names := make([]string, 0, len(creds))
	for n := range creds {
		if strings.TrimSpace(n) != "" {
			names = append(names, strings.TrimSpace(n))
		}
	}
	sort.Strings(names)
	return names
}

// truncateRunes 按字符数截断。
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "\n…（已截断）"
}
