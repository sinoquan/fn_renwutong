# S1 脚本 API 契约（规格，不含实现）

> 定位：`sidecar-plan.md` §2.4 只说了"脚本只来自规则库"，`s1-script-whitelist.md` 说了"怎么确保跑的是审过的字节"，但**没说脚本长什么样**。这份补上，并把"脚本永远不做成功判定"落成接口形状。
> 与 `s1-cli-contract.md` 的关系：那份定 CLI 的输入输出，这份定**脚本与引擎之间的那层 API**。CLI 把脚本产出翻译成 NDJSON。

---

## 0. 一句话

```js
export default async function run(ctx) { … return { data?, status? } }
```
**脚本只回答"页面上发生了什么"，永远不回答"这次算不算成功"。** 判定权在 Go 主程序的 `check` 里（`judgeAll`）。这条在任何重构中都不许破。

---

## 1. `ctx` 的形状（引擎给脚本的全部能力）

| 成员 | 类型 | 说明 |
|---|---|---|
| `ctx.page` | Playwright `Page` | 已注入 cookie、已挂 `route` 白名单拦截的主页面对象 |
| `ctx.vars` | `{ [k: string]: string }` | 任务入参（**只含清单 `params` 声明的键**，见 §3） |
| `ctx.step(name)` | `(name: string) => void` | 上报"即将执行某步"，引擎转成 NDJSON 的 `step` 行；`name` 是**作者写的展示文案**，引擎不加工 |
| `ctx.log(level, msg)` | `(level:'info'\|'warn'\|'error', msg: string) => void` | 转成 `log` 行（走 stderr 语义，已脱敏）；**不得用 `console.log`** |
| `ctx.allowedHosts` | `string[]` | 本次生效的白名单（已按"只能收窄"处理过），脚本可据此拼 URL 或做提示，**不得用它以外的域名** |
| `ctx.deadline` | `number` | 本次执行的**截止时刻**（epoch ms）。脚本把剩余时间传给 Playwright：`timeout: ctx.deadline - Date.now()`。**不要用固定的 `ctx.timeoutMs` 倒计时**——它不知道引擎已经花掉多少 |
| `ctx.fail(reason, kind?, message?)` | `(...) => never` | **抛出一个classified失败**（见 §4）。这是脚本唯一应该用的失败方式 |
| `ctx.tmpDir` | `string` | 本次执行的临时目录（下载/截图用）；引擎负责清理 |

**不提供**（刻意的）：`fs` / `child_process` / 自定义 `fetch` / 任意网络客户端。脚本要发请求就用 `ctx.page.request`，它受同一套 `allowedHosts` 与 cookie 约束。

---

## 2. 返回值

```js
return {
  data?: { [k: string]: string },  // 结构化产出，进 NDJSON 的 result.data，供主程序 result[] 抽取
  status?: number                  // 可选：覆盖引擎自动捕获的主文档状态码
}
```

- **不返回 `ok` / `success` / `code`** 之类的判定字段 —— 引擎不认，主程序也不认。
- `status` 缺省时用"最后一次**主 frame** 文档响应的状态码"。⚠️ 不能只用 `response.request().isNavigationRequest()` 判：**iframe 的文档响应也算导航响应**，一个广告 iframe 的 404 会覆盖主文档的 200 —— 必须同时判 `request.frame() === page.mainFrame()`（或 `frame.parentFrame() === null`）。
- 返回 `undefined` 合法（等价于 `{}`）。

---

## 3. `vars` 的校验（在脚本执行前，由引擎做）

1. 只传清单 `params` 里声明过的键；**多余键丢弃并 `log('warn')`**（不是静默，也不是拒绝 —— 拒绝会让"前端多传一个字段"变成任务失败）；
2. `required: true` 的键缺失 → `ctx.fail('task_invalid')`，exit 2，**不启动浏览器**；
3. 值一律按字符串传（数字/布尔由脚本自己转），避免两侧类型解释不一致；
4. `secret: true` 的键在日志/异常里必须脱敏（与 `s1-cli-contract.md` §6 同一正则）。

---

## 4. 失败：脚本必须"分类地失败"

**脚本可用的 `reason` 只有三个**（其余由引擎产出，传了会被降级成 `script_step_failed` + `log('warn')`）：

| reason | 什么时候用 |
|---|---|
| `script_step_failed` | 默认。选择器失效、导航失败、页面结构变了 |
| `host_not_allowed` | 请求被白名单拦下（通常意味着规则写错了域） |
| `captcha_required` | 页面出现验证码/人机校验（对应 `manual`） |

**`task_invalid` 不在脚本可用集合里**：它的语义是"调用方入参不合法"，而这件事引擎在 **launch 之前**就能判（`required` 缺失、schema 错、`headless=false`）。脚本在 launch 之后抛它，会造成"退出码 2 表示没跑、其实浏览器已经起了"的自相矛盾。

**唯一推荐写法**：

```js
ctx.fail('script_step_failed', 'selector_timeout', '等待 #sign 超时')
```

- 第一个参数是 **`reason`（策略键，封闭集合，见 `s1-cli-contract.md` §4）**；
- 第二个是 **`kind`（排障细分，**封闭枚举**，见 `s1-cli-contract.md` §2.1.1：`nav_timeout` / `selector_timeout` / `cert_error` / `connection_refused` / `dns_error` / `nav_failed` / `host_blocked` / `unclassified`）**，可省；**引擎必须校验取值**，自造字符串一律按 `unclassified` 处理并 `log('warn')`；
- 第三个是给人看的 `message`。

**自由 `throw new Error(...)` 的后果**：引擎会兜底映射成 `reason=script_step_failed`、`kind=unclassified`，并在 `message` 里带原始错误串。这**不是错误**，但会丢掉"到底是选择器超时还是证书错误"的信息 —— 排障时只有 `unclassified`，等于回到靠猜。

**引擎必须负责补全的字段**（脚本不用管）：`step`（出错时正在执行哪一步）、`url`（当前页面地址）、`elapsedMs`、`seq/ts/runId`。

**脚本不要判"凭据好坏"**：cookie 失效的表现是"页面跳去了登录页"，那是主程序 `check.notLogin` 的活。脚本预检 cookie 格式（长度/分隔符）只会把"站点改版"和"用户凭据过期"混成同一类失败，而这两种的修复动作完全不同。**脚本只管把页面拿到、把事实报回来。**

---

## 5. 引擎的调用骨架（给实现者，非脚本作者）

```
1. 校验 vars（§3）→ 失败即 error{task_invalid} + exit 2，**不 launch**
2. launch + 注入 cookie + 挂 route 白名单
3. 监听 response：记录最后一次主文档的 status/url
4. 以 try/catch 调用 run(ctx)
5. 成功 → 取 html（main/frames/combined）→ 写 result 行 → exit 0
6. ctx.fail / 任意 throw → 写 error 行（补齐 §4 的字段）→ exit 1
7. 任何情况下：至少一行 start、恰好一行终态（见 s1-cli-contract.md §2）
```

**`ctx.step` 与 `total`**：引擎不猜步骤总数（S1 不给 `total`）。将来若需要进度百分比，由脚本 **`ctx.plan(['a','b','c'])`** 显式声明，而不是让引擎数 —— 但那是 S3 的事，S1 不做。

---

## 6. 一个完整的最小脚本（作者视角）

```js
export default async function run(ctx) {
  const remain = () => Math.max(1000, ctx.deadline - Date.now())

  ctx.step('打开首页')
  const resp = await ctx.page.goto('https://www.52pojie.cn/', { timeout: remain() })
  if (!resp) ctx.fail('script_step_failed', 'nav_failed', 'goto 未返回响应')

  ctx.step('确认登录态')
  const html = await ctx.page.content()
  ctx.log('info', `页面 ${html.length} 字节`)

  // 只产出事实，不判定成功：是否已签到交给主程序的 check 关键词
  return { status: resp.status(), data: { len: String(html.length) } }
}
```

---

## 7. 明确不做（S1）

- 不做"脚本内判定成功"的钩子（`ctx.success()` 之类）—— 判定权不外移；
- 不做 `ctx.plan`（进度百分比）；不做动作库（`fill/click/upload` 是 S3，S1 直接用 `ctx.page`）；
- 不做脚本间共享状态；不做脚本热重载（改脚本 = 换版本 + 更新清单）。
