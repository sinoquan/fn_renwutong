# 任务通 v2.0.2 增量架构设计与任务分解

> 文档性质：**增量设计**。只覆盖 2.0.1 → 2.0.2 的改动。
> 上游输入：`deliverables/software-company/prd-v2.0.2.md`（C1~C9）
> 前置设计：`design-v2.0.1.md`（已冻结）
> 作者：架构师 高见远　　读者：工程师 / 测试
> 工程：`F:/renwutong/app`（Go 1.23 + 标准库 ServeMux + SQLite/modernc（无 cgo）+ Vue3/Vite）

---

## 0. 决策摘要（先给结论，后面是论证）

| # | 硬问题 | 结论 | 一句话理由 |
| --- | --- | --- | --- |
| 1 | 站点→任务映射 | **Site 保持单例**，`RuleSite` 内部按 `taskKey` 分派；通过**可选接口** `TaskRunner` / `TaskProvider` 暴露能力，**不改 `Site` 接口签名、不改注册表结构** | `reg.All()` 有 5 处消费点（站点库、verify、overview 计数、ruleCount、启动日志），拆实例会让"341 站点"契约与首页/验证页统计同时失真 |
| 4 | 结果存哪 | **新表 `run_results`**，不塞 `runs` 的 JSON 列 | 差值查询要"同任务同字段最近两次成功值"，索引一条 SQL 就能出；JSON 列只能全表扫 + 没法定向清理 |
| 5 | 任务模型迁移 | `task_key`/`task_kind`/`account_fp`/`rule_state` 四列 + **部分唯一索引**；`account_fp` 由 `cmd/main.go` 带 key 回填（migrate 里没有 keyring）；**站点后来升级出 `tasks[]` 时老任务要运行时改绑**（§8.2） | SQLite 不能给已有表加 UNIQUE 约束，只能建唯一索引；回填必须在能解密的地方做；不改绑会让 41 条老任务集体误判"规则已下架" |
| 6 | 调度与失败隔离 | **调度器零改动**（每条 task 本就是独立行、独立 `next_run_at`、独立 `busy` 槽）；`not_login` 用**查询期聚合**、不落站点级状态；`rule_missing` **不落库**、运行时判定 | 现结构天然隔离；站点级状态一旦落库就必须回答"何时清除"，而清除时机同样观测不到 |

### 0.1 PRD 定稿（422 行）核对表

本设计**已是按 422 行定稿版写的**（PRD mtime 15:28，早于本文档生成时间）。六处变动逐条对账：

| # | PRD 定稿口径 | 本设计落点 | 状态 |
| --- | --- | --- | --- |
| 1 | §2.4 `coupon` 只承诺 Web 端 DevTools 可复现的接口；**本版只要求"格式支持 + 示例片段可加载"，不要求线上可用规则** | §3.2 校验器接受 `type: coupon`；§12 批次 3 明确"coupon 真实线上规则延到 2.0.3"；T05 只用 `coupon-demo.yaml` 验格式 | ✅ 未排成必落地 |
| 2 | §2.2 / §3.3 `defaultTask` 不填时**优先 `type=checkin`，没有才 `tasks[0]`** | §3.2 `resolveTasks` 第 4 步；§8 绑定同步；T01 完成判据"`defaultKey=="checkin"`" | ✅ |
| 3 | §⑤ C4 唯一约束 `(siteId, account_fp, taskKey)`；`account_fp` 口径"有 username/uid 就哈希它，只有 cookie 才哈希 cookie 内容，无凭据空串"；**禁止按 `Task.name` 判重**；**改凭据必须重算并重走校验、冲突要明确提示** | §4.4 算法（顺序与 PRD 一致）；§5.4/§5.6 创建与编辑两处都重算+查重；改名路径**不碰** `account_fp` | ✅ |
| 4 | §3.3 行 3：站点后来升级为 `tasks[]` → 老任务**改绑**到 `defaultTask`/checkin 那条，并同步 `task_kind`，**只改绑定不改用户设置** | §8.2 新增 `SyncTaskBindings()` | ⚠ **本版补齐**（初稿漏了"改绑"，只写了"不需要迁移"，见下方 §8.2） |
| 5 | C9 保留期 **60 天** | §4.1 索引设计、风险⑨清理 SQL、§5.5 详情不依赖超期数据 | ✅ |
| 6 | 310 条规则零修改、41/42 个任务升级后照常跑 | §3.1 强制共用 `runSteps`、§9 风险①、T01/T05 判据 | ✅ 硬底线 |

> 第 4 条是本次核对抓出来的**实质缺口**：初稿把"老任务绑定"当成一次性 DB 迁移就完事了，但 PRD §3.3 要求"站点后来才升级为 `tasks[]`"时**运行时改绑**。已补 §8.2，并改了 T02/T03 的负责范围。

### 0.2 与口头裁决不一致的两点 —— 现已按 PRD 定稿执行

先前提到的两处"执行偏差"，PRD 定稿后**都不再是偏差**，此处留档以免工程师困惑：

| 项 | 先前口头裁决 | PRD 定稿 | 本设计 |
| --- | --- | --- | --- |
| `account_fp` 字段优先级 | "cookie/token/passkey 优先，都没有才用 username" | **"username/uid/account/email 等稳定字段优先；只有 cookie 一类才退化为凭据内容哈希"** | 与 PRD 一致（稳定身份优先）。两个切片 `credentialKeys` / `identityKeys` 仍分开定义，便于将来一句话调序 |
| 无凭据站点 | "退化为 `name` 的哈希" | **"`account_fp = ""`，此类站点天然只允许一条任务"** | 与 PRD 一致（空串）。`name` 哈希会引入改名绕过，PRD C4⑤ 明令禁止 |

### 0.3 唯一保留的执行偏差：三个 YAML 样例不放 `rules/`

PRD C2① 要求"三个示例原样放进 `rules/` 可加载"；C3② 又要求"站点列表数量、分类统计不变（341 站点）"。

这两条在本**产品**上无法共存：`rules/` 会随 fpk 打包发到每个用户的 NAS，加 3 个文件后所有人的站点库从 341 变 344，冒出 `hdhome`（真实站缩写，可能与线上某条规则 ID 撞车）、`example-mall.com`（假域名）等条目，用户点进去会看到无法登录的站。

**裁决**：样例放 `app/rules-sample/`（不进 `rules/`、不进 `rules-extra/`、不打包），`cmd/main.go` 加 `--rules-sample-dir` 开发开关按需加载。C2① 的"可加载、可执行、可抽到全部字段"照常验收（T05 判据就是带开关跑），C3② 的 341 也保住。**若产品方坚持进 `rules/`，需要同步改 C3② 的站点数基线**，两件事必须一起改。

---

## 1. 现状与约束（设计的证据基础）

### 1.1 `reg.All()` 的五个消费点 —— 这是否决"拆实例"方案的直接证据

| 位置 | 用途 | 若站点数变 341→341×N 的后果 |
| --- | --- | --- |
| `server.go:212` `handleSites` | 站点库列表 | 同一站点重复出现 N 次 |
| `server.go:138` `handleOverview` | 首页 `siteStat.total/checkin/keepalive` | 首页"共 341 个站点"变成 400+，`capability` 统计翻倍 |
| `verify.go:46` `handleVerifyList` | 内部验证页 | 每条规则出现 N 行 |
| `rules.go:116` `ruleCount` | 设置页"规则 N 条" | 310 变 400+，用户以为规则库异常 |
| `cmd/main.go:147` | 启动日志 | 误导排障 |

另外 `scheduler` 用 `reg.Get(task.SiteID)`，`health` 用同法 → 复合 ID 方案会连带污染 `tasks.site_id`、`sites.json` 的 proxy、`site-alive.json`、`site-verify.json`。

**结论：站点在注册表里永远是一个实例。多任务只能是"站点内部的能力"，不能是"站点本身的复制"。**

### 1.2 现有执行链（必须被复用，不能复制）

```
scheduler.runTask(ctx, task, trigger)
  └─ reg.Get(task.SiteID) → Site
       └─ site.Run(ctx, fields)          ← 唯一执行入口
            └─ RuleSite.Run: for step in pack.Steps { 发请求 → bodies[] }
                 └─ judgeAll(bodies, lastBody, pack.Check) → RunResult
       └─ st.InsertRun(run) / FinishRun(...)
```

`RuleSite.Run` 里已有：cookie jar、`{{var}}` / `{{key|default("x")}}` 展开、`hostsFor` 白名单、Cloudflare JS 挑战识别、人机验证识别、`judgeAll` 多步判定。**这 400 行是 310 条规则能跑通的全部原因**，重构时绝对不能"照着抄一份"。设计强制它被抽成公共函数，两条路径共用（见 §3.1）。

另外：`rule.go:284-302` 有一段**重复的 Cloudflare 挑战代码块**（同一段写两遍），抽取时顺手删一份。

---

## 2. 问题 1 详解：站点→任务的映射

### 2.1 方案对比

| 方案 | 做法 | 判定 |
| --- | --- | --- |
| A. 拆实例 | `main.go` 注册时对每个 `tasks[]` 生成一个 `RuleSite`，ID 用 `siteId`（重复注册会互相覆盖）或 `siteId:key`（污染一切按 siteId 的关联） | ❌ 覆盖式注册只能留下最后一条；复合 ID 会打断 5 个 `reg.All()` 消费点 + `tasks.site_id` + 4 个 JSON 文件 + health check。否决 |
| B. 站内分派 | `RuleSite` 持有 `[]resolvedTask`，`Run` 时按 `taskKey` 选一个执行单元；注册表仍是 341 条 | ✅ 采纳 |

### 2.2 怎么把 taskKey 送进去 —— 不改 `Site` 接口

`Site` 接口被 4 个实现共用（`RuleSite` / `NexusSite` / `APISite` / `DemoCommunity`），改签名要动全部实现 + 调度器 + verify。所以照抄仓库里已有的 `Warmer` 模式（可选接口）：

```go
// internal/sites/site.go 追加（不改 Site 本体）

// TaskRunner 是"一个站点多种任务"的实现。不实现它，
// 调度器就退回 Site.Run，行为与 2.0.1 完全一致。
type TaskRunner interface {
    RunTask(ctx context.Context, taskKey string, p map[string]string) (model.RunResult, error)
    HasTask(taskKey string) bool
}

// TaskProvider 让服务端知道这个站点声明了哪些任务。不实现它的站点
// 由服务端合成一条隐式 default 任务。
type TaskProvider interface {
    TaskSpecs() []model.TaskSpec
}

// RunTask 是调度器唯一该调的入口：有 taskKey 且站点支持就走分派，
// 否则退回单任务 Run。整个工程只有这一处判断。
func RunTask(ctx context.Context, s Site, taskKey string, p map[string]string) (model.RunResult, error) {
    if tr, ok := s.(TaskRunner); ok && taskKey != "" {
        return tr.RunTask(ctx, taskKey, p)
    }
    return s.Run(ctx, p)
}
```

调度器只改一行：`result, err = site.Run(cctx, fields)` → `result, err = sites.RunTask(cctx, site, task.TaskKey, fields)`。

**为什么不用「`Run` 读 `p["__taskKey"]`」这种偷懒法**：凭据 map 是用户数据，往里塞保留键会被 `{{}}` 展开逻辑误伤（`{{__taskKey}}` 会被替换），且隐式契约没法做编译期检查。显式接口更脏一点但可测。

### 2.3 `RuleSite` 的内部结构变化

```go
type RuleSite struct {
    pack   RulePack
    client *netx.Client
    tasks  []resolvedTask   // 加载期解析一次，之后只读 → 并发安全
    warn   []string         // 校验警告，加载时 slog.Warn 一条汇总
}

type resolvedTask struct {
    Key     string
    Name    string
    Type    model.TaskType   // 7 枚举之一（已降级）
    Desc    string
    Steps   []StepSpec       // 与 pack.Steps 同结构
    Check   CheckSpec
    Results []resolvedResult // 已编译的抽取器规格
}
```

`RunTask(ctx, key, p)`：`rt := r.find(key)`；找不到 → 返回 `StatusRuleMissing`（见 §2.5）；找到 → 走 §3.1 的公共执行器 + §3.3 的抽取。

`Run(ctx, p)`（保留，兼容老调用点）：等价 `RunTask(ctx, r.defaultKey(), p)`。`defaultKey()` = 有 `tasks[]` 时按 `defaultTask` → 第一个 checkin → `tasks[0]`；无 `tasks[]` 时返回 `"default"`（隐式任务）。

> `verify` 页的 `verifyRun` 直接调 `Site.Run`，走的就是 `defaultTask`，语义正确无需改。

### 2.4 服务端如何知道"这个站点有哪些任务"

- `s.reg.Get(id)` 拿到 Site → 断言 `TaskProvider` → `TaskSpecs()`；不实现则合成：
  ```go
  []model.TaskSpec{{Key: "default", Name: info.Name, Type: inferTypeFromCapability(info), IsDefault: true}}
  ```
- 下发给前端的是**渲染用 schema**（`key/name/type/description/result[].{key,label,type,unit,primary,showTrend}`），**绝不下发 `steps/check/pattern/path`** —— 那是规则内部实现，泄漏出去既无必要也让作者改规则时被动。

### 2.5 新增状态常量

```go
// model.go
StatusRuleMissing = "rule_missing"   // 规则已下架：跳过调度、不计失败
```
加入 `StatusLabels` → 「规则已下架」。`api.js` 的 `STATUS_META` 同步加 `{text:'规则已下架', tone:'muted'}`，且**不加进 `BAD` 数组**（C8③ 不计入失败统计；`TaskStats` 的 SQL 白名单里也没有它，天然不计）。

---

## 3. 问题 2/3 详解：规则 v2 解析、校验、抽取引擎

### 3.1 强制重构：把执行体抽出来（兼容性的唯一保障）

```go
// internal/sites/rule.go
// runSteps 是所有规则执行的唯一实现。Run 与 RunTask 都必须走它，
// 禁止任何形式的复制粘贴——310 条老规则的兼容性靠"共用同一段代码"保证。
func (r *RuleSite) runSteps(ctx context.Context, steps []StepSpec, check CheckSpec,
    p map[string]string, warm bool) (model.RunResult, []stepResp, error)
```

- `stepResp` 保留每步的 `{Body string; Header http.Header; URL string; Code int}`，供 result 抽取按 `step` 取。
- **`Run` 与 `RunTask` 的差别只有三个入参**：`steps`/`check` 用站点级还是 task 级、`warm` 用不用。
- 抽取时**必须删掉** `rule.go:284-302` 的重复 Cloudflare 块（现有代码同一段写了两遍，第二段是死代码）。
- 其余逻辑（jar、`expand`、`hostsFor`、跳过 `accept-encoding` 等传输头、`5xx` 直接失败、`judgeAll`）**逐字不动**。

> 这是 C3「310 条零修改」的唯一可靠做法。代码评审时先看这一条：如果 `RunTask` 里出现了 `for _, step := range` 循环的副本，直接打回。

### 3.2 解析与校验（`internal/sites/rulepack_v2.go`）

```go
func resolveTasks(p RulePack) ([]resolvedTask, string /*defaultKey*/, []string /*warnings*/)
```

判定顺序（照写，别调换）：

1. `len(p.Tasks) == 0`：站点级 `Steps` 为空 → 返回 `nil`（保持现状"规则包未定义请求步骤"）；否则合成一条 `{Key:"default", Name:p.Name, Type:inferType(p.Steps), Steps:p.Steps, Check:p.Check, Results:nil}`，`defaultKey="default"`，warnings 为空（**旧规则不该产生任何警告噪音**）。
2. 有 `tasks[]`：**忽略站点级 `steps/check`**（PRD §3.1 行 2），不报错。
3. 逐条校验，**失败只跳过该条**：
   | 检查 | 不通过的处理 |
   | --- | --- |
   | `key` 匹配 `^[a-z0-9_]{1,32}$` | 跳过该 task + warning |
   | `key` 与已收集的重复 | 跳过后者（取第一条）+ warning |
   | `name` 空 | 用 `key` 兜底（不跳过） |
   | `type` 不在 7 枚举 | **降级 `custom`**，不跳过（PRD 明确） |
   | `steps` 为空 | 跳过 + warning |
   | `check` 三个列表全空 | 跳过 + warning（否则永远判 failed，等于制造假故障） |
   | `result[]` 单项见 §3.4 | 跳过该项，**不影响 task 执行** |
4. `defaultKey`：`p.DefaultTask` 命中某个 key → 用它；否则第一个 `type==checkin`；再否则 `tasks[0]`。
5. 全部 task 都被跳过 → 返回 `nil` + warnings（该站点变成"规则未定义请求步骤"，与现状同类行为）。

**YAML 未知键**：`yaml.v3` 默认忽略未知字段，**不要**加 `KnownFields(true)`（PRD §3.1 行 5 要求前向兼容）。

### 3.3 type 推断（无 `tasks[]` 的旧规则，`internal/sites/tasktype.go`）

复用现成函数，别新写关键词表：

```go
func inferType(steps []StepSpec) string {
    for _, st := range steps {            // 1. 任一步命中签到关键词
        if LooksLikeCheckin(st.URL) { return model.TypeCheckin }
    }
    allGetHome := len(steps) > 0
    for _, st := range steps {            // 2. 全 GET 且都指向根/首页
        if strings.ToUpper(defaultStr(st.Method, "GET")) != "GET" { allGetHome = false; break }
        if u, err := url.Parse(st.URL); err != nil || (u.Path != "" && u.Path != "/") ||
           u.RawQuery != "" { allGetHome = false; break }
    }
    if allGetHome { return model.TypeKeepalive }
    return model.TypeCustom
}
```
`LooksLikeCheckin` 已实现"去协议+去域名+关键词匹配"，关键词表就是 PRD §3.2 列的那批，直接用。

### 3.4 `result[]` 校验与抽取器（`internal/sites/extract.go`）

**校验**（逐项，失败只丢该项）：

| 检查 | 不通过 |
| --- | --- |
| `key` 匹配 `^[a-z0-9_]{1,32}$` | 丢 |
| `label` 空 | 用 `key` 兜底 |
| `type` 不在 `number/money/percent/date/duration/text` | 降级 `text` |
| `from` 不在 `body/header/json/url` | 丢 |
| `from ∈ {body,header,url}` 且 `pattern` 空 → 丢；`pattern` 编译失败 → 丢 | 丢 |
| `regexp.NumSubexp() != 1` | **丢**（PRD 硬要求"必须且只能 1 组"） |
| `from=header` 且 `name` 空 → 丢；`from=json` 且 `path` 空 → 丢 | 丢 |
| `step` < 0 或 ≥ len(steps) | **回退到最后一步** + warning（不丢：回退后大概率仍能取到值，丢掉会让作者困惑） |
| 多个 `primary: true` | 只保留第一条，其余降级 `false` + warning |

**四个抽取器统一接口**：

```go
type extractor interface {
    // extract 返回 (数值, 是否解析成数字, 展示文本, 原始匹配文本, 是否取到)
    extract(resps []stepResp) (num float64, hasNum bool, text, raw string, ok bool)
}
```

| from | 实现要点 |
| --- | --- |
| `body` | 取第 `step` 步响应。**先匹配 raw body，不中再匹配 `htmlToText(body)`** —— 与 `judgeAll` 的双跑策略一致，否则被标签/实体夹断的数字抽不到。取 `FindStringSubmatch()[1]` |
| `header` | `resp.Header.Get(name)`（net/http 保证大小写不敏感）→ 有 `pattern` 则跑正则取 group1，无 pattern 则整值 |
| `json` | 手写点路径：`strings.Split(path,".")`，逐段在 `map[string]any`/`[]any` 里走，纯数字段当数组下标。**不引入 JSONPath 库**（PRD 明确）。叶子值转字符串：`float64` 整数且 <1e15 时按整数打印（避免 `1234` 变成 `1234.000000`） |
| `url` | 对第 `step` 步 `resp.Request.URL.String()` 跑正则 |

**统一铁律**（C7② 硬要求）：`ok == false` → **不写这条结果**，绝不写 `0` 或 `""`。写 0 会让"较上次"变成假跌停，比不显示更糟。

**数值清洗** `parseNumber(raw string) (float64, bool)`：

```
1. TrimSpace，去掉前置 "+"（保留 "-"）
2. 去掉千分位逗号：1,234 → 1234
3. 末尾单位：万/w/W → ×1e4；亿 → ×1e8；k/K → ×1e3（仅当单位在末尾且前面是数字）
4. 去掉尾部 %（type=percent）
5. strconv.ParseFloat；失败返回 ok=false
```
`1.2万 → 12000`、`1,234 → 1234`、`+12 → 12`、`12GB → 失败（原样作文本）`。
不判 `type` 决定要不要清洗 —— **只要能解析成数字就存数值**，`type` 只决定前端怎么格式化（避免"作者把 type 写成 text 就丢了数值"这种规则侧事故）。

**写入**：`value_num`（解析成功才非 NULL）、`value_text`（始终写原文清洗后的文本）、`raw`（正则 group1 原文 / JSON 叶子原文，供"原始响应"TAB 的对照表）。

### 3.5 抽取时机（决定"差值"能不能算对）

**只在 `status ∈ {success, already}` 时抽取并落 `run_results`。** 失败执行、`not_login`、`manual`、`rule_missing` 一律不跑抽取。

理由：C7④ 要求"与上一次**成功**执行比较"。若失败也写结果，就要在查询侧额外过滤，且失败响应里抽到的数字（错误页的"0 积分"）会污染趋势。定在写入侧最干净，查询侧 SQL 也随之简化成"按 id DESC 取前两条"。

---

## 4. 数据模型

### 4.1 DDL

```sql
-- tasks：v3 新增四列（SQLite 的 ADD COLUMN 带常量默认值即可）
ALTER TABLE tasks ADD COLUMN task_key   TEXT NOT NULL DEFAULT 'default';  -- 规则里 tasks[].key；老任务='default'
ALTER TABLE tasks ADD COLUMN task_kind  TEXT NOT NULL DEFAULT '';         -- 冗余缓存的 type，启动时同步
ALTER TABLE tasks ADD COLUMN account_fp TEXT NOT NULL DEFAULT '';         -- 账号指纹，16 hex；无凭据站=''
ALTER TABLE tasks ADD COLUMN rule_state TEXT NOT NULL DEFAULT '';         -- '' | 'missing'（规则已下架）

-- 唯一约束：SQLite 不能给已有表加 UNIQUE，只能建（部分）唯一索引。
-- 部分索引的 WHERE 让 rule_state 之类不影响，且将来若引入空 task_key 也不会被误拦。
CREATE UNIQUE INDEX IF NOT EXISTS uq_task_site_acct_key
  ON tasks(site_id, account_fp, task_key)
  WHERE task_key <> '';

-- 结果明细：新表，不塞 JSON 列
CREATE TABLE IF NOT EXISTS run_results (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id     INTEGER NOT NULL,
  task_id    INTEGER NOT NULL,
  site_id    TEXT    NOT NULL DEFAULT '',
  key        TEXT    NOT NULL,
  value_num  REAL,                               -- 解析成数字才有值；NULL ≠ 0，这是刻意的
  value_text TEXT    NOT NULL DEFAULT '',
  raw        TEXT    NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_rr_run      ON run_results(run_id);
CREATE INDEX IF NOT EXISTS idx_rr_task_key ON run_results(task_id, key, id DESC);
```

驱动是 `modernc.org/sqlite v1.34.5`（SQLite 3.4x），**部分索引（3.8+）与窗口函数（3.25+）都支持**，无需降级写法。

**为什么 `value_num` 允许 NULL 而不是 `DEFAULT 0`**：C7② 的核心是"抽不到不写键"，而"抽到了 0"必须能与"没抽到"区分。用 NULL 表示"无值"是唯一可靠表达，前端 `v == null` 判断即可。

### 4.2 `run_results` vs `runs.results_json` 的量化对比

| 维度 | 新表（采纳） | JSON 列 |
| --- | --- | --- |
| 取"本任务每字段最近两次成功值" | `idx_rr_task_key` + 窗口函数，单次索引扫描 | `json_extract` 全表扫 + 无法索引 → 每开一个详情面板扫 60 天数据 |
| C9 按 60 天清理 | `DELETE FROM run_results WHERE run_id IN (SELECT id FROM runs WHERE started_at<?)` 走 `idx_rr_run` | 与 runs 同删，但历史大 JSON 行长期占页 |
| 原始响应 TAB 的"匹配值对照" | `raw` 列直读 | 解析 JSON 再取 |
| 日增量（41 任务 × 均 3 字段） | ~123 行/天，60 天 ≈ 7.4k 行（<1MB） | 同量级 |
| 迁移风险 | 纯新增表，零风险 | 改 runs 结构，影响备份/导出 |

**结论**：新表的唯一代价是多一张表、多一次 INSERT（同事务批量），换来的索引能力是刚需。

### 4.3 迁移与 `account_fp` 回填（关键顺序）

`store.migrate()` 里**没有 master key**（keyring 在 `cmd/main.go` 加载），所以回填必须分两段：

```
store.migrate()（幂等，每次启动都跑，只在 v<3 时标记版本）
  ① CREATE schema（新表/新索引）
  ② ALTER TABLE × 4（重复执行报错 → 忽略，照现有 v2 的写法）
  ③ PRAGMA user_version = 3

cmd/main.go（拿到 key 之后）
  ④ if GetSetting("account_fp_backfilled") == "1" → skip
  ⑤ 遍历 st.ListTasks()：解密 fields → AccountFingerprint() → st.SetTaskIdentity(id, key, fp)
     · 老任务 task_key 已是 'default'（列默认值），无需再写
     · 解密失败（cred_unreadable）→ fp 留空，记日志，绝不阻断启动
  ⑥ 建唯一索引（见下），失败只 Warn
  ⑦ SetSetting("account_fp_backfilled", "1")
```

**唯一索引的建法要包一层容错**：

```go
if _, err := st.ExecRaw(`CREATE UNIQUE INDEX IF NOT EXISTS uq_task_site_acct_key
        ON tasks(site_id, account_fp, task_key) WHERE task_key <> ''`); err != nil {
    // 已有的多账号数据可能撞索引（同站点两条老任务、凭据相同/都为空）
    slog.Warn("唯一索引建立失败，降级为服务层校验", "err", err)
}
```
降级后由 `handleCreateTask` / `handlePatchTask` 里的显式查重兜住（`SELECT COUNT(*) FROM tasks WHERE site_id=? AND account_fp=? AND task_key=?`），行为一致，只是少了数据库兜底。

> **现网实测**：`data/renwutong.db` 里 41 条任务、**同站点多任务 0 组**、`user_version=2`。所以本次升级不会撞索引。但设计必须容错 —— 用户的 NAS 上可能有同站多账号（PRD A4 的立论就是这个）。

### 4.4 `account_fp` 算法（`internal/server/account.go`）

```go
var credentialKeys = []string{"cookie", "token", "access_token", "passkey", "api_key", "session"}
var identityKeys   = []string{"username", "uid", "account", "email", "user"}

// AccountFingerprint 从解密后的凭据派生账号指纹（16 hex）。
// 绝不使用 Task.name —— 用户改名就能绕过唯一约束。
func AccountFingerprint(fields map[string]string) string {
    for _, group := range [][]string{credentialKeys, identityKeys} {   // ← 想回退到"凭据优先"只需对调这两组
        var parts []string
        for _, k := range group {
            if v := strings.TrimSpace(fields[k]); v != "" {
                parts = append(parts, k+"="+normalizeForFP(v))
            }
        }
        if len(parts) > 0 {
            sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
            return hex.EncodeToString(sum[:8])   // 8 字节 = 16 hex
        }
    }
    return ""   // 无凭据站：天然只允许一条任务（PRD §C4.3）
}

// normalizeForFP 去掉对稳定性无意义的抖动：cookie 里的空白与末尾分号、
// 大小写（仅 identity 类）、全角空格。不裁剪内容本身。
```

**重算时机**（PRD 明确要求）：
- `POST /api/tasks`（创建）：算 → 查重 → 冲突返回 409。
- `PATCH /api/tasks/{id}` 且 `fields` 非空：重算 → 查重（排除自身）→ 冲突返回 409 并说明"该账号的「X」任务已存在"；成功则连同 `fields_enc` 一起落库。
- `fields` 为空的 PATCH（改名/改时段）：**不动 `account_fp`**，改名因此绕不过判重（C4⑤ 验收点）。

---

## 5. 接口契约

统一错误体沿用 `{"error":"人话原因"}`。**所有既有字段名一律不改，只增字段**（旧 dist 兼容）。

### 5.1 `GET /api/sites`（改：只增字段）

`item` 追加：

```jsonc
{
  "tasks": [                                  // 该站点声明的任务（渲染 schema，不含 steps/check）
    { "key": "checkin", "name": "每日签到", "type": "checkin",
      "description": "打开 attendance.php 完成每日签到", "isDefault": true,
      "result": [ { "key":"streak","label":"连续签到","type":"number","unit":"天",
                    "primary":true,"showTrend":true } ] }
  ],
  "taskKeys": ["checkin", "reward"],          // 该站点"已添加"的 taskKey（来自 DB，去重）
  "multiTask": true                           // len(tasks) > 1
}
```

**老字段语义必须逐字保持**：`hasTask`/`enabled`/`lastStatus`/`lastMessage`/`lastRunAt` 仍表示"该站点的一条任务"。多条时的取值规则 = **与现状完全一致**（现状 `for _, t := range tasks { bySite[t.SiteID]=t }` 遍历的是 `ListTasks()` 的 `created_at DESC` 顺序，最终留下的是**最早创建**那条）。工程师必须保留这个遍历顺序，否则站点卡片显示的状态会与 2.0.1 不一致。

### 5.2 `GET /api/task-types`（新）

C1① 要求后端下发枚举，前端不硬编码文案。

```jsonc
{ "types": [
  { "type":"checkin",  "label":"签到",   "tone":"blue",   "defaultRuns":1, "defaultWindow":["03:00","05:00"] },
  { "type":"login",    "label":"模拟登录","tone":"cyan",   "defaultRuns":1, "defaultWindow":["03:00","05:00"] },
  { "type":"reward",   "label":"领积分", "tone":"gold",   "defaultRuns":1, "defaultWindow":["05:00","07:00"] },
  { "type":"game",     "label":"游戏",   "tone":"purple", "defaultRuns":2, "defaultWindow":["08:00","22:00"] },
  { "type":"coupon",   "label":"领券",   "tone":"orange", "defaultRuns":1, "defaultWindow":["09:00","11:00"] },
  { "type":"keepalive","label":"保活",   "tone":"gray",   "defaultRuns":1, "defaultWindow":["03:00","05:00"] },
  { "type":"custom",   "label":"自定义", "tone":"slate",  "defaultRuns":1, "defaultWindow":["03:00","05:00"] }
] }
```
`tone` 是 CSS class 名（`.tt-blue` 等），不传色值 —— 主题换色时前端一处改。

### 5.3 `POST /api/tasks`（改：支持批量）

```jsonc
// 请求（单条与批量共用一个端点，老调用方只传 name 时行为不变）
{
  "siteId": "hdhome",
  "name": "主号",                    // 可选；仅用于用户区分，不参与判重
  "fields": { "cookie": "..." },
  "windowStart": "03:00", "windowEnd": "05:00", "runsPerDay": 1,
  "simulateLogin": false,
  "tasks": [                         // 新增：勾选的任务列表
    { "key": "checkin" },            // name 可省略，缺省取 tasks[].name
    { "key": "reward", "name": "魔力" }
  ]
}
```

- `tasks` 缺省 → 等价 `[{ key: <defaultKey> }]`（**2.0.1 的前端不带这个字段，必须能跑**）。
- 响应：
  ```jsonc
  { "ids": [12, 13], "created": 2, "nextRunAt": 1748700000,
    "skipped": [ { "key":"game", "reason":"该类型任务已存在" } ] }
  ```
- 冲突：**任一条冲突则整批 409**，`{"error":"该账号的「每日签到」任务已存在"}`（PRD C5⑤ 与 C4② 同口径，前端整体提示比部分成功更好理解）。
- 事务：`BEGIN` → 建 N 条 → 加密一次（N 条共用同一份 `fields`，**AAD 是 taskId**，所以仍要逐条加密，但**解密/校验只做一次**，满足 C5③"只有 1 个凭据解密开销"）→ `COMMIT`。
- 时段/次数（C5）：按所选任务类型的 `defaultRuns` 取**最大值**、时段取第一条的默认值；请求里显式给了 `runsPerDay/windowStart/windowEnd` 就用请求值。实现放在前端算好再传更简单 —— 后端只做校验与兜底（`runsPerDay<=0 → 1`）。

### 5.4 `GET /api/tasks`（改：只增字段）

`Task` 追加（`model.Task` 上直接加 json tag）：

```jsonc
{
  "taskKey": "checkin",
  "taskKind": "checkin",
  "taskKindLabel": "签到",                // 后端已下发枚举，列表直接能显示
  "ruleMissing": false,                   // 实时判定，不落库
  "credWarning": false,                   // 同站点其他任务 not_login → 提示"凭据可能已失效"
  "primary": {                            // 主数值（C7③ 要求列表行内可见）
    "label": "连续签到", "text": "12", "unit": "天", "num": 12, "hasNum": true
  }
}
```

- `primary` 取该任务**最近一次成功**的 `primary:true` 字段；无则 `null`。
- `credWarning`：**查询期聚合**。先算 `siteNotLogin[siteID] = 该站点任意任务 last_status=='not_login' && last_run_at > now-24h`，再对同站点**其他**任务置 `credWarning=true`。**不改 DB 状态**（C8④ 明确"不自动改其状态"）。
- `ruleMissing`：`reg.Get(siteId)` 不存在 OR `TaskRunner.HasTask(taskKey)==false` → `true`。**实时算**，规则更新后立即生效，无需迁移标记。

> 每条任务都要 `reg.Get` + `HasTask`，`HasTask` 是内存里对 `[]resolvedTask` 的线性查找（最多 7 条），41 条任务 × 7 = 可忽略。**不要**为此加缓存。

### 5.5 `GET /api/tasks/{id}/detail`（新）

详情面板一次拿全，避免 4 个请求。

```jsonc
{
  "task": { /* 同 /api/tasks 单条 */ },
  "spec": {
    "key": "checkin", "name": "每日签到", "type": "checkin", "typeLabel": "签到",
    "description": "打开 attendance.php 完成每日签到",
    "ruleVersion": "2.0.0",
    "result": [ { "key":"streak","label":"连续签到","type":"number","unit":"天",
                  "primary":true,"showTrend":true } ]
  },
  "latestRun": { "id":88, "status":"success", "message":"执行成功",
                 "trigger":"schedule", "startedAt":1748700000, "durationMs":820,
                 "detail":"[HTTP 200 · https://...] ..." },
  "latestSuccess": {                       // 最近一次成功执行的结果（不是最近一次执行）
    "runId": 88, "startedAt": 1748700000,
    "results": [ { "key":"streak","num":12,"hasNum":true,"text":"12","raw":"12" } ]
  },
  "prevSuccess": { "runId": 74, "startedAt": 1748613600,
    "results": [ { "key":"streak","num":9,"hasNum":true,"text":"9","raw":"9" } ] },
  "runs": [ /* 默认 20 条，字段同 model.Run */ ],
  "stats7d": { "ok": 5, "bad": 1, "rate": 0.83 }
}
```

三种"空"的语义必须分清（前端据此决定显示什么）：

| 字段 | 为 null 的含义 | 前端表现 |
| --- | --- | --- |
| `spec` | 规则里没这条 key（`ruleMissing`） | 顶部提示「规则已下架」，结果区显示「该任务的规则已下架」 |
| `latestSuccess` | 从未成功过 | 结果区显示「还没有成功记录」 |
| 某 key 不在 `latestSuccess.results` 里 | 执行成功但该字段没抽到 | 「本次未取到」+「上次：值（日期）」（来自 `prevSuccess`） |

**`prevSuccess` 的 SQL**（"各 key 最近一次成功"，天然排除本次）：

```sql
WITH succ AS (
  SELECT rr.key, rr.value_num, rr.value_text, rr.raw, rr.run_id, r.started_at,
         ROW_NUMBER() OVER (PARTITION BY rr.key ORDER BY rr.run_id DESC) AS rn
  FROM run_results rr JOIN runs r ON r.id = rr.run_id
  WHERE rr.task_id = ?1 AND r.status IN ('success','already') AND rr.run_id < ?2
)
SELECT key, value_num, value_text, raw, run_id, started_at FROM succ WHERE rn = 1;
```
`?2` = `latestSuccess.runId`。`latestSuccess` 本身用同一条 SQL 去掉 `rr.run_id < ?2` 条件、`rn<=1` 取出。

**差值（±N）由前端算，不由后端算。** 后端只给 `latestSuccess` 与 `prevSuccess` 两组值 —— 因为"±0 显示灰、无上次值不显示"是纯展示口径（C7⑤），放后端会让接口为 UI 而变形。前端：

```
diff = latest.num - prev.num          // 两边 hasNum 都为真才算
diff > 0 → `+N` 绿； diff < 0 → `-N` 红； diff == 0 → `±0` 灰
任一边缺失 / 任一非数值 → 不显示差值（不显示 +0）
```

### 5.6 `PATCH /api/tasks/{id}`（改）

- 请求体不变，追加处理：`fields` 非空 → 重算 `account_fp` → 查重（`AND id<>?`）→ 409。
- `name` 变更**不触发**重算（否则改名就能绕过判重）。
- 响应不变 `{"ok":true}`（可加 `accountChanged: true` 供前端提示"已识别为新账号"）。

### 5.7 兼容保留

`GET /api/tasks/{id}/runs`、`POST /api/tasks/{id}/run`、`POST /api/tasks/retry-failed` **一律不动**。旧 dist 仍能工作。

---

## 6. 关键时序图

### 6.1 加载期：YAML → 多任务 → 注册表仍是 341

```mermaid
sequenceDiagram
    autonumber
    participant FS as rules/*.yaml
    participant L as sites.LoadRuleDir
    participant RS as RuleSite
    participant REG as sites.Registry
    participant M as cmd/main.go
    participant ST as Store

    FS->>L: 逐文件 ReadFile + yaml.Unmarshal → RulePack
    L->>RS: NewRuleSite(pack, client)
    RS->>RS: resolveTasks(pack) → []resolvedTask, defaultKey, warnings
    alt 有 tasks[]
        Note over RS: 每条 task 独立校验<br/>坏的只跳过那一条
    else 无 tasks[]
        RS->>RS: 合成 {Key:"default", Type:inferType(steps)}
        Note over RS: 与 2.0.1 完全等价
    end
    RS-->>L: 1 个 RuleSite（内含 N 个执行单元）
    L->>REG: Register(site)  ← 键仍是 siteID，341 条不变
    M->>ST: ListTasks()
    loop 每条老任务
        M->>ST: 解密 fields → AccountFingerprint()
        M->>ST: SetTaskIdentity(id, task_key='default', account_fp)
    end
    M->>ST: CREATE UNIQUE INDEX uq_task_site_acct_key（失败仅 Warn）
    M->>ST: SetSetting("account_fp_backfilled","1")
    M->>M: srv.SyncTaskBindings()
    loop 每条任务
        M->>REG: Get(siteId) → specsFor(site)
        alt task_key 命中 specs
            M->>ST: SetTaskIdentity(id, key, kind=spec.Type)  ← 只刷 type 缓存
        else task_key=='default' 但站点已有 tasks[]
            M->>ST: SetTaskIdentity(id, defaultKeyOf(site), kind)  ← 改绑
            Note over M,ST: 只改 task_key/task_kind<br/>enabled/时段/次数/凭据 一个字节不动
        else 真的不存在
            Note over M: 不写库 → 由 rule_missing 逻辑处理
        end
    end
    Note over REG: reg.All() 仍返回 341<br/>站点库/verify/overview/ruleCount 全部零改动
    Note over M,REG: 规则热加载后（apply/apply-pending）<br/>同样再调一次 SyncTaskBindings()
```

### 6.2 执行期：一条任务 → 该 task 的 steps → 判定 → 抽取 → 落库

```mermaid
sequenceDiagram
    autonumber
    participant SCH as scheduler
    participant REG as Registry
    participant RS as RuleSite
    participant NET as 站点
    participant ST as Store

    SCH->>ST: ClaimDue()（WHERE 不变，含 rule_state 不影响）
    SCH->>REG: Get(task.SiteID)
    alt 站点不存在
        SCH->>ST: FinishRun(failed,"站点已下架")
    else 存在
        SCH->>RS: sites.RunTask(site, task.TaskKey, fields)
        alt 站点不实现 TaskRunner 或 taskKey==""
            RS->>RS: Run(ctx, fields)  ← 老路径，行为逐字不变
        else taskKey 不存在于 resolvedTasks
            RS-->>SCH: RunResult{Status:"rule_missing"}
            Note over SCH: 不打网络、不计失败<br/>next_run_at 照常推进
        else 命中
            RS->>RS: runSteps(ctx, rt.Steps, rt.Check, p)
            loop 每个 step
                RS->>NET: 请求（jar / expand / hosts 白名单）
                NET-->>RS: body + header + finalURL（存 stepResp）
            end
            RS->>RS: judgeAll(bodies, lastBody, rt.Check) → status
            alt status ∈ {success, already}
                RS->>RS: extractAll(rt.Results, stepResps) → []ResultValue
                Note over RS: 抽不到就不产生该项<br/>绝不写 0 / 空串
            else 其他状态
                Note over RS: 不抽取（失败页的"0 积分"<br/>会污染趋势）
            end
            RS-->>SCH: RunResult{Status, Message, Detail, Results}
        end
        SCH->>ST: InsertRun(run) → runId
        opt 有 Results
            SCH->>ST: InsertRunResults(runId, taskID, siteID, Results)  ← 同事务
        end
        SCH->>ST: FinishRun(status, message, next, day, inc)
    end
```

### 6.3 抽屉批量添加：勾 3 条 → 一次建 3 条 → 拒绝改名绕过

```mermaid
sequenceDiagram
    autonumber
    participant U as 用户
    participant D as SiteDrawer
    participant API as POST /api/tasks
    participant KEY as Keyring
    participant ST as Store

    U->>D: 填 Cookie，勾选「签到」「领魔力」「游戏」
    D->>D: runsPerDay = max(1,1,2) = 2；时段取第一条默认
    D->>API: {siteId, name, fields, tasks:[{key:checkin},{key:reward},{key:game}]}
    API->>API: site.reg.Get → TaskProvider.TaskSpecs()
    API->>API: 校验每个 key 存在于 TaskSpecs；未知 key → 400
    API->>KEY: 解密/校验凭据（一次）
    API->>API: fp := AccountFingerprint(fields)
    API->>ST: 查重 (site_id, fp, task_key) IN (…3 个 key…)
    alt 任一已存在
        ST-->>API: 冲突
        API-->>D: 409 {"error":"该账号的「每日签到」任务已存在"}
        D->>U: toast，不创建任何一条
    else 全部可用
        API->>ST: BEGIN
        loop 每个 key
            API->>ST: CreateTask(..., task_key=key, account_fp=fp)
            API->>KEY: Encrypt(taskId, k, v)  ← AAD 是 taskId，必须逐条
            API->>ST: UpdateTaskFields(id, enc)
            API->>ST: FinishRun(id,"","",next,day,0)
        end
        API->>ST: COMMIT
        API-->>D: {"ids":[12,13,14],"created":3}
        D->>U: toast「已添加 3 个任务」
    end
    Note over U,ST: 之后用户把任务改名 → PATCH 只改 name<br/>fp 不变 → 同类型第二次创建仍被 409 拒绝
```

### 6.4 详情页：本次值 / 上次值 / 未取到

```mermaid
sequenceDiagram
    autonumber
    participant C as TaskDetailPanel
    participant API as GET /api/tasks/{id}/detail
    participant ST as Store

    C->>API: 展开某一行
    API->>ST: GetTask(id)
    API->>API: reg.Get(siteId) → spec(key,type,result[])
    API->>ST: 最近一次 run（任意状态）
    API->>ST: 最近一次成功 run_results（rn=1）
    API->>ST: 上一次成功 run_results（rn=2，run_id < latestSuccess.runId）
    API->>API: stats7d（runs 近 7 天聚合）
    API-->>C: {spec, latestRun, latestSuccess, prevSuccess, runs, stats7d}

    loop spec.result[] 每一项
        alt latestSuccess 有该 key
            C->>C: 显示值（type 决定格式）
            opt showTrend 且 prevSuccess 也有该 key 且都是数字
                C->>C: 右侧显示 +N 绿 / -N 红 / ±0 灰
            end
        else latestSuccess 缺失该 key 但 prevSuccess 有
            C->>C: 「本次未取到」+ 灰字「上次：值（日期）」
        else 两边都没有
            C->>C: 「暂无数据」
        end
    end
    Note over C: 任何分支都只影响该字段的 DOM 节点<br/>面板其余部分照常渲染（C8② 不白屏）
```

---

## 7. 前端信息架构

### 7.1 任务列表（`Tasks.vue`）

- 第二行：`站点名 · [类型徽标]`；徽标文案与颜色全部来自 `/api/task-types`（不硬编码）。
- 主数值（`t.primary`）显示在"上次结果"列下方，格式 `连续签到 12 天`；为 `null` 时不占位。
- `ruleMissing` → 该行降饱和 + 徽标「规则已下架」+ 行内提示「可删除或等待规则更新」；**不计入"异常 N"计数**。
- `credWarning` → 行内灰字「该站点凭据可能已失效」。
- 行点击 → `expandedId` toggle（同时只展开一行）；4 个图标按钮 + switch 全部加 `@click.stop`（C6④ 事件隔离）。
- 展开内容是一个 `<tr><td colspan="6">` 里挂 `<TaskDetailPanel>`，**三 TAB 状态在 panel 内部**（切 TAB 不重载行）。

### 7.2 `TaskDetailPanel.vue`（新增）

| TAB | 内容 | 空态 |
| --- | --- | --- |
| 基础信息 | ① 元信息：类型徽标 / `key` / 规则版本 ② 调度：时段、次数、下次执行、连续成功天数 ③ **主数值区**（`primary` 大号） ④ **其余字段区**（按 `result[]` 声明顺序，两列） ⑤ 稳定性：近 7 天 ok/bad/rate | 无 `result[]` → 「该任务未声明结果字段」；`ruleMissing` → 「该任务的规则已下架」 |
| 执行日志 | `runs` 时间线：时间 · 触发方式 · 状态徽标 · 耗时 · 消息，默认 20 条 + 「加载更多」 | 「还没有执行记录」 |
| 原始响应 | `latestRun.detail` 等宽滚动 + **对照表**（`latestSuccess.results[]` 的 `label / value / raw`）+ 复制按钮 | 「还没有执行记录」 |

**分区方式（对 Q7 的回答）**：不做"type → 字段组"的前端硬编码表。分区只有 3 个固定槽（元信息 / 调度 / 结果），结果区完全由 `result[]` 顺序 + `primary` 决定。理由：PRD §4.4 末尾明确"字段区不写死版式，一律按规则声明的 `result[]` 顺序 + `primary` 主数值置顶渲染；上表只是三种 type 的预期字段组合，用于给作者写规则时对齐"。若前端硬编码"PT 站显示魔力值、论坛显示金币"，作者新增字段就得改程序，直接违背 v2 规则化的初衷。

给作者的**对齐约定**（写进 README，不进代码）：

| type | 建议 result 字段组合 |
| --- | --- |
| `checkin` | `streak`(number,天,primary,showTrend) / `today_bonus`(number) / `total_days`(number) / `rank`(number) / `points`(number) / `ratio`(number) |
| `login` | `nickname`(text) / `uid`(text) / `session_expire`(date) |
| `reward` | `claimed`(number,primary) / `total`(number,showTrend) / `level`(text) |
| `game` | `result`(text,primary) / `gain`(number,showTrend) / `left_times`(number) |
| `coupon` | `coupon_count`(number,张,primary) / `max_amount`(money,元) / `expire`(date) / `saved_month`(money) |
| `keepalive` | （留空） |
| `custom` | 由作者自由声明 |

### 7.3 添加任务抽屉（`SiteDrawer.vue`）

按站点任务数分支，三条路径互不干扰：

| 条件 | 渲染 |
| --- | --- |
| `tasks.length <= 1` | **完全走现有代码路径**（`v-if="!multiTask"` 包住现有 ①② 区块，一个字符不改）→ C5① "像素级一致"靠结构隔离保证，不靠"小心别改坏" |
| `tasks.length > 1` | 凭据块之后插「② 选择任务」：每行 `[类型徽标] 任务名` + 灰字 description；已添加（在 `taskKeys` 里）→ 置灰 + 「已添加」+ 禁用；默认勾选 `isDefault` 那条 |
| 全部已添加 | 只显示「该站点的 N 个任务都已添加」+ 「关闭」，无提交按钮 |
| 提交按钮文案 | 勾 1 → 「添加任务」；勾 N → 「添加 N 个任务」 |

提交时 `runsPerDay`/时段：勾多条 → 按所选类型的 `defaultRuns` 取最大值，时段取第一条的默认值；用户可在"② 执行规则"里覆盖（该区块对多任务站点仍然显示，避免"多条任务共用一组时间"却无处调整）。

---

## 8. 问题 6 详解：调度、失败隔离、下架、凭据失效

| 关注点 | 结论 | 实现位置 |
| --- | --- | --- |
| 同站点 3 条任务互不阻塞 | **无需改动**。每条 task 是独立行：独立 `next_run_at`、独立 `busy[taskID]`、独立 `FinishRun`。`ClaimDue` 一次批量领取，逐条 `runTask` goroutine | 现状已满足，C8① 天然通过 |
| 全局并发 | 沿用 `s.sem`（`concurrency` 设置），3 条任务共享额度，不额外限流 | 不动 |
| `not_login` 是否提到站点级 | **不提**。查询期聚合 `credWarning`，不写 DB | `handleListTasks` |
| "规则已下架"判定 | **不落库**，实时 `HasTask(taskKey)`；`runTask` 命中 missing → 不联网、写 `rule_missing` 状态、`next_run_at` 照常推进 | `scheduler.runTask` + `handleListTasks` |
| 下架任务是否停用 | **不停用**（`enabled` 是用户设置，PRD 明确"不改用户设置"）。靠运行时拦截，用户可自行删除 | — |
| 下架是否计入失败 | 不计。`TaskStats` 白名单只有 `success/already` 与 `failed/not_login/manual/cred_unreadable`，`rule_missing` 不在任何一侧 | 现状 SQL 已满足 |
| 首页"今日失败"是否受影响 | 不受影响（`TodayStats` 按 `runs` 统计，缺 missing 类） | 不动 |
| 规则更新后绑定是否要迁移 | **要，且必须在运行时做**（初稿这里写错了，见 §8.2）。老任务的 `task_key='default'` 在站点升级出 `tasks[]` 之后必须**改绑**到 `defaultTask` / 第一个 checkin，否则会被误判 `rule_missing` | `SyncTaskBindings()` |

### 8.1 `task_kind` 的定位

`task_kind` 是**冗余缓存**（`taskKey → type`），用于列表筛选与徽标，**运行时判定始终以 `resolvedTask.Type` 为准，不信任 DB 缓存**。它由 §8.2 的同步函数刷新。

### 8.2 `SyncTaskBindings()` —— 老任务改绑（PRD §3.3 行 3）

**为什么必须有**：站点 A 在 2.0.1 只有站点级 `steps`，用户建了任务（`task_key='default'`）。某天规则更新，A 升级成 `tasks: [checkin, reward]`。此时 `resolvedTasks` 里没有 `default` 这个 key → 该任务被判定"规则已下架"，用户什么都不改就突然不跑了。PRD 要求的是**自动改绑到 `defaultTask`（无则第一个 checkin，再无则 `tasks[0]`）**，并同步 `task_kind`，**只改绑定、不动 `enabled/时段/次数/凭据`**。

**为什么必须落库、不能只在读取时换算**：唯一约束是 `(site_id, account_fp, task_key)`。若只在读取时把 `'default'` 解释成 `'checkin'`，DB 里仍是 `'default'`，则用户为同站点同账号再建一条「签到」（`task_key='checkin'`）时，查重查不到那行 `'default'` → **唯一约束被绕过**，出现两条同类型任务。所以改绑必须写回 DB。

```go
// internal/server/taskspec.go
// SyncTaskBindings 把"站点后来才升级出 tasks[]"的老任务绑到新的默认任务上。
// 必须幂等：每次启动、每次规则热加载后都调。只改 task_key/task_kind（绑定），
// 绝不碰 enabled / window_* / runs_per_day / fields_enc（用户设置）。
// 返回 (rebound, refreshed int)，供调用方打一行日志。
func (s *Server) SyncTaskBindings() (rebound, refreshed int) {
    tasks, _ := s.st.ListTasks()
    for _, t := range tasks {
        site, ok := s.reg.Get(t.SiteID)
        if !ok { continue }                       // 站点整条消失：沿用现有逻辑，不在这里处理
        specs := specsFor(site)                   // 不实现 TaskProvider → 合成一条 default
        byKey := indexByKey(specs)

        key, kind := t.TaskKey, t.TaskKind
        if spec, hit := byKey[key]; hit {
            kind = spec.Type                      // 命中：只刷新 type 缓存
        } else if key == "default" && len(specs) > 0 {
            key = defaultKeyOf(site)              // ← 改绑：defaultTask → checkin → tasks[0]
            kind = byKey[key].Type
            rebound++
        } else {
            continue                              // 真·下架：交给 rule_missing 逻辑
        }
        if kind != t.TaskKind || key != t.TaskKey {
            if err := s.st.SetTaskIdentity(t.ID, key, kind, t.AccountFP); err != nil {
                // 极端情况：改绑后撞唯一索引（同账号同 key 两条）。
                // 只告警不阻断——留着让用户自己删一条，绝不自动删用户数据。
                slog.Warn("任务改绑失败，保留原绑定", "task", t.ID, "site", t.SiteID, "err", err)
                continue
            }
            refreshed++
        }
    }
    return
}
```

**调用点（三个，缺一不可）**
1. `cmd/main.go`：注册表建好、`backfillAccountFP` 之后，`srv.SyncTaskBindings()` + 一行 `slog.Info("任务绑定同步完成", "rebound", n)`。**必须在回填之后**（要靠 `account_fp` 才能算唯一索引冲突）。
2. 规则热加载后：`applyPendingLocked` / `handleRulesApply` 里 `reg.Register` 循环之后，追加一次 `s.SyncTaskBindings()`。**这是"站点后来升级"的唯一触发路径** —— 不调这里，用户必须重启才生效。
3. （可选）`handleListTasks` 前不做，避免每条列表请求都写库。

**幂等性**：改绑只在 `key=='default' && default 不在 specs 里` 时发生一次；第二次调用时 `key` 已是 `checkin`，走"命中刷新 type"分支且 `kind` 未变 → 不写库。所以每 20 分钟/每次重启都调是安全的。

**边界（都要落到判据里）**
- 无 `tasks[]` 的站点：`specsFor` 合成 `default` → `byKey["default"]` 命中 → 只刷新 `task_kind`（站点 type 可能从 custom 推断成 checkin）。**不会**把老任务改绑到别处。
- 站点整条规则消失：`reg.Get` 失败 → `continue`，任务保持 `default` → 列表显示"规则已下架"/"站点已下架"，与 2.0.1 一致。
- 有 `tasks[]` 但**没有** checkin（如只有 reward/game）：`defaultKeyOf` 返回 `tasks[0]`（PRD §2.2 的兜底）。
- 同站点两个账号（两条 `default`）：各自改绑到同一 `checkin`，`account_fp` 不同 → 唯一索引不冲突，两条都正常。
- 同站点同账号两条 `default`（历史脏数据）：改绑第二条时撞唯一索引 → Warn 保留原样，该条变 `rule_missing`，用户手动处理。**绝不自动删**。

---

## 9. 风险与坑（逐条给判据）

### ① 抽取执行体时"顺手优化"，310 条老规则静默失效
最大风险。`RuleSite.Run` 里的 `expand` / `hostsFor` / 传输头过滤 / `5xx` 短路 / `judgeAll` 双跑，任何一处被"重写得更优雅"都会让某批站点失败，而且只在真实网络下暴露。
**防线**：`runSteps` 必须是**原样搬迁**（IDE 的 extract function，不手打），`Run` 改成 `return r.runSteps(ctx, r.pack.Steps, r.pack.Check, p, false)`。
**判据**：改完后 `git diff` 里 `rule.go` 的改动**只有函数签名行与调用行**，循环体 0 diff；对 `rules/` 全量启动后站点数仍 341；随机抽 5 个已有任务的站点手动执行，`status` 与 `message` 与 2.0.1 逐字相同。

### ② 唯一索引建不上 → 升级失败
老数据可能有同站点两条任务、`account_fp` 都为空 → `(site, '', 'default')` 撞车，`CREATE UNIQUE INDEX` 直接报错，若没容错会让**程序起不来**。
**防线**：索引创建包 `if err := ...; err != nil { slog.Warn(...) }`，绝不 `return err`；查重另有服务层兜底。
**判据**：手工造两条 `task_key='default', account_fp=''` 的同站任务 → 启动不崩、日志有 Warn、第二个创建请求返回 409。

### ③ `account_fp` 回填在错误的位置做
`store.migrate()` 里没有 keyring，硬要解密只能把 key 传进 store，破坏分层。
**防线**：回填放 `cmd/main.go`（`openStore` 之后、`srv` 构造之前），用 settings 里的 `account_fp_backfilled` 做幂等开关。
**判据**：连续启动两次，第二次日志里没有 `回填` 相关行；`sqlite3 data/renwutong.db "select id,task_key,account_fp from tasks limit 5"` 无空 `account_fp`（除无凭据站）。

### ④ 抽不到写 0 / 写空串
一旦写 0，"较上次"会显示 `-12`（红），用户以为魔力掉了 12。
**防线**：`extract` 返回 `ok bool`，`InsertRunResults` 只接收 `ok==true` 的项；`value_num` 列**允许 NULL 且无默认值**（写 DDL 时若加 `DEFAULT 0` 就等着出这个 bug）。
**判据**：造一条正则必然不匹配的 result 项 → `select * from run_results where task_id=?` 里**没有该 key 的行**；详情页显示「本次未取到」。

### ⑤ `primary` 多条导致详情页版式错乱
规则作者写了两个 `primary: true`，前端"大号区"出现两个块。
**防线**：加载期只保留第一条，其余降级 false + warning；后端 `spec` 里只可能有一个 `primary`。
**判据**：造两个 primary 的样例 → 加载日志有 warning，`/api/sites` 里 `result[]` 只有一个 `primary:true`。

### ⑥ 站点库卡片状态语义被顺手"改进"
`handleSites` 里 `bySite` 从单条改多条时，如果把取值改成"最近执行的那条"，老用户会看到卡片状态变化（C3 要求与 2.0.1 一致）。
**防线**：保持原遍历顺序与覆盖语义（`ListTasks()` 的 `created_at DESC` 遍历 + 直接覆盖 → 得到"最早创建"那条）。
**判据**：同一站点建 3 条任务、只有第 2 条执行成功 → 站点卡片仍显示"最早那条"的状态，与 2.0.1 行为一致。

### ⑦ `tasks[]` 站点的 `capability` / verify 语义
`RuleSite.Capability()` 用 `pack.Steps` 判断 checkin/keepalive。有 `tasks[]` 时 `pack.Steps` 可能为空 → 被误判成 keepalive，站点卡片显示"仅保活"。
**防线**：`Capability()` 改为遍历**所有 resolvedTask 的 steps**（任一命中 `LooksLikeCheckin` 即 checkin）；`Info()` 里 `siteURL` 取"第一个非空 step 的 URL"（兼容 tasks[] 站点）。
**判据**：只有 `tasks[]`、站点级 `steps` 为空的双任务规则 → 站点卡片仍显示"每日任务"而非"仅保活"。

### ⑧ 详情接口的 N+1
`/api/tasks` 每条都要算 `primary`（要查 `run_results`）。41 条任务 = 41 次查询，15 秒轮询一次。
**防线**：`/api/tasks` **不算 primary 的完整值**，只做一次批量查询：`SELECT task_id, key, value_num, value_text FROM run_results WHERE task_id IN (...) AND key IN (primaryKeys) ORDER BY id DESC` 后按 task_id 取第一条。若嫌麻烦，**可以本轮先不返回 `primary`**（前端只显示状态，主数值只在详情页显示）—— 这属于可裁剪项，见 §12。

### ⑨ `run_results` 与 `runs` 的删除一致性
`DeleteTask` 现在删 `runs` 再删 `tasks`；不删 `run_results` 会留下孤儿行（C9 清理按 `runs.started_at` 反查，孤儿永远清不掉 → 库缓慢膨胀）。
**防线**：`DeleteTask` 追加 `DELETE FROM run_results WHERE task_id=?`；`PurgeOldRuns` 追加按 `run_id` 子查询删 `run_results`（**先删子表再删父表**）。
**判据**：删一条任务后 `select count(*) from run_results where task_id=?` = 0；把 `logRetention` 设 1 天跑清理，`run_results` 行数同步下降。

### ⑩ 批量创建的事务与 AAD 加密
`Encrypt(taskId, k, v)` 的 AAD 是 taskId，所以必须先 INSERT 拿到 id 才能加密。批量时若中途失败，不能留下"有任务行但没凭据"的半成品。
**防线**：整批 `BEGIN/COMMIT`；任一条 `Encrypt` 失败 → `ROLLBACK` + 500。`Store` 目前没有事务 API，需要新增 `func (s *Store) WithTx(fn func(*sql.Tx) error) error`（或直接暴露 `BeginTx`）。
**判据**：故意让第 2 条的 key 非法 → 返回 400/409 且 `select count(*) from tasks` 不增加。

### ⑪ 规则样例污染站点库
见 §0.3。样例放 `rules-sample/`，绝不进 `rules/` 或 `rules-extra/`。
**判据**：升级后 `/api/sites` 仍返回 341；`ls app/rules-sample/` 有 3 个 yaml。

### ⑫ 前端"类型徽标"文案二次硬编码
C1② 要求徽标文案与 PRD 表逐字一致。若前端自己写一份中文，后端改一个字就漂移。
**防线**：文案只在 `internal/sites/tasktype.go` 定义一次，前端只渲染 `taskKindLabel` / `type.label`。
**判据**：`grep -rn "领积分\|模拟登录" web/src` 只出现在样式类名或注释里，不出现中文字面量。

### ⑬ 版本号仍是两处
`cmd/main.go:27` 与 `build/fpk/manifest`。命令 `grep -rn "2\.0\.2" cmd/main.go build/fpk/manifest` 应各 1 处；`grep -rn "2\.0\.1" --include=*.go --include=*.vue cmd internal web/src` 零命中（`.bak-2.0.0` 除外）。

### ⑭ 老任务没改绑，规则一升级就集体"下架"
站点从"只有站点级 steps"升级成 `tasks[]` 后，老任务的 `task_key='default'` 在新规则里不存在 → 全部被判 `rule_missing`、跳过调度。用户没动任何设置，任务却突然不跑了，且 PRD C3③ 要求"升级后 24 小时内无『规则已下架』误报"。
**防线**：`SyncTaskBindings()`（§8.2），三个调用点缺一不可 —— 启动、`backfillAccountFP` 之后、**规则热加载之后**（漏这一处就得重启才生效）。
**判据**：造一个"先只有站点级 steps → 建任务 → 把规则换成带 `tasks[]`+`defaultTask: checkin`"的序列：① 改规则前任务正常跑；② 热加载后（不重启）`task_key` 变 `checkin`、`ruleMissing:false`、`enabled/时段/次数/凭据` 一字节未变（C3③）；③ 再调一次 `SyncTaskBindings` 不产生任何写库（幂等）。

---

## 10. 本次不做的事

1. 不做用户自建任务（自填 URL/正则/请求头）。
2. 不做 task 级独立凭据、不做 task 级 `fields` 覆盖。
3. 不做折线图 / 迷你趋势 / 跨任务聚合大盘（只做"较上次"差值）。
4. 不做结果字段的历史导出（CSV/图表）。
5. 不做 type 的运行时开放扩展（新增 type 只能由程序版本带来）。
6. 不做规则版本回滚、多版本规则并存。
7. 不做一次性改写 310 条规则为 `tasks[]`。
8. 不做 `check` 判定语义变更（`notLogin/already/success` 与 `regex:` 前缀保持原样）。
9. 不做任务列表批量操作（批量启停/批量改时段）、不重排列。
10. 不做调度算法变更（`NextRunAt`、失败 10 分钟重试、`success_days` 语义全部不动）。
11. 不给 `run_results` 加外键约束（与现有 `runs` 一致，靠代码保证一致性）。
12. 不引入 JSONPath 库、不引入 regexp2、不引入任何前端状态库。
13. 不改 `appname` / `desktop_applaunchname` / 安装目录 / 服务名（v2.0.1 的同一红线）。
14. 不改 `internal/crypto`、`internal/netx`、`internal/importer`、`internal/updater`、`internal/cookiecloud`。
15. **不做单位换算**（PRD A6）：`unit` 由规则作者填，前端只按字面展示。`1.5TB` 永远显示 `1.5 TB`，绝不自动折算成 `1536 GB` —— 每个站的"魔力/积分/茉莉"含义不同，自动换算必然出错。
16. 不做 `coupon` 的 App-only 场景（签名/风控/WebView 桥接），PRD §2.4 已明确排除。

---

# Part B 任务分解

## 11. 依赖包

**无新增第三方依赖。** 已有即可满足全部需求：

```
gopkg.in/yaml.v3      # 规则 v2 解析（已在用）
modernc.org/sqlite    # 部分索引 + 窗口函数（v1.34.5 = SQLite 3.4x，已满足）
golang.org/x/net      # 已在用
# 前端：Vue3 + Vite 现状，不引入状态库 / UI 库 / 图表库
```

---

## 12. 任务列表（5 个，按依赖排序）

### T01　规则 v2 引擎：解析、校验、抽取、站内分派　【P0】

**依赖**：无
**文件**
- `internal/sites/tasktype.go`（新增）— 7 类枚举 + 默认次数/时段 + `inferType`
- `internal/sites/rulepack_v2.go`（新增）— `RuleTask` YAML 结构 + `resolveTasks` + 逐条校验
- `internal/sites/extract.go`（新增）— 4 路 `extractor` + `parseNumber` + `extractAll`
- `internal/sites/rule.go`（改）— 抽 `runSteps`、删重复 Cloudflare 块、实现 `RunTask`/`HasTask`/`TaskSpecs`、`Capability` 覆盖 tasks[]
- `internal/sites/site.go`（改）— 追加 `TaskRunner`/`TaskProvider` 接口 + `RunTask` 包函数
- `internal/model/model.go`（改）— `TaskSpec`/`ResultSpec`/`ResultValue` + `StatusRuleMissing` + `Task` 新字段

**做什么**
1. `tasktype.go`：7 条 `TaskType{Type,Label,Tone,DefaultRuns,DefaultWindow}`（文案逐字照 PRD §2.1）；`inferType(steps)` 按 §3.3 三步判定，复用 `LooksLikeCheckin`。
2. `rulepack_v2.go`：`RulePack` 追加 `Tasks []RuleTask` + `DefaultTask string`；`RuleTask{Key,Name,Type,Description,Steps,Check,Result}`；`resolveTasks` 严格按 §3.2 的顺序与跳过规则；warnings 用一条 `slog.Warn` 汇总输出（不要把 310 条旧规则的"无 warnings"变成噪音）。
3. `extract.go`：4 个 extractor（body 双跑、header 大小写、json 点路径、url）、`parseNumber` 清洗、`ok==false` 绝不返回零值。
4. `rule.go`：**原样搬迁**执行循环到 `runSteps`；`Run` → `runSteps(pack.Steps, pack.Check)`；`RunTask` → `runSteps(rt.Steps, rt.Check)` + 抽取；`Capability()` 与 `Info().URL` 兼容 tasks[] 站点。
5. `model.go`：`TaskSpec`/`ResultSpec`（下发用，**不含** pattern/path/step）、`ResultValue{Key,Num,HasNum,Text,Raw}`、`RunResult.Results []ResultValue`。

**完成判据**
- `go build ./... && go vet ./...` 通过。
- **`git diff internal/sites/rule.go` 里 step 循环体 0 行变化**（只有签名与调用行）。
- 用现有 310 条规则启动：`/api/sites` 仍 341 条；抽 5 个有任务的站点跑 `POST /api/tasks/{id}/run`，`status`/`message` 与 2.0.1 逐字相同（老路径回归）。
- `rules-sample/hdhome.yaml` 加载后 `TaskSpecs()` 返回 2 条，`defaultKey=="checkin"`。
- 三项抽取各有单测通过：`from=body`（HTML 夹标签）、`from=header`（`x-user-id`）、`from=json`（`data.list.0.amount`）。
- 两段式任务：`step:0` 从领取响应取到 `claimed`、`step:1` 从首页取到 `magic_total`（值不同即为通过）。
- 正则 0 组 / 2 组各造一条 → 该 result 被跳过、task 仍能成功执行、日志有 warning。
- 重复 key / 缺 steps / 未知 type 各造一条 → 只跳过出错那条，其余 task 可执行；未知 type 降级为 `custom`。
- `parseNumber` 单测：`1,234→1234`、`1.2万→12000`、`+12→12`、`12GB→false`。

---

### T02　数据模型 v3：迁移、账号指纹、结果表　【P0】

**依赖**：无（与 T01 并行）
**文件**
- `internal/store/schema.sql`（改）— 新表 + 索引
- `internal/store/store.go`（改）— v3 迁移、`taskCols`/`scanTask` 扩列、`CreateTask`/`UpdateTaskMeta` 带新字段、`run_results` 读写、`WithTx`、`DeleteTask`/`PurgeOldRuns` 一致性
- `internal/server/account.go`（新增）— `AccountFingerprint` + `normalizeForFP`
- `cmd/main.go`（改）— `account_fp` 回填 + 唯一索引容错 + 版本号 2.0.2

**做什么**
1. `schema.sql`：`run_results` 表 + `idx_rr_run` + `idx_rr_task_key`（§4.1）。
2. `store.go`：
   - `migrate()` 追加 4 条 `ALTER TABLE`（照现有"报错忽略"写法）+ `PRAGMA user_version = 3`；唯一索引**不在这里建**（要等 `account_fp` 回填后）。
   - `taskCols` 与 `scanTask` 加 `task_key/task_kind/account_fp/rule_state`（**顺序必须与 SELECT 一致**，加在末尾最安全）。
   - `CreateTask` 签名追加 `taskKey, accountFP string`（保持向后兼容的调用点由 T03 处理）。
   - 新增 `SetTaskIdentity(id, taskKey, kind, fp)`、`SetTaskRuleState(id, state)`、`SetTaskKind(id, kind)`。
   - 新增 `InsertRunResults(runID, taskID, siteID string, vals []model.ResultValue) error`（**同事务批量 INSERT，ok=false 的项直接跳过**）。
   - 新增 `LatestResults(taskID int64, limit int)` / `PrevResults(taskID, excludeRunID int64)`（§5.5 的窗口函数 SQL）。
   - 新增 `WithTx(fn func(*sql.Tx) error) error`。
   - `DeleteTask` 追加删 `run_results`；`PurgeOldRuns` 先删 `run_results` 再删 `runs`。
3. `account.go`：§4.4 的实现，两个切片分开以便一句话回退顺序。
4. `cmd/main.go`：`version = "2.0.2"`；`openStore` 之后做 `backfillAccountFP(st, key)`（幂等开关 `account_fp_backfilled`）+ 建唯一索引（失败仅 Warn）。

**完成判据**
- 拿现网 `data/renwutong.db` 副本（`user_version=2`, 41 任务）升级：`user_version` 变 3、41 条任务 `task_key='default'`、`account_fp` 非空（有凭据的）、`enabled/next_run_at/fields_enc` 一个字节没变（`select count(*)` + 抽样 `fields_enc` 前后对比）。
- 连续启动两次：第二次无回填日志（幂等）。
- 手工造两条同站 `task_key='default'` 且 `account_fp=''` → 索引建不上但**程序正常启动**、日志有 Warn。
- `AccountFingerprint` 单测：同凭据两次同值；改 `name` 不变；换 cookie 变值；空 fields 返回 `""`。
- `InsertRunResults` 传 3 项其中 1 项 `HasNum=false && Text==""` → 只落 2 行。
- 删任务后 `run_results` 无残留；`PurgeOldRuns(1)` 后子表同步缩减。

---

### T03　接口层与调度隔离　【P0】

**依赖**：T01、T02
**文件**
- `internal/server/server.go`（改）— `handleSites` 带 tasks/taskKeys/multiTask、`handleCreateTask` 批量 + 判重、`handlePatchTask` 重算 fp、`handleListTasks` 加 taskKey/kind/label/ruleMissing/credWarning、路由注册
- `internal/server/taskdetail.go`（新增）— `/api/tasks/{id}/detail` + `/api/task-types`
- `internal/server/taskspec.go`（新增）— `specsFor(site)` + `defaultKeyOf` + `kindLabel` + **`SyncTaskBindings()`（§8.2）**
- `internal/server/rules.go`（改）— 规则热加载后追加 `SyncTaskBindings()`
- `internal/scheduler/scheduler.go`（改）— 走 `sites.RunTask`、`rule_missing` 分支、结果落库
- `cmd/main.go`（改）— 追加 `srv.SyncTaskBindings()` 调用（版本号与 fp 回填在 T02 已加）

**做什么**
1. `taskspec.go`：`specsFor(site Site) []model.TaskSpec`（不实现 `TaskProvider` → 合成 `default`，type 用 `info.Capability` 推断）；`defaultKeyOf(site)`（`defaultTask` → 第一个 checkin → `tasks[0]`）；`kindLabel`。
2. **`SyncTaskBindings()`（§8.2，本次核对新增）**：把 `task_key='default'` 且站点已升级出 `tasks[]` 的老任务改绑到 `defaultKeyOf`，并刷新 `task_kind`；**只改 `task_key/task_kind`，绝不碰 `enabled/window_*/runs_per_day/fields_enc`**；撞唯一索引时只 Warn 不删数据；幂等。
3. `handleSites`：item 加 `Tasks`/`TaskKeys`/`MultiTask`；`taskKeys` 来自 `map[string][]string`（按 site 聚合所有任务的 key）；**`bySite` 的单条覆盖语义保持原样**（§5.1 的坑⑥）。
4. `handleCreateTask`：解析 `tasks[]`（缺省 → `[{key: defaultKey}]`）；校验 key 存在于 `specsFor`；解密一次算 `fp`；`WithTx` 内批量建 + 逐条加密（AAD=taskId）+ `FinishRun`；冲突 409。
5. `handlePatchTask`：`fields` 非空 → 重算 fp → 排除自身查重 → 409；`fields` 为空 → 不动 fp。
6. `handleListTasks`：加 `TaskKey/TaskKind/TaskKindLabel/RuleMissing/CredWarning`；`RuleMissing` = `!reg.Get || !HasTask`；`CredWarning` = 同站点其他任务 24h 内 `not_login`。**`primary` 本轮可不做**（见风险⑧的可裁剪说明）。
7. `taskdetail.go`：`GET /api/tasks/{id}/detail`（§5.5 全量字段）+ `GET /api/task-types`（§5.2）。
8. `scheduler.runTask`：`site.Run` → `sites.RunTask(...)`；返回 `rule_missing` 时跳过 `notify`、`inc=0`、照常推进 `next_run_at`；有 `Results` 时调 `InsertRunResults`。
9. `rules.go` + `cmd/main.go`：两个热加载/启动调用点各加一行 `SyncTaskBindings()`，并 `slog.Info("任务绑定同步完成", "rebound", n)`。

**完成判据**
- `curl /api/sites | jq '.sites|length'` = 341；某双任务站点返回 `tasks` 长度 2、`multiTask:true`。
- `curl -XPOST /api/tasks -d '{"siteId":"hdhome","fields":{"cookie":"x"},"tasks":[{"key":"checkin"},{"key":"reward"}]}'` → `created:2`，`tasks` 表新增 2 行，`task_key` 分别为 checkin/reward，`account_fp` 相同。
- 再提交同样请求 → **409**，`tasks` 表不增行。
- 把其中一条 `PATCH {"name":"改个名"}` → 200；再提交原请求 → 仍 409（改名绕不过）。
- `PATCH {"fields":{"cookie":"别的"}}` → fp 变化后若与另一账号冲突则 409 且提示含「已存在」。
- 造一条规则删掉某 key → `GET /api/tasks` 中该行 `ruleMissing:true`；手动 run → `last_status='rule_missing'`、`okCount/badCount` 不变、`next_run_at` 仍推进。
- **改绑（§8.2，必测）**：站点先只有站点级 steps → 建任务 → 把规则换成带 `tasks[]`+`defaultTask: checkin` → **热加载后不重启**该任务 `task_key` 变 `checkin`、`ruleMissing:false`、`enabled/window_start/window_end/runs_per_day/fields_enc` 逐列比对未变；再触发一次同步无写库（幂等）。
- `GET /api/tasks/{id}/detail` 返回 `spec/latestRun/latestSuccess/prevSuccess/runs/stats7d`；从无成功记录的任务里三个 success 字段为 `null` 而非报错。
- 旧接口回归：`GET /api/tasks/{id}/runs`、`POST /api/tasks/{id}/run`、`POST /api/tasks`（只传 `name`、不带 `tasks`）全部正常。


---

### T04　前端：徽标、行内展开三 TAB、抽屉多选　【P0】

**依赖**：T03
**文件**
- `web/src/views/Tasks.vue`（改）
- `web/src/components/TaskDetailPanel.vue`（新增）
- `web/src/components/SiteDrawer.vue`（改）
- `web/src/api.js`（改）
- `web/src/styles.css`（改）

**做什么**
1. `api.js`：加 `taskTypes()`、`taskDetail(id)`；`createTask` 支持 `tasks[]`。
2. `Tasks.vue`：`expandedId` + 行点击 toggle + 所有按钮 `@click.stop`；第二行 `站点名 · [徽标]`；徽标数据来自 `taskTypes()`（模块级缓存一次）；`ruleMissing` 行降饱和 + 提示，不进 `BAD` 计数；`credWarning` 灰字提示；展开行挂 `TaskDetailPanel`（`colspan="6"`）。
3. `TaskDetailPanel.vue`：三 TAB（基础信息/执行日志/原始响应）；结果区由 `spec.result[]` 驱动，`primary` 大号置顶；差值三态（+N 绿 / -N 红 / ±0 灰）；`本次未取到`+`上次：值（日期）`；字段缺失整行不渲染；`复制` 用已有 `copyText`。
4. `SiteDrawer.vue`：`multiTask` 分支结构隔离（`v-if` 包住现有块，单任务路径 0 改动）；复选列表 + 已添加禁用 + 全已添加空态 + 按钮文案切换；提交带 `tasks[]`；`defaultRuns` 取最大值。
5. `styles.css`：`.tt-blue/.tt-cyan/.tt-gold/.tt-purple/.tt-orange/.tt-gray/.tt-slate` 徽标；`.task-expand`/`.tab-bar`/`.res-grid`/`.res-primary`/`.res-diff-up|down|flat`；`.row-missing` 降饱和。

**完成判据**
- 单任务站点（现有 310 条里任选）打开抽屉：与 2.0.1 **截图比对一致**，无新增区块（C5①）。
- 双任务站点：出现「② 选择任务」，默认勾 `checkin`，已添加项置灰；勾 2 条提交 → toast「已添加 2 个任务」，列表出现 2 行、徽标不同。
- 全部已添加 → 无提交按钮。
- 列表每行第二行有徽标；点行空白区在**下方**展开，右侧无抽屉；点"立即执行/日志/编辑/删除/开关"**不会**展开（逐个点一遍）。
- 同时只展开一行；再点收起。
- 详情三 TAB 可切换且切 TAB 不收起面板；`showTrend` 字段显示差值，颜色正确；无上次值时不显示差值（无 `+0`）。
- 造一条"执行成功但某字段抽不到" → 显示「本次未取到」+「上次：12（2026-11-18）」，**面板其余部分正常，控制台无报错**（C8②）。
- `ruleMissing` 任务行显示「规则已下架」，且「异常 N」计数不含它。

---

### T05　规则样例、兼容回归与发布　【P0】

**依赖**：T01~T04
**文件**
- `app/rules-sample/hdhome.yaml`（新增，PRD §2.3 片段 1+2 合并）
- `app/rules-sample/two-phase-demo.yaml`（新增，两段式 + `from:header` + `from:json`）
- `app/rules-sample/coupon-demo.yaml`（新增，PRD §2.3 片段 3）
- `README.md`（改）— 规则格式 v2 说明 + type→result 字段对齐表 + 发布记录
- `build/fpk/manifest`（改）— `version = 2.0.2` + changelog

**做什么**
1. 三个样例放 `rules-sample/`（**不进 `rules/`、不进 `rules-extra/`、不打包**——理由见 §0.3），并在 README 写明"这是示例，不会被加载"。
2. `cmd/main.go` 加一个开发开关 `--rules-sample-dir`（默认空），给了才加载样例目录 → 便于按 C2① 验收而不用污染站点库。
3. README：v2 格式说明（`tasks[]`/`result[]`/7 类 type/降级规则）、type→result 建议字段表（§7.2）、`unit` 只按字面展示不做换算（PRD A6）、"样例不随包发布"的说明。
4. `build/fpk/manifest`：version + changelog。

**完成判据**
- `go run ./cmd --rules-sample-dir ./rules-sample --data ./data-tmp --port 35498` 启动后 `/api/sites` 含 3 个样例站点，且三个站点的 `tasks` 分别能跑通、能抽到声明的全部字段（含 `coupon-demo` 的 `from:json` 三项）。
- 正常启动（不带开关）`/api/sites` = 341，**样例不出现**、`ls build/fpk/app/` 里没有 `rules-sample`（C3② 保住）。
- **老库兼容（硬底线）**：用现网 DB 副本 + 310 条规则启动 → 41 条任务全部 `ruleMissing:false`（**含"站点无 `tasks[]`、任务 `task_key='default'`"这一主流形态，不得被误改绑或误判下架**，C3③）、24 小时内调度无异常、首页统计与 2.0.1 一致、`detail` 格式仍是 `[HTTP 200 · URL] 摘要`（C3④）。
- `grep -rn "2\.0\.2" cmd/main.go build/fpk/manifest` 各 1 处；`grep -rn "2\.0\.1" --include=*.go --include=*.vue cmd internal web/src` 零命中。
- 双份产物同步：`grep -rl "爱签到\|v2\.0\.1" web/dist/assets build/fpk/app/web/assets` 无输出。


---

## 13. 分批建议（一次做不完时按这个顺序砍）

**结论先说**：T01~T05 是一个不可再拆的最小闭环 —— 引擎、数据、接口、前端、样例任缺一块，C2/C3/C4 的验收都跑不通。所以"分批"只能砍**功能面**，不能砍**任务**。

### 批次 1（**必做，否则 2.0.2 不能发**）

`C1`（type 枚举+徽标）、`C2`（规则 v2 + 校验器 + 三路抽取）、`C3`（310 条零修改）、`C4`（模型/唯一约束/迁移）、`C6`（徽标+行内展开）、`C8`①③④（多任务隔离、下架、凭据失效提示）

理由：这七条构成"多任务能跑起来"的最小集合，任何一条缺失都会让用户看到半成品（比如有徽标但点不动、有详情但没数据）。**DDL 一旦上线就不好回退**，模型层必须在 2.0.2 一次做对。

### 批次 2（**建议保，但可砍**）

`C5`（抽屉勾 N 条一次创建）→ 可降级为"一次只建一条，用户点 N 次"
`C7`④⑤（差值 + 上次值）→ 可降级为"只显示本次值"
`C7`③ 的列表内主数值 → 可降级为"只在详情页显示"

**砍单顺序（从最划算开始）**：

| 顺序 | 砍什么 | 代价 | 为什么最划算 |
| --- | --- | --- | --- |
| 1 | 列表行内 `primary`（风险⑧） | 用户要多点一次才看到魔力值 | 省一次 N+1 批量查询，接口与前端都变简单 |
| 2 | `C5` 批量一次事务（风险⑩） | 双任务站点要提交 2 次 | 省掉 `WithTx` + 批量加密回滚 + 部分成功语义，是全套设计里最容易出 bug 的一块 |
| 3 | `C7`④⑤ 差值 | 少一个 `+12` | 省掉 `prevSuccess` 查询与前端三态样式 |
| 4 | `C9`（本来就是 P2） | 库慢慢变大 | 60 天清理随时可加，不阻塞 |

### 批次 3（**明确延到 2.0.3**）

- `C9` 结果明细保留策略（P2，PRD 自己也标了 P2）
- `coupon` 的真实线上规则（PRD §2.4 明确"枚举位先留好，规则后补"，不要求本版有可用规则）
- PRD §4.4 三种 type 的字段组打磨（等真实规则的字段稳定后再调）
- 规则库侧：把 310 条逐步改写成 `tasks[]`（按需增量，PRD ⑦8 已明确不做一次性改写）

### 一个排期提醒

T01 的"原样搬迁执行体"和 T02 的"迁移 + 回填顺序"是两个**不可压缩**的点：前者错了是 310 条规则的静默批量失效（最容易在"代码看起来更干净了"的时候发生），后者错了是用户起不来程序。这两个任务给足时间，别压。T03/T04 反而是线性的、可并行调试的。

---

## 14. 变更记录

| 日期 | 变更 | 说明 |
| --- | --- | --- |
| 2026-11-20 | 初版 | 基于 `prd-v2.0.2.md` 输出；三处执行偏差（`account_fp` 优先级、无凭据站指纹、样例规则位置）已在 §0.1 显式标注并给出回退方式 |
| 2026-11-20 | 按 PRD 定稿（422 行）复核，补一处实质缺口 | ① 新增 §0.1 六处变动核对表；② 抓出 §3.3 行 3「站点后来升级为 `tasks[]` 时老任务要改绑」初稿漏写 → 新增 §8.2 `SyncTaskBindings()`、风险⑭，并把 T03 负责范围扩到 `taskspec.go`/`rules.go`/`cmd/main.go` 三个调用点；③ 原「偏差 1 / 偏差 2」经 PRD 定稿确认与本设计一致（`account_fp` 稳定身份优先、无凭据空串），改记为 §0.2「与口头裁决不一致、现按 PRD 执行」；④ 唯一保留偏差改为 §0.3（样例不放 `rules/`），按产品影响重写论证；⑤ 补「不做单位换算」（PRD A6）、「不做 coupon App-only」（§2.4）；⑥ 确认 C9 已按 60 天 |
