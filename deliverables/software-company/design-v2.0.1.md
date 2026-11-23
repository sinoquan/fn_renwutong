# 任务通 v2.0.1 增量架构设计与任务分解

> 文档性质：**增量设计**。只覆盖 2.0.0 → 2.0.1 的改动，未涉及的部分沿用现状。
> 上游输入：`deliverables/software-company/prd-v2.0.1.md`（C1~C7）。
> 作者：架构师 高见远　　读者：工程师 / 测试
> 工程基线：`F:/renwutong/app`（Go 1.23 + 标准库 ServeMux + SQLite/WAL + Vue3/Vite，无 cgo）

---

## 0. 产品方裁决（覆盖 PRD 中的旧表述，实施以此为准）

| 编号 | PRD 旧表述 | 本次实施口径 |
| --- | --- | --- |
| Q1 赞助文案 | 「完全免费、**开源**的」 | 改为「完全免费、**无内购**的」，其余逐字照 PRD §3.3 |
| Q2 号段 | 建议 2.0.101… | 采纳：本次 2.0.1；以后 2.0.2 → 2.0.100 → 2.0.101…2.0.199，**第三位只增不减，永不跨 2.1** |
| Q3 无人值守 | 建议加后端日更 | 采纳：**前端 + 后端每日各查一次，但都不自动落库**；后端无人访问也照查，差异记为"待应用"，结果跨重启保留到下次打开页面弹窗；设置页两个开关仍按 PRD 移除 |

---

# Part A 实现方案

## 1. 技术判断与总体思路

### 1.1 本次真正的难点

不是代码量，而是**"一天只查一次"与"两个触发源"的一致性**，以及**"查到但不落库"的状态生命周期**。

| 难点 | 结论 |
| --- | --- |
| 前端打开页面 + 后端定时器都要触发检查，如何保证一天只发一次网络请求 | 把"每日检查"收敛成后端**唯一一个带锁的幂等函数** `ensureDailyRulesCheck(force)`，用 SQLite `settings` 里的 `rulesCheckedDay` 作日界守卫。两个触发源都调它，第二个调用者命中守卫直接返回缓存。 |
| 查到差异后不落库，用户点了才落库；中间可能隔几天/重启 | 差异快照 + **完整 manifest 原文**一起存进 settings。应用时用存下来的 manifest 落盘，不再二次联网（避免用户点"立即更新"时网络抖动导致失败）。 |
| 后端无人访问时也要查 | `cmd/main.go` 的 goroutine 从"每小时判断间隔→Check→Apply"改成"每 20 分钟调一次幂等检查函数"，函数内部几乎零成本（读一行 setting 就返回）。 |
| "本次更新过的站点排最前"要一次性、不持久化 | 后端只在 apply 响应里回传 `changed[]`，前端用**模块级 reactive** 持有，切页面不丢、用户一动筛选就清、整页刷新自然重置。**后端不落库**（详见 §5）。 |

### 1.2 技术选型（无新增依赖）

- 不需要新的第三方库。`rulesync.Service.Check/Apply` 签名**保持不变**，只在 `ApplyResult` 上**追加**一个 `Changed []string` 字段（追加字段不破坏现有调用）。
- 前端不引入状态管理库：`web/src/rulesAuto.js` 用 Vue 的 `reactive` 做一个模块级单例，够用且零依赖。
- 不新增数据表、不改 store schema。所有新状态走已有 `settings(key,value)` 字符串 KV。

### 1.3 一个必须提前说清的设计取舍

PRD §3.3 的"赞助"定稿**只有两段**。当前 `About.vue` 的 `.donate-story` 有四段（带娃、自用、免费开源、数据恢复的钱）。按 C4 验收 ①「两段文字逐字一致、不得增删句子」，实施结果是**整块替换为两段**——带娃与自用两段也随之删除。这是 PRD 的必然推论，不是工程师擅自删减。

---

## 2. 文件清单与逐文件改动

### 2.1 后端

#### `cmd/main.go`

| 位置 | 改动 |
| --- | --- |
| L27 | `const version = "2.0.1"` ← 运行时版本唯一真源 |
| L174-208 | **整段替换**：删除"每小时判断 rulesCron 间隔 → Check → 静默 Apply"的 goroutine，改为每 20 分钟调一次幂等检查 |
| L74 之后（openStore 拿到 st 后） | 新增一次性幂等迁移：把非内嵌的 `rulesRepo` 覆盖成内嵌地址 |
| L41/L46 | **不动**。`.bak-2.0.0` 是历史备份文件名后缀，改了会让老库备份名漂移 |

```go
// 启动后首次：把老用户 DB 里残留的自填仓库地址收敛到内嵌地址（幂等）
if v := st.GetSetting("rulesRepo", ""); v != "" && v != rulesync.RepoHome {
    _ = st.SetSetting("rulesRepo", rulesync.RepoHome)
    slog.Info("规则库地址已固定为内置地址", "repo", rulesync.RepoHome)
}

// …（srv 构造之后）规则每日比对：只查不落库；有差异记「待应用」，等用户确认
go func() {
    time.Sleep(45 * time.Second)
    for {
        srv.RunDailyRulesCheck()
        time.Sleep(20 * time.Minute)
    }
}()
```
删除该 goroutine 后 `fmt`/`strconv`/`sites`/`rulesync` 仍有其它用处（`runImport`、purge、`rulesync.New`），**不要顺手删 import**。

#### `internal/rulesync/service.go`

| 改动 | 说明 |
| --- | --- |
| 新增常量 `RepoBase` / `RepoHome` | `RepoBase = "https://raw.githubusercontent.com/sinoquan/fn_renwutong/main"`（拉取用）<br>`RepoHome = "https://github.com/sinoquan/fn_renwutong"`（展示用） |
| `ApplyResult` 追加 `Changed []string \`json:"changed"\`` | 落盘成功的 id 列表，供前端置顶。`Updated/Added/Removed/Failed/Reload` 全部保留 |
| `loadLocalVersions()` 读文件后归一化换行 | `b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))`，再 `yaml.Unmarshal` |
| `Apply()` 里校验用的 `yaml.Unmarshal(raw, &head)` 之前同样归一化 | 同 CRLF 防护；并在写盘前 `raw = bytes.ReplaceAll(...)`，保证落盘的本地文件永远是 LF |
| `Apply()` 成功写入分支追加 `out.Changed = append(out.Changed, e.ID)` | 位置在 `Updated++/Added++` 旁边 |

`Check()` 完全不动（它已经返回 `Items` 带 `State/LocalVer/RemoteVer/Name/Note`，信息足够）。

#### `internal/server/server.go`

| 位置 | 改动 |
| --- | --- |
| `type Server struct` | 新增 `rulesMu sync.Mutex`（与已有 `mu` 分开，避免和备份/图标互锁） |
| `New(...)` | 同步初始化（零值即可，无需赋值） |
| `Handler()` | 新增 4 条路由，**保留**原有 3 条 |
| `handleGetSettings` | 删掉 `rulesRepo / autoUpdateRules / rulesCron` 三个字段的输出 |
| `handlePutSettings` | 删掉 `if k == "rulesRepo" { normalizeRepoURL… }` 整个分支；新增忽略名单 `rulesRepo/autoUpdateRules/rulesCron`（防旧缓存 JS 回写） |

```go
// 新增路由
mux.HandleFunc("GET  /api/rules/pending",       s.handleRulesPending)
mux.HandleFunc("POST /api/rules/daily-check",   s.handleRulesDailyCheck)
mux.HandleFunc("POST /api/rules/daily-dismiss", s.handleRulesDismiss)
mux.HandleFunc("POST /api/rules/apply-pending", s.handleRulesApplyPending)
```

```go
// handlePutSettings 内，替换原 rulesRepo 特判
switch k {
case "rulesRepo", "autoUpdateRules", "rulesCron":
    continue // 2.0.1 起规则库地址内嵌、日更固定，不再接受写入
}
```

#### `internal/server/rules.go`（本次改动最集中的文件）

保留 `normalizeRepoURL`（`handleSiteDetail` 之外没人用，但留着零成本，且旧缓存 JS 的 PUT 万一漏过忽略名单还能兜住）。整体重写为「一个状态函数 + 一组 handler」。

```go
// ---- 内嵌地址：全后端唯一入口，任何 handler 都不许再读 settings ----
func rulesBase() string { return rulesync.RepoBase }

func today() string { return time.Now().Format("2006-01-02") }

// ---- 待应用快照（存 settings，跨重启） ----
type pendingRules struct {
    New       int              `json:"new"`
    Outdated  int              `json:"outdated"`
    Same      int              `json:"same"`
    Total     int              `json:"total"`          // new + outdated
    ManifestVersion string     `json:"manifestVersion"`
    ManifestAt      string     `json:"manifestAt"`
    CheckedAt       int64      `json:"checkedAt"`
    Items           []rulesync.Item `json:"items"`     // 只存 new/outdated，别把 310 条 same 也存进去
}

// ---- 对外快照（GET /pending、POST /daily-check、dismiss 都返回它） ----
type rulesSnapshot struct {
    Version        string        `json:"version"`        // ← 侧栏版本号也吃这个，省一次请求
    Day            string        `json:"day"`
    CheckedToday   bool          `json:"checkedToday"`
    CheckedAt      int64         `json:"checkedAt"`
    CheckedNow     bool          `json:"checkedNow"`     // 本次请求是否真的联网
    Base           string        `json:"base"`
    RuleCount      int           `json:"ruleCount"`
    LastUpdate     int64         `json:"lastUpdate"`
    LastError      string        `json:"lastError"`
    Pending        *pendingRules `json:"pending"`
    Prompt         bool          `json:"prompt"`
    DismissedToday bool          `json:"dismissedToday"`
}

// ---- 唯一入口，加锁 + 日界守卫 ----
func (s *Server) ensureDailyRulesCheck(force bool) *rulesSnapshot
func (s *Server) RunDailyRulesCheck()          // main.go goroutine 调它
func (s *Server) buildSnapshot(checkedNow bool) *rulesSnapshot
func (s *Server) applyPendingLocked() (*rulesync.ApplyResult, error) // 调用方已持锁或由 handler 持有
```

`ensureDailyRulesCheck` 的判定顺序（**照这个顺序写，别调换**）：

1. `s.rulesMu.Lock()` / `defer Unlock()`（并发去重：前端和后端定时器同时打进来，第二个等锁后命中守卫，不会发第二次网络请求）。
2. 非 force 时：`rulesCheckedDay == today` → 直接 `return buildSnapshot(false)`，**不发任何网络请求**。
3. 非 force 时：失败退避——`rulesFailAt` 在 10 分钟内 → 返回缓存（避免打开页面就把失败重试一遍）。
4. `res, m, err := s.rules.Check(rulesBase())`
5. 失败 → 写 `rulesFailAt`/`rulesFailMsg`，记 `slog.Warn`，返回缓存快照（**HTTP 仍是 200**，`lastError` 带原因；自动路径前端静默，手动路径前端自己 toast）。
6. 成功 → `localKnown := res.Same + res.Outdated`：
   - `localKnown == 0 && res.New > 0` → **首次安装/本地规则全不可解析**：`s.rules.Apply(base, m)` 静默全量落库 + 热加载 + 写 `rulesLastUpdate`，**不写 pending、不弹窗**，`slog.Info("首次安装，已静默落库规则", "count", res.New)`。
   - 否则 `res.New+res.Outdated == 0` → 清空 `rulesPending`/`rulesPendingManifest`（上游回滚或已被应用）。
   - 否则 → 写 `rulesPending`（只含 new/outdated 的 items）+ `rulesPendingManifest`（`json.Marshal(m)` 原文）。
7. 写 `rulesCheckedDay=today`、`rulesCheckedAt=now`、`rulesFailMsg=""`，返回 `buildSnapshot(true)`。

`buildSnapshot` 里 prompt 的计算（**不含 checkedToday**，否则昨天查到、今天才打开的用户永远看不到弹窗）：

```go
prompt := p != nil && p.Total > 0 && s.st.GetSetting("rulesDismissedDay", "") != today()
```

#### `internal/server/health.go`
**不动。** 巡检照旧跑，`alive/aliveKnown` 照旧入库，只是前端不再渲染（C7 ④）。

---

### 2.2 前端

#### `web/index.html`
L6 `<title>爱签到</title>` → `<title>任务通</title>`。

#### `web/src/api.js`
追加 4 个方法，原 3 个（`rulesStatus/rulesCheck/rulesApply`）**保留**，供旧缓存 bundle 兼容：

```js
rulesPending:      () => req('GET',  '/api/rules/pending'),
rulesDailyCheck:   (force) => req('POST', `/api/rules/daily-check${force ? '?force=1' : ''}`),
rulesApplyPending: () => req('POST', '/api/rules/apply-pending', {}),
rulesDismiss:      () => req('POST', '/api/rules/daily-dismiss', {}),
```

#### `web/src/rulesAuto.js`（新增，约 70 行）

模块级单例，App.vue 与 Sites.vue 共用同一份状态：

```js
import { reactive, computed } from 'vue'
import { api } from './api'

export const rulesState = reactive({
  snapshot: null,   // rulesSnapshot
  prompt: false,    // 是否弹窗
  busy: false,
  changed: [],      // 本次已应用的 id，用于列表置顶（一次性，不持久化）
  rev: 0            // 每次应用 +1，Sites.vue 监听它重新 load()
})

let toastFn = () => {}
export function setToast(fn) { toastFn = fn }
export const appVersion = computed(() => rulesState.snapshot?.version || '')
export const pendingOf   = computed(() => rulesState.snapshot?.pending || null)

export async function bootstrap()            // 打开页面：POST /daily-check（无 force），命中守卫则零网络
export async function checkManual()          // 工具栏/设置页：POST /daily-check?force=1，无差异时 toast
export async function applyPending()         // POST /apply-pending → toast 定稿文案 → changed / rev
export async function dismissPending()       // POST /daily-dismiss → prompt=false
export function hasChanged(id)               // 置顶判定
export function clearChanged()               // 用户一动筛选就清
```

要写死的文案（PRD §3.5）：
- 成功 `规则已更新（新增 ${added} / 修改 ${updated}）`
- 失败 `规则更新失败，请稍后再试`（详细原因只进日志，不进 toast）
- 手动无差异 `规则已是最新（${same} 条一致）`

#### `web/src/components/RulesUpdateModal.vue`（新增）

| 项 | 值 |
| --- | --- |
| props | `open:Boolean`、`pending:Object`、`busy:Boolean` |
| emits | `apply`、`later` |
| 标题 | `发现新的任务规则` |
| 正文首行 | `本次共 {N} 个站点规则有变化，新增 {X} 个、修改 {Y} 个：`（N = new + outdated） |
| 列表项 | `{name} · 新增` / `{name} · 修改`，容器 `max-height: 260px; overflow-y: auto`（约 8 行） |
| 底部 | 左「暂不更新」（`.btn`）、右「立即更新」（`.btn.primary`） |

**重要：不要新写弹窗样式。** `styles.css` 里已有一整套**没人用的**弹窗样式（`.modal-mask` L1029 / `.modal` / `.modal-head` / `.modal-title` / `.modal-body` / `.modal-foot` / `.upd-list` / `.upd-line` / `.upd-name` / `.upd-ver` / `.upd-ok` / `.upd-done`）——这是 2.0.0 删掉弹窗模板时留下的 CSS 孤儿（对应 `Sites.vue` 里那批 `upd*` 死代码）。本次正好回收复用：

```html
<div class="modal-mask" @click.self="emit('later')">
  <div class="modal">
    <div class="modal-head"><div class="modal-title">发现新的任务规则</div></div>
    <div class="modal-body">
      <div class="small muted">本次共 {{ n }} 个站点规则有变化，新增 {{ x }} 个、修改 {{ y }} 个：</div>
      <div class="upd-list">   <!-- 只加 max-height:260px;overflow-y:auto -->
        <div v-for="it in pending.items" :key="it.id" class="upd-line">
          <span class="upd-name">{{ it.name }}</span>
          <span class="upd-ver">{{ it.state === 'new' ? '新增' : '修改' }}</span>
        </div>
      </div>
    </div>
    <div class="modal-foot">
      <button class="btn" @click="emit('later')">暂不更新</button>
      <button class="btn primary" :disabled="busy" @click="emit('apply')">立即更新</button>
    </div>
  </div>
</div>
```
样式侧只需给 `.upd-list` 补 `max-height: 260px; overflow-y: auto`（PRD 要求超 8 项内部滚动、不撑高弹窗）。

#### `web/src/App.vue`

1. **菜单三组**（L31-44 替换）。`groups` 从"单组 7 项平铺"改成 3 组，顺序与文字逐字照 PRD §3.1：

```js
const groups = [
  { title: '任务', items: [home, tasks, live, sites] },   // 首页/我的任务/实时日志/任务中心
  { title: '账号', items: [sync] },                        // 同步账号
  { title: '其他', items: [about, settings] }              // 关于我们/设置
]
```
图标 SVG 原样搬过去，**一个字符都不改**（C2 ④ 回归要求）。`pages` 数组不变，`Verify`（内部页）**不要**加进菜单。

2. **侧栏版本号**：`<span>v2.0.0</span>` → `<span>{{ appVersion ? 'v' + appVersion : '' }}</span>`，`import { appVersion, rulesState, bootstrap, applyPending, dismissPending, setToast } from './rulesAuto'`。不再硬编码。

3. **挂载时**：`onMounted(() => { setToast(toast); bootstrap() })`（`toast` 是已有的 `provide('toast', …)`，这里拿到的是函数本身，注意在 `provide` 之后调用）。

4. **渲染弹窗**（放在 `.toast-wrap` 前）：`<RulesUpdateModal :open="rulesState.prompt" :pending="rulesState.snapshot?.pending" :busy="rulesState.busy" @apply="applyPending" @later="dismissPending" />`

弹窗放在 App 根，Sites.vue 的工具栏按钮只需 `checkManual()`，弹窗自然出现——**全站只有一个弹窗实例、一份状态机**。

#### `web/src/views/Sites.vue`

| 改动 | 细节 |
| --- | --- |
| 删 C7 相关 | `onlyDead`(L15)、`deadCount`(L19)、`.dead-tip` 整块(L167-171)、`.dead` class 绑定(L215)、`.tag-dead` span(L224)、`.filtered` 里的 `onlyDead` 分支(L82) |
| 右侧状态位简化 | 删除 `tag-dead` 分支后自然变成：`v-if="s.hasTask" → dot` / `v-else → plus` |
| C5-a 改名 | 按钮文字 `规则更新` → `任务/规则更新` |
| 删死代码 | `updOpen/updBusy/updResult/updDone`(L22-25)、`openRuleUpdate`(27-40)、`applyRuleUpdate`(42-54) 全删——模板里**根本没有渲染这个弹窗**，是 2.0.0 遗留的死代码 |
| 接入 rulesAuto | `openRuleUpdate` 改为 `checkManual()`；`onMounted` 里 `load()` + 读 `rulesState.changed` 做置顶 |
| 置顶排序 | `groups` 的 `g.items.sort` 前加一层 pinned 比较（见下） |
| 一次性清除 | `watch([activeCat, onlyMissing, keyword], () => clearChanged())` |
| 重新加载 | `watch(() => rulesState.rev, () => load())` |

```js
// groups 内的排序，pinned 优先级高于 hasTask
g.items.sort((a, b) => {
  const pa = hasChanged(a.id) ? 0 : 1
  const pb = hasChanged(b.id) ? 0 : 1
  if (pa !== pb) return pa - pb
  if (!!a.hasTask !== !!b.hasTask) return a.hasTask ? -1 : 1
  return String(a.name).localeCompare(String(b.name), 'zh')
})
```
> `hasChanged` 内部读 `rulesState.changed` 数组，因此 `groups` 这个 computed 会自动依赖它，apply 后无需手动触发。

#### `web/src/components/SiteDrawer.vue`

1. 删 `acked`(L32)、`risky`(L59)、`submit()` 里的 `请先勾选风险知悉` 校验(L70)。
2. 删 `.risk-bar` 块(L145-148)、「③ 风险确认」整块(L218-224)。
3. 删**重复的 PATCH 代理代码块**：L86-101 同一段写了两遍，保留一份（连注释）。
4. ①② 编号**不改**（PRD §3.4 明说不要求重排）。
5. `props.site.riskLevel/riskNote` 后端照旧下发，只是不渲染——**不要去改 model 和 rule 解析**。

#### `web/src/views/Settings.vue`

| 改动 | 细节 |
| --- | --- |
| 默认值 | 删 `rulesRepo`/`autoUpdateRules`/`rulesCron` 三行(L16-18) |
| `save()` | 删这三项回传(L71-73) |
| 规则库地址 | 输入框(L170-172) → 只读展示块，**不接受键盘输入**：`<div class="repo-ro"><span>{{ rulesState.snapshot?.base \|\| 'https://github.com/sinoquan/fn_renwutong' }}</span><span class="repo-badge">已内置，无需填写</span></div>`。不要用 `<input readonly>`（仍可被点选聚焦，容易被误解成可编辑） |
| 自动更新 / 更新周期 | 两个 `.setting-row` 整块删除(L173-189) |
| 当前规则 | 文案保留「共 N 条 · 上次更新 …」，按钮改为调 `checkManual()` |
| `syncRules()` | 改调 `rulesAuto.checkManual()`，删掉自己那套 check+apply 逻辑 |
| 关于与反馈 | `v1.0.0 原型`(L264) → `v{{ ruleStateVersion }}`，值取 `appVersion`（来自 rulesAuto，**不要**再硬编码） |

#### `web/src/views/About.vue`

`.donate-story` 四段 → 两段，逐字（含标点、两段间空行、去掉 `<b>`）：

```html
<p>本软件完全免费、无内购的：没有会员、没有广告。所有账号凭据只加密保存在你自己的 NAS 上，不经过任何服务器。</p>
<p>如果它对你有用，可以请小女子喝杯咖啡。你的支持，会变成下一个版本的更新。</p>
```
标题「赞助」、`.donate-codes`（微信/支付宝二维码）**原样不动**。

#### `web/src/styles.css`

| 位置 | 改动 |
| --- | --- |
| L819 `.nav-group` | `margin-bottom: 14px` → `9px`；追加 `.nav-group:last-child { margin-bottom: 0 }`（用间距不用分割线，PRD §3.1） |
| L820 `.nav-group-title` | 补 `font-weight: 500; cursor: default; user-select: none;`（尺寸 11.5px / 色值 / 左内边距 10px 已符合，不动） |
| L805-817 | 删 `.site-row.dead`、`.site-row.dead .nm`、`.tag-dead`。**注意这块在文件里重复了两遍（L805-810 与 L812-817 完全相同），两处都要删** |
| L1021-1027 | 删 `.dead-tip`、`.dead-tip b`、`.dead-tip a` |
| L465 起 `.risk-bar` | 整块删除（全仓仅 SiteDrawer 一处引用，已一并删掉） |
| 新增 | `.repo-ro` / `.repo-badge`（只读地址块）；`.upd-list { max-height:260px; overflow-y:auto; }`（弹窗列表滚动） |

---

### 2.3 打包与发布资源

| 文件 | 改动 |
| --- | --- |
| `build/fpk/manifest` | `version = 2.0.1`；`changelog` 重写为 2.0.1 的一句话摘要。**`appname = aiqiandao`、`desktop_applaunchname = aiqiandao.main` 绝对不动** |
| `build/fpk/app/ui/config` | `"title": "爱签到"` → `"title": "任务通"`（fnOS 桌面图标名，C6 ②）。key `aiqiandao.main` 不动 |
| `build/fpk/wizard/{install,uninstall,upgrade,config}` | 各 1 处 `helpText` 里「爱签到安装后将运行在…」→「任务通安装后将运行在…」（安装/卸载/升级向导标题，C6 ②） |
| `scripts/publish_rules.py` | ① 额外产出 `.gitattributes`（`* text=auto eol=lf` + `rules/*.yaml text eol=lf`）；② 加 `--push`：`git add -A && git commit -m "rules: <date>" && git push`（失败只打印提示，不中断）；③ 结尾提示改成 `sinoquan/fn_renwutong` |
| `README.md` | 发布记录追加一行：`2.0.1 / 2025-06-01 / 版本号收口、菜单分组、规则每日一次确认式更新、去掉风险与失效提示`；版本约定补一句"第三位只增不减、永不跨 2.1" |

---

## 3. 接口契约

统一错误体沿用现有约定：`{"error": "人话原因"}` + 4xx/5xx。成功体直接返回对象。

### 3.1 `GET /api/rules/pending`

只读，**绝不联网**。前端可随时调，用于页面打开后判断要不要弹窗。

```jsonc
{
  "version": "2.0.1",
  "day": "2025-06-01",
  "checkedToday": true,
  "checkedAt": 1748700000,
  "checkedNow": false,
  "base": "https://github.com/sinoquan/fn_renwutong",
  "ruleCount": 344,
  "lastUpdate": 1748600000,
  "lastError": "",
  "pending": {
    "total": 8, "new": 3, "outdated": 5, "same": 333,
    "manifestVersion": "2025-06-01",
    "manifestAt": "2025-06-01T02:11:00Z",
    "checkedAt": 1748700000,
    "items": [
      { "id": "hdsky", "name": "HDSky", "state": "outdated",
        "localVersion": "1.0.0", "remoteVersion": "1.0.2", "note": "" }
    ]
  },
  "prompt": true,
  "dismissedToday": false
}
```
`pending` 为 `null` 表示无待应用差异。

### 3.2 `POST /api/rules/daily-check`

- Query：`force=1` 时跳过日界守卫（手动触发，PRD C5 ⑦）。
- Body：无。
- 200：同 3.1 结构，`checkedNow=true` 表示本次真的联网了。
- 网络/解析失败**不返回 4xx**：200 + `lastError` 有值。`prompt` 的取值：**失败时若已存在缓存的 `pending`，`prompt` 保持 `true`**（`rulesPendingManifest` 已落盘，用户离线也能应用已存的 manifest，隐藏弹窗反而会让用户以为没有更新）；**无 pending 时才为 `false`**。理由：自动路径不能弹"错误"；手动路径由前端自己判断 `lastError` 去 toast。

### 3.3 `POST /api/rules/apply-pending`

- Body：`{}`（本次不做按站点勾选）。
- 200：

```jsonc
{
  "ok": true,
  "noop": false,               // true = 没有待应用差异，什么都没做
  "updated": 5,
  "added": 3,
  "removed": 0,
  "failed": ["xxx：校验和不匹配，已跳过"],
  "changed": ["hdsky", "hhanclub", "pttime"],   // ← 本次落盘成功的站点 id，用于列表置顶
  "reload": true,
  "ruleCount": 344,
  "lastUpdate": 1748700060
}
```
- 400：`{"error":"待应用的规则清单已损坏，请稍后重新检查"}`（`rulesPendingManifest` 反序列化失败）。
- 500：`{"error":"规则更新失败"}`（写盘整体失败；详细原因进日志，不进响应体，PRD §3.5 要求不向用户暴露 HTTP 细节）。
- 语义补充（**工程师照做**）：只要本次 Apply 返回了（含部分 `failed`），就清空 `pending` 并把 `rulesDismissedDay` 设为今天，避免"部分失败 → 立刻重新弹窗"的死循环；失败的站点会在明天的检查里重新进入 pending。

### 3.4 `POST /api/rules/daily-dismiss`

- Body：无。写 `rulesDismissedDay = today`，`pending` **保留**（不落库、不丢弃）。
- 200：同 3.1 结构，`prompt=false`、`dismissedToday=true`。

### 3.5 兼容保留的三个老接口

| 接口 | 2.0.1 后的行为 |
| --- | --- |
| `GET /api/rules/status` | 返回 `{version, repo, base, lastUpdate, ruleCount, lastError, checkedToday, day}`。**去掉** `autoUpdate`/`cron`（旧前端只读 `ruleCount/lastUpdate/lastError`，安全） |
| `POST /api/rules/check` | 等价 `daily-check?force=1`，且响应**额外平铺** `new/outdated/same/items/manifestVersion/manifestAt`（旧 bundle 的 `Settings.syncRules` 依赖这几个字段） |
| `POST /api/rules/apply` | 等价"force 检查 + apply-pending"合并，返回 `ApplyResult`（含 `changed`） |

保留它们的唯一目的是**防浏览器缓存/未更新的 dist** 打到 404 白屏（见 §7 风险①）。

### 3.6 站点列表如何标记"本次更新过的站点"

**`GET /api/sites` 完全不改，不新增 `updatedThisRound` 之类字段。**

理由：PRD C5 ⑥ 明确要求"一次性、不持久化标记"。一旦把"本轮"语义塞进列表接口，就必须回答"什么时候算本轮结束"——而这个事件只存在于用户交互里，后端无从得知。所以"本轮变更集合"由 apply 响应携带、前端内存持有，刷新即失效。

前端消费方式：
- `applyPending()` 把 `changed` 写进 `rulesState.changed`，`rev++`；
- `Sites.vue` 的 `groups` 计算属性通过 `hasChanged(id)` 天然依赖它 → 置顶自动生效；
- 用户切分类 / 勾"仅看未添加" / 改搜索词 → `clearChanged()` → 排序恢复；
- 整页刷新 → 模块状态重置 → 恢复默认。**全程零后端状态**。

---

## 4. 状态存储设计（settings 表，`store.GetSetting/SetSetting`）

没有新表，全部落在已有 `settings(key,value)` 字符串 KV 里，因此**天然跨重启**。

| key | 值格式 | 写入时机 | 读取方 | 说明 |
| --- | --- | --- | --- | --- |
| `rulesCheckedDay` | 本地日期 `2006-01-02` | 检查成功后 | `ensureDailyRulesCheck` | **日界守卫**。只有成功才写；失败不写，靠退避控制重试 |
| `rulesCheckedAt` | unix 秒 | 检查成功后 | 设置页展示 | |
| `rulesPending` | JSON `pendingRules`（仅 new/outdated 项） | 查到差异时 | `buildSnapshot` | 不含 same，避免 310 条塞进一行业 |
| `rulesPendingManifest` | manifest.json 原文（~45KB） | 与 pending 同时写 | `apply-pending` | 应用时**不再联网**，用户看到的与实际应用的严格一致 |
| `rulesDismissedDay` | 本地日期 | 点「暂不更新」、或 apply 后 | `buildSnapshot` | 当天不再询问；**按天**，所以昨天拒绝不影响今天 |
| `rulesFailAt` | unix 秒 | 检查失败 | `ensureDailyRulesCheck` | 10 分钟退避，防打开页面就重试 |
| `rulesFailMsg` | 文本 | 检查失败 | 设置页 / snapshot.lastError | |
| `rulesLastUpdate` | unix 秒 | 应用成功、或首装静默落库 | 设置页 / snapshot | **已存在**，沿用 |
| `rulesRepo` | URL | 仅启动时幂等迁移一次 | **不再被任何逻辑读取** | 保留只为 C6 ② "旧残留可见性"审查和迁移日志 |

**跨重启保证的推演**（对应 team-lead 的硬要求"后端即使无人打开页面也照查，结果保留到下次打开弹窗"）：

1. 凌晨 03:00 无人访问，后端 ticker 调 `ensureDailyRulesCheck(false)` → 联网查 → 写 `rulesPending` / `rulesPendingManifest` / `rulesCheckedDay` → 无 UI 参与。
2. 进程重启 → 数据在 SQLite → `pending` 仍在。
3. 用户后天打开页面 → `daily-check`（非 force）命中 `rulesCheckedDay`？不命中（日期变了）→ 会再查一次；查到同样的差异 → pending 刷新；`dismissedDay ≠ today` → `prompt=true` → 弹窗。
4. 用户点「立即更新」→ 用存下来的 manifest 落盘，**不依赖此刻网络**。

废弃 key（`autoUpdateRules`/`rulesCron`）：不删行（避免为删行给 store 加方法），但**后端不再读、GET 不再返回、PUT 忽略写入**，grep 可验证（见 §7 风险⑤）。

---

## 5. "规则更新排前"的实现选择与理由

**选择：前端模块级 reactive 状态（`rulesAuto.changed`），后端只在 apply 响应里回传 id 列表，不落库。**

| 方案 | 评价 |
| --- | --- |
| **A. 前端一次性 state（采纳）** | 生命周期 = 当前 SPA 会话。切页面不丢（满足 ⑥"更新完再进任务中心排最前"）；用户任何筛选交互即清（满足"切换筛选后恢复正常"）；刷新即重置（满足"一次性、不持久化"）。零后端状态、零清理时序问题。 |
| B. 后端持久化（settings 存 `rulesLastChangedSites`） | 必须回答"何时清除"，而后端**观测不到**用户"已经看见了"这个事件。只能靠时间窗或"下次 apply 覆盖"猜测 → 会出现"三天前更新的站点还排在最前"，直接违反 PRD。还要多一次写库、多一个清理路径。 |
| C. URL 参数 / sessionStorage | URL 会污染路由、刷新后残留；sessionStorage 与 A 等价但多一层序列化，且跨标签页行为不确定。A 更直接。 |

一句话：**这是纯视图态，不该进数据库。** 后端只负责把"事实"（哪些 id 真的变了）交出来。

---

## 6. 时序图

### 6.1 用户打开页面 → 判定 → 弹窗 → 确认 → 应用 → 列表置顶

```mermaid
sequenceDiagram
    autonumber
    participant U as 用户
    participant A as App.vue
    participant RA as rulesAuto.js
    participant SRV as Server(rules.go)
    participant RS as rulesync.Service
    participant ST as Store(settings)
    participant REG as sites.Registry
    participant S as Sites.vue

    U->>A: 打开/刷新页面
    A->>RA: setToast(toast); bootstrap()
    RA->>SRV: POST /api/rules/daily-check
    SRV->>SRV: rulesMu.Lock()
    SRV->>ST: GetSetting(rulesCheckedDay)
    alt 今天已比对
        ST-->>SRV: "2025-06-01"
        SRV->>ST: GetSetting(rulesPending / rulesDismissedDay)
        Note over SRV: 不发任何网络请求<br/>checkedNow=false
    else 今天未比对
        SRV->>RS: Check(RepoBase)
        RS-->>SRV: CheckResult{new,outdated,same,items}, Manifest
        alt 本地一条都识别不出 & new>0（首次安装）
            SRV->>RS: Apply(RepoBase, manifest)
            RS-->>SRV: ApplyResult{Added:N, Reload:true, Changed:[...]}
            SRV->>REG: LoadRuleDir(dataDir/rules) → Register
            SRV->>ST: SetSetting(rulesLastUpdate)
            Note over SRV: 静默落库，不弹窗
        else 有差异
            SRV->>ST: SetSetting(rulesPending=JSON)
            SRV->>ST: SetSetting(rulesPendingManifest=manifest 原文)
        else 无差异
            SRV->>ST: SetSetting(rulesPending="")
        end
        SRV->>ST: SetSetting(rulesCheckedDay=today, rulesCheckedAt=now)
    end
    SRV->>ST: GetSetting(rulesPending / rulesDismissedDay)
    SRV-->>RA: snapshot{pending, prompt, version, ruleCount}
    SRV->>SRV: rulesMu.Unlock()

    alt prompt == true
        RA->>A: rulesState.prompt = true
        A->>U: RulesUpdateModal「发现新的任务规则」<br/>本次共 N 个站点规则有变化，新增 X 个、修改 Y 个
        alt 用户点「暂不更新」
            U->>A: later
            A->>RA: dismissPending()
            RA->>SRV: POST /api/rules/daily-dismiss
            SRV->>ST: SetSetting(rulesDismissedDay=today)
            SRV-->>RA: snapshot{prompt:false, pending 保留}
            Note over ST: 当天不再询问；数据库规则零变化
        else 用户点「立即更新」
            U->>A: apply
            A->>RA: applyPending()
            RA->>SRV: POST /api/rules/apply-pending
            SRV->>ST: GetSetting(rulesPendingManifest)
            SRV->>RS: Apply(RepoBase, manifest)
            RS-->>SRV: ApplyResult{updated,added,failed,changed,Reload}
            SRV->>REG: LoadRuleDir(dataDir/rules) → Register（热加载）
            SRV->>ST: SetSetting(rulesLastUpdate)
            SRV->>ST: SetSetting(rulesPending="", rulesPendingManifest="")
            SRV->>ST: SetSetting(rulesDismissedDay=today)
            SRV-->>RA: {updated,added,changed:[...],ruleCount}
            RA->>RA: rulesState.changed = changed; rev++
            RA->>A: toast「规则已更新（新增 X / 修改 Y）」
            A->>U: 关闭弹窗
            U->>A: 点击左侧「任务中心」
            A->>S: mount
            S->>SRV: GET /api/sites
            S->>RA: hasChanged(id) 参与 groups 排序
            Note over S: 本次新增/修改的站点排在每组最前
            U->>S: 切分类 / 勾「仅看未添加」/ 输入搜索词
            S->>RA: clearChanged()
            Note over S: 恢复默认排序（hasTask → 名称），一次性语义达成
        end
    else prompt == false
        Note over A: 静默结束，无弹窗、无 toast
    end
```

### 6.2 后端启动 / 每 20 分钟的静默检查路径

```mermaid
sequenceDiagram
    autonumber
    participant M as main.go
    participant SRV as Server(rules.go)
    participant ST as Store(settings)
    participant RS as rulesync.Service
    participant REG as sites.Registry

    M->>ST: GetSetting(rulesRepo)
    alt 老用户残留了自填地址
        M->>ST: SetSetting(rulesRepo=RepoHome) + 日志「已固定为内置地址」
    end
    M->>M: rulesSvc := rulesync.New(...); srv := server.New(...)
    M->>M: go func(){ sleep 45s; loop }
    loop 每 20 分钟
        M->>SRV: RunDailyRulesCheck()
        SRV->>SRV: rulesMu.Lock()
        SRV->>ST: GetSetting(rulesCheckedDay)
        alt == today
            Note over SRV: 立即返回，零网络、零写库
        else 失败退避中（now - rulesFailAt < 10min）
            Note over SRV: 立即返回
        else 需要检查
            SRV->>RS: Check(RepoBase)
            alt 失败（离线 / 404 / 代理不通）
                RS-->>SRV: err
                SRV->>ST: SetSetting(rulesFailAt=now, rulesFailMsg=err)
                Note over SRV: 只记日志；已有 pending 则保留，<br/>prompt 仍为 true（离线可应用已存 manifest）
            else 成功
                RS-->>SRV: CheckResult, Manifest
                alt 首次安装（Same+Outdated == 0 且 New > 0）
                    SRV->>RS: Apply(RepoBase, manifest)
                    RS-->>SRV: ApplyResult{Reload:true}
                    SRV->>REG: LoadRuleDir → Register
                    SRV->>ST: SetSetting(rulesLastUpdate)
                    Note over SRV: 静默全量落库，不弹窗
                else new+outdated == 0
                    SRV->>ST: SetSetting(rulesPending="")
                else 有差异
                    SRV->>ST: SetSetting(rulesPending=JSON)
                    SRV->>ST: SetSetting(rulesPendingManifest=manifest 原文)
                    Note over SRV: ⚠ 只记「待应用」，绝不 Apply<br/>无人访问时结果就静静躺在库里
                end
                SRV->>ST: SetSetting(rulesCheckedDay=today, rulesCheckedAt=now)
            end
        end
        SRV->>SRV: rulesMu.Unlock()
    end
    Note over M,REG: 用户下次打开页面 → daily-check 命中守卫 → 直接返回 pending<br/>→ prompt=true → 弹窗（跨重启有效）
```

---

## 7. 风险与坑（逐条给判据）

### ① dist 是两份产物，漏一份就是"假 bug"
- `web/dist`：Go 进程 `-dist ./web/dist` 用。
- `build/fpk/app/web`：打包进 fpk，`scripts/deploy_all.sh` 用 `cp -r /tmp/deploy/app/web "$T/web"` 铺到 NAS 的 `target/web`。
- **若只重建了 `web/dist`**：本机和 `go run` 看到新 UI，装到 NAS 还是旧 UI，测试会报"设置页还有规则库输入框"这种假 bug；更糟的是旧 JS 会 PUT `rulesRepo` 回写（已被后端忽略，但仍会造成困惑）。
- 正确操作：`rm -rf build/fpk/app/web && cp -a web/dist build/fpk/app/web`（先删再拷，避免旧 hash 的 assets 残留）。
- 判据：`grep -rl "规则库地址\|v2\.0\.0\|爱签到" build/fpk/app/web/assets/ web/dist/assets/` 无输出。

### ② 版本号单一真源
- 运行时唯一真源 = `cmd/main.go:27`，经 `server.New(..., version, ...)` 进入 `/api/settings.version` 与 `/api/rules/pending.version`，前端侧栏/设置页/关于页**全部读接口**，`.vue` 里一个版本字符串都不许留。
- `build/fpk/manifest` 是 fnOS 打包元数据，进程读不到它，只能同步手改（这是唯一的"双点"）。
- **`cmd/main.go:41/46` 的 `.bak-2.0.0` 不许改**——它是老库备份文件名的固定后缀，改了会让备份名随版本漂移。
- 判据：`grep -rn "2\.0\.1" cmd/main.go build/fpk/manifest` 各命中 1 处；`grep -rn "2\.0\.0\|v1\.0\.0\|原型" --include=*.go --include=*.vue --include=*.html cmd internal web/src web/index.html` 零命中（`.bak-2.0.0` 除外，需在 grep 里用 `--exclude` 或人工确认）。

### ③ CRLF 会让规则"全部消失"
Windows 上 `rules/*.yaml` 被 git `autocrlf` 改成 CRLF 后，Go 的 yaml 块标量解析失败 → `loadLocalVersions` 读不出 id → 本地 341 条全变"新增" → 弹出巨大的更新弹窗，且 `Apply` 时同样的校验会失败、`Failed` 满屏。
三道防线，缺一不可：
1. `publish_rules.py` 生成 `.gitattributes`（`* text=auto eol=lf`、`rules/*.yaml text eol=lf`）——从源头锁死；
2. `rulesync` 里读本地文件与写盘前统一 `bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))`——运行时兜住已发布出去的历史数据；
3. 首次兜底后手工 `git add --renormalize . && git commit && git push`，把仓库里已有 CRLF 文件洗一遍。
判据：`curl -s <RepoBase>/rules/hdsky.yaml | file -` 显示 ASCII text（无 CRLF）；本地 `grep -c $'\r' data/rules/*.yaml` 全 0。

### ④ 老用户本地已有 `data/rules/` 时首次比对误判
`loadLocalVersions` 会合并读 `progDir/rules`、`progDir/rules-extra`、`dataDir/rules`（后者优先级最高，是 2.0.0 在线更新下来的）。误判场景与对策：

| 场景 | 表现 | 对策 |
| --- | --- | --- |
| data/rules 里是老版本号 | 全都 `outdated` | **这是正确行为**，PRD 要求弹窗告知，不特殊处理 |
| data/rules 文件是 CRLF / 解析失败 | 341 条全 `new` | 风险③ 的换行归一化；若归一化后仍全部解析失败，则 `Same+Outdated == 0` → 落入"首装静默落库"分支 → 静默重下 341 条（内容相同、LF 格式），顺带修好，且不会吓到用户 |
| 用户手工删过 data/rules | 341 条全 `new` | 同上，走静默落库 |
| 误把"首装"判定写成"本地表为空"但没加 `New>0` | manifest 空时 Apply 空转 | 必须同时判断 `res.New > 0` |

**关键实现约束**：首装静默落库的判据是 `res.Same + res.Outdated == 0 && res.New > 0`（**不是**看 `dataDir/rules` 目录是否存在）。理由：目录存在但内容不可解析时，覆盖式重下正是修复手段。

### ⑤ 设置页删字段后旧 DB 的残留 key
- 老用户库里 `rulesRepo` / `autoUpdateRules` / `rulesCron` 三行仍在。
- 处理：**不删行**（避免为删行给 `store` 加 `DeleteSetting` 方法、扩大改动面），只做三件事——① 后端任何逻辑不再读它们（grep 校验）；② `GET /api/settings` 不再返回；③ `PUT /api/settings` 忽略写入（防旧缓存 bundle 回写）。
- 另外启动时把 `rulesRepo` 覆盖成内嵌地址 + 打一条日志，这样万一用户翻数据库/看日志能理解"地址已被内置，不是丢了"。
- 判据：`grep -rn "autoUpdateRules\|rulesCron" cmd internal web/src` 零命中（`handlePutSettings` 的忽略名单除外，那是字符串常量不是读取）。

### ⑥ 旧浏览器缓存 / 未更新的 dist 打到已删接口
用户浏览器可能缓存着 2.0.0 的 `assets/index-*.js`，它会调 `/api/rules/status`、`/api/rules/check`、`/api/rules/apply`。**这三个接口必须保留且字段兼容**，否则老页面白屏。已在 §3.5 定好。

### ⑦ 热加载与 ruleCount
`Apply` 后必须 `for _, site := range sites.LoadRuleDir(s.rules.LocalRulesDir(), client) { s.reg.Register(site) }`（覆盖式注册，幂等）。选"全量注册"而不是"只注册 changed"：改动最小，341 条纯内存操作毫秒级。注意 `reg.All()` 数量会变，设置页 `ruleCount` 要重新拉接口（`applyPending` 后 `bootstrap`/snapshot 刷新即可）。

### ⑧ 菜单分组别顺手动路由
`pages` 数组与 `Verify`（内部验证页）都不在 PRD 范围内。`Verify` 目前不在菜单里、只能手敲 hash 进入——保持原样，**不要**顺手加进"其他"组。

### ⑨ 删失效提示别连带删"仅看未添加"
`filtered` 里有两个相邻的布尔分支（`onlyMissing` / `onlyDead`），只删后者。删完 `onlyDead` 后要确认模板里"仅看未添加"的 checkbox 还在。

### ⑩ 文案逐字，别"顺手润色"
- 赞助段里的「小女子」是作者自称，逐字保留，不要"修正"成「我」。
- 「无内购」是按裁决改的，**不要**因为 PRD §3.3 写着"开源"就改回去。
- 弹窗四条文案（标题/首行/列表项/两个按钮/toast 两条）必须与 §3.5 完全一致，标点用全角。

### ⑪ 别把"孤儿代码"当成线索去复活
2.0.0 删掉规则更新弹窗模板时，留下了两处孤儿：`Sites.vue` 里的 `updOpen/updBusy/updResult/updDone` + `openRuleUpdate/applyRuleUpdate`（模板从未渲染），和 `styles.css` L1029-1074 的整套 `.modal*`/`.upd-*`。**CSS 要复用，JS 要删除**。不要因为看到这些变量名就以为"弹窗已经做好了"，也不要把两套弹窗状态（`upd*` 与 `rulesAuto`）混着用——全站只保留 `rulesAuto` 一份弹窗状态机。

---

## 8. 本次不做的事（防止扩大改动面）

1. **不动 `appname`**：`build/fpk/manifest` 的 `appname = aiqiandao`、`desktop_applaunchname = aiqiandao.main`、`build/fpk/app/ui/config` 的 key `aiqiandao.main`、部署脚本里的 `/var/apps/aiqiandao`、`data/` 目录名、`ai-qiandao.db` 迁移逻辑——**一律不改**。改了等于换一个应用，老用户数据全丢。本次只改"给人看的字符串"（title/display_name/wizard helpText）。
2. 不做菜单折叠/二级菜单/拖拽/自定义；不做分割线（只用间距）。
3. 不做规则库地址的高级模式/隐藏入口；不做多仓库、不做镜像源切换。
4. 不做规则更新回滚、多版本并存、按站点跳过某次更新（`apply-pending` 不接受 `only` 参数）。
5. 不改规则文件格式、下载协议、签名校验方式；不给规则仓库加索引文件或压缩包。
6. 不做规则下载进度条/断点续传/并发加速。
7. 不做版本号自动生成与 CI 流水线（只人工改两处：`cmd/main.go` + `build/fpk/manifest`）。
8. 不做"更新内容"历史页/变更日志弹窗。
9. 不改 `internal/scheduler`、`internal/crypto`、`internal/netx`、`internal/importer`、`internal/updater`、`internal/sites`（除 `rulesync` 包）、`internal/store` schema。
10. 不改 `internal/server/health.go`：巡检完全保留，只是前端不渲染。
11. 不删 `settings` 表里的历史 key（见风险⑤）。
12. 不做除本设计列出的删除项以外的任何页面重构、配色改版、组件重写。

---

# Part B 任务分解

## 9. 依赖包

无新增第三方依赖。Go 侧只用标准库 + 已有 `gopkg.in/yaml.v3`；前端沿用 Vue3 + Vite 现状（不引入状态库、不引入 UI 库）。

```
# 无需 npm install / go get
```

---

## 10. 任务列表（按实现顺序，共 5 个任务）

### T01　后端：规则每日比对引擎 + 接口 + 设置收口　【P0】

**依赖**：无（可立即开工）
**文件**：
- `cmd/main.go`
- `internal/rulesync/service.go`
- `internal/server/rules.go`
- `internal/server/server.go`

**做什么**
1. `cmd/main.go`：`version = "2.0.1"`；删除 L174-208 的"静默 Apply"goroutine，改为每 20 分钟调 `srv.RunDailyRulesCheck()`（首轮延迟 45s）；在 `openStore` 之后加 `rulesRepo` 幂等迁移。
2. `internal/rulesync/service.go`：加 `RepoBase`/`RepoHome` 常量；`ApplyResult` 追加 `Changed []string`；`loadLocalVersions` 与 `Apply` 的 yaml 解析前做 CRLF→LF 归一化，写盘内容也归一化；`Apply` 成功分支 append 到 `out.Changed`。**`Check` 与 `Apply` 的签名不许变。**
3. `internal/server/rules.go`：实现 `ensureDailyRulesCheck(force)` / `RunDailyRulesCheck()` / `buildSnapshot()` / `applyPendingLocked()`，以及 4 个新 handler（pending / daily-check / daily-dismiss / apply-pending）；改造 3 个老 handler 走新逻辑并保持字段兼容（§3.5）；所有取地址的地方统一 `rulesync.RepoBase`，**再也不读 `settings.rulesRepo`**。
4. `internal/server/server.go`：加 `rulesMu sync.Mutex` 字段；注册 4 条新路由；`handleGetSettings` 去掉 3 个字段；`handlePutSettings` 去掉 `rulesRepo` 特判、加忽略名单。

**完成判据**
- `go build ./...` 通过，`go vet ./...` 无新增告警。
- `grep -rn "GetSetting(\"rulesRepo\"\|GetSetting(\"autoUpdateRules\"\|GetSetting(\"rulesCron\"" internal/` 零命中（`cmd/main.go` 里的迁移那一行除外）。
- 起服务后 `curl -s localhost:35432/api/rules/pending` 返回含 `version:"2.0.1"`、`prompt`、`pending` 的 JSON。
- 同一天内连打 3 次 `curl -X POST localhost:35432/api/rules/daily-check`，日志里只有 1 次规则库请求（第二三次 `checkedNow:false`）。
- `curl -X POST localhost:35432/api/rules/daily-dismiss` 后 `pending` 仍在、`prompt:false`。
- 手动 `curl -X POST 'localhost:35432/api/rules/daily-check?force=1'` 能突破日界守卫（`checkedNow:true`）。
- 故意把网络断开跑一次 → 日志有 Warn、`lastError` 非空、接口仍 200。`prompt`：**已缓存 pending 时为 `true`**（离线可应用），**无 pending 时为 `false`**。（两种状态都要各测一次）

---

### T02　前端底座：rulesAuto 状态机 + 弹窗组件 + 菜单分组 + 版本收口　【P0】

**依赖**：T01（要吃新接口字段）
**文件**：
- `web/src/rulesAuto.js`（新增）
- `web/src/components/RulesUpdateModal.vue`（新增）
- `web/src/api.js`
- `web/src/App.vue`

**做什么**
1. `api.js` 追加 `rulesPending/rulesDailyCheck/rulesApplyPending/rulesDismiss`，保留原有三个。
2. `rulesAuto.js`：模块级 `reactive` 单例 + `bootstrap/checkManual/applyPending/dismissPending/hasChanged/clearChanged/setToast` + `appVersion`/`pendingOf` computed；三条 toast 文案按 §2.2 写死。
3. `RulesUpdateModal.vue`：按 PRD §3.5 逐字实现（标题/首行/列表项/8 行滚动/两个按钮）。**复用 `styles.css` 里现成但无人引用的 `.modal-mask/.modal/.modal-head/.modal-title/.modal-body/.modal-foot/.upd-list/.upd-line/.upd-name/.upd-ver`**（2.0.0 删模板时留下的孤儿样式），不要另起一套类名。
4. `App.vue`：`groups` 拆成 任务/账号/其他 三组（图标 SVG 原样搬，顺序 首页→我的任务→实时日志→任务中心 / 同步账号 / 关于我们→设置）；侧栏版本号改读 `appVersion`；`onMounted` 调 `setToast` + `bootstrap()`；在根模板挂一个 `RulesUpdateModal`，`@apply`/`@later` 接 rulesAuto。

**完成判据**
- 浏览器控制台无报错；首屏打开后 `Network` 里 `/api/rules/daily-check` 只发 1 次，刷新第 2、3 次 `checkedNow:false` 且无规则库外部请求。
- 左侧菜单渲染 3 组，项数 4/1/2，组标题 `任务/账号/其他`，点击组标题无跳转无高亮；当前页高亮、图标与 2.0.0 一致。
- 侧栏底部显示 `v2.0.1`（值来自接口，不是硬编码）。
- 有差异时弹出「发现新的任务规则」，正文首行数字与 `pending.new/outdated` 一致；点「暂不更新」弹窗关闭、再刷新当天不再弹。
- 列表超过 8 项时弹窗内部滚动、高度不撑开。

---

### T03　前端页面收口：C3 风险确认 / C4 赞助文案 / C5 置顶 / C7 失效提示 + 样式　【P0】

**依赖**：T02（要用 `hasChanged/clearChanged/checkManual`）
**文件**：
- `web/src/views/Sites.vue`
- `web/src/components/SiteDrawer.vue`
- `web/src/views/Settings.vue`
- `web/src/views/About.vue`
- `web/src/styles.css`

**做什么**
1. `Sites.vue`：删 `onlyDead/deadCount/.dead-tip/.dead/.tag-dead`（C7）；按钮改「任务/规则更新」（C5-a）；删 `upd*` 死代码与两个函数，改调 `checkManual()`；`groups` 排序加 pinned 层；`watch` 筛选三项 → `clearChanged()`；`watch(rulesState.rev)` → `load()`。
2. `SiteDrawer.vue`：删 `acked`/`risky`/风险校验 toast/`.risk-bar`/「③ 风险确认」块（C3）；删重复的 PATCH 代理代码块（L86-101 保留一份）；①② 编号不动。
3. `Settings.vue`：规则库地址改只读展示块 + 「已内置，无需填写」；删「自动更新」「更新周期」两行；默认值与 `save()` 去掉三个字段；`syncRules()` 改调 `checkManual()`；`v1.0.0 原型` 改读版本（C1）。
4. `About.vue`：`.donate-story` 换成两段定稿文案（「无内购」版，去 `<b>`）。
5. `styles.css`：`.nav-group` 间距 14→9px + `:last-child` 归零、`.nav-group-title` 补 `font-weight:500/cursor:default/user-select:none`；删 `.site-row.dead`/`.site-row.dead .nm`/`.tag-dead`（**重复两遍，都删**）、`.dead-tip` 三条、`.risk-bar`；新增 `.repo-ro`/`.repo-badge`，`.upd-list` 补 `max-height:260px;overflow-y:auto`。

**完成判据**
- 添加任意 `riskLevel:high` 的站点：抽屉无风险提示条、无「③ 风险确认」、不勾任何东西能提交成功且无「请先勾选风险知悉」；必填校验仍生效（清空 Cookie 提交会提示「请填写…」）。
- 任务中心顶部无「有 N 个任务已失效」与「只看已失效」；卡片无「已失效」标签、无灰化/删除线；`aliveKnown/alive` 接口字段仍在（`curl /api/sites | grep alive` 有值）。
- 设置页「任务规则」区只剩：只读地址块、「当前规则」一行；全站无 `v1.0.0`、无「原型」、无「开源」。
- 应用一次规则更新后进任务中心，变更站点排在每组最前；点任意分类 chip 或勾「仅看未添加」后恢复原排序；刷新页面也恢复。
- `grep -rn "请先勾选风险知悉\|已失效\|规则库地址\|开源" web/src` 零命中（`.vue`/`.css` 内）。

---

### T04　命名与打包资源收口（C1 打包侧 + C6）　【P0】

**依赖**：无（可与 T01 并行）
**文件**：
- `web/index.html`
- `build/fpk/manifest`
- `build/fpk/app/ui/config`
- `build/fpk/wizard/{config,install,uninstall,upgrade}`
- `scripts/publish_rules.py`
- `README.md`

**做什么**
1. `web/index.html` 标题 → `任务通`。
2. `build/fpk/manifest`：`version = 2.0.1`、`changelog` 重写为 2.0.1 摘要。**`appname`/`desktop_applaunchname`/`service_port`/`platform` 不动。**
3. `build/fpk/app/ui/config`：`"title": "爱签到"` → `"任务通"`（key 不动）。
4. 4 个 wizard 文件里 `helpText` 的「爱签到」→「任务通」。
5. `publish_rules.py`：生成 `.gitattributes`（`* text=auto eol=lf` + `rules/*.yaml text eol=lf`）；加 `--push`；结尾提示改 `sinoquan/fn_renwutong`。
6. `README.md`：追加 2.0.1 发布记录一行；版本约定补"第三位只增不减、永不跨 2.1"。

**完成判据**
- `grep -rn "爱签到" --include=*.html --include=*.json --include=manifest --include=*.vue --include=*.go cmd internal web/index.html web/src build/fpk/manifest build/fpk/wizard build/fpk/app/ui` 零命中。
- `grep -n "^version" build/fpk/manifest` = `2.0.1`；`grep -n "^appname" build/fpk/manifest` = `aiqiandao`（未被误改）。
- 跑 `python3 scripts/publish_rules.py /tmp/rr` 后 `/tmp/rr/.gitattributes` 存在且含 `eol=lf`；`/tmp/rr/rules/*.yaml` 无 `\r`。
- `head -40 README.md` 能看到 2.0.1 那一行。

---

### T05　构建、双份产物同步与端到端自检　【P0】

**依赖**：T01、T02、T03、T04 全部完成
**文件**（均为构建产物，不手改源码）：
- `web/dist/**`
- `build/fpk/app/web/**`
- `build/fpk/app/renwutong`（二进制）
- `build/rules-repo/**`（规则库，如需重发）

**做什么**
1. `cd web && npm run build`。
2. 同步两份产物：`rm -rf ../build/fpk/app/web && cp -a dist ../build/fpk/app/web`。
3. `go build -o build/fpk/app/renwutong ./cmd`（或既有打包命令），确认二进制内版本为 2.0.1。
4. 起本地服务（`--data ./data --dist ./web/dist`），按 §11 自检清单逐条过，出截图。
5. 重新发布规则库（`publish_rules.py build/rules-repo` → `--push`），确认远端 YAML 是 LF。

**完成判据**
- `grep -rl "爱签到\|规则库地址\|2\.0\.0\|v1\.0\.0\|原型" web/dist/assets build/fpk/app/web/assets` 无输出（两份产物都干净）。
- `build/fpk/app/web/index.html` 的 title 为 `任务通`。
- 二进制启动日志 `version=2.0.1`；`curl localhost:35432/api/settings | grep version` → `2.0.1`；页面侧栏、设置页、关于页三处版本号肉眼一致。
- 同一天内刷新页面 3 次，服务端日志只出现 1 次规则库拉取。
- 远端 `curl -s <RepoBase>/rules/<id>.yaml | grep -c $'\r'` = 0。
- §11 自检清单全绿。

---

## 11. 端到端自检清单（T05 用，测试可直接复用）

| # | 场景 | 期望 |
| --- | --- | --- |
| 1 | 全新数据目录启动 | 首次打开**不询问任何地址**，静默完成比对；无弹窗、无 toast |
| 2 | 同一天连续打开 5 次 | 外部规则拉取仅 1 次（日志可核） |
| 3 | 造差异（改本地某个 yaml 的 version） | 弹「发现新的任务规则」，数字与日志一致 |
| 4 | 点「暂不更新」 | `data/rules/` 文件零变化（`md5sum` 前后一致）；当天不再弹；次日再开再弹 |
| 5 | 点「立即更新」 | 只落差异项；toast 为定稿文案；任务中心变更站点置顶 |
| 6 | 应用后切分类 | 置顶消失，排序恢复 |
| 7 | 断网启动 | 不弹"错误"提示、页面正常；日志有 Warn；`lastError` 可见于设置页。**若此前已缓存 pending，弹窗照常出现且「立即更新」能离线成功** |
| 8 | 无人访问 24h 后再打开 | 服务端已在后台查到差异，打开即弹（跨重启同样有效：查完重启进程再打开，pending 仍在） |
| 9 | 添加高风险站点 | 无风险提示、无勾选、提交成功 |
| 10 | 任务中心 | 无失效提示条、无失效标签、无灰化删除线；巡检照跑（日志有巡检记录） |
| 11 | 菜单 | 3 组 4/1/2，组标题不可点；高亮/图标与 2.0.0 一致 |
| 12 | 版本号 | 侧栏=设置页=关于页=接口=`2.0.1`；全仓无 `2.0.0`/`v1.0.0`/「原型」/「爱签到」 |
| 13 | 名称 | 浏览器标签、fnOS 桌面图标名、安装/卸载/升级向导全部「任务通」 |
| 14 | 赞助页 | 两段逐字、无加粗、无"数据恢复的钱"、二维码可用 |
| 15 | 老库升级 | 老 `ai-qiandao.db` 被迁移备份；`rulesRepo` 旧值被覆盖为内置地址；设置页无地址输入框 |

---

## 12. 变更记录

| 日期 | 变更 | 说明 |
| --- | --- | --- |
| 2026-11-20 15:26 | 按实现修正失败分支 `prompt` 语义（设计原为 `false`，实现为 `true`，裁决以实现为准） | 检查失败时若已存在缓存 `pending`，`prompt` 保持 `true`——`rulesPendingManifest` 已落盘，用户离线仍可应用；隐藏弹窗反而让用户误以为没有更新。无 `pending` 时才为 `false`。同步修改 §3.2 契约、T01 完成判据、§6.2 时序图注记、§11 自检项 7 |
