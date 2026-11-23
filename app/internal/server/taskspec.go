package server

import (
	"log/slog"
	"strings"

	"renwutong/internal/model"
	"renwutong/internal/sites"
)

// specsFor 返回站点声明的任务（渲染 schema）。
// 实现 TaskProvider 的站点自己报；其余站点由服务端合成一条隐式 default，
// 这样 上一版 的 341 个站点与前端都能按同一套字段工作。
func specsFor(site sites.Site) []model.TaskSpec {
	// nil 站点 = 规则已从规则库消失。这里返回空切片而不是 panic：
	// 编辑弹层仍要能打开（用户得能清理 rule_missing 的残骸），
	// 而调用方都是"拿不到 specs 就降级"的语义，不需要为 nil 单独写分支。
	if site == nil {
		return nil
	}
	if tp, ok := site.(sites.TaskProvider); ok {
		if sp := tp.TaskSpecs(); len(sp) > 0 {
			return sp
		}
	}
	info := site.Info()
	typ := typeFromCapability(info.Capability)
	return []model.TaskSpec{{
		Key: "default",
		// 任务名走统一回落链：summary → 类型中文名 → 「默认任务」。
		// 绝不能填 info.Name —— 那会让列表的「任务」列等于「站点」列，
		// 前端也会把它当账号标签显示出来。
		Name:      sites.TaskDisplayName("", info.Summary, typ),
		Type:      typ,
		TypeLabel: sites.TaskTypeLabel(typ),
		IsDefault: true,
		Result:    []model.ResultSpec{},
	}}
}

// typeFromCapability 只用于合成隐式任务：站点本身没有 tasks[]，
// 只能靠"这个站有没有任务入口"这个粗粒度信号决定徽标。
func typeFromCapability(cap string) string {
	switch cap {
	case sites.CapCheckin:
		return model.TypeCheckin
	case sites.CapKeepalive:
		return model.TypeKeepalive
	default:
		return model.TypeCustom
	}
}

// defaultKeyOf 默认任务的 key。老任务、站点卡片、验证页都走这条。
func defaultKeyOf(site sites.Site) string {
	for _, sp := range specsFor(site) {
		if sp.IsDefault {
			return sp.Key
		}
	}
	if sp := specsFor(site); len(sp) > 0 {
		return sp[0].Key
	}
	return "default"
}

// specOf 在站点的任务列表里找一条，找不到返回 nil。
func specOf(site sites.Site, key string) *model.TaskSpec {
	specs := specsFor(site)
	for i := range specs {
		if specs[i].Key == key {
			return &specs[i]
		}
	}
	return nil
}

// primarySpecOf 取该任务的主数值字段声明（最多一条，加载期已去重）。
func primarySpecOf(site sites.Site, key string) *model.ResultSpec {
	sp := specOf(site, key)
	if sp == nil {
		return nil
	}
	for i := range sp.Result {
		if sp.Result[i].Primary {
			return &sp.Result[i]
		}
	}
	return nil
}

// SyncTaskBindings 处理"站点后来才升级出 tasks[]"的场景（PRD §3.3 行 3、设计 §8.2）：
// 站点 A 在上一版只有站点级 steps，用户建了任务（task_key='default'）；
// 某天规则更新成 tasks:[checkin, reward]，`default` 这个 key 就不存在了。
// 不改绑的话这条任务立刻被判 rule_missing —— 用户什么都没改就静默停跑。
//
// 三个不变量：
//  1. 只改 task_key / task_kind 两列。enabled / window_* / runs_per_day / fields_enc
//     一个字节都不许动（用户设置）。
//  2. 撞唯一索引（同账号同 key 已有另一条）时只 Warn、保留原绑定，绝不删用户数据。
//  3. 幂等：改绑后 key 已能在规格里命中，再调不会写库。
//
// 为什么必须落库、不能只在读取时换算：唯一约束是 (site_id, account_fp, task_key)。
// 库里留着 'default' 而读取时假装它是 'checkin'，用户再为同账号建一条「签到」时
// 查重查不到那行 → 唯一约束直接被绕过，出现两条同类型任务。
//
// 只处理 key=='default'：非 default 的 key 消失是"规则真删了那个任务"，
// 应该老老实实显示「规则已下架」让用户决定，而不是悄悄绑到别的任务上。
//
// 返回 (rebound, refreshed)：rebound 是真正改绑的条数，refreshed 是刷新了
// task_kind 缓存的条数，供调用方打一行日志。
func (s *Server) SyncTaskBindings() (rebound, refreshed int) {
	tasks, err := s.st.ListTasks()
	if err != nil {
		slog.Warn("读取任务失败，跳过任务绑定同步", "err", err)
		return 0, 0
	}
	for _, t := range tasks {
		site, ok := s.reg.Get(t.SiteID)
		if !ok {
			// 站点整条规则消失：沿用现有逻辑（列表显示"规则已下架/站点已下架"），
			// 不在这里处理，否则会与 rule_missing 的语义打架。
			continue
		}
		specs := specsFor(site)
		if len(specs) == 0 {
			continue
		}
		byKey := make(map[string]model.TaskSpec, len(specs))
		for _, sp := range specs {
			byKey[sp.Key] = sp
		}

		key, kind := t.TaskKey, t.TaskKind
		isRebind := false
		if sp, hit := byKey[key]; hit {
			// 命中：最多刷新 type 缓存（站点可能从 custom 被推断成 checkin）
			kind = sp.Type
		} else if key == "default" {
			key = defaultKeyOf(site)
			sp, ok := byKey[key]
			if !ok {
				continue
			}
			kind = sp.Type
			isRebind = true
		} else {
			// 真·下架：交给 rule_missing 显示，用户自己删或等规则回来
			continue
		}
		if key == t.TaskKey && kind == t.TaskKind {
			continue // 幂等：没变化就不写库
		}
		if err := s.st.SetTaskBinding(t.ID, key, kind); err != nil {
			// 极端情况：改绑后撞唯一索引（同账号同 key 两条）。
			// 只告警不阻断 —— 留着让用户自己删一条，绝不自动删用户数据。
			slog.Warn("任务改绑失败，保留原绑定", "task", t.ID, "site", t.SiteID,
				"from", t.TaskKey, "to", key, "err", err)
			continue
		}
		refreshed++
		if isRebind {
			rebound++
			slog.Info("任务已改绑到规则的新默认任务", "task", t.ID, "site", t.SiteID,
				"from", t.TaskKey, "to", key)
		}
	}
	return rebound, refreshed
}

// siteTaskKeys 汇总每个站点"已添加"的 taskKey（去重），
// 供抽屉里把已添加的任务置灰。注意不去重站点本身。
func siteTaskKeys(tasks []*model.Task) map[string][]string {
	out := make(map[string][]string, len(tasks))
	seen := make(map[string]map[string]bool, len(tasks))
	for _, t := range tasks {
		key := strings.TrimSpace(t.TaskKey)
		if key == "" {
			key = "default"
		}
		if seen[t.SiteID] == nil {
			seen[t.SiteID] = map[string]bool{}
		}
		if seen[t.SiteID][key] {
			continue
		}
		seen[t.SiteID][key] = true
		out[t.SiteID] = append(out[t.SiteID], key)
	}
	return out
}
