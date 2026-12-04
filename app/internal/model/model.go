package model

import "time"

// Category 站点分类。新增分类只需后端登记，前端标签由接口下发。
type Category string

const (
	CatCommunity Category = "community"
	CatAI        Category = "ai"
	CatPT        Category = "pt"
	CatOther     Category = "other"
	CatAirport   Category = "airport"
)

// 任务类型枚举（7 类，封闭集合）。新增类型只能由程序版本带来，
// 规则作者只能在 type 里写这 7 个值，写错会降级成 custom。
const (
	TypeCheckin   = "checkin"
	TypeLogin     = "login"
	TypeReward    = "reward"
	TypeGame      = "game"
	TypeCoupon    = "coupon"
	TypeKeepalive = "keepalive"
	TypeCustom    = "custom"
)

// TaskType 一条任务类型的元信息。文案与颜色只在这里定义一次（sites 包），
// 前端渲染徽标时只读接口下发的字段，不维护第二份中文。
type TaskType struct {
	Type          string    `json:"type"`
	Label         string    `json:"label"`
	Tone          string    `json:"tone"` // CSS class 后缀：tt-blue / tt-gold ...
	DefaultRuns   int       `json:"defaultRuns"`
	DefaultWindow [2]string `json:"defaultWindow"` // [起, 止]
}

// FormField 站点配置字段描述，前端据此动态渲染表单。
type FormField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"` // text | password | textarea | number | select | switch
	Required    bool     `json:"required"`
	Placeholder string   `json:"placeholder,omitempty"`
	Help        string   `json:"help,omitempty"`
	Example     string   `json:"example,omitempty"`
	Options     []string `json:"options,omitempty"`
}

// SiteInfo 站点元数据。
type SiteInfo struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	URL         string    `json:"url,omitempty"`
	Aliases     []string  `json:"aliases,omitempty"`
	Category    Category  `json:"category"`
	Icon        string    `json:"icon"`
	Summary     string    `json:"summary"`
	Description string    `json:"description"`
	RiskLevel   string    `json:"riskLevel"` // none | low | high
	RiskNote    string    `json:"riskNote,omitempty"`
	Version     string    `json:"version"`
	UpdatedAt   time.Time `json:"updatedAt"`
	Kind        string    `json:"kind"` // go | rule
	// Source 是规则来源：builtin（内置/导入）| rulesync（在线规则库）| user_ai（AI 会话生成、用户已确认）。
	// 缺省空串由读方（handleSites/buildTaskViews）兜底成 builtin，前端不用判空。
	Source       string   `json:"source"`
	AllowedHosts []string `json:"allowedHosts,omitempty"`
	// Capability 是站点能力：checkin（有任务接口）| keepalive（只能访问页面保活）
	Capability string `json:"capability"`
	// VerifyStatus 是验证状态：verified | pending | blocked
	VerifyStatus string `json:"verifyStatus"`
	VerifyNote   string `json:"verifyNote,omitempty"`
}

// 执行结果状态。凭据不可解必须与未登录严格区分。
const (
	StatusSuccess        = "success"
	StatusAlready        = "already"
	StatusNotLogin       = "not_login"
	StatusFailed         = "failed"
	StatusManual         = "manual"
	StatusCredUnreadable = "cred_unreadable"
	StatusPendingConfirm = "pending_confirm"
	StatusMissed         = "missed"
	StatusRunning        = "running"
	// StatusRuleMissing 规则已下架：站点还在，但规则里已经没有这个 task key。
	// 不打网络、不计失败、不计成功，next_run_at 照常推进。
	StatusRuleMissing = "rule_missing"
)

var StatusLabels = map[string]string{
	StatusSuccess:        "执行成功",
	StatusAlready:        "今日已完成",
	StatusNotLogin:       "凭据已失效",
	StatusFailed:         "失败",
	StatusManual:         "需要人工处理",
	StatusCredUnreadable: "凭据不可解",
	StatusPendingConfirm: "待确认",
	StatusMissed:         "未执行",
	StatusRunning:        "执行中",
	StatusRuleMissing:    "规则已下架",
}

// ResultSpec 结果字段的渲染 schema（下发用）。
// 刻意不含 pattern / path / step —— 那是规则内部实现，泄漏出去既无必要，
// 也会让作者改规则时被动（前端会开始依赖具体抽取写法）。
type ResultSpec struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Type      string `json:"type"` // number | money | percent | date | duration | text
	Unit      string `json:"unit,omitempty"`
	Primary   bool   `json:"primary"`
	ShowTrend bool   `json:"showTrend"`
}

// TaskSpec 站点声明的一条可执行任务（下发用）。
type TaskSpec struct {
	Key         string       `json:"key"`
	Name        string       `json:"name"`
	Type        string       `json:"type"`
	TypeLabel   string       `json:"typeLabel"`
	Description string       `json:"description,omitempty"`
	IsDefault   bool         `json:"isDefault"`
	Result      []ResultSpec `json:"result"`
}

// ResultValue 一次执行里抽取到的一个字段。
// HasNum=false 表示没能解析成数字（Num 无意义），Text 始终是清洗后的展示文本。
type ResultValue struct {
	Key    string  `json:"key"`
	Num    float64 `json:"num"`
	HasNum bool    `json:"hasNum"`
	Text   string  `json:"text"`
	Raw    string  `json:"raw"`
}

// RunResult 站点执行结果。
type RunResult struct {
	Status  string            `json:"status"`
	Message string            `json:"message"`
	Data    map[string]string `json:"data,omitempty"`
	Detail  string            `json:"detail,omitempty"`
	// Results 只在 status ∈ {success, already} 时非空。
	// 抽不到的字段不会出现在这里 —— 绝不写 0 或空串。
	Results []ResultValue `json:"results,omitempty"`
	// EnvBlocked 表示"这次失败不是任务或站点的问题，而是本机环境没准备好"
	// （没装浏览器、能力没启用、内存不足、启动失败）。
	//
	// 调度器据此**不重试、不计入连续失败天数（不自动暂停）、不推送**：
	// 否则用户只是没装 chromium，三次重试后任务会被"自动停用"，
	// 而这条任务从头到尾没做错任何事。状态仍是 failed（用户要能看到并处理）。
	EnvBlocked bool `json:"envBlocked,omitempty"`
	// Reason 是这次失败的**机器可读**错误码（如 browser_missing / script_step_failed /
	// sidecar_timeout）。策略（重试/计失败/推送/重试上限）由 model.PolicyOf 按它算，
	// 调度器里不出现任何 reason 字面量，也不解析 Detail 的文案 ——
	// 三者各司其职：Detail 给人看、Data["reason"] 给接口层、Reason 给调度器。
	// 空串 = 未分类，按保守默认（可重试/计失败/推送）处理。
	Reason string `json:"reason,omitempty"`
	// Reward 本次获得的奖励，形如「九零币 21」「魔力 3.2」；抽不到就不写。
	// 与 Results 的区别：Results 要规则声明 result[] 才有，是"账户数值"，
	// Reward 是"这次动作的产出"，靠文案兜底，任何站点都可能抽到。
	Reward string `json:"reward,omitempty"`
	// UpdatedFields 本次执行后需要写回的新凭据（可选，仅 Go 内核站点使用）。
	// 调度器在 RunTask 返回后、落库前，若本字段非空，逐字段 Encrypt 写回 keyring。
	//
	// ⚠️ 这是 Go 内核的**专属通道**：规则包（YAML）、sidecar（Node）都产不出这个字段，
	//   它只开放给受信任的内置站点（如 workbuddy 保号刷新出新 token）。
	// ⚠️ token 型站点只写单个原子字段（如 "token"），绝不把 accessToken/refreshToken
	//   拆成两个 key 写回 —— 那会重新引入多字段一致性维护。
	// json:"-" 表示绝不下发：这是「调度器→store」的内部通道，不经过任何 HTTP 响应。
	UpdatedFields map[string]string `json:"-"`
}

// Task 任务。单用户产品，不引入 owner。
type Task struct {
	ID            int64             `json:"id"`
	SiteID        string            `json:"siteId"`
	SiteName      string            `json:"siteName"`
	Name          string            `json:"name"` // 用户自定义的任务名，一个站点可以有多个账号
	RunsPerDay    int               `json:"runsPerDay"`
	SimulateLogin bool              `json:"simulateLogin"`
	Category      Category          `json:"category"`
	Fields        map[string]string `json:"-"` // 明文仅在内存中短暂存在
	FieldsMask    map[string]string `json:"fieldsMask,omitempty"`
	CronExpr      string            `json:"cronExpr"`
	WindowStart   string            `json:"windowStart"` // 03:00
	WindowEnd     string            `json:"windowEnd"`   // 05:00
	Enabled       bool              `json:"enabled"`
	State         string            `json:"state"`
	NextRunAt     int64             `json:"nextRunAt"`
	ScheduleDay   string            `json:"scheduleDay"`
	LastStatus    string            `json:"lastStatus"`
	LastMessage   string            `json:"lastMessage"`
	// LastReward 最近一次成功执行拿到的奖励（列表行内展示用），没抽到就是空串。
	LastReward  string `json:"lastReward,omitempty"`
	LastRunAt   int64  `json:"lastRunAt"`
	SuccessDays int    `json:"successDays"`
	// FailDays 连续失败的天数（同一天多次失败只算一天）。达到阈值自动暂停任务。
	FailDays    int    `json:"failDays"`
	LastFailDay string `json:"lastFailDay"`
	Attempt     int    `json:"attempt"`
	OkCount     int    `json:"okCount"`
	BadCount    int    `json:"badCount"`
	CreatedAt   int64  `json:"createdAt"`
	UpdatedAt   int64  `json:"updatedAt"`

	// v2.0.2 多任务
	TaskKey  string `json:"taskKey"`  // 规则里 tasks[].key；老任务='default'
	TaskKind string `json:"taskKind"` // type 的冗余缓存，启动时同步
	// TaskKindLabel 由后端枚举下发，前端不硬编码中文
	TaskKindLabel string `json:"taskKindLabel"`
	// RuleMissing 实时判定（规则里是否还有这个 key），不落库
	RuleMissing bool `json:"ruleMissing"`
	// CredWarning 同站点其他任务 24h 内出现过 not_login，提示"凭据可能已失效"
	CredWarning bool `json:"credWarning"`
	// AccountFP 账号指纹：只用于判重，绝不下发
	AccountFP string `json:"-"`
	// AccountKey 账号指纹的不可逆短标识（sha256 前 8 位 hex），仅用于前端分组与跳转定位。
	// AccountFP 本身是 json:"-"，绝不下发；这里下发的是它的哈希前缀，反推不回原始凭据。
	AccountKey string `json:"accountKey"`
	// SpecName 规则里 tasks[].name（如「每日签到」），规则已下架时为空，前端回落 taskKindLabel。
	SpecName string `json:"specName"`
	// Source 任务来源：''（历史/手动创建，读方按 builtin 处理）| user_ai（AI 会话确认入库）。
	Source string `json:"source"`
	// Verified 已验证：accept 入库时试跑 success/already 置真；
	// 其余任务在首次定时执行 success/already 后也自动置真（调度器写状态处）。
	Verified bool `json:"verified"`
	// RuleState 兼容保留（'' | 'missing'），运行时判定不依赖它
	RuleState string `json:"-"`
	// Primary 列表行内展示的主数值，取最近一次成功的 primary 字段；无则 nil
	Primary *PrimaryValue `json:"primary,omitempty"`
}

// PrimaryValue 任务列表里那一行"上次结果"旁边的主数值。
type PrimaryValue struct {
	Label  string  `json:"label"`
	Text   string  `json:"text"`
	Unit   string  `json:"unit,omitempty"`
	Num    float64 `json:"num"`
	HasNum bool    `json:"hasNum"`
}

// Run 一次执行记录。
type Run struct {
	ID         int64  `json:"id"`
	TaskID     int64  `json:"taskId"`
	SiteID     string `json:"siteId"`
	SiteName   string `json:"siteName"`
	Trigger    string `json:"trigger"` // schedule | manual
	Status     string `json:"status"`
	Message    string `json:"message"`
	Detail     string `json:"detail,omitempty"`
	StartedAt  int64  `json:"startedAt"`
	DurationMS int64  `json:"durationMs"`
	// Reward 这次执行拿到的奖励文案（空串表示没抽到，前端不显示）。
	// 冗余存一份而不是每次从 run_results 拼：奖励是"这一步的产出"，
	// 与 result[] 的账户数值不是同一类东西，也不该受 60 天明细清理影响。
	Reward string `json:"reward,omitempty"`
}
