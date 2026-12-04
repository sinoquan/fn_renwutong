// Package agent 实现「AI 帮用户探索站点并生成规则草稿」的后台流程：
// 访问站点 → 分析页面 → 探测接口 → 生成规则草稿 → 验证草稿 → 产出报告。
// 每一步都把进度写进内存态并落盘；AI 成功率不会 100%，失败时如实报错，
// 绝不把「没验证过」包装成「成功」。
package agent

import (
	"errors"

	"renwutong/internal/ai"
)

// 探索任务状态（API 契约字段值，逐字一致）。
const (
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
)

// 步骤状态。
const (
	StepRunning = "running"
	StepDone    = "done"
	StepFailed  = "failed"
	StepSkipped = "skipped"
)

// 六个固定步骤名（前端按名字渲染进度条）。
const (
	StepVisit   = "访问站点"
	StepAnalyze = "分析页面"
	StepProbe   = "探测接口"
	StepDraft   = "生成规则草稿"
	StepVerify  = "验证草稿"
	StepReport  = "产出报告"
)

// Step 是一步进度事件。
type Step struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	At     int64  `json:"at"`
}

// LintItem 是一条草稿检查结果。
type LintItem struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// Trial 是草稿真带凭据试跑的结论。status 取 model.RunResult 的状态值
// （success/already/not_login/manual/failed），failed 如实写，绝不改判。
type Trial struct {
	Status      string `json:"status"`
	CheckResult string `json:"checkResult"`
	Detail      string `json:"detail,omitempty"`
}

// Draft 是规则草稿与验证结论。
type Draft struct {
	YAML  string     `json:"yaml"`
	Lint  []LintItem `json:"lint"`
	Trial Trial      `json:"trial"`
}

// Run 是一次探索任务的完整状态。
// Credentials 只存在于内存（json:"-"），绝不落盘、绝不下发、绝不进日志。
type Run struct {
	ID          string            `json:"id"`
	URL         string            `json:"url"`
	Note        string            `json:"note,omitempty"`
	Status      string            `json:"status"`
	Error       string            `json:"error,omitempty"`
	Steps       []Step            `json:"steps"`
	Draft       *Draft            `json:"draft,omitempty"`
	Credentials map[string]string `json:"-"`
	CreatedAt   int64             `json:"createdAt"`
	UpdatedAt   int64             `json:"updatedAt"`
}

// StartRequest 是 POST /api/agent/explore 的入参。
type StartRequest struct {
	URL         string            `json:"url"`
	Credentials map[string]string `json:"credentials"`
	Note        string            `json:"note"`
}

// AISettings 是用户自填的 OpenAI 兼容接入配置。
type AISettings struct {
	BaseURL string
	APIKey  string
	Model   string
}

// SettingsProvider 由 server 层实现：设置表（明文 baseUrl/model）+ keyring（解密 apiKey）。
type SettingsProvider interface {
	AISettings() (AISettings, error)
}

// ClientFactory 用设置构造 LLM 客户端。测试注入假实现。
type ClientFactory func(s AISettings) ai.Client

// Service 级错误。server 层按错误类型映射 HTTP 状态码：
// ErrBusy / ErrChatBusy → 409，ErrNoSettings / 其他 → 400，ErrNotFound → 404，
// ErrAcceptNotSupported → 501（explore 的 accept 仍是占位）。
var (
	ErrBusy               = errors.New("已有探索任务在运行，请等待完成后再发起")
	ErrChatBusy           = errors.New("已有会话在处理中，请等待当前会话结束后再操作")
	ErrNoSettings         = errors.New("AI 未配置：请先在设置里填写 Base URL、API Key 与模型名")
	ErrNotFound           = errors.New("探索任务不存在")
	ErrAcceptNotSupported = errors.New("草稿确认入库将在后续版本提供：请先复制 YAML 自行验证")
)
