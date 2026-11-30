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
	var (
		res model.RunResult
		err error
	)
	if tr, ok := s.(TaskRunner); ok && taskKey != "" {
		res, err = tr.RunTask(ctx, taskKey, p)
	} else {
		res, err = s.Run(ctx, p)
	}
	// **边界收口**：所有"需要人工处理"的结果统一打上 reason。
	//
	// 为什么放在这里而不是各个实现里：StatusManual 的生产者有十几处
	// （规则关键词 / 验证码 / Cloudflare / Nexus 的 API 未确认……），逐个加字段必然会漏；
	// 而漏掉的那一处会落到 defaultRunPolicy（计失败），让"必须人点一下"的站
	// 三天后被自动停用 —— 线上已经真实发生过（failDays 在涨、任务被停）。
	//
	// 语义：manual_required = 该叫人，但任务本身没做错；既不是环境问题（装东西没用），
	// 也不是脚本写错（改脚本没用）。处置由 model.PolicyOf 给出：不重试、不计失败、推送。
	if res.Status == model.StatusManual && res.Reason == "" {
		res.Reason = ReasonManualRequired
	}
	return res, err
}

// ReasonManualRequired 是"需要人工处理"的统一 reason（见 RunTask 里的边界收口）。
const ReasonManualRequired = "manual_required"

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
	case model.CatAirport:
		return "机场"
	default:
		return "其他"
	}
}
