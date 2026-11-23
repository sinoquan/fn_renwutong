package sites

import (
	"context"
	"sort"
	"sync"

	"renwutong/internal/model"
)

// Site 所有站点实现必须满足同一接口：Go 内核与声明式规则共用。
// Warmer 是"模拟登录"用的预热步骤：像真人一样先打开站点首页建立会话，
// 再去执行真正的任务请求。不实现该接口的站点会跳过预热。
type Warmer interface {
	Warmup(ctx context.Context) error
}

type Site interface {
	Info() model.SiteInfo
	Fields() []model.FormField
	Run(ctx context.Context, p map[string]string) (model.RunResult, error)
}

// TaskRunner 是"一个站点多种任务"的实现。不实现它，
// 调度器就退回 Site.Run，行为与 上一版 完全一致。
//
// 刻意不改 Site 本体：Site 被 4 个实现共用（RuleSite / NexusSite / APISite /
// DemoCommunity），改签名要动全部实现 + 调度器 + verify，收益却只是省一次断言。
type TaskRunner interface {
	RunTask(ctx context.Context, taskKey string, p map[string]string) (model.RunResult, error)
	HasTask(taskKey string) bool
}

// TaskProvider 让服务端知道这个站点声明了哪些任务。
// 不实现它的站点由服务端合成一条隐式 default 任务。
type TaskProvider interface {
	TaskSpecs() []model.TaskSpec
}

// RunTask 是调度器唯一该调的入口：站点支持多任务且给了 taskKey 就走分派，
// 否则退回单任务 Run。整个工程只有这一处判断。
func RunTask(ctx context.Context, s Site, taskKey string, p map[string]string) (model.RunResult, error) {
	if tr, ok := s.(TaskRunner); ok && taskKey != "" {
		return tr.RunTask(ctx, taskKey, p)
	}
	return s.Run(ctx, p)
}

type Registry struct {
	mu    sync.RWMutex
	sites map[string]Site
}

func NewRegistry() *Registry {
	return &Registry{sites: map[string]Site{}}
}

func (r *Registry) Register(s Site) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sites[s.Info().ID] = s
}

// Unregister 移除一个站点实现。规则在线更新后，被删除的规则要跟着下线，
// 否则注册表里会残留一个已经不存在于规则库的站点。
func (r *Registry) Unregister(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sites, id)
}

func (r *Registry) Get(id string) (Site, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.sites[id]
	return s, ok
}

func (r *Registry) All() []Site {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Site, 0, len(r.sites))
	for _, s := range r.sites {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Info().UpdatedAt.Equal(out[j].Info().UpdatedAt) {
			return out[i].Info().Name < out[j].Info().Name
		}
		return out[i].Info().UpdatedAt.After(out[j].Info().UpdatedAt)
	})
	return out
}

// CategoryLabel 分类标签由后端下发，前端不维护枚举。
func CategoryLabel(c model.Category) string {
	switch c {
	case model.CatPT:
		return "PT"
	case model.CatCommunity:
		return "社区"
	case "forum":
		return "论坛"
	case "media":
		return "影视"
	case "cloud":
		return "云盘"
	case "game":
		return "游戏"
	case model.CatAI:
		return "AI"
	case "tool":
		return "工具"
	default:
		return "其他"
	}
}
