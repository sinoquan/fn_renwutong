package sites

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/netx"

	"gopkg.in/yaml.v3"
)

// 规则包：声明式站点定义。Go 内核负责复杂站点，规则包覆盖大多数
// “带 Cookie 请求一次接口、按文案判定结果”的站点。
//
// v2.0.2 起多了一种写法：站点可以声明 tasks[]，一个站点挂多条任务。
// 有 tasks[] 时站点级 Steps/Check 被忽略（PRD §3.1 行 2），不报错。
type RulePack struct {
	ID           string   `yaml:"id"`
	Name         string   `yaml:"name"`
	Aliases      []string `yaml:"aliases"`
	Category     string   `yaml:"category"`
	Icon         string   `yaml:"icon"`
	Summary      string   `yaml:"summary"`
	Description  string   `yaml:"description"`
	Risk         string   `yaml:"risk"`
	RiskNote     string   `yaml:"riskNote"`
	Version      string   `yaml:"version"`
	UpdatedAt    string   `yaml:"updatedAt"`
	AllowedHosts []string `yaml:"allowedHosts"`
	// CredDomains 是「用户凭据允许发往的主域集合」的显式声明（eTLD+1 级别，
	// 如 PT 站镜像场景填 [m-team.cc, m-team.io]）。凭据域集合 =
	// allowedHosts 推导的公共主域 ∪ credDomains（见 credhost.go）。
	// 它**不是**请求白名单：请求能不能发仍由 allowedHosts（EnsureHost）管，
	// credDomains 只放宽"凭据可以去哪"。AI 生成的草稿不允许声明该字段
	//（internal/agent 的 prompt + lint 双闸），公共库投稿由人工审核。
	CredDomains []string    `yaml:"credDomains"`
	Fields      []FieldSpec `yaml:"fields"`
	Steps       []StepSpec  `yaml:"steps"`
	Check       CheckSpec   `yaml:"check"`
	// Tasks 规则 v2：站点声明的多条任务。
	Tasks []RuleTask `yaml:"tasks"`
	// DefaultTask 指定哪条任务作为默认（老任务、站点卡片、验证页走这条）。
	// 不填时优先 type=checkin，没有才取 tasks[0]。
	DefaultTask string `yaml:"defaultTask"`
	// ManualOnly：该站只能人工完成（例如全站 Cloudflare 人机验证）。
	// 到点不发起任何网络请求，直接记一条 manual，把站点链接推给用户。
	//
	// 为什么需要这个开关：ubits.club 全站 Cloudflare managed challenge，
	// 纯 HTTP 一律 403（cf-mitigated: challenge），无头浏览器也不稳定（IP 会被标记）。
	// 那种站点自动化只会每天报一次"context deadline exceeded"，
	// 不如明确告诉用户"这个要你自己点"，而不是留一个永远失败的红色任务。
	ManualOnly bool `yaml:"manualOnly"`
	// ManualHint：manual 时给用户看的说明，留空用默认文案。
	ManualHint string `yaml:"manualHint"`
}

type FieldSpec struct {
	Key         string   `yaml:"key"`
	Label       string   `yaml:"label"`
	Type        string   `yaml:"type"`
	Required    bool     `yaml:"required"`
	Placeholder string   `yaml:"placeholder"`
	Help        string   `yaml:"help"`
	Example     string   `yaml:"example"`
	Options     []string `yaml:"options"`
}

type StepSpec struct {
	Name    string            `yaml:"name"`
	Method  string            `yaml:"method"`
	URL     string            `yaml:"url"`
	Headers map[string]string `yaml:"headers"`
	Body    string            `yaml:"body"`
	// Capture 从这一步的响应体里抠变量，供后续步骤用 {{name}} 引用。
	// 值必须是带一个捕获组的正则（Go 语法）。
	//
	// 为什么需要：Discuz 的签到插件（zqlj_sign / k_misign）都要求先打开页面、
	// 从 HTML 里拿到 formhash / sign 令牌，再带令牌提交。令牌是按会话或按天变的，
	// 无法写死在规则里，请求步骤不能是纯静态的。
	Capture map[string]string `yaml:"capture"`
	// CaptureHeaders 从这一步的响应头里取变量（与 Capture 互补）。
	//
	// 为什么需要：有些站点把图形验证码明文放在 Set-Cookie 里（值本身是 base64），
	// 响应体只有一张图片，按响应体正则的 Capture 抠不到，只能从响应头取。
	// 值类型见 HeaderCapture；**只对 http 步骤生效**（浏览器/sidecar 的产出
	// 结构里没有真实响应头，runSteps 那两条路径不调用 applyHeaderCapture）。
	// 现有 551 条规则一条都没写这个键 → 零值 → 老路径逐字不变。
	CaptureHeaders map[string]HeaderCapture `yaml:"captureHeaders"`
	// Transport 这一步怎么发出去："" / "http"（缺省，551 条老规则都是这种）、
	// "browser"（P0 内置浏览器）或 "sidecar"（Node + Playwright，S2 起）。
	//
	// 浏览器不是"另一条执行路径"，而是"这一步的传输层"：它只负责把页面打开、
	// 交回渲染后的 HTML，后面的 capture / check / reward 全部走同一段代码。
	// 这条边界是"新增浏览器能力但不回归老规则"的唯一保证，别在分支里另写判定。
	Transport string `yaml:"transport"`
	// Browser 仅 Transport == "browser" 时有效。
	Browser *BrowserSpec `yaml:"browser"`
	// Script 仅 Transport == "sidecar" 时有效：声明要跑哪个白名单脚本。
	// 与 browser 的分工：browser 是"打开这一页"，sidecar 是"跑一段审过的脚本"。
	Script *SidecarSpec `yaml:"script"`
	// Each / As 是 v2.0.181 起可选的「按列表重复执行」能力，严格 opt-in。
	//
	// Each 是一个变量名：引擎从 p[Each] 读用户填的列表（fields 里的 textarea），
	// 切分后把这一步按列表逐项重复执行。典型场景是百度贴吧按「吧」逐个签到 ——
	// 每个账号关注的吧不同，不能把吧名硬编码进公共规则库。
	// As 是每一项注入的占位符变量名，缺省 "item"：模板里写 {{As}} / {{As|urlencode}}，
	// 展开时会被换成该项原文。
	//
	// 现有 550+ 条规则一条都没写这两个键 → 两个字段恒为零值 →
	// expandEachSteps 只返回一个内容完全相同的新 slice，所有老路径逐字不变。
	Each string `yaml:"each"`
	As   string `yaml:"as"`
	// EachDelayMs 是展开后每份副本发出前的等待毫秒数，缺省 0。
	// 贴吧 /sign/add 对同一会话的连续请求有限频（no:1102 您签得太快了），
	// 逐个签十几个吧需要轻微间隔；不带 each 的规则恒为 0，不会多睡一次。
	EachDelayMs int `yaml:"eachDelayMs"`
}

type CheckSpec struct {
	Success  []string `yaml:"success"`
	Already  []string `yaml:"already"`
	NotLogin []string `yaml:"notLogin"`
	// Manual 命中即"需要人工"：典型是站点要求先做前置任务（发帖/邀请/管理员审核），
	// 纯请求过不去，重试也没用。归到 failed 会显示成"站点可能已改版"，误导用户去换 Cookie。
	Manual []string `yaml:"manual"`
	// Reward 可选：本站点奖励文案的正则（Go 语法），带一个捕获组取展示值，
	// 写成一个捕获组时取 group1，写成整体匹配时取整段。
	// 逐个试，命中即返回；都不命中再退到内置的通用兜底（extractReward）。
	// 声明它只为"文案特别、通用正则抽不准"的站点服务 —— 现有规则一条都不用改。
	// 特殊写法 reward: []（空数组）= 显式声明"本站不提取奖励"：
	// 页面上的数字（积分总数、累计打卡数）不是当日收益，见 reward.go 的 rewardFrom。
	Reward []string `yaml:"reward"`
	// RewardDeclared 记录 YAML 里是否写了 reward 键（哪怕写成 []）。只由
	// UnmarshalYAML 设置，规则文件里不需要写它 —— 写了也会被当成未知字段忽略。
	// 为什么需要它：yaml.v3 把空数组解析成 nil，和"没写 reward"无法从值上区分，
	// 而这两种意图完全不同（未配置=走兜底；空数组=不许提取）。
	RewardDeclared bool `yaml:"-"`
}

// UnmarshalYAML 在标准解码之外补一件事：检查 check 映射里有没有 reward 键，
// 有的话置 RewardDeclared，让 rewardFrom 能区分「没写 reward」和「写了 reward: []」。
func (c *CheckSpec) UnmarshalYAML(value *yaml.Node) error {
	var raw struct {
		Success  []string `yaml:"success"`
		Already  []string `yaml:"already"`
		NotLogin []string `yaml:"notLogin"`
		Manual   []string `yaml:"manual"`
		Reward   []string `yaml:"reward"`
	}
	if err := value.Decode(&raw); err != nil {
		return err
	}
	c.Success, c.Already, c.NotLogin, c.Manual, c.Reward =
		raw.Success, raw.Already, raw.NotLogin, raw.Manual, raw.Reward
	if value.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(value.Content); i += 2 {
			if value.Content[i].Value == "reward" {
				c.RewardDeclared = true
				break
			}
		}
	}
	return nil
}

// RuleSite 在注册表里永远是一个实例：多任务是"站点内部的能力"，
// 不能是"站点本身的复制"——否则 reg.All() 的五个消费点全部失真。
type RuleSite struct {
	pack   RulePack
	client *netx.Client
	// tasks 加载期解析一次，之后只读 → 并发安全。
	tasks []resolvedTask
	// defKey 默认任务 key；无 steps 的空包为空串。
	defKey string
	// lastBodies 保留最近一次执行的原始响应，供探测接口导出排查（不参与业务逻辑）。
	muL        sync.Mutex
	lastBodies []StepBody
	// br 是浏览器执行器，由 cmd 层注入；nil = 本机没有浏览器能力。
	// 此时 transport: browser 的步骤直接报 browser_unavailable，
	// **不会**悄悄退回 HTTP —— 回退会让规则作者以为浏览器跑通了。
	br BrowserRunner
	// sc 是 sidecar 执行器；nil = 本机不支持 sidecar（或 sidecarEnabled=false）。
	// 与 br 并存不合并：两条执行器各自独立，互不影响（见 s2-tasks.md 的边界）。
	sc SidecarRunner
	// autoFallback 读取「失败后自动降级到浏览器」开关（settings.autoFallbackBrowser）。
	// nil = 未注入 → 按开启处理（设置项默认就是 true）；显式注入时以返回值决定。
	// 用函数而不是 bool：设置页改完要立刻生效，不能等重启或重新加载规则。
	autoFallback func() bool
	// source 是规则来源标记：''（内置/在线，读方按 builtin 处理）| user_ai。
	// 只有 user_rules/ 目录加载的规则会标 user_ai（见 server.registerUserRules）。
	source string
}

// SetBrowserRunner 注入浏览器执行器。传 nil 表示"本机不支持浏览器步骤"。
func (r *RuleSite) SetBrowserRunner(b BrowserRunner) { r.br = b }

// SetAutoFallbackBrowser 注入「失败后自动降级到浏览器」的开关读取函数。
//
// 传 nil = 按开启处理（设置项默认 true）。传函数则每次执行时现读，
// 这样用户在设置页关掉开关后，下一条任务立刻按新值走，不用重启。
func (r *RuleSite) SetAutoFallbackBrowser(fn func() bool) { r.autoFallback = fn }

// SetSidecarRunner 注入 sidecar 执行器。传 nil 表示"本机不支持 sidecar 步骤"。
// 形状与 SetBrowserRunner 完全一致 —— 注入方式不要为第二个执行器发明第二种。
func (r *RuleSite) SetSidecarRunner(sc SidecarRunner) { r.sc = sc }

// SetSource 标记规则来源（目前只有 user_rules/ 目录加载时标 "user_ai"）。
// 必须在 Register 之前调用：Info() 是读方，注册后再改就来不及了。
func (r *RuleSite) SetSource(source string) { r.source = source }

func NewRuleSite(p RulePack, c *netx.Client) *RuleSite {
	tasks, defKey, warns := resolveTasks(p)
	// 310 条老规则不会产生任何 warning，这里的日志只在作者新写 tasks[] 时出现。
	if len(warns) > 0 {
		slog.Warn("规则任务定义有问题", "site", p.ID, "count", len(warns), "detail", warns)
	}
	return &RuleSite{pack: p, client: c, tasks: tasks, defKey: defKey}
}

// siteURL 返回站点根地址，供 manual 文案里给用户点进去。
//
// 两条来源，都不写死：
//  1. 任一 step 的 URL 派生出 scheme://host/（与 Info() 的算法一致）
//  2. 没有 step 时（manualOnly 的包通常一条 step 都没有）退回 allowedHosts[0]
//
// 刻意不让 Info() 也改用它：Info() 对没有 steps 的老规则一直返回空 URL，
// 改成会回落 allowedHosts 属于**无需求的行为变更**（551 条规则的站点卡片会跟着变），
// 这里宁可多六行也不动已上线口径。
func (r *RuleSite) siteURL() string {
	if raw := r.firstStepURL(); raw != "" {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			return u.Scheme + "://" + u.Host + "/"
		}
	}
	if len(r.pack.AllowedHosts) > 0 {
		return "https://" + r.pack.AllowedHosts[0] + "/"
	}
	return ""
}

func (r *RuleSite) Info() model.SiteInfo {
	at := time.Now()
	if t, err := time.Parse("2006-01-02", r.pack.UpdatedAt); err == nil {
		at = t
	}
	siteURL := ""
	if raw := r.firstStepURL(); raw != "" {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			siteURL = u.Scheme + "://" + u.Host + "/"
		}
	}
	cap := r.Capability()
	vs, vn := ResolveVerify(r.pack.ID, cap)
	return model.SiteInfo{
		ID: r.pack.ID, Name: r.pack.Name, URL: siteURL, Aliases: r.pack.Aliases,
		Category: model.Category(r.pack.Category), Icon: r.pack.Icon,
		Summary: r.pack.Summary, Description: r.pack.Description,
		RiskLevel: defaultStr(r.pack.Risk, "none"), RiskNote: r.pack.RiskNote,
		Version: defaultStr(r.pack.Version, "1.0.0"), UpdatedAt: at,
		Kind: "rule", AllowedHosts: r.pack.AllowedHosts,
		// 来源缺省 builtin：老规则/在线规则都没标，前端不用判空。
		Source:     defaultStr(r.source, "builtin"),
		Capability: cap, VerifyStatus: vs, VerifyNote: vn,
	}
}

// firstStepURL 取第一个非空步骤地址。老规则等价于原来的 Steps[0].URL；
// 只有 tasks[]、站点级 steps 为空的规则靠它拿到站点域名。
func (r *RuleSite) firstStepURL() string {
	for _, st := range r.pack.Steps {
		if strings.TrimSpace(st.URL) != "" {
			return st.URL
		}
	}
	for _, rt := range r.tasks {
		for _, st := range rt.Steps {
			if strings.TrimSpace(st.URL) != "" {
				return st.URL
			}
		}
	}
	return ""
}

// Capability 由规则地址判断：只要有一处地址指向任务/领奖接口，
// 就认定这个站有真实的任务入口；否则只是访问页面保活。
// 不用“有 POST”当证据——充值、登录、搜索也是 POST，会误判。
//
// 有 tasks[] 的站点要遍历所有任务：站点级 steps 可能为空，
// 只看 pack.Steps 会把它误判成"仅保活"。
func (r *RuleSite) Capability() string {
	for _, st := range r.pack.Steps {
		if LooksLikeCheckin(st.URL) {
			return CapCheckin
		}
	}
	for _, rt := range r.tasks {
		for _, st := range rt.Steps {
			if LooksLikeCheckin(st.URL) {
				return CapCheckin
			}
		}
	}
	return CapKeepalive
}

func (r *RuleSite) Fields() []model.FormField {
	out := make([]model.FormField, 0, len(r.pack.Fields))
	for _, f := range r.pack.Fields {
		label, help := FieldLabel(f.Key)
		// yaml 里写的中文标签优先，没有才用映射
		if f.Label != "" && !isASCIIKey(f.Label) {
			label = f.Label
		}
		if f.Help != "" {
			help = f.Help
		}
		out = append(out, model.FormField{
			Key: f.Key, Label: label, Type: defaultStr(f.Type, "text"), Required: f.Required,
			Placeholder: f.Placeholder, Help: help, Example: f.Example, Options: f.Options,
		})
	}
	return out
}

// isASCIIKey 判断标签是不是就是变量名本身（英文原样），这种需要替换成中文。
func isASCIIKey(s string) bool {
	for _, c := range s {
		if c > 127 {
			return false
		}
	}
	return true
}

// 支持 {{key}} 与 {{key|default("x")}} 两种写法。
// QD 模板里大量使用后者，例如 allowedHosts: [{{domain|default("2dfan.org")}}]。
var placeholderRe = regexp.MustCompile(`\{\{\s*([^{}]+?)\s*\}\}`)

// expand 把 {{变量}} / {{变量|urlencode}} / {{变量|default(默认值)}} 展开。
//
// 之前只认 |default(...)：写成 {{formhash|urlencode}} 时会去查名为
// "formhash|urlencode" 的变量（永远没有），于是静默展开成空串 ——
// 接口收到空参数，回一句"未定义操作"，用户看到的是"站点可能已改版"。
// 现在按 | 拆成过滤器链依次执行，链上任何一环不认识就跳过，不再整段吞掉。
// browserFail 造一条"浏览器这一步没跑成"的结果。
//
// 四条通道，各司其职（别合并，也别互相替代）：
//   - Detail 里写 "reason=xxx"：给人看的，日志和详情页直接可读；
//   - Data["reason"]：给接口层/前端读的（目前没有消费者，将来详情页要展示才加白名单）；
//   - Reason：给调度器读的机器码，`model.PolicyOf` 据此算"重试/计失败/推送/重试上限"；
//   - EnvBlocked：环境类的便捷标志，与 reason 表互为冗余兜底。
//
// **调度器不解析 Detail、也不用 Data** —— 那种隐式契约改一次文案就静默失效，
// 而失效方向是"又开始重试 + 三天后自动停用任务"，极难发现。
func browserFail(reason, msg string) model.RunResult {
	return model.RunResult{
		Status:  model.StatusFailed,
		Message: msg,
		Detail:  "reason=" + reason,
		Data:    map[string]string{"reason": reason},
		Reason:  reason,
		// 只有"装了/开了就能好"的原因才豁免重试/暂停/推送；超时、崩溃、页面错误仍按真失败算
		EnvBlocked: EnvBlockedReason(reason),
	}
}

// applyCapture 从这一步的响应体里抠出后续步骤要用的令牌（Discuz 的 formhash / 签到 sign 等）。
//
// 取不到不算失败：交给 check 去判定。取不到就报"网络失败"会把"站点改版"
// 误导成"网络问题"，用户会去反复换 Cookie。
//
// HTTP 步骤与浏览器步骤共用它 —— 这是"浏览器只当传输层"的具体落点。
func applyCapture(step StepSpec, body string, params map[string]string) {
	for varName, pattern := range step.Capture {
		if pattern == "" {
			continue
		}
		re, cerr := regexp.Compile(pattern)
		if cerr != nil {
			slog.Warn("规则 capture 正则无效，已跳过", "step", step.Name, "var", varName, "err", cerr)
			continue
		}
		if m := re.FindStringSubmatch(body); len(m) > 1 {
			params[varName] = m[1]
		} else {
			slog.Debug("规则 capture 未匹配", "step", step.Name, "var", varName)
		}
	}
}

func expand(s string, p map[string]string) string {
	return placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
		expr := placeholderRe.FindStringSubmatch(m)[1]
		parts := strings.Split(expr, "|")
		head := strings.TrimSpace(parts[0])
		// 先当表达式求值（变量名 / random(...) / timestamp(...) / multiply(...) /
		// md5(...) / 切片）。**不认识就退回"当变量名查表"** —— 这是老行为，
		// 绝不能因为新增了表达式支持，就让原本能跑的规则变成报错。
		val, ok := evalExpr(head, p)
		if !ok {
			val = p[head]
		}
		for _, f := range parts[1:] {
			f = strings.TrimSpace(f)
			switch {
			case f == "urlencode":
				val = url.QueryEscape(val)
			case f == "int":
				// 录制规则里常见 {{ multiply(timestamp('float'), 1000)|int }}：
				// 转成整数形态（截断小数），保证签名参数不带小数点。
				if n, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
					val = formatNumber(math.Trunc(n))
				}
			case strings.HasPrefix(f, "default("):
				if val == "" {
					dv := strings.TrimSuffix(f[len("default("):], ")")
					val = strings.Trim(dv, `"' `)
				}
			}
		}
		return val
	})
}

// expandRandom 解析 {{random(min,max,?)}}，取 [min,max) 的随机整数。
func expandRandom(expr string) string {
	expr = strings.TrimSpace(expr)
	i := strings.Index(expr, "(")
	j := strings.LastIndex(expr, ")")
	if i < 0 || j <= i {
		return ""
	}
	args := strings.Split(expr[i+1:j], ",")
	if len(args) < 2 {
		return ""
	}
	lo, err1 := strconv.Atoi(strings.TrimSpace(args[0]))
	hi, err2 := strconv.Atoi(strings.TrimSpace(args[1]))
	if err1 != nil || err2 != nil || hi <= lo {
		return ""
	}
	return strconv.Itoa(lo + rand.Intn(hi-lo))
}

// expandHostList 把域名列表里的变量展开成真实域名；展开不出（残留 {{）的条目丢弃。
// hostsFor 与 credDomains 的展开共用这一套 —— allowedHosts 与 credDomains 必须
// 对"什么样的条目算可用"有一致的口径。
func expandHostList(list []string, p map[string]string) []string {
	out := make([]string, 0, len(list))
	for _, h := range list {
		e := strings.TrimSpace(expand(h, p))
		if e != "" && !strings.Contains(e, "{{") {
			out = append(out, e)
		}
	}
	return out
}

// hostsFor 把 allowedHosts 里的变量展开成真实域名。
// 有些规则写成 [{{domain}}]，用户填了 domain 才可执行；展开不出结果就退回原样。
func (r *RuleSite) hostsFor(p map[string]string) []string {
	out := expandHostList(r.pack.AllowedHosts, p)
	if len(out) == 0 {
		return r.pack.AllowedHosts
	}
	return out
}

var baseURL string

// SetBaseURL 供本地演示与自建站点使用：规则包中以 {{__base}} 引用。
func SetBaseURL(u string) { baseURL = u }

// looksLikeJSChallenge 识别"403 + 跳转脚本"这种轻量 WAF 挑战页。
// 正常的 403 提示页通常是完整的 HTML 报错，不会带 location.href 跳自己。
func looksLikeJSChallenge(body string) bool {
	if len(body) > 4096 || body == "" {
		return false
	}
	return strings.Contains(body, "location.href") ||
		strings.Contains(body, "location.replace")
}

// looksLikeWzwsChallenge 识别创宇盾（知道创宇 WAF）的 JS 挑战页。
//
// 单独一个函数、不复用 looksLikeJSChallenge：后者靠"403 + location.href + 4KB 以内"，
// 而创宇盾三个都不满足 —— 它返回 200、页面 30KB+、靠一段混淆 JS 而不是 location 跳转。
// 这里只认它独有的固定文案/路径，不做任何模糊匹配，避免把正常页面误判成挑战
// （一旦误判就会多发一次请求，对 551 条规则是全局影响）。
func looksLikeWzwsChallenge(body string) bool {
	if body == "" {
		return false
	}
	return strings.Contains(body, "Please enable JavaScript and refresh the page") ||
		strings.Contains(body, "wzws-waf-cgi")
}

// WarmupJar 用指定 jar 访问首页，目的是拿到 Cloudflare 下发的 clearance cookie。
func (r *RuleSite) WarmupJar(ctx context.Context, jar http.CookieJar) error {
	if len(r.pack.AllowedHosts) == 0 {
		return fmt.Errorf("no host")
	}
	hosts := r.hostsFor(map[string]string{})
	u := url.URL{Scheme: "https", Host: hosts[0], Path: "/"}
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", netx.PickUA())
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	resp, err := r.client.DoJar(req, hosts, "", jar)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return nil
}

// Warmup 先访问站点首页，模拟真人进入站点。
func (r *RuleSite) Warmup(ctx context.Context) error {
	// 老规则等价于 len(pack.Steps)==0；只有 tasks[] 的站点靠 tasks 判断。
	if len(r.tasks) == 0 || len(r.pack.AllowedHosts) == 0 {
		return nil
	}
	hosts := r.hostsFor(map[string]string{})
	u := url.URL{Scheme: "https", Host: hosts[0], Path: "/"}
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", netx.PickUA())
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	resp, err := r.client.Do(req, hosts, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return nil
}

// find 线性查找执行单元。最多 7 条（7 类任务），不值得为它建 map。
func (r *RuleSite) find(key string) *resolvedTask {
	for i := range r.tasks {
		if r.tasks[i].Key == key {
			return &r.tasks[i]
		}
	}
	return nil
}

// HasTask 实现 TaskRunner：规则里是否还有这个 task key。
// 空 steps 的老规则包没有执行单元，视为只有隐式 default（保持 上一版 语义）。
func (r *RuleSite) HasTask(key string) bool {
	if len(r.tasks) == 0 {
		return key == "default" || key == ""
	}
	return r.find(key) != nil
}

// TaskSpecs 实现 TaskProvider：站点声明了哪些任务（渲染 schema）。
func (r *RuleSite) TaskSpecs() []model.TaskSpec {
	return taskSpecs(r.tasks, r.defKey)
}

// DefaultTaskKey 默认任务 key，服务端合成隐式任务时用得到。
func (r *RuleSite) DefaultTaskKey() string { return r.defKey }

// Run 兼容 上一版 的老调用点（verify 页、旧调度路径）：等价于执行默认任务。
func (r *RuleSite) Run(ctx context.Context, p map[string]string) (model.RunResult, error) {
	return r.RunTask(ctx, r.defKey, p)
}

// RunTask 执行指定任务。找不到该 key 时返回 rule_missing：
// 不打网络、不计失败，next_run_at 由调度器照常推进。
func (r *RuleSite) RunTask(ctx context.Context, taskKey string, p map[string]string) (model.RunResult, error) {
	// **必须是第一条语句**：manualOnly 的站点一条网络请求都不能发 ——
	// 这是这个功能的全部意义（否则又变成"每天失败一次"）。
	// 放在 find(taskKey) 之前也更安全：即使规则更新后 taskKey 对不上，也仍然只提醒。
	if r.pack.ManualOnly {
		hint := strings.TrimSpace(r.pack.ManualHint)
		if hint == "" {
			hint = "该站有云端人机验证，程序无法自动完成，请到浏览器手工签到"
		}
		return model.RunResult{
			Status:  model.StatusManual,
			Message: hint,
			Detail:  "站点地址 " + r.siteURL(),
		}, nil
	}
	if len(r.tasks) == 0 {
		// 与 上一版 逐字一致：规则包没写 steps 就是这个结果。
		return model.RunResult{Status: model.StatusFailed, Message: "规则包未定义请求步骤"}, nil
	}
	rt := r.find(taskKey)
	if rt == nil {
		return model.RunResult{
			Status:  model.StatusRuleMissing,
			Message: "规则里已经没有这个任务了，可删除或等待规则更新",
		}, nil
	}
	// 任务级人工：只拦这一条，同站其他任务照常发请求。
	// 放在 find 之后、runSteps 之前 —— 必须先确认这个 taskKey 存在，
	// 否则规则更新后 key 对不上时会把「规则已下架」错报成「需要人工」。
	if rt.Manual {
		hint := strings.TrimSpace(rt.ManualHint)
		if hint == "" {
			hint = strings.TrimSpace(r.pack.ManualHint)
		}
		if hint == "" {
			hint = "这条任务需要人工完成（验证码或纯前端页面），程序做不了"
		}
		return model.RunResult{
			Status:  model.StatusManual,
			Message: hint,
			Detail:  "站点地址 " + r.siteURL(),
		}, nil
	}
	// 保活与「模拟登录」的判定放宽：两种情况都只要求站点可达，
	// 因为两者的动作本来就是同一件事 —— 带 Cookie 访问一次站点。
	// 差别只在于：模拟登录在命中 notLogin 关键词时会明确报「凭据已失效」
	// （judgeAll 先跑，不会被这里的放宽覆盖）；没命中任何关键词时按「访问正常」计成功，
	// 而不是报「未匹配到预期结果」—— 后者会让用户以为站点改版了。
	literal := rt.Type == model.TypeKeepalive || rt.Type == model.TypeLogin
	res, resps, err := r.runSteps(ctx, rt.Steps, rt.Check, p, literal)
	if err != nil {
		return res, err
	}
	// 失败自愈：纯 GET 的 http 规则失败后，自动用浏览器重跑一次（只一次）。
	// 目的：把「站点改版 / 需要 JS 渲染」这类本来浏览器能跑的任务救回来，
	// 而不是每天让它变成一条「需要人工处理」。
	if r.canFallbackToBrowser(rt.Steps, res) {
		fbRes, fbResps, _ := r.runSteps(ctx, fallbackSteps(rt.Steps), rt.Check, p, literal)
		if fbRes.Status == model.StatusSuccess || fbRes.Status == model.StatusAlready {
			fbRes.Message = "已自动降级到浏览器 · " + fbRes.Message
			fbRes.Detail = appendDetail(fbRes.Detail, "原 http 请求失败："+res.Message)
			res, resps = fbRes, fbResps
		} else {
			// 浏览器也没成：保留**原始**失败（站点自身报错对排查更有用），
			// 但注明"降级已试过"，避免用户以为程序没试就放弃了。
			res.Detail = appendDetail(res.Detail,
				"已尝试自动降级到浏览器，仍未成功："+fbRes.Message)
		}
	}
	// 只在成功/已完成时抽取结果：失败页里的"0 积分"会污染趋势。
	if res.Status == model.StatusSuccess || res.Status == model.StatusAlready {
		res.Results = extractAll(rt.Results, resps)
		// 本次获得的奖励（「九零币 21」）。判据同上：失败/未登录页上的
		// 「获得 0 积分」不是奖励，抽出来只会误导。
		// 放在这里而不是 runSteps：Run 与 RunTask 共用这一处，
		// 两个入口（默认任务 / 指定 taskKey）不会出现"一个有奖励一个没有"。
		bodies := make([]string, len(resps))
		for i, r := range resps {
			bodies[i] = r.Body
		}
		res.Reward = rewardFrom(rt.Check, bodies)
	}
	return res, nil
}

// runSteps 是所有规则执行的唯一实现。Run 与 RunTask 都必须走它，
// 禁止任何形式的复制粘贴 —— 310 条老规则的兼容性靠"共用同一段代码"保证。
//
// 返回每步的响应素材，供 result[] 按 step 抽取。
// looseOK 是「保活」任务的判定放宽：保活只要求站点可达，不追究登录态。
// 保活站点的首页对未登录用户同样返回 200，如果按常规 check 去匹配，
// 只会永远落在「未匹配到预期结果」上，反而让人以为规则坏了。
func (r *RuleSite) runSteps(ctx context.Context, steps []StepSpec, check CheckSpec,
	p map[string]string, looseOK bool) (model.RunResult, []stepResp, error) {
	params := make(map[string]string, len(p)+1)
	for k, v := range p {
		params[k] = v
	}
	params["__base"] = baseURL
	p = params

	// each 展开：把声明了 each 的步骤按用户填的列表复制成 N 步。
	// 必须在 for 之前、且必须在下面 len(steps)==0 早退之前：
	//   - 老规则一条都没有 each，返回内容完全相同的新 slice，行为逐字不变；
	//   - 列表为空时该步展开成 0 份，若整条任务只有它，展开后正好 0 步，
	//     走下面"未定义请求步骤"，即"不执行"，语义正确。
	// 展开只改局部 steps 变量，不写回 resolvedTask（加载期结构并发只读）。
	steps = expandEachSteps(steps, p)

	if len(steps) == 0 {
		return model.RunResult{Status: model.StatusFailed, Message: "规则包未定义请求步骤"}, nil, nil
	}
	jar, _ := cookiejar.New(nil)
	hosts := r.hostsFor(p)
	// 凭据外发硬约束（安全前置，见 credhost.go）：凭据域集合 = allowedHosts 全部
	// host 的公共主域 ∪ credDomains 显式声明域（声明项同样支持模板展开，展开不出
	// 的条目丢弃）。credDomains 不声明时集合与上一版完全一致（向后兼容）。
	// 用户凭据值也在循环外取好 —— capture 抠出来的会话令牌（formhash/sign）
	// 不是用户凭据，不参与检查。credDomains 为空表示没有任何域可以接收凭据。
	credDomains := CredentialDomainSet(hosts, expandHostList(r.pack.CredDomains, p))
	credValues := credentialValues(p)
	var lastBody string
	var lastURL string
	var lastCode int
	var bodies []string
	resps := make([]stepResp, 0, len(steps))
	for _, step := range steps {
		// each 展开出来的副本按顺序连发，站点（贴吧 /sign/add）会判「签得太快了」。
		// 放在三个传输分支之前，保证 browser / sidecar / http 一视同仁；
		// 不带 each 的步骤该字段恒为 0，老规则一次都不会多睡。
		if step.EachDelayMs > 0 {
			time.Sleep(time.Duration(step.EachDelayMs) * time.Millisecond)
		}
		// ---------- 浏览器步骤：只换"发出去"这一层，判定完全复用 ----------
		//
		// 这里刻意不另写判定：拿到渲染后的 HTML 之后，capture / bodies / resps /
		// 5xx 处理全部与 HTTP 分支走同一段代码，循环结束后 judgeAll / rewardFrom /
		// looseOK / Cloudflare 判定一行都不用改。
		if step.Transport == "browser" {
			rawURL := expand(step.URL, p)
			// 进度上报与 HTTP 分支同一入口（ReportProgress 内部已判空/过滤空步骤名），
			// 执行控制台因此能看到**规则作者写的那一步的名字**，而不是一直挂着上一步。
			// 注意：引擎不拼"用浏览器打开…"这类前缀 —— 步骤名是规则作者的展示文案，
			// 传输方式是实现细节，不该泄漏到用户可见文字里。
			ReportProgress(ctx, step.Name)
			if r.br == nil {
				return browserFail("browser_unavailable",
					"本机没有可用的浏览器，这条规则需要浏览器能力"), resps, nil
			}
			spec := BrowserSpec{URL: rawURL}
			if step.Browser != nil {
				spec = *step.Browser
				spec.URL = rawURL // URL 不在 yaml 里声明，由这里填
			}
			// 浏览器路径始终携带用户 Cookie（CookiesFromParams 按**导航目标**下发），
			// 任务里有凭据就必须做导航域校验。域集合经 BrowserSpec（yaml:"-"）
			// 传给 driver，由 driver 在 Navigate 前执行 —— 选择改动最小的注入点。
			cookies := CookiesFromParams(p)
			if len(cookies) > 0 {
				spec.CredEnforce = true
				spec.CredDomains = credDomains
			}
			br, berr := r.br.RunStep(ctx, spec, p, cookies)
			if berr != nil {
				// 凭据外发被 driver 拦下：语义与 HTTP 路径一致，归为 manual。
				if ReasonOf(berr) == ReasonCredHostViolation {
					vh := rawURL
					if u, e := url.Parse(rawURL); e == nil && u.Hostname() != "" {
						vh = u.Hostname()
					}
					return credViolationResult(vh, credDomains), resps, nil
				}
				msg := "浏览器执行失败"
				var be *BrowserError
				if errors.As(berr, &be) && be.Msg != "" {
					msg = be.Msg
				}
				return browserFail(ReasonOf(berr), msg), resps, nil
			}
			// cookie 回灌：浏览器里拿到的会话立刻给后续 HTTP 步骤用。
			// P0 只回灌本次执行，不写回任务凭据（那是 P1 的 persistCookies）。
			if u, e := url.Parse(rawURL); e == nil && len(br.Cookies) > 0 {
				jar.SetCookies(u, br.Cookies)
			}
			lastBody = br.Body
			lastCode = br.Status
			lastURL = br.URL
			if lastURL == "" {
				lastURL = rawURL
			}
			applyCapture(step, lastBody, params)
			bodies = append(bodies, lastBody)
			resps = append(resps, stepResp{
				Name: step.Name, Body: lastBody, Header: http.Header{}, URL: lastURL, Code: lastCode,
			})
			if lastCode >= 500 {
				return model.RunResult{Status: model.StatusFailed, Message: fmt.Sprintf("站点返回 %d", lastCode), Detail: short(lastBody, 512)}, resps, nil
			}
			continue
		}

		// ---------- sidecar 步骤：与 browser 同一条思路 —— 只换"发出去"这一层 ----------
		//
		// 拿到脚本渲染后的 HTML 之后，capture / bodies / resps / 5xx 处理
		// 与 HTTP 分支走同一段代码，循环结束后的 judgeAll / rewardFrom / looseOK 一行都不用改。
		// 判定权不外移：sidecar 返回什么字段都不构成"成功"。
		if step.Transport == "sidecar" {
			rawURL := expand(step.URL, p)
			ReportProgress(ctx, step.Name)
			if r.sc == nil {
				return sidecarFail("sidecar_disabled", "sidecar_unavailable",
					"本机未启用 sidecar（设置里打开，或本机没有 node）"), resps, nil
			}
			spec := SidecarSpec{URL: rawURL}
			if step.Script != nil {
				spec = *step.Script
				spec.URL = rawURL // URL 不在 yaml 里声明，由这里填
			}
			if spec.ID == "" {
				return sidecarFail("script_invalid", "unclassified",
					"transport: sidecar 但缺少 script.id"), resps, nil
			}
			// 站点声明的域名交给 sidecar 当网络白名单（脚本只能用它的子集）
			spec.AllowedHosts = hosts
			sr, serr := r.sc.RunStep(ctx, spec, p)
			if serr != nil {
				msg := "sidecar 执行失败"
				var se *SidecarError
				if errors.As(serr, &se) && se.Msg != "" {
					msg = se.Msg
				}
				return sidecarFail(SidecarReasonOf(serr), SidecarKindOf(serr), msg), resps, nil
			}
			// cookie 回灌：站点在脚本里建立的会话立刻给后续 HTTP 步骤用
			if u, e := url.Parse(firstNonEmpty(sr.URL, rawURL)); e == nil && len(sr.Cookies) > 0 {
				jar.SetCookies(u, httpCookies(sr.Cookies))
			}
			lastBody = sr.Body
			lastCode = sr.Status
			lastURL = firstNonEmpty(sr.URL, rawURL)
			applyCapture(step, lastBody, params)
			bodies = append(bodies, lastBody)
			resps = append(resps, stepResp{
				Name: step.Name, Body: lastBody, Header: http.Header{},
				URL: lastURL, Code: lastCode, Data: sr.Data,
			})
			if lastCode >= 500 {
				return model.RunResult{Status: model.StatusFailed,
					Message: fmt.Sprintf("站点返回 %d", lastCode), Detail: short(lastBody, 512)}, resps, nil
			}
			continue
		}

		method := strings.ToUpper(defaultStr(step.Method, "GET"))
		rawURL := expand(step.URL, p)
		var body io.Reader
		if step.Body != "" {
			body = strings.NewReader(expand(step.Body, p))
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
		if err != nil {
			return model.RunResult{Status: model.StatusFailed, Message: "请求构造失败"}, resps, nil
		}
		for k, v := range step.Headers {
			// 传输层头交给 Go 自己处理：手动带 accept-encoding 会导致
			// 响应不被自动解压（br 更是根本不支持），判定就永远匹配不到。
			switch strings.ToLower(k) {
			case "accept-encoding", "connection", "content-length", "host":
				continue
			}
			req.Header.Set(k, expand(v, p))
		}
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", netx.PickUA())
		}
		if req.Header.Get("Accept") == "" {
			req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json;q=0.9,*/*;q=0.8")
		}
		// 上报"即将执行这一步"：执行控制台靠它显示进度。
		// 回调里只做内存写（不 IO、不打日志），所以放在发请求之前不会拖慢执行；
		// ctx 里没塞回调（试跑/验证/测试）时 ReportProgress 直接返回。
		// 凭据外发硬约束放在它前面 —— 被拦下的步骤不能看起来"已开始执行"。
		if vr := checkCredentialExfil(req, credValues, credDomains); vr != nil {
			return *vr, resps, nil
		}
		ReportProgress(ctx, step.Name)
		resp, err := r.client.DoJar(req, hosts, "", jar)
		if err != nil {
			// 被重定向到登录/通行证页时，Go 会报一个"网络请求失败"，
			// 把一长串 passport.pinggu.org/login?message=您需要先登录... 直接甩给用户，
			// 看着像网络问题，实际是 Cookie 失效。这里按特征归为凭据失效。
			if looksLikeLoginRedirect(err.Error()) {
				return model.RunResult{
					Status:  model.StatusNotLogin,
					Message: "凭据已失效，请在任务里重新填写 Cookie",
					Detail:  "请求被重定向到登录页：" + short(err.Error(), 160),
				}, resps, nil
			}
			return model.RunResult{Status: model.StatusFailed, Message: "网络请求失败：" + short(err.Error(), 120)}, resps, nil
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		resp.Body.Close()

		// 有一类 WAF 对首次请求返回 JS 挑战页并下发会话 cookie，浏览器带着它重试就正常。
		// 两种形态：① 老式 403 + location.href 跳转脚本；② 创宇盾 200 + 混淆 JS 挑战页。
		// 都不执行 JS，只按它们的做法带 cookie 补一次同样的请求——只对 GET 补，且只补一次。
		jsChallenge := (resp.StatusCode == 403 && looksLikeJSChallenge(string(b))) ||
			looksLikeWzwsChallenge(string(b))
		if method == "GET" && jsChallenge {
			time.Sleep(400 * time.Millisecond)
			req2, e2 := http.NewRequestWithContext(ctx, method, rawURL, nil)
			if e2 == nil {
				for k, vv := range req.Header {
					req2.Header[k] = vv
				}
				if resp2, e3 := r.client.DoJar(req2, hosts, "", jar); e3 == nil {
					b2, _ := io.ReadAll(io.LimitReader(resp2.Body, 512*1024))
					resp2.Body.Close()
					slog.Info("站点返回 JS 挑战，已带会话 cookie 重试一次",
						"site", r.pack.ID, "step", step.Name, "code", resp2.StatusCode)
					resp, b = resp2, b2
				}
			}
		}

		// GBK 站点先转成 UTF-8，否则 check 里的中文关键词永远匹配不到
		b = toUTF8(b, resp.Header.Get("Content-Type"))

		lastBody = string(b)
		applyCapture(step, lastBody, params)
		// 响应头取值（captureHeaders）：图形验证码明文存在 Set-Cookie 里时，
		// 响应体只有图片、capture 抠不到，只能从 header 取。
		// **这是唯一调用点**：浏览器/sidecar 分支拿不到真实 http.Header
		//（BrowserResult/SidecarResult 无响应头字段），那两条路径不调、也不造假 Header。
		applyHeaderCapture(step, resp.Header, params)
		bodies = append(bodies, lastBody)
		lastCode = resp.StatusCode
		if resp.Request != nil && resp.Request.URL != nil {
			lastURL = resp.Request.URL.String()
		}
		resps = append(resps, stepResp{
			Name: step.Name,
			Body: lastBody, Header: resp.Header.Clone(), URL: lastURL, Code: lastCode,
		})
		if resp.StatusCode >= 500 {
			return model.RunResult{Status: model.StatusFailed, Message: fmt.Sprintf("站点返回 %d", resp.StatusCode), Detail: short(lastBody, 512)}, resps, nil
		}
	}
	// Cloudflare 的 JS 挑战：不是凭据问题，也不是改版，得说清楚怎么办
	if lastCode == 403 && strings.Contains(strings.ToLower(lastBody), "just a moment") {
		return model.RunResult{
			Status:  model.StatusManual,
			Message: "站点开启了 Cloudflare 防护，纯请求过不去",
			Detail: "需要浏览器里含 cf_clearance 的完整 Cookie，并且访问 IP 与该 Cookie 一致（不要走代理）。" +
				"也可以关掉本条规则，改用首页保号。",
		}, resps, nil
	}

	res := judgeAll(bodies, lastBody, check)
	// 保活任务：没匹配到任何关键词但站点正常回了 2xx/3xx，就算这次访问成功。
	// 放在 judgeAll 之后、Detail 拼装之前，保证其它状态（not_login / already）不被覆盖。
	if looseOK && res.Status == model.StatusFailed && lastCode >= 200 && lastCode < 400 {
		res.Status = model.StatusSuccess
		res.Message = "访问正常"
		res.Detail = fmt.Sprintf("HTTP %d · 保活任务只确认站点可达，不判定登录态", lastCode)
	}
	// 步骤轨迹放最前面：正文会被截断到 512 字，放后面就丢了。
	// 有了它，"哪一步返回了什么"一眼可见，排查规则时省掉大量猜测。
	r.muL.Lock()
	r.lastBodies = r.lastBodies[:0]
	for _, x := range resps {
		r.lastBodies = append(r.lastBodies, StepBody{Name: x.Name, URL: x.URL, Body: x.Body})
	}
	r.muL.Unlock()

	head := stepTrace(resps)
	// 失败时再附上每一步的响应片段：签到接口经常"HTTP 200 + 正文里说失败"，
	// 只看最后一步的页面永远查不出原因。
	if res.Status == model.StatusFailed {
		var sb strings.Builder
		// 先把每一步真正发出去的 URL 打出来（隐藏 query 里的 cookie）：
		// "参数是不是空的"这类问题，看一眼 URL 就清楚了。
		for _, r := range resps {
			sb.WriteString("[请求] " + maskURL(r.URL) + "\n")
		}
		for _, r := range resps {
			snip := clip(htmlToText(r.Body), 70)
			if snip == "" {
				continue
			}
			sb.WriteString("[" + r.Name + "] " + snip + "\n")
		}
		// 顺带把页面里出现的插件链接原样列出来（最多 3 条）：
		// 签到插件各版本 operation 名不一样，靠猜不如把它自己的链接打出来。
		seen := map[string]bool{}
		for _, r := range resps {
			for _, u := range pluginLinks(r.Body) {
				if seen[u] {
					continue
				}
				seen[u] = true
				sb.WriteString("[链接] " + u + "\n")
				if len(seen) >= 3 {
					break
				}
			}
		}
		head = head + "\n" + sb.String()
	}
	res.Detail = clip(fmt.Sprintf("%s｜[HTTP %d · %s] %s", head, lastCode, lastURL, res.Detail), 900)
	return res, resps, nil
}

// StepBodies 返回最近一次执行的每步原始响应（URL + 正文）。
// 只给排查用：签到插件各家实现差别很大，看不到真实 HTML 就只能靠猜。
func (r *RuleSite) LastStepBodies() []StepBody {
	r.muL.Lock()
	defer r.muL.Unlock()
	return append([]StepBody(nil), r.lastBodies...)
}

// StepBody 一步的原始响应。
type StepBody struct {
	Name string
	URL  string
	Body string
}

// judgeAll 对所有步骤的响应做判定。任务模板常常是「执行 → 回首页 → 查积分」，
// 只拿最后一步判定会永远匹配不到执行结果。
func judgeAll(bodies []string, lastBody string, c CheckSpec) model.RunResult {
	texts := make([]string, len(bodies))
	for i, b := range bodies {
		texts[i] = htmlToText(b)
	}
	det := clip(htmlToText(lastBody), 512)

	for _, t := range append(texts, bodies...) {
		if matchAny(t, c.NotLogin) {
			return model.RunResult{Status: model.StatusNotLogin, Message: "凭据已失效，请在任务里重新填写", Detail: det}
		}
	}
	for _, t := range append(texts, bodies...) {
		if matchAny(t, c.Manual) {
			return model.RunResult{Status: model.StatusManual, Message: "需要人工处理：站点要求先完成前置步骤（详见详情）", Detail: det}
		}
	}
	for _, t := range append(texts, bodies...) {
		if matchAny(t, c.Already) {
			return model.RunResult{Status: model.StatusAlready, Message: "今日已完成", Detail: det}
		}
	}
	for _, t := range append(texts, bodies...) {
		if matchAny(t, c.Success) {
			return model.RunResult{Status: model.StatusSuccess, Message: "执行成功", Detail: det}
		}
	}
	// 任务页要求人机验证（滑块 / 验证码）时，不能笼统说“站点改版”，
	// 那会让用户去反复改 Cookie。真实原因是没有浏览器环境，改凭据也没用。
	captchaWords := []string{"滑动认证", "滑动验证", "拖动滑块", "人机验证", "安全验证", "验证码错误", "请完成验证"}
	for _, t := range append(texts, lastBody) {
		for _, kw := range captchaWords {
			if strings.Contains(t, kw) {
				return model.RunResult{
					Status:  model.StatusManual,
					Message: "任务页要求人机验证（滑块或验证码），纯请求过不去",
					Detail:  det,
				}
			}
		}
	}
	return model.RunResult{Status: model.StatusFailed, Message: "未匹配到预期结果，站点可能已改版", Detail: det}
}

func judge(body string, c CheckSpec) model.RunResult {
	text := htmlToText(body)
	det := clip(text, 512)
	if matchAny(body, c.NotLogin) || matchAny(text, c.NotLogin) {
		return model.RunResult{Status: model.StatusNotLogin, Message: "凭据已失效，请在任务里重新填写", Detail: det}
	}
	if matchAny(body, c.Already) || matchAny(text, c.Already) {
		return model.RunResult{Status: model.StatusAlready, Message: "今日已完成", Detail: det}
	}
	if matchAny(body, c.Success) || matchAny(text, c.Success) {
		return model.RunResult{Status: model.StatusSuccess, Message: "执行成功", Detail: det}
	}
	// 任务页要求人机验证（滑块 / 验证码）时，不能笼统说“站点改版”，
	// 那会让用户去反复改 Cookie。真实原因是没有浏览器环境，改凭据也没用。
	captchaWords := []string{"滑动认证", "滑动验证", "拖动滑块", "人机验证", "安全验证", "验证码错误", "请完成验证"}
	for _, t := range []string{text, body} {
		for _, kw := range captchaWords {
			if strings.Contains(t, kw) {
				return model.RunResult{
					Status:  model.StatusManual,
					Message: "任务页要求人机验证（滑块或验证码），纯请求过不去",
					Detail:  det,
				}
			}
		}
	}
	return model.RunResult{Status: model.StatusFailed, Message: "未匹配到预期结果，站点可能已改版", Detail: det}
}

var (
	scriptRe = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	styleRe  = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	anyTagRe = regexp.MustCompile(`(?s)<[^>]*>`)
	spaceRe  = regexp.MustCompile(`\s+`)
)

// htmlToText 把 HTML 压成纯文本，便于判定与展示；
// 否则响应摘要永远是 <head> 那一堆 meta，看不到任何有用信息。
func htmlToText(s string) string {
	s = scriptRe.ReplaceAllString(s, " ")
	s = styleRe.ReplaceAllString(s, " ")
	s = anyTagRe.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = spaceRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func matchAny(body string, patterns []string) bool {
	for _, p := range patterns {
		kind, val, ok := strings.Cut(p, ":")
		if !ok {
			val, kind = p, "contains"
		}
		switch kind {
		case "contains":
			if strings.Contains(body, val) {
				return true
			}
		case "regex":
			if re, err := regexp.Compile(val); err == nil && re.MatchString(body) {
				return true
			}
		}
	}
	return false
}

func short(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

func defaultStr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// LoadRuleDir 扫描规则目录，坏包跳过并返回错误清单，不影响其他站点。
func LoadRuleDir(dir string, c *netx.Client) []Site {
	var out []Site
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() || !(strings.HasSuffix(e.Name(), ".yaml") || strings.HasSuffix(e.Name(), ".yml")) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var p RulePack
		if err := yaml.Unmarshal(b, &p); err != nil {
			continue
		}
		if p.ID == "" || p.Name == "" {
			continue
		}
		out = append(out, NewRuleSite(p, c))
	}
	return out
}

var ErrNoSite = errors.New("站点不存在")
