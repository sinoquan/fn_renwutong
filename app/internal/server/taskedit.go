package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/scheduler"
	"renwutong/internal/sites"
)

// handleTaskEdit 一次把「编辑弹层」要的全部数据给出，避免前端串行打 3-4 个请求。
//
// 与 /api/tasks/{id}/detail 的分工：
//   - /detail  回答"这条任务这次到底跑成什么样"（runs / results / 主数值）
//   - /edit    回答"这个账号现在绑了哪几件事、还能加哪几件、凭据要填哪些字段"
//
// 规则已下架（站点从规则库消失）时仍返回 200：用户还要能改名、改时段、删任务，
// 只是 specs 为空、site 用 siteId 兜底名字。
func (s *Server) handleTaskEdit(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	task, err := s.st.GetTask(id)
	if err != nil {
		fail(w, 500, "读取任务失败："+err.Error())
		return
	}
	if task == nil {
		fail(w, 404, "任务不存在")
		return
	}

	// 与列表同一口径：站点名、分类、徽标、specName、okCount/badCount 全在 buildTaskViews 里
	tv := s.buildTaskViews([]*model.Task{task})[0]
	tv.LastMessage = softenOldWording(tv.LastMessage)

	siteView := map[string]any{
		"id": task.SiteID, "name": task.SiteID, "url": "",
		"icon": "", "category": "", "categoryText": "",
	}
	specs := []model.TaskSpec{}
	fields := []model.FormField{}
	site, hasSite := s.reg.Get(task.SiteID)
	if hasSite {
		info := site.Info()
		siteView["name"] = info.Name
		siteView["url"] = info.URL
		siteView["icon"] = info.Icon
		siteView["category"] = string(info.Category)
		siteView["categoryText"] = sites.CategoryLabel(info.Category)
		fields = site.Fields()
		specs = specsFor(site)
		if fields == nil {
			fields = []model.FormField{}
		}
		if specs == nil {
			specs = []model.TaskSpec{}
		}
	}

	// 同账号任务：siteId 相同 + account_fp 相同。
	// 这里比的是**库里存的原始指纹**，不是下发的 accountKey —— 前者是等价的真实身份，
	// 后者只是给人看的短哈希。条数只有几十，内存过滤足够，不为它加 SQL。
	all, err := s.st.ListTasks()
	if err != nil {
		fail(w, 500, "读取任务失败："+err.Error())
		return
	}
	fp := task.AccountFP
	if fp == "" {
		fp = s.taskFingerprint(task)
	}
	group, _ := s.accountGroup(task, all, fp)

	accTasks := make([]map[string]any, 0, len(group))
	rawName := ""
	for _, t := range group {
		if rawName == "" {
			rawName = strings.TrimSpace(t.Name)
		}
		accTasks = append(accTasks, map[string]any{
			"id":       t.ID,
			"taskKey":  t.TaskKey,
			"taskName": bindingName(site, hasSite, t),
			"enabled":  t.Enabled,
		})
	}
	// 账号名：只显示用户自己起的。等于站点名/站点摘要/任一任务名的都算占位值，
	// 归空让前端按"未命名"处理 —— 拿站点名或任务名当账号名是最糟的显示。
	accName := normalizeAccountName(rawName, site, task.SiteID,
		siteDisplayName(site, hasSite, task.SiteID))

	writeJSON(w, 200, map[string]any{
		"task":   tv,
		"site":   siteView,
		"fields": fields,
		"specs":  specs,
		"account": map[string]any{
			"key":   accountKeyOf(task.AccountFP),
			"name":  accName,
			"tasks": accTasks,
		},
	})
}

// bindingName 取"这条任务叫什么"：规则里的 tasks[].name 优先，
// 规则不在时回落到 type 的中文标签，最后才是 key。绝不回落到站点名 ——
// 网点名会让"站点名 / 任务名"两栏显示同一串字。
func bindingName(site sites.Site, hasSite bool, t *model.Task) string {
	if hasSite {
		if sp := specOf(site, t.TaskKey); sp != nil && sp.Name != "" {
			return sp.Name
		}
	}
	if label := sites.TaskTypeLabel(t.TaskKind); label != "" {
		return label
	}
	return t.TaskKey
}

// taskFingerprint 解密一条任务的凭据并算账号指纹。
// 解不开的字段跳过（与启动时的回填口径一致）；一个都解不开时返回空串。
//
// 注意：这里"跳过"只用于**只读展示**（/edit 的账号分组）。
// 真要落库（task-bindings）时必须严格：任一字段解不开就 409，
// 否则用残缺凭据算出的空/错指纹会让唯一索引失效、同一账号重复建任务。
//
// 走 siteFingerprint（按规则声明的字段收窄）而不是裸 AccountFingerprint：
// 否则库里残留的旧字段密文会让这里算出与写路径不同的指纹，展示出来的
// "这个账号绑了哪几件事"就会和实际不符。
func (s *Server) taskFingerprint(t *model.Task) string {
	plain := make(map[string]string, len(t.Fields))
	for k, v := range t.Fields {
		if p, err := s.key.Decrypt(t.ID, k, v); err == nil {
			plain[k] = p
		}
	}
	// 规则已下架时 site 为 nil，siteFingerprint 会退回裸 AccountFingerprint
	site, _ := s.reg.Get(t.SiteID)
	return siteFingerprint(site, plain)
}

// accountGroup 取出"与 task 属于同一个账号"的全部任务，顺序沿用 all（created_at 倒序），
// 保证同一份数据每次调用结果顺序一致。
//
// 正常情况下比 account_fp 就够了。但指纹可能为空（早期导入，或当初凭据不可解），
// 这时**绝不能**把"指纹都为空"当成同一个号 —— 同站点可能恰好有两个这样的账号，
// 拿这个集合去 remove 就会删掉别人的任务。指纹为空时退化为逐个解密比对：
// 只有算出来的指纹与 task 完全相同（且非空）才并入，否则只认 task 自己。
//
// 第二个返回值是需要补写指纹的任务 ID（只出现在"指纹为空但这次算得出来"的情况）：
// 不补的话，新增的任务（有指纹）和这些老任务（空指纹）会被前端当成两个账号。
func (s *Server) accountGroup(task *model.Task, all []*model.Task, fp string) ([]*model.Task, []int64) {
	out := make([]*model.Task, 0, 3)
	needFP := make([]int64, 0, 2)
	if fp == "" {
		return append(out, task), needFP
	}
	sameFP := task.AccountFP != ""
	haveSelf := false
	for _, t := range all {
		switch {
		case t.ID == task.ID:
			haveSelf = true
			out = append(out, t)
			if !sameFP {
				needFP = append(needFP, t.ID)
			}
		case t.SiteID != task.SiteID:
			continue
		case sameFP:
			if t.AccountFP == task.AccountFP {
				out = append(out, t)
			}
		default:
			if t.AccountFP != "" || s.taskFingerprint(t) != fp {
				continue
			}
			out = append(out, t)
			needFP = append(needFP, t.ID)
		}
	}
	if !haveSelf {
		out = append(out, task)
	}
	return out, needFP
}

// taskBindingUpdate 是 task-bindings 里 add/update 的一项。
//
// 刻意不复用 taskPick：taskPick 是建任务路径（task-taskPick）的对外契约，
// 给它加字段会牵动老前端。这里多一个逐条 simulateLogin，只服务编辑弹层。
// 三个规则字段可省略：add 省略按任务类型默认值，update 省略保留原值。
type taskBindingUpdate struct {
	Key           string `json:"key"`
	WindowStart   string `json:"windowStart"`
	WindowEnd     string `json:"windowEnd"`
	RunsPerDay    int    `json:"runsPerDay"`
	SimulateLogin *bool  `json:"simulateLogin"` // nil = 不改（add 时表示继承被编辑任务）
}

// taskKindOf 取这条任务的类型：规则里声明的优先（规则热更新后以规则为准），
// 规则不在了才回落到库里缓存的 task_kind。用于判断"模拟登录开关是否生效"。
func taskKindOf(site sites.Site, key, cached string) string {
	if sp := specOf(site, key); sp != nil {
		return sp.Type
	}
	return cached
}

// handleTaskBindings 提交「编辑弹层」里勾选/取消任务的差异。
//
// 语义（对应 PRD §4.2 / §7 B4）：
//   - add：新增任务复用被编辑任务的凭据，用户不用再填一次 Cookie；新任务必须
//     重新加密（AAD 绑 taskId，密文不能直接拷）。已绑定的 key 幂等跳过。
//   - remove：删掉该账号该 key 的那条任务；未绑定的 key 静默忽略。
//   - update：只改已绑定任务的时段/次数/逐条模拟登录；未绑定的 key 静默忽略。
//   - 删完为空 → 400：不能用"取消勾选"绕过删除确认。
//   - 默认任务（isDefault）**不做**"不可取消勾选"的限制：站点默认任务恰好是签到、
//     而用户只想留模拟登录的场景必须能成立。
//
// 校验全部先做完再动库，落库走单事务，中途失败整体回滚。
func (s *Server) handleTaskBindings(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var req struct {
		Add    []taskBindingUpdate `json:"add"`
		Remove []string            `json:"remove"`
		Update []taskBindingUpdate `json:"update"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	task, err := s.st.GetTask(id)
	if err != nil {
		fail(w, 500, "读取任务失败："+err.Error())
		return
	}
	if task == nil {
		fail(w, 404, "任务不存在")
		return
	}
	// 站点规则可能已经下架（站点从规则库消失）。这时降级的是"读规则的能力"，
	// 不是"操作已有数据的能力"：没有 specs 就判不了 key 合法性、也判不了任务类型，
	// 所以只拒绝 add / update；remove 必须放行 —— 否则那条 rule_missing 的任务
	// 在页面上永远删不掉，只能走"删整个账号"，对单任务账号等于没有出口。
	site, hasSite := s.reg.Get(task.SiteID)
	if !hasSite && (len(req.Add) > 0 || len(req.Update) > 0) {
		fail(w, 400, "站点规则已下架，只能取消任务，不能再添加")
		return
	}
	// site 为 nil 时下游有三处会踩空：specsFor(site) / site.Info() / taskKindOf(site,…)，
	// 它们内部都直接调 site.Info() 或遍历规则。放开上面的早返回后必须绕开，
	// 否则 panic 会崩掉整个请求（本函数没有 recover）。
	byKey := make(map[string]model.TaskSpec)
	if hasSite {
		for _, sp := range specsFor(site) {
			byKey[sp.Key] = sp
		}
	}

	// 被编辑任务的明文凭据：新增的每条任务都要用它重新加密一遍。
	//
	// 任一字段解不开就整单拒绝（409），**不能**跳过坏字段继续建：那样算出的指纹
	// 是残缺甚至空的，而唯一索引是 (site_id, account_fp, task_key)，
	// 空指纹拦不住 → 同一账号能重复建任务。这条比"少建一条"重要得多。
	plain := make(map[string]string, len(task.Fields))
	for k, v := range task.Fields {
		p, derr := s.key.Decrypt(task.ID, k, v)
		if derr != nil {
			slog.Warn("编辑任务时凭据无法解开", "task", task.ID, "field", k, "err", derr)
			fail(w, 409, "该账号的凭据无法解开，请先在编辑里重新填写 Cookie")
			return
		}
		plain[k] = p
	}

	// 账号身份：优先用库里已算好的指纹；为空（早期导入/当初凭据不可解）才现算。
	// 现算出的值会同时写进新增任务，保证它们和这条老任务归到同一个账号。
	fp := task.AccountFP
	if fp == "" {
		fp = siteFingerprint(site, plain)
	}

	all, err := s.st.ListTasks()
	if err != nil {
		fail(w, 500, "读取任务失败："+err.Error())
		return
	}
	// 同账号现有任务（指纹为空时的安全退化逻辑见 accountGroup）。
	//
	// 用切片装而不是单值：唯一索引没建上时，历史重复行会并存（同 site + 同 fp + 同 key），
	// 而新 UI 把它们合并进同一个账号组。取消勾选必须把这个 key 下的行**全部**删掉，
	// 否则用户取消勾选后一刷新那行还在，会认为删除失败。
	group, needFP := s.accountGroup(task, all, fp)
	bound := make(map[string][]*model.Task, len(group))
	for _, t := range group {
		bound[t.TaskKey] = append(bound[t.TaskKey], t)
	}

	// 新增任务继承"账号名"：只继承用户自己起的名字；占位值（站点名/任务名）
	// 归空，让新任务同样显示成"未命名"。绝不把站点名或任务名写成账号名。
	accName := normalizeAccountName(task.Name, site, task.SiteID,
		siteDisplayName(site, hasSite, task.SiteID))

	// ---------- 校验：一次判完，一行数据都还没动 ----------
	nowT := time.Now()
	// requestedAdd 记录"请求里点名要有的 key"（含已经绑定的）。
	// 它同时承担两件事：算「至少保留一条」时的最终集合，以及 remove 的同 key 去重
	// —— 同一个 key 既写进 remove 又写进 add 时以 add 为准（add 优先），
	// 否则"取消勾选又勾回来"会把这条任务删掉，账号直接空掉。
	requestedAdd := make(map[string]bool, len(req.Add))
	seenAdd := make(map[string]bool, len(req.Add))
	addPlans := make([]createPlan, 0, len(req.Add))
	for _, a := range req.Add {
		k := strings.TrimSpace(a.Key)
		if k == "" || seenAdd[k] {
			continue
		}
		sp, exists := byKey[k]
		if !exists {
			fail(w, 400, "该站点没有「"+k+"」这个任务")
			return
		}
		seenAdd[k] = true
		requestedAdd[k] = true
		if len(bound[k]) > 0 {
			// 幂等：前端重复提交/两端并发都当成功，不计入 added
			continue
		}
		ws, we := strings.TrimSpace(a.WindowStart), strings.TrimSpace(a.WindowEnd)
		if ws == "" || we == "" {
			def := sites.TaskTypeDefaultWindow(sp.Type)
			ws, we = def[0], def[1]
		}
		runs := a.RunsPerDay
		if runs <= 0 {
			runs = sites.TaskTypeDefaultRuns(sp.Type)
		}
		next, day := scheduler.NextRunAt(ws, we, nowT, runs, 0)
		// 逐条模拟登录：nil = 继承被编辑任务的值。
		// 类型过滤与建任务路径同一口径（server.go handleCreateTask）：
		// login / keepalive 上出现 simulateLogin 一律静默忽略，不报错 ——
		// 前端本来就该把开关藏起来，这里只是不让脏数据落库。
		sim := task.SimulateLogin
		if a.SimulateLogin != nil {
			sim = *a.SimulateLogin
		}
		sim = sim && sp.Type != model.TypeLogin && sp.Type != model.TypeKeepalive
		addPlans = append(addPlans, createPlan{
			Key: sp.Key, Name: accName, Kind: sp.Type,
			WindowStart: ws, WindowEnd: we, RunsPerDay: runs,
			NextAt: next, Day: day, Sim: sim,
		})
	}

	seenRemove := make(map[string]bool, len(req.Remove))
	removeIDs := make([]int64, 0, len(req.Remove))
	for _, raw := range req.Remove {
		k := strings.TrimSpace(raw)
		if k == "" || seenRemove[k] || requestedAdd[k] {
			continue
		}
		seenRemove[k] = true
		// 取消勾选 = 这个 key 全部删掉（勾选本来就是 key 级的）。
		// 重复行并存时只删一条会让用户以为删除失败，所以这里按切片全量取。
		for _, t := range bound[k] {
			removeIDs = append(removeIDs, t.ID)
		}
	}

	type updPlan struct {
		id     int64
		name   string
		runs   int
		sim    bool
		ws, we string
		nextAt int64
		day    string
	}
	updates := make([]updPlan, 0, len(req.Update))
	for _, u := range req.Update {
		k := strings.TrimSpace(u.Key)
		if k == "" {
			continue
		}
		list := bound[k]
		if len(list) == 0 {
			continue // 没绑定的 key 改规则没意义，忽略
		}
		// 重复行并存时逐条都改：update 是按 key 提交的，不能只改第一条，
		// 否则两条同 key 任务的时段会不一致。
		for _, t := range list {
			name, runs, sim := t.Name, t.RunsPerDay, t.SimulateLogin
			ws, we := t.WindowStart, t.WindowEnd
			if u.RunsPerDay > 0 {
				runs = u.RunsPerDay
			}
			if v := strings.TrimSpace(u.WindowStart); v != "" {
				ws = v
			}
			if v := strings.TrimSpace(u.WindowEnd); v != "" {
				we = v
			}
			// 逐条模拟登录：只在任务类型 ∉ {login, keepalive} 时生效，
			// 与建任务路径 server.go 里的口径一致。放在这两类任务上按"忽略"处理，
			// 不报错 —— 前端本来就该把开关藏起来，这里只是不让脏数据落库。
			if u.SimulateLogin != nil {
				kind := taskKindOf(site, k, t.TaskKind)
				if kind != model.TypeLogin && kind != model.TypeKeepalive {
					sim = *u.SimulateLogin
				}
			}
			next, day := scheduler.NextRunAt(ws, we, nowT, runs, 0)
			updates = append(updates, updPlan{id: t.ID, name: name, runs: runs, sim: sim,
				ws: ws, we: we, nextAt: next, day: day})
		}
	}

	// 至少保留一条任务。口径 = 现有 key - remove + add。
	// add 里的 key 即使已经绑定（幂等跳过）也算"最终还在"，所以用 requestedAdd 而不是 addPlans；
	// remove 里与 add 重名的 key 上面已按"add 优先"过滤掉，不会同时出现在两边。
	remain := make(map[string]bool, len(bound)+len(requestedAdd))
	for k := range bound {
		remain[k] = true
	}
	for k := range seenRemove {
		delete(remain, k)
	}
	for k := range requestedAdd {
		remain[k] = true
	}
	if len(remain) == 0 {
		fail(w, 400, "至少要保留一条任务；要停掉这个账号请用启停开关，要删除请用删除账号")
		return
	}

	// ---------- 落库：单事务，中途失败整体回滚 ----------
	// 指纹为空但这次算得出来的任务，先补写指纹：否则新任务（有 fp）和它（空 fp）
	// 会被前端当成两个账号。这是派生值不是用户数据，放在事务外写出错也不影响一致性。
	for _, tid := range needFP {
		if err := s.st.SetTaskAccountFP(tid, fp); err != nil {
			fail(w, 500, "更新账号指纹失败："+err.Error())
			return
		}
	}

	err = s.st.WithTx(func(tx *sql.Tx) error {
		for _, tid := range removeIDs {
			if err := s.st.DeleteTaskTx(tx, tid); err != nil {
				return fmt.Errorf("删除任务 %d: %w", tid, err)
			}
		}
		for _, up := range updates {
			if err := s.st.UpdateTaskMetaTx(tx, up.id, up.name, up.runs, up.sim,
				up.ws, up.we, up.nextAt, up.day); err != nil {
				return fmt.Errorf("更新任务 %d 的执行规则: %w", up.id, err)
			}
		}
		// 新增任务与「建任务」走同一份实现：同事务、同样的逐条重新加密。
		if len(addPlans) > 0 {
			if _, err := s.createTaskRowsTx(tx, task.SiteID, addPlans, plain, fp); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.Warn("提交任务绑定失败", "task", task.ID, "site", task.SiteID, "err", err)
		fail(w, 500, "更新任务失败："+err.Error())
		return
	}

	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"added":   len(addPlans),
		"removed": len(removeIDs),
		"updated": len(updates),
	})
}
