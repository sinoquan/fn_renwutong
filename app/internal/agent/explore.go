package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"renwutong/internal/ai"
	"renwutong/internal/model"
	"renwutong/internal/netx"
	"renwutong/internal/sites"

	"gopkg.in/yaml.v3"
)

const (
	// maxHints 探测入口上限：控制总时长与 LLM 上下文体积。
	maxHints = 8
	// probeBodyLimit 单次探测读响应的上限。
	probeBodyLimit = 64 * 1024
	// probeCtxLimit 喂给 LLM 的单条探测摘要上限（字符）。
	probeCtxLimit = 1200
	// trialTimeout 草稿试跑上限。
	trialTimeout = 2 * time.Minute
)

// ProbeResult 是一次入口探测的结果（也进 report.json）。
type ProbeResult struct {
	HintType string `json:"type"`
	URL      string `json:"url"`
	Method   string `json:"method"`
	Status   int    `json:"status"`
	Snippet  string `json:"snippet,omitempty"`
	Err      string `json:"err,omitempty"`
	Skipped  string `json:"skipped,omitempty"`
}

// page 是一次页面抓取的结果。
type page struct {
	status int
	body   string
	url    string
}

// explore 是探索主流程。只在 Start 起的 goroutine 里运行，顺序推进六个步骤。
// 每一步都写进度；任何一步失败都如实结束任务，绝不跳步造假。
func (s *Service) explore(ctx context.Context, run *Run, set AISettings) {
	llm := s.factory(set)
	mainHost := mainDomain(run.URL)
	allowed := []string{mainHost}
	jar, _ := cookiejar.New(nil)

	// 步骤1 访问站点：站点都打不开就结束，后面的步骤毫无意义。
	s.beginStep(run, StepVisit, run.URL)
	home, err := fetchPage(ctx, s.nc, run.URL, allowed, jar, run.Credentials)
	if err != nil {
		s.failRun(run, "站点无法访问："+shortMsg(err.Error()), "访问站点失败："+shortMsg(err.Error()))
		return
	}
	s.endStep(run, StepDone, fmt.Sprintf("HTTP %d · 正文 %d 字符", home.status, len([]rune(home.body))))

	// 步骤2 分析页面
	s.beginStep(run, StepAnalyze, "AI 正在分析页面结构")
	an, err := s.analyzePage(ctx, llm, run, home.body)
	if err != nil {
		s.failRun(run, "AI 分析失败："+shortMsg(err.Error()), "分析页面失败："+shortMsg(err.Error()))
		return
	}
	s.endStep(run, StepDone, fmt.Sprintf("%s · %d 个候选入口",
		firstNonEmpty(an.SiteName, "未命名站点"), len(an.SigninHints)))

	// 步骤3 探测接口
	s.beginStep(run, StepProbe, "")
	probes := s.probeHints(ctx, run, allowed, jar, an.SigninHints)
	okN := 0
	for _, p := range probes {
		if p.Err == "" && p.Skipped == "" {
			okN++
		}
	}
	s.endStep(run, StepDone, fmt.Sprintf("探测 %d 个入口：%d 个成功响应，其余跳过或失败", len(probes), okN))

	// 步骤4 生成规则草稿
	s.beginStep(run, StepDraft, "AI 正在生成规则 YAML")
	yamlText, err := s.generateDraft(ctx, llm, run, &an, probes)
	if err != nil {
		s.failRun(run, "AI 生成规则失败："+shortMsg(err.Error()), "生成规则草稿失败："+shortMsg(err.Error()))
		return
	}
	s.endStep(run, StepDone, fmt.Sprintf("%d 字符", len([]rune(yamlText))))

	// 步骤5 验证草稿
	s.beginStep(run, StepVerify, "语法与 lint 检查，通过后真带凭据试跑")
	draft := s.verifyDraft(ctx, run, yamlText, mainHost)
	lintPart := "无问题"
	if len(draft.Lint) > 0 {
		lintPart = fmt.Sprintf("%d 条问题", len(draft.Lint))
	}
	s.endStep(run, StepDone, fmt.Sprintf("lint %s · 试跑%s", lintPart, trialLabel(draft.Trial.Status)))

	// 步骤6 产出报告
	s.beginStep(run, StepReport, "")
	if err := s.writeReport(run, &an, probes, draft); err != nil {
		s.failRun(run, "报告写盘失败："+err.Error(), "产出报告失败："+err.Error())
		return
	}
	s.finishRun(run, draft)
}

// fetchPage GET 一个页面（带会话 jar 与用户凭据），返回状态码与响应体。
func fetchPage(ctx context.Context, nc *netx.Client, rawURL string, allowed []string,
	jar http.CookieJar, creds map[string]string) (page, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return page{}, fmt.Errorf("地址无法解析: %w", err)
	}
	req.Header.Set("User-Agent", netx.PickUA())
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	attachCredentials(req, creds)
	resp, err := nc.DoJar(req, allowed, "", jar)
	if err != nil {
		return page{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	final := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	return page{status: resp.StatusCode, body: string(b), url: final}, nil
}

// analyzePage 调 LLM 分析页面。ChatJSON 内部失败自动纠错重试一次
// （模型偶尔无视 JSON 指令，原样重发等于重复失败），两次都失败就
// 放弃 —— 不硬编造分析结果。
func (s *Service) analyzePage(ctx context.Context, llm ai.Client, run *Run, html string) (Analysis, error) {
	return s.analyzePageObserved(ctx, llm, run, html, nil)
}

// analyzePageObserved 是 analyzePage 的可观察版本：onDelta 实时收到模型的思考 / 输出片段（可 nil）。
func (s *Service) analyzePageObserved(ctx context.Context, llm ai.Client, run *Run, html string,
	onDelta ai.DeltaObserver) (Analysis, error) {
	raw, err := ai.ChatJSONObserved(ctx, llm, ai.ChatRequest{
		System:      analyzeSystemPrompt(),
		Messages:    []ai.Message{{Role: "user", Content: analyzeUserPrompt(run.URL, run.Note, html)}},
		Temperature: 0.2,
		MaxTokens:   4000,
	}, func(raw string) error {
		_, perr := ParseAnalysis(raw)
		return perr
	}, onDelta)
	if err != nil {
		return Analysis{}, err
	}
	an, _ := ParseAnalysis(raw)
	return an, nil
}

// probeHints 逐个探测分析给出的入口。只允许站点主域（netx.EnsureHost 把关），
// 请求带用户凭据（多数任务接口要登录态）；结果截断后进 LLM 上下文与报告。
func (s *Service) probeHints(ctx context.Context, run *Run, allowed []string,
	jar http.CookieJar, hints []SigninHint) []ProbeResult {
	out := make([]ProbeResult, 0, len(hints))
	for i, h := range hints {
		if i >= maxHints {
			break
		}
		p := ProbeResult{
			HintType: h.Type,
			Method:   defaultMethod(h.Method),
			URL:      h.URL,
		}
		target := resolveHintURL(run.URL, h.URL)
		if target == "" {
			p.Skipped = "无法解析地址"
			out = append(out, p)
			continue
		}
		p.URL = target
		// 主域白名单：分析再自信，域名不对就不发。
		if err := netx.EnsureHost(target, allowed); err != nil {
			p.Skipped = "域名不在站点主域白名单内"
			out = append(out, p)
			continue
		}
		if p.Method != http.MethodGet && p.Method != http.MethodPost {
			p.Method = http.MethodGet
		}
		req, err := http.NewRequestWithContext(ctx, p.Method, target, nil)
		if err != nil {
			p.Err = "请求构造失败"
			out = append(out, p)
			continue
		}
		req.Header.Set("User-Agent", netx.PickUA())
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Referer", siteBase(run.URL))
		// 用户凭据：很多任务接口要登录态，探测必须带着去。
		attachCredentials(req, run.Credentials)
		resp, err := s.nc.DoJar(req, allowed, "", jar)
		if err != nil {
			p.Err = shortMsg(err.Error())
			out = append(out, p)
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, probeBodyLimit))
		resp.Body.Close()
		p.Status = resp.StatusCode
		p.Snippet = clipBody(string(b), probeCtxLimit)
		out = append(out, p)
	}
	return out
}

// generateDraft 调 LLM 产出规则 YAML（explore 路径的薄封装，无用户反馈）。
// 围栏/杂质容忍见 ai.ExtractYAML。
func (s *Service) generateDraft(ctx context.Context, llm ai.Client, run *Run,
	an *Analysis, probes []ProbeResult) (string, error) {
	return s.draftCore(ctx, llm, run, an, probes, "")
}

// draftCore 是生成草稿的可复用内核（explore 与 chat 共用）。
// feedback 非空表示这是用户反馈驱动的重试：把上一稿的问题随 prompt 送给模型。
func (s *Service) draftCore(ctx context.Context, llm ai.Client, run *Run,
	an *Analysis, probes []ProbeResult, feedback string) (string, error) {
	return s.draftCoreObserved(ctx, llm, run, an, probes, feedback, nil)
}

// draftCoreObserved 是 draftCore 的可观察版本：onDelta 实时收到模型的思考 / 输出片段（可 nil）。
func (s *Service) draftCoreObserved(ctx context.Context, llm ai.Client, run *Run,
	an *Analysis, probes []ProbeResult, feedback string, onDelta ai.DeltaObserver) (string, error) {
	user := draftUserPrompt(run, an, probes, s.now().Format("2006-01-02"))
	if strings.TrimSpace(feedback) != "" {
		user += "\n\n## 用户反馈（上一稿的问题，这次必须修正）\n" +
			truncateRunes(strings.TrimSpace(feedback), 2000) +
			"\n\n请输出修正后的完整规则 YAML。"
	}
	raw, err := ai.ChatObserved(ctx, llm, ai.ChatRequest{
		System:      draftSystemPrompt(),
		Messages:    []ai.Message{{Role: "user", Content: user}},
		Temperature: 0.1,
		MaxTokens:   8192,
	}, onDelta)
	if err != nil {
		return "", err
	}
	y := ai.ExtractYAML(raw)
	if strings.TrimSpace(y) == "" {
		return "", errors.New("AI 没有返回规则内容")
	}
	return y, nil
}

// verifyDraft 验证草稿（explore 路径的薄封装：草稿写进任务自己的目录）。
func (s *Service) verifyDraft(ctx context.Context, run *Run, yamlText, mainHost string) *Draft {
	return s.verifyDraftIn(ctx, run.Credentials, s.runDir(run.ID), yamlText, mainHost)
}

// verifyDraftIn 是验证草稿的可复用内核（explore 与 chat 共用）：
// YAML 语法 → lint → 加载成 RuleSite 真带凭据试跑（走现有 runSteps）。
// dir 是草稿落盘目录（哪怕验证没过，用户也能看到 AI 到底写了什么）；
// creds 是试跑凭据。P0 只有 HTTP：不注入浏览器/sidecar 执行器，草稿若声明
// browser/sidecar 步骤会如实得到 browser_unavailable / sidecar_unavailable，
// 而不是假成功。
func (s *Service) verifyDraftIn(ctx context.Context, creds map[string]string,
	dir, yamlText, mainHost string) *Draft {
	d := &Draft{YAML: yamlText, Lint: []LintItem{}}
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "draft.yaml"), []byte(yamlText), 0o600)

	var pack sites.RulePack
	if err := yaml.Unmarshal([]byte(yamlText), &pack); err != nil {
		d.Lint = append(d.Lint, LintItem{Line: yamlErrLine(err), Message: "YAML 解析失败：" + shortMsg(err.Error())})
		d.Trial = Trial{Status: model.StatusFailed, CheckResult: "未通过检查", Detail: "草稿存在 lint 问题，未进行试跑"}
		return d
	}
	d.Lint = lintDraft(yamlText, dir, mainHost)
	if len(d.Lint) > 0 {
		d.Trial = Trial{Status: model.StatusFailed, CheckResult: "未通过检查", Detail: "草稿存在 lint 问题，未进行试跑"}
		return d
	}
	rs := sites.NewRuleSite(pack, s.nc)
	tctx, cancel := context.WithTimeout(ctx, trialTimeout)
	defer cancel()
	res, err := sites.RunTask(tctx, rs, "", creds)
	if err != nil {
		d.Trial = Trial{Status: model.StatusFailed, CheckResult: "执行出错", Detail: shortMsg(err.Error())}
		return d
	}
	d.Trial = Trial{Status: res.Status, CheckResult: res.Message, Detail: res.Detail}
	return d
}

// trialLabel 是试跑状态的中文短标签（步骤详情用）。
func trialLabel(st string) string {
	switch st {
	case model.StatusSuccess:
		return "成功"
	case model.StatusAlready:
		return "已完成"
	case model.StatusNotLogin:
		return "凭据失效"
	case model.StatusManual:
		return "需人工"
	case "":
		return "未执行"
	default:
		return "失败"
	}
}

// mainDomain 取站点主域：去 www. 前缀与端口。allowedHosts、探测白名单、规则 id 都从它派生。
func mainDomain(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	h = strings.TrimSuffix(h, ".")
	h = strings.TrimPrefix(h, "www.")
	return h
}

// ruleIDForHost 是规则 id 约定：qd-ai-<主域去点>。
func ruleIDForHost(host string) string {
	return "qd-ai-" + strings.ReplaceAll(host, ".", "")
}

// siteBase 是站点根地址，探测请求的 Referer。
func siteBase(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Scheme + "://" + u.Host + "/"
}

// resolveHintURL 相对地址按站点根解析；绝对地址原样返回（域名由白名单把关）。
func resolveHintURL(siteURL, hint string) string {
	hint = strings.TrimSpace(hint)
	if hint == "" {
		return ""
	}
	if strings.HasPrefix(hint, "http://") || strings.HasPrefix(hint, "https://") {
		return hint
	}
	base, err := url.Parse(siteURL)
	if err != nil {
		return ""
	}
	ref, err := url.Parse(hint)
	if err != nil {
		return ""
	}
	return base.ResolveReference(ref).String()
}

// defaultMethod 缺省 GET，大写化。
func defaultMethod(m string) string {
	m = strings.ToUpper(strings.TrimSpace(m))
	if m == "" {
		return http.MethodGet
	}
	return m
}

// attachCredentials 把用户凭据挂到请求上。常见形态分类处理：
//   - cookie        → 并进 Cookie 头
//   - authorization → Authorization 头（值原样，用户可自行带 Bearer）
//   - x-* / x_*     → 按原头名挂自定义头
//   - 其它（token、uid 之类）→ 当 cookie 键值对并进 Cookie 头
//
// 按 key 排序处理保证确定性；凭据值绝不进日志。
func attachCredentials(req *http.Request, creds map[string]string) {
	if len(creds) == 0 {
		return
	}
	names := make([]string, 0, len(creds))
	for n := range creds {
		names = append(names, n)
	}
	sort.Strings(names)
	var cookies []string
	if existing := req.Header.Get("Cookie"); existing != "" {
		cookies = append(cookies, existing)
	}
	for _, name := range names {
		name = strings.TrimSpace(name)
		value := strings.TrimSpace(creds[name])
		if name == "" || value == "" {
			continue
		}
		low := strings.ToLower(name)
		switch {
		case low == "cookie" || (low == "value" && looksLikeCookieHeader(value)):
			// 整串 Cookie 头原样挂上。前端「凭据」输入框提交的是 {value: 整串}：
			// 以前会落进 default 分支拼成 "value=整串"，整串就被当成了一个 cookie 值。
			cookies = append(cookies, value)
		case low == "authorization":
			req.Header.Set("Authorization", value)
		case strings.HasPrefix(low, "x-") || strings.HasPrefix(low, "x_"):
			req.Header.Set(name, value)
		default:
			cookies = append(cookies, name+"="+value)
		}
	}
	if len(cookies) > 0 {
		req.Header.Set("Cookie", strings.Join(cookies, "; "))
	}
}

// looksLikeCookieHeader 判断一个凭据值是不是整串 Cookie 头
// （"a=1; b=2" 形态）。只看有没有 '=' 或 ';'：单值 token 里两者都极少见，
// 而整串 Cookie 头必含 '='。
func looksLikeCookieHeader(v string) bool {
	return strings.Contains(v, "=") || strings.Contains(v, ";")
}

// clipBody 截断响应体并压成单行，供记录与喂给 LLM。
func clipBody(s string, n int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// shortMsg 把错误压成短摘要，避免一个长 URL 撑爆前端进度条。
func shortMsg(s string) string {
	return clipBody(s, 200)
}

// firstNonEmpty 返回第一个非空串（变参：两个以上候选也直接可用）。
func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
