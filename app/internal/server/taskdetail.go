package server

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/sites"
)

// accountKeyOf 把账号指纹压成 8 位 hex 的短标识下发给前端。
//
// 前端只需要"这两个任务是不是同一个号"这个等价关系，以及"按它分组/跳转定位"，
// 不需要原始指纹。再哈希一次的意义：即使 account_fp 的构造方式将来变了
// （换字段、换 normalize 规则），下发的 key 也不会泄露"用哪几个字段算的"。
//
// 指纹为空时如实返回空串，**不做任何按任务 ID 的回落**，原因有三：
//   - 前端的分组键是 `siteId + '|' + accountKey`，不同站点之间天然不会串组；
//   - 空指纹实际只出现在两类任务上：一是站点本身没有凭据字段（这种站每站
//     只允许一条任务，拆不拆都一样），二是同站点多个账号在库里都是空指纹 ——
//     这时返回空串反而能把它们正确合并成一组，而 `task:<id>` 会拆成多行，
//     正是本次要修的病；
//   - `credentialKeys` 补上 `cookies` 且指纹算法版本号升级后，空指纹在实践中
//     基本消失，回落逻辑只剩下"制造错误的唯一性"这一面。
func accountKeyOf(fp string) string {
	if fp == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(fp))
	return hex.EncodeToString(sum[:])[:8]
}

// badStatuses 与前端 BAD 数组同口径，也用于 stats7d 的失败侧统计。
// rule_missing 刻意不在两侧任何一边：它既不是成功也不是失败。
var badStatuses = map[string]bool{
	model.StatusFailed:         true,
	model.StatusNotLogin:       true,
	model.StatusManual:         true,
	model.StatusCredUnreadable: true,
}

// buildTaskViews 把库里的任务补齐成前端要的样子：站点名、分类、徽标文案、
// 规则是否还在、同站凭据是否可疑、主数值。
//
// 这里是"多任务"落地后唯一需要聚合的地方，handleListTasks 与详情接口共用。
func (s *Server) buildTaskViews(tasks []*model.Task) []*model.Task {
	stats, _ := s.st.TaskStats()
	primaries, _ := s.st.PrimaryResults()
	rewards := s.st.LatestSuccessRewards()

	// 站点级凭据失效信号：同站点任意任务 24 小时内出现过 not_login。
	// 查询期聚合、不写 DB —— 站点级状态一旦落库就要回答"何时清除"，
	// 而清除时机本身观测不到（C8④ 明说"不自动改其状态"）。
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	notLoginAt := map[string]int64{}
	for _, t := range tasks {
		if t.LastStatus == model.StatusNotLogin && t.LastRunAt >= cutoff {
			if v, ok := notLoginAt[t.SiteID]; !ok || t.LastRunAt > v {
				notLoginAt[t.SiteID] = t.LastRunAt
			}
		}
	}

	out := make([]*model.Task, 0, len(tasks))
	for _, t := range tasks {
		tc := *t
		tc.Fields = nil
		// 停用的任务不会被调度，库里残留的 nextRunAt 是停用前算的，早就过期了；
		// 原样下发会让前端显示一个永远不会再触发的"下次执行"。置 0 = 未安排。
		if !tc.Enabled {
			tc.NextRunAt = 0
		}
		// 空也要覆盖：不能因为"这次没抽到奖励"就留着上一次的旧值，
		// 否则海胆这种当天签到失败的站会一直挂着历史余额。
		tc.LastReward = rewards[t.ID]
		mask := map[string]string{}
		for k := range t.FieldsMask {
			mask[k] = t.FieldsMask[k]
		}
		tc.FieldsMask = mask
		if v, ok := stats[t.ID]; ok {
			tc.OkCount, tc.BadCount = v[0], v[1]
		}
		if tc.TaskKey == "" {
			tc.TaskKey = "default"
		}
		// 账号短标识：前端按它把"一个号的 N 条任务"合成一行
		tc.AccountKey = accountKeyOf(tc.AccountFP)
		// 来源缺省 builtin：历史任务/手动创建的都没标，前端不用判空。
		if tc.Source == "" {
			tc.Source = "builtin"
		}

		site, hasSite := s.reg.Get(t.SiteID)
		if hasSite {
			info := site.Info()
			tc.SiteName = info.Name
			tc.Category = info.Category
			for _, f := range site.Fields() {
				tc.FieldsMask[f.Key] = "已保存"
			}
			// 规则里是否还有这个 task key —— 实时算，规则更新后立即生效。
			if tr, isRunner := site.(sites.TaskRunner); isRunner && !tr.HasTask(tc.TaskKey) {
				tc.RuleMissing = true
			}
			// 徽标：优先用规则里声明的 type，规则不在了才回落到 DB 里的缓存
			kind := tc.TaskKind
			if sp := specOf(site, tc.TaskKey); sp != nil {
				kind = sp.Type
				// 结果行要显示「每日签到」这种规则里的任务名，而不是笼统的 type 文案。
				// 规则不在（sp==nil）时保持空串，由前端回落 taskKindLabel —— 不能拿站点名顶替。
				tc.SpecName = sp.Name
				if p := primarySpecOf(site, tc.TaskKey); p != nil {
					if vals, ok := primaries[t.ID]; ok {
						if v, ok := vals[p.Key]; ok {
							tc.Primary = &model.PrimaryValue{
								Label: p.Label, Text: v.Text, Unit: p.Unit,
								Num: v.Num, HasNum: v.HasNum,
							}
						}
					}
				}
			}
			tc.TaskKind = kind
			tc.TaskKindLabel = sites.TaskTypeLabel(kind)
		}
		if !hasSite {
			tc.RuleMissing = true
			tc.TaskKindLabel = sites.TaskTypeLabel(tc.TaskKind)
		}
		if tc.SiteName == "" {
			tc.SiteName = t.SiteID
		}
		// 账号名：只有"用户自己起的"才下发。
		//
		// 库里有不少任务的 name 被写成了站点名或任务名（早期建任务时后端拿站点名
		// 做默认值、另一些是前端把 spec 名当账号名传上来的）。前端把 name 直接当
		// 账号标签显示，于是列表里出现「每日签到」当账号名、「如此玩GM基地论坛」
		// 和站点名重复这种情况。
		//
		// 这里**不改库里的值**（那是用户数据，而且分不清"历史来源"和"用户真这么起名"），
		// 只在读接口上把占位值归一成空串 —— 判定见 accountname.go。
		// 前端已经按空串处理：同站点多账号时回落「账号 2 / 账号 3」，
		// 只有一个账号就干脆不显示。绝不拿任务名兜底。
		tc.Name = normalizeAccountName(tc.Name, site, t.SiteID, tc.SiteName)
		// 同站点的「其他」任务凭据失效 → 这一条大概率也快废了，提前提示。
		if _, ok := notLoginAt[t.SiteID]; ok && t.LastStatus != model.StatusNotLogin {
			tc.CredWarning = true
		}
		out = append(out, &tc)
	}
	return out
}

// handleTaskTypes 下发 7 类任务枚举。前端徽标的文案与配色全部来自这里，
// 前端不维护第二份中文，后端改一个字也不会漂移。
func (s *Server) handleTaskTypes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"types": sites.TaskTypes()})
}

// handleTaskDetail 一次把详情面板要的东西全给出，避免展开一行打 4 个请求。
//
// 三种"空"的语义必须分清：
//   - spec == null：规则里没这条 key（ruleMissing）
//   - latestSuccess == null：从未成功过
//   - 某 key 不在 latestSuccess.results 里：成功了但这次没抽到
func (s *Server) handleTaskDetail(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	task, err := s.st.GetTask(id)
	if err != nil || task == nil {
		fail(w, 404, "任务不存在")
		return
	}
	views := s.buildTaskViews([]*model.Task{task})
	tv := views[0]

	var spec any
	if site, ok := s.reg.Get(task.SiteID); ok {
		if sp := specOf(site, task.TaskKey); sp != nil {
			spec = map[string]any{
				"key": sp.Key, "name": sp.Name, "type": sp.Type, "typeLabel": sp.TypeLabel,
				"description": sp.Description, "ruleVersion": site.Info().Version,
				"result": sp.Result,
			}
		}
	}

	// 最近一次执行（任意状态）——"执行日志"与"原始响应"两个 TAB 用它
	latest := map[string]any(nil)
	runs, _ := s.st.ListRunsByTask(id, 200)
	if len(runs) > 0 {
		r := runs[0]
		latest = map[string]any{
			"id": r.ID, "status": r.Status, "statusText": model.StatusLabels[r.Status],
			"message": softenOldWording(r.Message), "trigger": r.Trigger,
			"startedAt": r.StartedAt, "durationMs": r.DurationMS, "detail": r.Detail,
			// 这次拿到什么（空串 = 没抽到）
			"reward": r.Reward,
		}
	}

	latestSuccess := map[string]any(nil)
	successRunID, successAt, vals, _ := s.st.LatestSuccessResults(id)
	if successRunID > 0 {
		latestSuccess = map[string]any{
			"runId": successRunID, "startedAt": successAt, "results": vals,
		}
		// 顺带把这次拿到的奖励带上：面板顶部的「本次结果」要显示"得了什么"，
		// LatestSuccessResults 只回账户数值，奖励在 runs 里。
		for _, r := range runs {
			if r.ID == successRunID && r.Reward != "" {
				latestSuccess["reward"] = r.Reward
				break
			}
		}
	}
	prevSuccess := map[string]any(nil)
	prevRunID, prevAt, prevVals, _ := s.st.PrevSuccessResults(id, successRunID)
	if prevRunID > 0 {
		prevSuccess = map[string]any{
			"runId": prevRunID, "startedAt": prevAt, "results": prevVals,
		}
	}

	// 近 7 天稳定性。ok/bad 口径与列表的"结果"列一致。
	since := time.Now().AddDate(0, 0, -7).Unix()
	ok, bad := 0, 0
	for _, r := range runs {
		if r.StartedAt < since {
			continue
		}
		switch {
		case r.Status == model.StatusSuccess || r.Status == model.StatusAlready:
			ok++
		case badStatuses[r.Status]:
			bad++
		}
	}
	rate := 0.0
	if ok+bad > 0 {
		rate = float64(ok) / float64(ok+bad)
	}

	// 执行日志默认给 20 条，"加载更多"由前端复用 /api/tasks/{id}/runs
	logs := runs
	if len(logs) > 20 {
		logs = logs[:20]
	}

	writeJSON(w, 200, map[string]any{
		"task":          tv,
		"spec":          spec,
		"latestRun":     latest,
		"latestSuccess": latestSuccess,
		"prevSuccess":   prevSuccess,
		"runs":          s.decorateRuns(logs),
		"stats7d":       map[string]any{"ok": ok, "bad": bad, "rate": rate},
	})
}
