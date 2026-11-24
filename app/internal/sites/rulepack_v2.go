package sites

import (
	"fmt"
	"regexp"
	"strings"

	"renwutong/internal/model"
)

// RuleResult 是规则里 result[] 的一项（YAML 原文结构）。
// 这里允许出现 pattern / path / step —— 它们是实现细节，只在本包内使用，
// 下发到前端时会转成 model.ResultSpec，把这三样全部摘掉。
type RuleResult struct {
	Key       string `yaml:"key"`
	Label     string `yaml:"label"`
	Type      string `yaml:"type"`
	Unit      string `yaml:"unit"`
	From      string `yaml:"from"`    // body | header | json | url
	Step      int    `yaml:"step"`    // 取第几步的响应，默认 0
	Name      string `yaml:"name"`    // from=header 时的响应头名
	Path      string `yaml:"path"`    // from=json 时的点路径
	Pattern   string `yaml:"pattern"` // from∈{body,header,url} 时的正则，必须且只能 1 组
	Primary   bool   `yaml:"primary"`
	ShowTrend bool   `yaml:"showTrend"`
}

// RuleTask 是规则里 tasks[] 的一项（YAML 原文结构）。
type RuleTask struct {
	Key         string       `yaml:"key"`
	Name        string       `yaml:"name"`
	Type        string       `yaml:"type"`
	Description string       `yaml:"description"`
	Steps       []StepSpec   `yaml:"steps"`
	Check       CheckSpec    `yaml:"check"`
	Result      []RuleResult `yaml:"result"`
	// Manual 标记"这一条任务只能人工完成"（例如签到要输图片验证码）。
	// 与站点级 manualOnly 的区别：manualOnly 是整站都进不去（Cloudflare 全站挑战），
	// 连保活都不该发请求；手动任务只是"这一个动作"做不了，同站别的任务照常跑。
	Manual bool `yaml:"manual"`
	// ManualHint 任务级的人工说明；留空先回落站点级 manualHint，再回落默认文案。
	ManualHint string `yaml:"manualHint"`
}

// resolvedTask 是加载期解析好、之后只读的执行单元（并发安全）。
type resolvedTask struct {
	Key     string
	Name    string
	Type    string
	Desc    string
	Steps   []StepSpec
	Check   CheckSpec
	Results []resolvedResult
	// Manual/ManualHint 是任务级「只能人工完成」标记（见 RuleTask.Manual 的注释）。
	Manual     bool
	ManualHint string
}

var taskKeyRe = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// 结果字段允许的展示类型。写错只降级成 text，不丢字段。
var resultTypes = map[string]bool{
	"number": true, "money": true, "percent": true, "date": true, "duration": true, "text": true,
}

// resolveTasks 把规则包解析成执行单元列表 + 默认任务 key + 校验警告。
// 判定顺序严格照 PRD §3.2，不要调换：
//
//  1. 无 tasks[]：合成一条隐式 default（与 上一版 完全等价，且不产生任何警告噪音）
//  2. 有 tasks[]：忽略站点级 steps/check
//  3. 逐条校验，失败只跳过该条
//  4. 定 defaultKey
//  5. 全部被跳过 → 返回 nil（该站点退回"规则包未定义请求步骤"）
func resolveTasks(p RulePack) ([]resolvedTask, string, []string) {
	if len(p.Tasks) == 0 {
		if len(p.Steps) == 0 {
			return nil, "", nil
		}
		typ := inferType(p.Steps)
		rt := resolvedTask{
			Key:  "default",
			Name: TaskDisplayName("", p.Summary, typ),
			Type: typ,
			// 老规则没有描述，给空串，让前端按"没有说明"处理
			Steps: p.Steps,
			Check: p.Check,
		}
		return []resolvedTask{rt}, "default", nil
	}

	var warns []string
	seen := make(map[string]bool, len(p.Tasks))
	out := make([]resolvedTask, 0, len(p.Tasks))
	for i, t := range p.Tasks {
		key := strings.TrimSpace(t.Key)
		if !taskKeyRe.MatchString(key) {
			warns = append(warns, fmt.Sprintf("tasks[%d].key=%q 不合法（只允许小写字母/数字/下划线，1~32 位），已跳过", i, t.Key))
			continue
		}
		if seen[key] {
			warns = append(warns, fmt.Sprintf("tasks[%d].key=%q 与前一条重复，保留第一条", i, key))
			continue
		}
		// 没有 steps 的任务一律跳过 —— 但**人工任务例外**：
		//   ① 站点级 manualOnly（如 ubits 全站 Cloudflare，整站都不发请求）
		//   ② 任务级 manual（如 tjupt 的签到要选图片验证码，只有这一条做不了）
		// 两类任务的 steps 本来就是空的；若也跳过，tasks 会少掉，用户已经建好的任务
		// （taskKey=checkin/login）会被判成「规则已下架」—— 那正是要避免的坑。
		if len(t.Steps) == 0 && !p.ManualOnly && !t.Manual {
			warns = append(warns, fmt.Sprintf("tasks[%d].key=%q 没有 steps，已跳过", i, key))
			continue
		}
		typ := strings.TrimSpace(t.Type)
		// check 三空 = 永远判失败，正常任务必须拒；但「模拟登录 / 保活」这类
		// 只看可达性的任务本来就"不判定"，由 runSteps 的 looseOK 按 HTTP 状态码兜底，
		// 所以对它放行。注意：类型合法性警告放在这道闸门之后，否则被跳过的任务
		// 会多出一条"type 不在枚举内"的噪音警告（空 type 本来就只是没写）。
		if typ != model.TypeKeepalive && typ != model.TypeLogin &&
			len(t.Check.Success)+len(t.Check.Already)+len(t.Check.NotLogin) == 0 {
			warns = append(warns, fmt.Sprintf("tasks[%d].key=%q 的 check 三个列表全空，会永远判失败，已跳过", i, key))
			continue
		}
		if !ValidTaskType(typ) {
			warns = append(warns, fmt.Sprintf("tasks[%d].key=%q 的 type=%q 不在 7 类枚举内，降级为 custom", i, key, t.Type))
			typ = model.TypeCustom
		}
		results, rw := resolveResults(t.Result, len(t.Steps))
		warns = append(warns, rw...)
		seen[key] = true
		out = append(out, resolvedTask{
			Key: key,
			// 任务名回落链见 TaskDisplayName：tasks[].name → summary → 类型中文名 → 「默认任务」。
			// 早期这里回落到 key（显示成 checkin 这种英文），用户同样看不懂是什么任务。
			Name:       TaskDisplayName(t.Name, p.Summary, typ),
			Type:       typ,
			Desc:       strings.TrimSpace(t.Description),
			Steps:      t.Steps,
			Check:      t.Check,
			Results:    results,
			Manual:     t.Manual,
			ManualHint: strings.TrimSpace(t.ManualHint),
		})
	}
	if len(out) == 0 {
		return nil, "", warns
	}

	def := ""
	if d := strings.TrimSpace(p.DefaultTask); d != "" && seen[d] {
		def = d
	}
	if def == "" {
		for _, rt := range out {
			if rt.Type == model.TypeCheckin {
				def = rt.Key
				break
			}
		}
	}
	if def == "" {
		def = out[0].Key
	}
	return out, def, warns
}

// resolveResults 逐项校验 result[]，坏项只丢该项，不影响任务执行。
func resolveResults(specs []RuleResult, nsteps int) ([]resolvedResult, []string) {
	var warns []string
	seen := make(map[string]bool, len(specs))
	out := make([]resolvedResult, 0, len(specs))
	primaryTaken := false
	for i, s := range specs {
		key := strings.TrimSpace(s.Key)
		if !taskKeyRe.MatchString(key) {
			warns = append(warns, fmt.Sprintf("result[%d].key=%q 不合法（只允许小写字母/数字/下划线，1~32 位），已跳过", i, s.Key))
			continue
		}
		if seen[key] {
			warns = append(warns, fmt.Sprintf("result[%d].key=%q 重复，保留第一条", i, key))
			continue
		}
		from := strings.ToLower(strings.TrimSpace(s.From))
		if from == "" {
			from = "body"
		}
		if from != "body" && from != "header" && from != "json" && from != "url" {
			warns = append(warns, fmt.Sprintf("result[%d].key=%q 的 from=%q 不支持（只允许 body/header/json/url），已跳过", i, key, s.From))
			continue
		}
		step := s.Step
		if step < 0 || step >= nsteps {
			warns = append(warns, fmt.Sprintf("result[%d].key=%q 的 step=%d 超出范围 0~%d，回退到最后一步", i, key, step, nsteps-1))
			step = nsteps - 1
		}

		typ := strings.TrimSpace(s.Type)
		if !resultTypes[typ] {
			typ = "text"
		}
		label := defaultStr(s.Label, key)

		var ex extractor
		switch from {
		case "body":
			re, err := compileSingleGroupPattern(s.Pattern)
			if err != nil {
				warns = append(warns, fmt.Sprintf("result[%d].key=%q %v，已跳过", i, key, err))
				continue
			}
			ex = bodyExtractor{step: step, re: re}
		case "url":
			re, err := compileSingleGroupPattern(s.Pattern)
			if err != nil {
				warns = append(warns, fmt.Sprintf("result[%d].key=%q 的 from=url %v，已跳过", i, key, err))
				continue
			}
			ex = urlExtractor{step: step, re: re}
		case "header":
			name := strings.TrimSpace(s.Name)
			if name == "" {
				warns = append(warns, fmt.Sprintf("result[%d].key=%q 的 from=header 缺少 name，已跳过", i, key))
				continue
			}
			var re *regexp.Regexp
			if strings.TrimSpace(s.Pattern) != "" {
				var err error
				re, err = compileSingleGroupPattern(s.Pattern)
				if err != nil {
					warns = append(warns, fmt.Sprintf("result[%d].key=%q %v，已跳过", i, key, err))
					continue
				}
			}
			ex = headerExtractor{step: step, name: name, re: re}
		case "json":
			path := strings.TrimSpace(s.Path)
			if path == "" {
				warns = append(warns, fmt.Sprintf("result[%d].key=%q 的 from=json 缺少 path，已跳过", i, key))
				continue
			}
			ex = jsonExtractor{step: step, path: strings.Split(path, ".")}
		}

		primary := s.Primary
		if primary && primaryTaken {
			warns = append(warns, fmt.Sprintf("result[%d].key=%q 也写了 primary，只保留第一条主数值", i, key))
			primary = false
		}
		if primary {
			primaryTaken = true
		}

		seen[key] = true
		out = append(out, resolvedResult{
			Spec: RuleResult{
				Key: key, Label: label, Type: typ, Unit: strings.TrimSpace(s.Unit),
				From: from, Step: step, Name: s.Name, Path: s.Path, Pattern: s.Pattern,
				Primary: primary, ShowTrend: s.ShowTrend,
			},
			ex: ex,
		})
	}
	return out, warns
}

// compileSingleGroupPattern 编译正则并强制"必须且只能 1 个捕获组"（PRD 硬要求）。
func compileSingleGroupPattern(pattern string) (*regexp.Regexp, error) {
	p := strings.TrimSpace(pattern)
	if p == "" {
		return nil, fmt.Errorf("缺少 pattern")
	}
	re, err := regexp.Compile(p)
	if err != nil {
		return nil, fmt.Errorf("的 pattern 编译失败：%v", err)
	}
	if re.NumSubexp() != 1 {
		return nil, fmt.Errorf("的 pattern 必须且只能有 1 个捕获组，实际 %d 个", re.NumSubexp())
	}
	return re, nil
}

// taskSpecs 把已解析的执行单元转成下发用的渲染 schema。
func taskSpecs(tasks []resolvedTask, defKey string) []model.TaskSpec {
	out := make([]model.TaskSpec, 0, len(tasks))
	for _, rt := range tasks {
		specs := make([]model.ResultSpec, 0, len(rt.Results))
		for _, rr := range rt.Results {
			specs = append(specs, model.ResultSpec{
				Key: rr.Spec.Key, Label: rr.Spec.Label, Type: rr.Spec.Type,
				Unit: rr.Spec.Unit, Primary: rr.Spec.Primary, ShowTrend: rr.Spec.ShowTrend,
			})
		}
		out = append(out, model.TaskSpec{
			Key: rt.Key, Name: rt.Name, Type: rt.Type, TypeLabel: TaskTypeLabel(rt.Type),
			Description: rt.Desc, IsDefault: rt.Key == defKey, Result: specs,
		})
	}
	return out
}
