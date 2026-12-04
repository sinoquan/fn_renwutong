// AI 接入功能的 mock 数据层（后端并行开发期间，前端用它自测五种状态）。
//
// 用法：浏览器控制台执行下面任意一行后刷新页面：
//   localStorage.setItem('aiMock', 'unconfigured')       // 设置未配置（引导态）
//   localStorage.setItem('aiMock', 'running')            // 探索中途（永远停在第三步，测持续轮询 + 409）
//   localStorage.setItem('aiMock', 'done-success')       // 完成 + 试跑 success
//   localStorage.setItem('aiMock', 'done-manual')        // 完成 + 试跑 manual（只能人工）
//   localStorage.setItem('aiMock', 'failed')             // 探索 failed（带 error 明文）
//   localStorage.setItem('aiMock', 'accept-unsupported') // 完成 + 「加入任务库」后端未实现（501）
//   localStorage.removeItem('aiMock')                    // 关闭 mock，恢复真实接口
//
// 字段名与 API 契约一一对应，不许有任何出入：
//   GET  /api/settings/ai            -> {baseUrl, model, hasKey}
//   PUT  /api/settings/ai            body {baseUrl, apiKey, model}（apiKey 空串 = 不修改已存值）
//   POST /api/settings/ai/test       -> {ok, message, latencyMs}
//   POST /api/agent/explore          body {url, credentials: {name: value}, note?} -> {id}（409 = 已有任务在跑）
//   GET  /api/agent/explore/:id      -> {status, steps, draft?, error?}
//   POST /api/agent/explore/:id/accept
//
// 后端就绪后：删掉本文件，并去掉 api.js 顶部对 mockReq 的引用即可。

const KEY = 'aiMock'

function scenarioOf() {
  // 场景两个入口：URL 查询参数 ?aiMock=<场景>（便于自动化测试），或 localStorage['aiMock']
  try {
    const q = new URLSearchParams(location.search).get('aiMock')
    if (q) return q
    return localStorage.getItem(KEY) || ''
  } catch { return '' }
}

// api.js 的 req 在调 mockReq 之前不用先问这句；这里导出只是给控制台/测试用的开关查询
function aiMockOn() { return !!scenarioOf() }

function ok(data, ms = 180) {
  return new Promise(res => setTimeout(() => res(data), ms))
}

// 与 api.js 的 req 抛错保持同构：Error.status + Error.data（409 等语义错误要能读 body）
function fail(status, error, extra) {
  const e = new Error(error)
  e.status = status
  e.data = { error, ...(extra || {}) }
  return new Promise((_, rej) => setTimeout(() => rej(e), 180))
}

// ---------------- AI 设置 ----------------
let aiCfg = { baseUrl: 'https://api.deepseek.com/v1', apiKey: 'sk-mock-000', model: 'deepseek-chat' }

function settingsGet() {
  if (scenarioOf() === 'unconfigured') return { baseUrl: '', model: '', hasKey: false }
  return { baseUrl: aiCfg.baseUrl, model: aiCfg.model, hasKey: !!aiCfg.apiKey }
}

function settingsPut(b = {}) {
  if (typeof b.baseUrl === 'string') aiCfg.baseUrl = b.baseUrl
  if (typeof b.model === 'string') aiCfg.model = b.model
  // 契约：apiKey 空串 = 不修改已存值
  if (b.apiKey) aiCfg.apiKey = b.apiKey
  return { ok: true }
}

function connTest(b = {}) {
  const sc = scenarioOf()
  if (sc === 'unconfigured' && !b.apiKey) return { ok: false, message: 'API Key 未配置，先填 Key 再测试', latencyMs: 0 }
  if ((b.apiKey || '').includes('bad') || (b.baseUrl || '').includes('bad'))
    return { ok: false, message: '连接失败：401 Unauthorized，请检查 API Key', latencyMs: 380 }
  return { ok: true, message: `模型 ${b.model || aiCfg.model} 可用`, latencyMs: 421 }
}

// ---------------- 探索任务 ----------------
const CANON = ['访问站点', '分析页面', '探测接口', '生成规则草稿', '验证草稿', '产出报告'] // 与后端 types.go Step* 一致

const DETAIL = {
  ok: [
    'GET 站点首页返回 200，用时 1.1s',
    '登录态有效；识别到签到入口在 /user 页',
    '找到候选接口 POST /api/checkin（响应里有积分字段）',
    '规则草稿 v1 已生成：1 个请求步骤 + 积分采集',
    '试跑一次签到：返回 success，积分 +5',
    '草稿与试跑结论已就绪，请在下方确认'
  ],
  manual: [
    'GET 站点首页返回 200，用时 1.4s',
    '签到按钮由 JS 渲染，静态 HTML 里没有直接接口',
    '未找到可安全重放的签到接口（防重放 token 一次性）',
    '生成提醒型草稿：每天定时提醒手动签到',
    '试跑：成功打开页面，确认登录态有效',
    '结论：本站暂时只能人工签到，草稿已就绪'
  ]
}

const DRAFT_OK = {
  yaml: `# AI 生成的接入规则草稿（加入任务库后可在「我的任务」里调整）
site: example
name: Example 每日签到
category: forum
capability: checkin
steps:
  - request:
      method: POST
      url: "https://example.com/api/checkin"
      headers:
        cookie: "{{ credential.cookie }}"
      expect:
        status: 200
        body_contains: "success"
reward:
  - capture: "{{ $.data.points }}"
    as: 积分`,
  lint: [{ line: 7, message: '建议给 request 增加 timeout 字段，站点高峰期响应较慢' }],
  trial: {
    status: 'success',
    checkResult: '签到成功 · 获得 5 积分',
    detail: 'POST /api/checkin 返回 200 且 body 含 success；用户积分由 128 变为 133，与站点页面显示一致。'
  }
}

const DRAFT_MANUAL = {
  yaml: `# AI 生成的提醒型草稿（本站暂无法全自动签到）
site: example
name: Example 签到提醒
category: forum
capability: remind
steps:
  - open: "https://example.com/user"
  - check:
      selector: ".checkin-btn"
      note: "按钮由 JS 渲染，无固定接口"
notify:
  - event: manual
    text: "记得去 Example 点一下签到"`,
  lint: [],
  trial: {
    status: 'manual',
    checkResult: '未执行自动签到试跑',
    detail: '签到按钮带一次性防重放 token，自动重放会被站点记为异常操作。已生成提醒型任务：每天在固定时间提醒你手动签到。'
  }
}

let tasks = {}
let seq = 0

function startExplore(b = {}) {
  const sc = scenarioOf()
  // 「running」场景里保留一个永远跑不完的任务：既能测持续轮询，也能测 409（再发一条就撞上）
  if (sc === 'running') {
    for (const id of Object.keys(tasks)) {
      if (tasks[id].scenario === 'running') return fail(409, '已有探索任务在跑，等它结束再发新的', { id })
    }
  }
  const id = 'exp' + (++seq) + '-' + (Date.now() % 100000)
  tasks[id] = {
    id,
    scenario: sc,
    url: (b.url || 'https://example.com').trim(),
    t0: Math.floor(Date.now() / 1000)
  }
  return ok({ id }, 260)
}

function stepAt(t, i) { return t.t0 + 2 + i * 2 }

function exploreGet(id) {
  const t = tasks[id]
  if (!t) return fail(404, '探索任务不存在或已过期')
  const el = Math.floor(Date.now() / 1000) - t.t0

  // running：永远停在第三步「探测接口」
  if (t.scenario === 'running') {
    return ok({
      status: 'running',
      steps: [
        { name: CANON[0], status: 'done', detail: `GET ${t.url} 返回 200，用时 1.1s`, at: stepAt(t, 0) },
        { name: CANON[1], status: 'done', detail: '登录态有效；识别到签到入口在 /user 页面', at: stepAt(t, 1) },
        { name: CANON[2], status: 'running', detail: '正在比对 3 个候选接口的响应特征…', at: stepAt(t, 2) }
      ]
    }, 120)
  }

  // failed：约 6 秒后失败，error 用明文说清原因与建议
  if (t.scenario === 'failed') {
    if (el < 3) return ok({ status: 'running', steps: [{ name: CANON[0], status: 'running', detail: `GET ${t.url} …`, at: stepAt(t, 0) }] }, 120)
    if (el < 6) return ok({
      status: 'running',
      steps: [
        { name: CANON[0], status: 'done', detail: `GET ${t.url} 返回 403（Cloudflare 防护页）`, at: stepAt(t, 0) },
        { name: CANON[1], status: 'running', detail: '尝试从防护页里提取真实内容…', at: stepAt(t, 1) }
      ]
    }, 120)
    return ok({
      status: 'failed',
      steps: [
        { name: CANON[0], status: 'done', detail: `GET ${t.url} 返回 403（Cloudflare 防护页）`, at: stepAt(t, 0) },
        { name: CANON[1], status: 'failed', detail: '防护页拿不到真实内容，无法继续分析', at: stepAt(t, 1) }
      ],
      error: '站点被 Cloudflare 防护拦截（HTTP 403），AI 无法读取页面内容。建议：在「设置 → 连接」里配置代理后再试；或换个时段重试。'
    }, 120)
  }

  // done-success / done-manual / accept-unsupported：约 15 秒内逐步推进到完成
  const kind = t.scenario === 'done-manual' ? 'manual' : 'ok'
  const phase = Math.min(6, Math.floor(el / 2.5))
  if (phase < 6) {
    const steps = []
    for (let i = 0; i < phase; i++) steps.push({ name: CANON[i], status: 'done', detail: DETAIL[kind][i], at: stepAt(t, i) })
    steps.push({ name: CANON[phase], status: 'running', detail: '进行中…', at: stepAt(t, phase) })
    return ok({ status: 'running', steps }, 120)
  }
  return ok({
    status: 'done',
    steps: CANON.map((n, i) => ({ name: n, status: 'done', detail: DETAIL[kind][i], at: stepAt(t, i) })),
    draft: kind === 'manual' ? DRAFT_MANUAL : DRAFT_OK
  }, 120)
}

function acceptExplore(id) {
  const t = tasks[id]
  if (!t) return fail(404, '探索任务不存在或已过期')
  if (t.scenario === 'accept-unsupported') return fail(501, '「加入任务库」还没有开放，等下个版本')
  return ok({ ok: true }, 300)
}

// ---------------- 统一入口：api.js 的 req 最先问这里 ----------------
export function mockReq(method, path, body) {
  if (!aiMockOn()) return null
  const p = String(path || '').split('?')[0]
  if (p === '/api/settings/ai') {
    if (method === 'GET') return ok(settingsGet(), 120)
    if (method === 'PUT') return ok(settingsPut(body), 200)
  }
  if (p === '/api/settings/ai/test' && method === 'POST') return ok(connTest(body), 500)
  if (p === '/api/agent/explore' && method === 'POST') return startExplore(body)
  let m = p.match(/^\/api\/agent\/explore\/([^/]+)\/accept$/)
  if (m && method === 'POST') return acceptExplore(m[1])
  m = p.match(/^\/api\/agent\/explore\/([^/]+)$/)
  if (m && method === 'GET') return exploreGet(m[1])
  return null // 其它路径不拦，继续走真实请求
}
