package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"renwutong/internal/ai"
	"renwutong/internal/netx"
)

// exploreTimeout 是单次探索的总时长上限。三次 LLM 调用（120s/次）+ 探测 + 试跑，
// 正常几分钟内结束；15 分钟还没完就视为失败。
const exploreTimeout = 15 * time.Minute

// Service 管理后台探索任务。
//
// 并发约束：同时只允许 1 个探索任务在跑（LLM 调用贵、且 AI 成功率不保证，
// 并发多个只会互相拖慢），后来的发起方拿到 ErrBusy（server 层映射 409）。
// 状态全部落盘到 <dataDir>/agent_runs/<id>/state.json；进程重启后
// 还挂着 running 的一律改判 failed —— goroutine 已经不在了，继续显示"运行中"就是造假。
type Service struct {
	mu        sync.Mutex
	runs      map[string]*Run
	runningID string
	// chats 是对话式会话（P0.1）。与 runs 并存：explore 接口保留，前端切到
	// chat 后自然退役。单并发闸门是 chatRunningID（与 runningID 互不干扰）。
	chats         map[string]*ChatSession
	chatRunningID string
	dir           string // agent_runs 目录
	chatsDir      string // agent_chats 目录（每会话一个 <id>.json）
	prov          SettingsProvider
	factory       ClientFactory
	nc            *netx.Client
	now           func() time.Time
}

// NewService 构造服务并恢复历史任务。
func NewService(dataDir string, prov SettingsProvider, nc *netx.Client) *Service {
	s := &Service{
		runs:     map[string]*Run{},
		chats:    map[string]*ChatSession{},
		dir:      filepath.Join(dataDir, "agent_runs"),
		chatsDir: filepath.Join(dataDir, "agent_chats"),
		prov:     prov,
		nc:       nc,
		now:      time.Now,
	}
	s.factory = func(a AISettings) ai.Client {
		return ai.NewOpenAICompat(a.BaseURL, a.APIKey, a.Model)
	}
	s.recoverRuns()
	s.recoverChats()
	return s
}

// SetClientFactory 覆盖 LLM 客户端构造（测试注入假实现）。
func (s *Service) SetClientFactory(f ClientFactory) { s.factory = f }

// Start 发起一次探索，返回任务 ID。
// 刻意忽略调用方的 ctx：这是后台任务，HTTP 请求结束后还要继续跑；
// 总时长由 exploreTimeout 兜底。
func (s *Service) Start(_ context.Context, req StartRequest) (string, error) {
	u := strings.TrimSpace(req.URL)
	if u == "" {
		return "", fmt.Errorf("请提供站点地址")
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return "", fmt.Errorf("站点地址必须是 http/https")
	}
	set, err := s.prov.AISettings()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(set.BaseURL) == "" || strings.TrimSpace(set.APIKey) == "" ||
		strings.TrimSpace(set.Model) == "" {
		return "", ErrNoSettings
	}

	s.mu.Lock()
	if s.runningID != "" {
		s.mu.Unlock()
		return "", ErrBusy
	}
	now := s.now()
	run := &Run{
		ID:          newRunID(now),
		URL:         u,
		Note:        strings.TrimSpace(req.Note),
		Status:      StatusRunning,
		Credentials: req.Credentials,
		Steps:       []Step{},
		CreatedAt:   now.Unix(),
		UpdatedAt:   now.Unix(),
	}
	s.runs[run.ID] = run
	s.runningID = run.ID
	s.persistLocked(run)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), exploreTimeout)
	go func() {
		defer cancel()
		s.explore(ctx, run, set)
	}()
	return run.ID, nil
}

// Get 读取一次探索任务的快照（深拷贝，避免 handler 序列化时与探索 goroutine 竞争）。
func (s *Service) Get(id string) (*Run, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[id]
	if !ok {
		return nil, false
	}
	return r.clone(), true
}

// RunningID 返回当前运行中任务的 ID；没有在跑的返回空串。
// 409 响应体带它，前端据此渲染「查看进行中的任务」入口。
// 注意：任务刚结束的瞬间查可能拿到空串，调用方要容忍（前端本就有空值兜底）。
func (s *Service) RunningID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runningID
}

// Accept 是「确认草稿入库」的入口。P0 未开放：草稿先交给用户人工确认，
// 入库通道在后续版本提供。
func (s *Service) Accept(id string) error {
	if _, ok := s.Get(id); !ok {
		return ErrNotFound
	}
	return ErrAcceptNotSupported
}

// clone 深拷贝运行状态。Credentials 不带出去。
func (r *Run) clone() *Run {
	c := *r
	c.Steps = append([]Step(nil), r.Steps...)
	if c.Steps == nil {
		c.Steps = []Step{}
	}
	c.Credentials = nil
	if r.Draft != nil {
		d := *r.Draft
		d.Lint = append([]LintItem(nil), r.Draft.Lint...)
		if d.Lint == nil {
			d.Lint = []LintItem{}
		}
		c.Draft = &d
	}
	return &c
}

// runDir 任务的数据目录。
func (s *Service) runDir(id string) string { return filepath.Join(s.dir, id) }

// beginStep 追加一条 running 步骤并落盘。explore 在单 goroutine 里顺序调用。
func (s *Service) beginStep(run *Run, name, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run.Steps = append(run.Steps, Step{Name: name, Status: StepRunning, Detail: detail, At: s.now().Unix()})
	s.persistLocked(run)
}

// endStep 把最后一条 running 步骤收尾。
func (s *Service) endStep(run *Run, status, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endStepLocked(run, status, detail)
	s.persistLocked(run)
}

// endStepLocked 收尾最后一条 running 步骤。调用方必须已持有 s.mu。
func (s *Service) endStepLocked(run *Run, status, detail string) {
	for i := len(run.Steps) - 1; i >= 0; i-- {
		if run.Steps[i].Status == StepRunning {
			run.Steps[i].Status = status
			if detail != "" {
				run.Steps[i].Detail = detail
			}
			run.Steps[i].At = s.now().Unix()
			return
		}
	}
}

// failRun 如实结束一次失败的任务。
func (s *Service) failRun(run *Run, stepDetail, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endStepLocked(run, StepFailed, stepDetail)
	run.Status = StatusFailed
	run.Error = errMsg
	if s.runningID == run.ID {
		s.runningID = ""
	}
	s.persistLocked(run)
}

// finishRun 结束一次成功产出草稿的任务。
func (s *Service) finishRun(run *Run, draft *Draft) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endStepLocked(run, StepDone, "草稿与试跑结果已落盘")
	run.Draft = draft
	run.Status = StatusDone
	if s.runningID == run.ID {
		s.runningID = ""
	}
	s.persistLocked(run)
}

// persistLocked 把状态落盘。调用方必须已持有 s.mu。
// Credentials 字段带 json:"-"，密文都不会出现在这里。
func (s *Service) persistLocked(run *Run) {
	run.UpdatedAt = s.now().Unix()
	d := s.runDir(run.ID)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return
	}
	b, err := json.MarshalIndent(run, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(d, "state.json"), b, 0o600)
}

// recoverRuns 启动时恢复历史任务：还挂着 running 的一律改判 failed。
func (s *Service) recoverRuns() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dir, e.Name(), "state.json"))
		if err != nil {
			continue
		}
		var r Run
		if err := json.Unmarshal(b, &r); err != nil || r.ID == "" {
			continue
		}
		if r.Status == StatusRunning {
			r.Status = StatusFailed
			r.Error = "进程重启，探索任务中断"
			for i := range r.Steps {
				if r.Steps[i].Status == StepRunning {
					r.Steps[i].Status = StepFailed
					r.Steps[i].Detail = "进程重启，步骤中断"
				}
			}
		}
		if r.Steps == nil {
			r.Steps = []Step{}
		}
		s.runs[r.ID] = &r
		s.persistLocked(&r)
	}
}

// newRunID 时间前缀 + 随机后缀，看目录名就能对上发起时间。
func newRunID(t time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return t.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}
