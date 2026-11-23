# 任务通 v2.0.1 验收与回归测试报告

| 项 | 内容 |
| --- | --- |
| 被测版本 | 任务通 2.0.1（`cmd/main.go:29` `const version = "2.0.1"`） |
| 工程路径 | `F:/renwutong/app` |
| 测试环境 | 本地 Windows + Go 1.23.12；`go run ./cmd --port 35499 --data ./data-qa --dist ./web/dist`；测试期远端规则库 `manifest.version = 2026-11-20`（310 条） |
| 测试时间 | 2026-11-20 14:56 ~ 15:20（本地时区） |
| 测试依据 | `prd-v2.0.1.md`（C1~C7）、`design-v2.0.1.md`（接口契约 §3 / 状态设计 §4 / 自检清单 §11） |
| 测试角色 | QA 严过关（独立验收，非复跑构建） |
| 定点复核 | 见 §10（Q-01 通过；复核时工作树已升至 `2.0.2` 并新增 `backfillAccountFP`，发布口径待主理人确认） |
| 结论 | **7/7 通过（C5 经第二轮复核后转通过）；阻塞缺陷 0；Q-01 已修复并复核通过**（复核记录见 §9） |

---

## 1. 结论总览（C1~C7）

| 编号 | 验收项 | 结论 | 一句话证据 |
| --- | --- | --- | --- |
| C1 | 版本号收口 2.0.1 | **通过** | `/api/settings`、`/api/overview`、`/api/rules/pending` 三处均 `2.0.1`；页面 `<title>`=任务通；源码/产物无 `2.0.0`、`v1.0.0`、「原型」字面量（仅保留设计要求的 `.bak-2.0.0` 备份后缀） |
| C2 | 菜单 3 组 4/1/2 | **通过**（代码+产物级） | `web/src/App.vue:48-84` 三组标题「任务/账号/其他」，项数 4/1/2，顺序逐字一致；组标题为纯 `div`，无 `@click`、不参与路由；构建产物含新文案 |
| C3 | 去掉风险确认 | **通过** | `SiteDrawer.vue` 全文无 `acked/risky/risk-bar/风险确认/请先勾选风险知悉`；高风险站点（audiences，`riskLevel=high`）不勾任何东西直接 `POST /api/tasks` 成功；缺 Cookie 仍被拦（400「请填写「Cookie」」） |
| C4 | 赞助文案 | **通过** | `About.vue` 两段与 PRD §3.3 逐字一致（含全角标点、无 `<b>`、无「数据恢复的钱」段）；用户可见文案无「开源」 |
| C5 | 规则每日一次 + 确认式更新 + 置顶 | **通过**（第二轮复核） | ③④⑤⑥⑦⑧⑨ 全部验证通过；首轮发现的 ⑤「首装误报 1 条差异」已由 Q-01 修复并复核（`pending=null, prompt=false`，见 §9）。⑥ 置顶为后端契约+代码级验证（像素级 UI 工具不可用，见遗留风险 R-01） |
| C6 | 更名残留 | **通过** | `curl /` → `<title>任务通</title>`；`grep -rn "爱签到"`（*.go/*.vue/*.html/*.json/*.md/*.css/*.js/*.py/manifest，排除 node_modules）**零命中**；`build/fpk/app/ui/config` title=任务通，4 个 wizard helpText=任务通；`appname = aiqiandao` 未被误改 |
| C7 | 去掉「已失效」提示 | **通过** | `Sites.vue` 无 `onlyDead/deadCount/dead-tip/tag-dead/.dead`；产物无「已失效/只看已失效」；`/api/sites` 仍返回 `alive`/`aliveKnown`（实测存在）；服务端日志仍有「开始站点巡检/站点巡检完成」 |

---

## 2. 四件必须重点证明的事

### 2.1 一天只拉一次远端（C5 ③）—— **通过**

实测序列（`data-qa` 全新，`daily-check` 连打 3 次）：

| 步骤 | 请求 | checkedNow | checkedToday | pending.total | lastError |
| --- | --- | --- | --- | --- | --- |
| 1 | `GET /api/rules/pending`（未检查前） | false | false | null | "" |
| 2 | `POST /api/rules/daily-check`（第 1 次） | **true** | true | 1 | "" |
| 3 | `POST /api/rules/daily-check`（第 2 次） | **false** | true | 1 | "" |
| 4 | `POST /api/rules/daily-check`（第 3 次） | **false** | true | 1 | "" |

- 服务端日志全程只出现 **1 条**规则拉取记录：`INFO 规则有更新，已记入待应用 new=0 outdated=1`（14:57:09），第 2、3 次无任何新记录 → 合计只拉 1 次。
- 更强证据（排除"拉了但静默"）：把 `proxy` 设为死端口 `http://127.0.0.1:9` 后再调非 force 检查，`checkedNow=false` 且 **`lastError` 仍为空**（说明根本没发起网络）；同一状态下 `?force=1` 立刻返回 200 + `lastError="无法连接规则库（网络或代理问题…proxyconnect tcp: dial tcp 127.0.0.1:9: connectex…"` → **force 确实突破日界守卫真的联网了**（C5 ⑦）。
- 断网/失败路径：HTTP 200 + `lastError` + `prompt` 不误弹（无 pending 时 `prompt=false`），前端不会白屏。
- 重启后日界仍生效：重启进程后非 force 检查 `checkedNow=false`、`checkedToday=true`。
- 后端定时器（设计 §2.1 每 20 分钟）实测两次触发都被锁+守卫拦住：首装实例日志中 `规则每日比对完成 checkedNow=false pending=0`，未产生第二次网络请求。

### 2.2 差异只进「待应用」、不落库（C5 ④⑧）—— **通过**

| 断言 | 实测 | 结论 |
| --- | --- | --- |
| 比对后 `GET /api/rules/pending` 列出差异 | `pending.total=1`，`items=[{id:ourbits,state:outdated,localVersion:1.0.0,remoteVersion:1.0.1}]` | ✔ |
| 此时磁盘规则文件未变 | `ls data-qa/rules` → **目录不存在**（零文件落盘） | ✔ |
| 站点版本未变 | `GET /api/sites` → `ourbits.version=1.0.1`，比对前后一致，运行中站点未中断 | ✔ |
| 点「暂不更新」后 | `POST daily-dismiss` → `prompt=false`、`dismissedToday=true`，**pending.total 仍为 1**（差异未被丢弃），随后非 force 检查 `checkedNow=false`（当天不再问） | ✔ |
| 点「立即更新」后才落盘 | `POST apply-pending` → `{updated:1, added:0, changed:["ourbits"], reload:true, ruleCount:310}`；随后 `data-qa/rules/ourbits.yaml` 出现，`version: 1.0.1`，`grep -c $'\r'` = **0**（LF 归一化生效） | ✔ |
| 幂等 | 再次 `apply-pending` → `{noop:true, changed:[], updated:0}` | ✔ |
| 跨重启保留（C5 ⑨） | 独立实例：先检查出 pending（prompt=true）→ **杀进程重启** → `GET /api/rules/pending` 返回 `prompt=true, pending.total=1, checkedToday=true`，且 `checkedNow=false`（未重复联网） | ✔ |

补充：`settings` 表实测落盘（Python sqlite3 直读 `data-qa/renwutong.db`）：
`rulesCheckedDay=2026-11-20`、`rulesPending=""`、`rulesPendingManifest=""`、`rulesDismissedDay=2026-11-20`、`rulesLastUpdate=1795157890`；**不存在** `rulesRepo` / `autoUpdateRules` / `rulesCron` 行（向 `PUT /api/settings` 回写 `rulesRepo=https://evil.example.com/rules` 被忽略，重启日志也无「已固定为内置地址」）。

### 2.3 首装不弹巨型弹窗（C5 首次安装分支）—— **通过（首轮发现 1 条误报，已修复并复核，见 §9）**

- **巨型弹窗风险已排除**：全新 `data-qa` 首次检查结果为 `new=0, outdated=1, same=309`，**不存在"310 条新增"**，因此不会弹 341 条的大弹窗。
- **但第一轮 `prompt` 为 `true`**（弹 1 条），与验收预期（`prompt=false`）不符 → 见缺陷 **Q-01**（**已修复：第二轮复核 `pending=null`、`prompt=false`**）。
- **首次安装静默落库分支单独验证通过**：把二进制放到空目录（`./rules`、`./rules-extra` 均不存在，即"本地规则库为空"）启动：
  - `POST /api/rules/daily-check` → `prompt=false`、`pending=null`；
  - 日志 `INFO 首次安装，已静默落库规则 count=310`；
  - 磁盘 `data-fresh/rules/*.yaml` 共 **309** 个文件（1 条 `qd-tpl-55880` 因下载瞬时失败被丢弃，见建议 Q-02）；
  - 再次 force 检查 → `pending.total=1 items=[qd-tpl-55880 new]`，`apply-pending` 后 → `{added:1, changed:["qd-tpl-55880"], ruleCount:310}`，站点数 310。
- 站点总数说明：全新数据目录 `ruleCount=310`（仅内置规则包），团队预期"341 左右"来自 NAS 上额外导入的 `data/sites.json`（实测 41 条导入，按 id 去重后合计 341）。**非缺陷**。

### 2.4 更新后置顶是一次性的（C5 ⑥）—— **通过（后端契约+代码级）**

- 后端契约：`apply-pending` 返回 `changed:["ourbits"]`（真实落盘成功的 id 列表），未新增任何"本轮"持久化字段（`/api/sites` 结构未变）。
- 前端实现（`web/src/views/Sites.vue:73-80`）：`hasChanged(a.id)` 作为第一排序键（先于 `hasTask`、名称），`rulesAuto.js` 的 `changed` 为模块级 reactive。
- 一次性：`Sites.vue:41` `watch([activeCat, onlyMissing, keyword], () => clearChanged())` → 用户一动筛选/搜索即清空；整页刷新模块状态重置。
- 说明：像素级 UI 验证手段在本机不可用（见 R-01），该项按"代码审查 + 构建产物断言 + 后端契约实测"判定通过。

---

## 3. 常规核对逐条结论

| 项 | 结论 | 证据 |
| --- | --- | --- |
| C1 五处版本一致 | 通过 | `/api/settings.version=2.0.1`、`/api/overview.version=2.0.1`（另有 `ruleVersion=2026-11-20` 为规则包版本，非程序版本）、`/api/rules/pending.version=2.0.1`；侧栏 `App.vue:101` 读 `appVersion`（来源即快照 `version`）；设置页 `Settings.vue:100` 读 `appVersion`→`s.version`；关于页 `About.vue:15` 读 `/api/settings.version` |
| C1 残留字符串 | 通过 | 源码扫描仅剩 `cmd/main.go:43,48` 的 `.bak-2.0.0`（设计 §7 明确要求保留）、`rules 地址` 类内部错误文案与注释；`web/dist/assets` 字面量 `2.0.0`=0、`爱签到`=0、`v1.0.0`=0、`原型`=0 |
| C1 打包侧 | 通过 | `build/fpk/manifest` `version = 2.0.1`、`appname = aiqiandao`、`service_port = 35432` 均正确；`build/fpk/app/web` 与 `web/dist` `diff -rq` 完全一致 |
| C2 菜单分组 | 通过 | 组标题「任务/账号/其他」，项数 4/1/2，项顺序 首页→我的任务→实时日志→任务中心 / 同步账号 / 关于我们→设置；组标题 `div` 无事件、不在 `pages` 路由表、无 `active` 绑定；`Verify` 内部页未加入菜单 |
| C2 样式 | 通过 | `.nav-group{margin-bottom:9px}` + `:last-child{margin-bottom:0}`；`.nav-group-title` 含 `font-size:11.5px/font-weight:500/cursor:default/user-select:none/padding:0 10px 6px`；无分割线 |
| C3 逻辑移除 | 通过 | `SiteDrawer.vue` 无风险提示条、无「③ 风险确认」、`submit()` 里只剩必填校验；重复 PATCH 代码块只保留 1 处 |
| C3 行为 | 通过 | 高风险站点 `audiences`（`riskLevel=high`）带凭据 `POST /api/tasks` → `{id:1,...}` 成功；`PATCH`/`DELETE` 均 200；空 `fields` → **400「请填写「Cookie」」**（必填校验仍有效） |
| C4 文案 | 通过 | 两段逐字一致；标题「赞助」+ `.donate-codes` 二维码区原样；无加粗 |
| C5 ① 只读地址 | 通过 | `Settings.vue:160-163` 为 `div.repo-ro`（非 `<input readonly>`），文案「已内置，无需填写」；产物无「规则库地址」；`GET /api/settings` 不再返回 `rulesRepo/autoUpdateRules/rulesCron`；`PUT` 忽略这三个 key（实测 DB 无 `rulesRepo` 行） |
| C5 ② 免配置比对 | 通过 | 全新数据目录无任何地址配置即完成比对（`base` 恒为内嵌 `https://github.com/sinoquan/fn_renwutong`） |
| C5 ⑤ 无差异不弹窗 | **失败（首装场景）** | 见 Q-01 |
| C5 ⑦ 手动不受限 | 通过 | `?force=1` 在当天已检查过的情况下仍 `checkedNow=true`（且拒绝了"暂不更新"当天也照样可手动查） |
| C5 ⑧ 只写待应用、不重启站点 | 通过 | 见 2.2（比对阶段 `data-qa/rules` 不存在、站点版本不变、健康巡检无中断） |
| C5-a 按钮改名 | 通过 | `Sites.vue:160` 文案「任务/规则更新」，`@click="checkManual"`，位置（工具栏右侧）与图标未变 |
| C6 命名 | 通过 | 见总览表 |
| C7 前端不渲染 | 通过 | `Sites.vue` 无 `onlyDead/dead-tip/.dead/tag-dead`；产物「已失效」=0；`filtered` 仅剩 `onlyMissing` 分支（「仅看未添加」保留） |
| C7 后端保留巡检 | 通过 | `/api/sites` 每项含 `alive`、`aliveKnown`（实测存在）；日志有「开始站点巡检 / 站点巡检完成」 |

### 3.1 回归接口（全部 200）

`GET /api/tasks` 200 · `POST /api/tasks` 200（成功建任务，缺凭据 400） · `PATCH /api/tasks/{id}` 200 · `DELETE /api/tasks/{id}` 200 · `GET /api/runs` 200 · `GET /api/verify/list` 200 · `GET /api/heatmap` 200 · `GET /api/backup` 200 · `GET /api/sites` 200 · `GET /api/overview` 200 · `GET /api/live` 200 · `GET /api/alerts` 200

`GET /api/rules/status` 200，返回 `{version:"2.0.1", base/repo:内嵌地址, ruleCount:310, lastUpdate, lastError:"", checkedToday:true, day:"2026-11-20"}` —— **`ruleCount` 仍在且不依赖 `rulesRepo`**（回写伪造地址后依旧返回内嵌地址与真实条数）。
三个兼容老接口保留：`GET /api/rules/status`、`POST /api/rules/check`（平铺 `new/outdated/same/items/manifestVersion/manifestAt`）、`POST /api/rules/apply`。

### 3.2 设置持久化

`PUT /api/settings {proxy:"http://127.0.0.1:7891", concurrency:"1", logRetention:"15"}` → 杀进程重启 → `GET /api/settings` 三者原值返回（**proxy 持久化正常**），`version=2.0.1`；重启日志「站点加载完成 count=310」「已加载在线更新的规则 count=1」。

---

## 4. 缺陷与建议清单

### Q-01【一般 · 源码 Bug → 路由至工程师】首装误报 1 条"修改"，导致 prompt=true

- **位置**
  - `internal/rulesync/service.go:114-148`（`loadLocalVersions` 的目录遍历顺序：`rules` → `rules-extra` → `data/rules`，**后读覆盖先读**）
  - 对照 `cmd/main.go:132-143`（注册顺序：`rules-extra` → `rules` → `data/rules`，即 **`rules/` 才是最终生效的那份**）
- **机理**：同一 `id` 在两个内置目录都有文件且版本不同时，比对用的是 `rules-extra/` 的旧版本，而运行中的站点实际用的是 `rules/` 的新版本 → 比对结论与真实生效状态相反。
  实测：`rules/ourbits.yaml = 1.0.1`、`rules-extra/ourbits.yaml = 1.0.0`；`GET /api/sites` 中 `ourbits.version = 1.0.1`（已生效 1.0.1），但 `daily-check` 报 `ourbits outdated 1.0.0 → 1.0.1`。
  同一份陈旧副本也进了打包目录：`build/fpk/app/rules-extra/ourbits.yaml`（1.0.0）与 `build/fpk/app/rules/ourbits.yaml`（1.0.1）→ 该误报会随 fpk 发到 NAS。
- **复现步骤**
  1. `cd F:/renwutong/app && rm -rf data-qa`
  2. `go run ./cmd --port 35499 --data ./data-qa --dist ./web/dist`
  3. `curl -s -X POST localhost:35499/api/rules/daily-check` → 返回 `pending.total=1, items=[{id:"ourbits",state:"outdated",localVersion:"1.0.0",remoteVersion:"1.0.1"}], prompt=true`
  4. `curl -s localhost:35499/api/sites | grep ourbits` → `"version":"1.0.1"`（与 3 矛盾）
- **期望**：无真实差异时 `pending=null`、`prompt=false`（PRD C5 ⑤、团队验收第 3 项）；**实际**：每个新装/清库用户首次打开都会看到一个"1 个站点规则有变化：OurBits · 修改"的假弹窗，点「立即更新」后其实什么都没变。
- **建议修复（二选一，成本极低）**
  - 代码：把 `loadLocalVersions` 的目录顺序改成与注册一致（`rules-extra` → `rules` → `data/rules`），保证"比对用的版本 = 实际生效的版本"；
  - 数据：删除陈旧副本 `rules-extra/ourbits.yaml`（以及 `build/fpk/app/rules-extra/ourbits.yaml`），并在 `scripts/publish_rules.py` 里加一步"同名 id 只保留 rules/"的清洗。
  > 两者都做最稳：前者防复发（另有 9 条同名规则目前版本相同，一旦将来只更新 `rules/` 就会重演），后者清理当前脏数据。
- **严重度判定**：一般（不阻塞发布：无数据损坏、无流程阻断；但直接违反 C5 ⑤ 且 100% 复现于首装场景，建议本次修掉再发）。
- **修复状态（第二轮）**：**已修复并复核通过**。工程师改了两处 —— `loadLocalVersions` 目录顺序改为 `rules-extra → rules → data/rules` 并在注释里锁定"必须与 `main.go` 注册顺序逐字一致"；同时删除陈旧副本 `rules-extra/ourbits.yaml` 与 `build/fpk/app/rules-extra/ourbits.yaml`。复核输出见 §9。

### Q-02【建议 → 路由至工程师】首装静默落库会静默丢弃下载失败的条目，且不记录原因

- 位置：`internal/server/rules.go:160-176`（首装分支只 `slog.Warn` 了 `Apply` 的整体 err，未记录 `ar.Failed`）
- 实测：首装 310 条落盘 **309** 个文件（`qd-tpl-55880` 丢失；该规则文件 sha256/id/name/steps 均正常，非规则本身问题，判断为 310 次串行下载中的瞬时失败）；因为首装分支随后清空 pending 并写 `rulesCheckedDay`，用户当天不会再被提示，只能等次日检查以"新增 1 条"的形式补回（实测次日等价路径 `force=1` → `pending qd-tpl-55880 new` → `apply` 后 `added:1, ruleCount:310`，可自愈）。
- 建议：在首装分支与自动检查分支都 `slog.Warn("部分规则落盘失败", "failed", ar.Failed)`，便于作者侧定位；是否要保留 pending 见仁见智（PRD 允许次日补）。
- **修复状态（第二轮）**：**已修**。`internal/server/rules.go:172-177` 已加 `slog.Warn("首次安装部分规则落盘失败", "failed", len(ar.Failed), "detail", ar.Failed)`（代码审查确认，字段完整）。

### Q-03【建议/文档不一致 → 路由至主理人（需求方）】失败时 `prompt` 语义与设计文档不一致

- 设计 §3.2 写"网络/解析失败 → 200 + `lastError` + **`prompt=false`**"；实测：**已有历史 pending 时失败仍返回 `prompt=true`**（`internal/server/rules.go:122` 只按 `pending.Total>0 && !dismissedToday` 计算，与"本次是否联网成功"无关）。
- 实测数据：死代理 + force → `checkedNow=false, lastError` 非空, `pending.total=1, prompt=true`；无 pending 时同样条件下 `prompt=false`。
- 判断：**实现的行为更好**（离线时用户仍能看到/应用上次存下的待应用差异，且 apply 不依赖网络），建议改设计文档而非改代码。请主理人确认口径。
- **主理人裁决（2026-11-20）**：认定 `prompt=true` 为正确行为，**改设计文档、不改代码**。本条关闭，实现无需调整。

### Q-04【建议 → 路由至工程师】侧栏版本号依赖规则检查接口，缺回退

- 位置：`web/src/App.vue:101`（`appVersion` ← `rulesState.snapshot.version` ← `/api/rules/daily-check`）
- 若该请求异常（非 200/JS 异常），`bootstrap()` 静默吞掉错误 → 侧栏版本号空白；而 `/api/settings.version` 是更直接的版本来源。
- 建议：`bootstrap()` 失败时回退一次 `GET /api/settings` 取 version（或在 `rulesAuto` 里加兜底）。非阻塞。
- **修复状态（第二轮）**：**已修**。`web/src/rulesAuto.js:24,35-36` 新增 `fallbackVersion`，`bootstrap()` 的 catch 分支（`:55-60`）改为 `GET /api/settings` 取值，`appVersion = snapshot.version || fallbackVersion`；复核时 `dist` 已重建（15:20），产物断言全绿。

### Q-05【说明 · 非缺陷】「开源」二字仍出现在第三方站点名

`build/fpk/app/seed/site-alive.json` 含站点名「Moto17摩托开源技术论坛」「立创开源平台签到」。C4 ④/Q1 的本意是"软件授权表述不得称开源"，这两条是站点的专有名称、不属于营销文案，**不判为违规**；如需绝对零命中，可改这两条站点展示名（不影响功能）。

### Q-06【说明 · 非缺陷】`.bak-2.0.0` 保留

`cmd/main.go:43,48` 的旧库备份后缀属设计 §7 明确要求"不许改"，grep 命中属预期。

### 测试方法问题

无。本轮所有失败项均为源码/数据问题或文档口径问题，未发现测试脚本自身断言错误。

---

## 5. 遗留风险

- **R-01 UI 未做像素级自动化验证**：本机浏览器工具不可用（`tab_screenshot` 恒定报 "exceeds the 10 MiB image limit"、`dom_cua_get_visible_dom` 返回空快照；系统内无独立 Edge/Chrome 可执行文件，仅有 EdgeWebView）。因此 C2 菜单渲染、C3 抽屉视觉、C5 ⑥ 置顶的**界面呈现**依据"源码审查 + `web/dist/assets` 文案断言（正断言 7 条、反断言 10 条全绿）"判定，而非渲染截图。建议发版前在 NAS 上人工过一遍 §11 清单第 11、9、6 项（3 分钟）。
- **R-02 结论与远端规则库状态绑定**：测试期远端 `manifest.version=2026-11-20`（310 条），与本地包仅 `ourbits` 一条不一致。远端后续发布新规则后，"首装是否弹窗"的结论会变化（这是设计预期）。
- **R-03 首装落库耗时**：串行下载 310 条约 **4 分钟**（PRD 明确不做进度条），弱网下存在条目丢失→次日补回（Q-02）。
- **R-04 单实例验证**：并发去重的正确性通过"前端请求 + 定时器同时进入"实测（第二个调用者等锁后命中守卫、零网络），但未做高并发压测（如 20 个标签页同时打开）。

---

## 6. 附：实际执行的关键命令（摘要）

```bash
# 环境与启动
cd F:/renwutong/app
go run ./cmd --port 35499 --data ./data-qa --dist ./web/dist          # 主验收实例
go build -o <tmp>/rt.exe ./cmd && cd <空目录> && rt.exe --port 35501 --data ./data-fresh --dist F:/renwutong/app/web/dist   # 首装静默落库分支

# C5 ③ 一天一次 + ⑦ force
curl -s -X POST localhost:35499/api/rules/daily-check                  # checkedNow:true
curl -s -X POST localhost:35499/api/rules/daily-check                  # checkedNow:false（同日第 2 次）
curl -s -X POST localhost:35499/api/rules/daily-check                  # checkedNow:false（同日第 3 次）
curl -s -X PUT  localhost:35499/api/settings -d '{"proxy":"http://127.0.0.1:9"}' -H 'Content-Type: application/json'
curl -s -X POST 'localhost:35499/api/rules/daily-check?force=1'        # 200 + lastError（证明 force 真联网）

# C5 ④⑧ + 暂不更新 + 应用
curl -s -X POST localhost:35499/api/rules/daily-dismiss                # prompt:false, pending 保留
ls data-qa/rules                                                       # apply 前：不存在
curl -s -X POST localhost:35499/api/rules/apply-pending -d '{}' -H 'Content-Type: application/json'   # changed:["ourbits"]
grep -c $'\r' data-qa/rules/ourbits.yaml                               # 0（LF 归一化）

# C1/C6 残留
grep -rn "爱签到\|v1\.0\.0\|原型" --include=*.{go,vue,html,json,md,css,js,py} . | grep -v node_modules   # 零命中
grep -rFo "2.0.0" web/dist/assets | wc -l                              # 0（注意用 -F，否则 "2.0.0" 会被当正则误报）
curl -s localhost:35499/ | grep -o '<title>[^<]*</title>'               # <title>任务通</title>

# 回归
for ep in /api/tasks /api/runs /api/verify/list /api/heatmap /api/backup /api/rules/status; do curl -s -o /dev/null -w "$ep %{http_code}\n" localhost:35499$ep; done

# 状态核对（settings 表直读）
python -c "import sqlite3;print(sqlite3.connect(r'F:/renwutong/app/data-qa/renwutong.db').execute('select key,value from settings').fetchall())"
```

---

## 7. 环境清理

- 三个测试实例（35499 / 35501 / 35502）已全部停止，三个端口 **无 LISTEN 监听**（仅余内核 TIME_WAIT，会自动回收）。
- 已删除 `F:/renwutong/app/data-qa`、`data-qa3`、`data-qa4` 与全部临时文件（含临时二进制、manifest 副本、比对脚本）。
- 未触碰 NAS（`192.168.10.250:35432`）与开发数据目录 `F:/renwutong/app/data`；未修改任何源码。

---

## 8. 智能路由判定

| 失败/问题项 | 判定 | 去向 |
| --- | --- | --- |
| Q-01 首装误报差异（C5 ⑤） | **源码 Bug**（`service.go:118-122` 优先级与 `main.go:132-143` 相反；附带 `rules-extra/ourbits.yaml` 脏数据） | → 工程师 Alex 修，附文件行号+复现步骤（本文 §4） |
| Q-02 首装失败条目无日志 | **源码改进（可观测性）** | → 工程师 Alex（建议级，可下个补丁） |
| Q-03 失败时 prompt 语义与设计不一致 | **需求歧义/文档** | → 主理人裁决（建议改文档，不改代码） |
| Q-04 侧栏版本号无回退 | **源码改进（健壮性）** | → 工程师 Alex（建议级） |
| Q-05「开源」出现在第三方站点名 | **非缺陷/说明** | 无需动作 |
| 其余 C1/C2/C3/C4/C6/C7 及 C5 其余子项 | 通过 | — |
| UI 像素级验证缺失（R-01） | **测试方法限制**（非缺陷） | 记录为遗留风险，建议发版前 NAS 人工复核 3 项 |

---

## 9. 第二轮复核（Q-01 修复后）

复核时间：2026-11-20 15:20 ~ 15:25　复核环境：同 §1（`--port 35499 --data ./data-qa --dist ./web/dist`，`data-qa` 重新清空）

### 9.1 先确认改动本身

| 改动 | 核对结果 |
| --- | --- |
| `internal/rulesync/service.go` 遍历顺序 | `rules-extra` → `rules` → `data/rules`，且注释明确"必须与 `cmd/main.go` 的 `LoadRuleDir` 注册顺序逐字一致" → 与 `cmd/main.go:132-143` **一致** ✔ |
| 删除陈旧副本 | `rules-extra/ourbits.yaml`、`build/fpk/app/rules-extra/ourbits.yaml` 均不存在；`rules/ourbits.yaml = 1.0.1` ✔ |
| 规则文件数 | `rules/*.yaml` 17 个、`rules-extra/*.yaml` 306 个，`build/fpk/app` 下两侧同数（17/306）；`diff -rq web/dist build/fpk/app/web` 无差异 ✔ |
| 首装失败日志 | `internal/server/rules.go:172-177` 已加 `首次安装部分规则落盘失败` + `failed`/`detail` ✔ |
| 侧栏版本兜底 | `web/src/rulesAuto.js:24,35-36,55-60` 的 `fallbackVersion` 实现完整，`bootstrap()` 失败时回退 `/api/settings` ✔ |
| 置顶/失效相关代码未被顺带改动 | `Sites.vue:41` `watch(...clearChanged())`、`:73-80` pinned 排序与首轮完全一致；`Sites.vue` 内「已失效」出现次数 = 0 ✔ |

### 9.2 按原复现步骤重跑（全新数据目录）

```
rm -rf data-qa
go run ./cmd --port 35499 --data ./data-qa --dist ./web/dist
→ INFO 站点加载完成 count=310 imported=0

curl -X POST 'localhost:35499/api/rules/daily-check?force=1'
→ checkedNow=true, checkedToday=true, pending=null, prompt=false, lastError="", ruleCount=310

curl -X POST localhost:35499/api/rules/daily-check        # 同日第 2 次
→ checkedNow=false, pending=null, prompt=false            # 日界守卫仍生效

curl -X POST localhost:35499/api/rules/apply-pending -d '{}'
→ {"ok":true,"noop":true,"updated":0,"added":0,"changed":[],"ruleCount":310}
ls data-qa/rules → 不存在（无任何文件被误落盘）

curl localhost:35499/api/sites → 站点数 310，ourbits.version = 1.0.1（与比对结果不再矛盾）
```

**结论：Q-01 修复生效** —— 首装不再弹假弹窗（`prompt=false`），比对版本与实际生效版本一致，`force`（C5 ⑦）与日界守卫（C5 ③）无回归。

### 9.3 三处文案改动的影响核对（工程师主动澄清项）

| 旧文案 | 新文案 | 是否影响既有断言 |
| --- | --- | --- |
| 规则库地址 | 规则来源（`Settings.vue:157`） | 不影响。C5 ① 断言的是"无可编辑输入框 + 「已内置，无需填写」"，仍成立；产物中旧串「规则库地址」= 0 |
| 凭据已失效（前端运行状态标签） | 凭据过期（`api.js:70`） | 不影响 C7（C7 管的是"任务已失效"的站点标签），产物「凭据已失效」= 0、「凭据过期」= 1 |
| 已失效（Verify 内部页） | 域名不可达（`Verify.vue:151,259`） | 不影响 C7；且使产物「已失效」= **0**，反而更干净 |

`web/dist/assets` 重新构建于 15:20，字面量断言复核（`grep -rFo`）：
- 正断言：`规则来源`1、`域名不可达`2、`凭据过期`1、`任务/规则更新`1、`无内购`1 ✔
- 反断言全 0：`规则库地址`、`凭据已失效`、`已失效`、`只看已失效`、`风险确认`、`请先勾选风险知悉`、`开源`、`爱签到`、`v1.0.0`、`原型`、`2.0.0` ✔

### 9.4 未重跑的项与理由（如实记录）

- **真正首装分支（空 cwd、310 条全量下载）未重跑**：本轮改动的 `loadLocalVersions` 在"三个目录都不存在"时行为不变（`ReadDir` 失败 → `continue` → 空 map），判据与顺序无关；首轮已实测两次通过。若需要，可在发版前用 NAS 干净环境再跑一次（约 4 分钟）。
- **Q-03（失败时 `prompt` 语义与设计 §3.2 不一致）仍未闭环**：属文档口径问题，**不阻塞发版**，等主理人裁决"改文档"即可。

### 9.5 第二轮结论

**7/7 通过，阻塞缺陷 0，建议发布。** 仅剩两项非阻塞事项：① Q-03 文档口径待主理人确认；② R-01（UI 像素级验证）建议发版前在 NAS 人工过 3 项。

---

## 10. 定点复核（主理人指定，Q-01 专项）

复核时间：2026-11-20 15:23 ~ 15:45　方式：按 §4 Q-01 的原复现路径，仅验证 4 项判定 + Q-02 残留。
说明：复核期间工作树在 15:27~15:42 仍在变动（详见 10.4），为锁定被测对象，最终一轮改用 `go build -o spot.exe` 的**二进制快照**运行（15:44:38 构建），避免"边改边测"。

### 10.1 四项判定（当前工作树快照）

| # | 判定项 | 实测值 | 结论 |
| --- | --- | --- | --- |
| ① | `POST /api/rules/daily-check` | `checkedNow=true, pending=null, prompt=false, lastError="", ruleCount=310` | **通过**（ourbits 不再出现在 pending 里；首轮为 `pending.total=1 ourbits`） |
| ② | `GET /api/rules/pending` | `pending=null, prompt=false, checkedToday=true` | **通过** |
| ③ | `GET /api/sites` | 总数 **310**（删副本没把站点删少）、`ourbits.version = 1.0.1` | **通过** |
| ④ | 服务端日志 | 仅 `站点加载完成 count=310` / `服务已启动`，**无**「首次安装部分规则落盘失败」 | **通过** |

补充：`rules-extra/ourbits.yaml`、`build/fpk/app/rules-extra/ourbits.yaml` 均确认不存在；`rules/ourbits.yaml = 1.0.1`；`loadLocalVersions` 顺序与 `main.go` 注册顺序一致。

### 10.2 Q-02 残留核对（分两层，结论不同）

- **在仓库目录内正常运行**：`data-qa/rules` 文件数 = **0**，**这是正确行为**，不是残留缺陷 —— 内置规则包已覆盖全部 310 条，比对结果为"无差异"，按 PRD「无差异不落盘」本就不该写任何文件。因此"`data-qa/rules` 应等于 310"只在**本地规则库为空**的真首装场景成立。
- **真首装场景（空 cwd + 全部从远端下载）实测**：本次得到 **290/310** —— 20 条下载失败（`EOF` / `TLS handshake timeout`，全部是网络层错误，非规则内容问题），耗时约 10 分钟。**Q-02 的修复已生效**：日志新增
  `WARN 首次安装部分规则落盘失败 failed=20 detail="[freefarm：无法连接规则库… qd-2dfan… totheglory…]"`（20 个 id 全部可读）。
- **自愈验证**：随后手动 `daily-check?force=1` → `pending new=20 outdated=3`，`apply-pending` → `{added:20, updated:3, failed:0, ruleCount:310}`，`data-qa/rules` = **310**，`/api/sites` = **310**。即失败项不会永久丢失，可补齐到 310/310。
  - `outdated=3`（audiences/hdhome/pthome 1.0.0→1.0.1）是**测试期间远端仓库真实发布**导致（manifest `updatedAt` 07:31Z，作者在 15:31 左右更新了这 3 条），不是 Q-01 复发；当前内置包也已同步为 1.0.1，因此新装比对为 0 差异。
- **由此产生一条新的建议级风险（Q-07，见 §11）**：首装弱网会静默少装若干条，且首装分支会清空 pending + 标记当天已检查，用户当天不会再被自动提示，只能手动点「任务/规则更新」或等次日。

### 10.3 结论

**Q-01 定点复核通过，建议发布。** 判定项 ①②③④ 全部符合预期，ourbits 误报已消失，站点数与版本未受影响。

### 10.4 复核期间发现的两件事（不影响 Q-01 结论，但需主理人知晓）

1. **工作树已被改为 2.0.2 并有新增功能**：`cmd/main.go:29` 现为 `const version = "2.0.2"`，接口 `/api/settings`、`/api/overview`、启动日志均已是 `2.0.2`；`cmd/main.go:63` 新增 `backfillAccountFP`（启动日志「已回填任务绑定与账号指纹」）。文件 mtime：`cmd/main.go` 15:41:48、`internal/server/server.go` 15:42:52。这超出 2.0.1 验收范围 —— 因此本次定点复核的结论只对"Q-01 行为"负责。**发布前请确认：本轮发 2.0.1 还是 2.0.2**；若发 2.0.2，C1 的五处一致性需按 2.0.2 重新签一次字（当前接口侧已一致，前端三处均读接口，风险低，但仍建议复跑 §3 的 C1 断言）。
2. **构建与编辑并发**：15:40 我用 `go run` 时遇到一次瞬时编译失败 `internal\server\server.go:403:3: declared and not used: sp`，随后 15:44 `go build ./...` 通过、二进制快照也正常启动。判断为工程师正在保存文件造成的瞬时状态，**不是缺陷**；但发版打包必须在编辑停止后重新构建，避免打进半成品。

---

## 11. 追加建议（定点复核新发现）

### Q-07【建议 · 路由至工程师/主理人】首装弱网"静默少装"后当天无自动补装

- 现象：真首装（空本地规则库）实测 290/310，20 条因 `EOF`/`TLS handshake timeout` 失败；首装分支（`internal/server/rules.go:160-180`）随后仍 `SetSetting("rulesPending","")` 并写 `rulesCheckedDay=今天`，于是当天再打开页面只会命中日界守卫（`checkedNow=false`），不会自动重试。
- 影响：用户首日实际可用站点比预期少（本次 20/310 ≈ 6%），且没有提示；点「任务/规则更新」或次日才会补。
- 建议（任选，均不改变 PRD 的交互约定）：
  1. `Apply` 内对失败项做**一次内联重试**（失败多因瞬时 EOF/握手超时，重试成功率较高）；
  2. 首装分支若 `len(ar.Failed) > 0`，**不写 `rulesCheckedDay`**（让下一次页面打开/定时器重试），或把失败项写成 pending 以弹窗告知；
  3. 首装失败数 > 0 时仍保持静默，但把 `failed` 计入设置页「当前规则」旁的提示（不新增弹窗）。
- 严重度：建议级（可自愈、有手动入口），但建议排进下一个补丁。

### Q-08【说明 · 非缺陷】远端规则库在测试期间被真实更新

manifest `updatedAt` 从 `05:30Z` 变为 `07:31Z`，audiences/hdhome/pthome 升到 1.0.1。测试中出现的"3 条修改"来源于此，非代码问题；也提醒：**任何"首装 0 差异"的结论都与远端某一时刻绑定**。
