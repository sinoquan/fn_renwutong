// AI 助手聊天页的 mock 数据层（后端并行开发期间，前端用它自测）。
//
// 用法：浏览器控制台执行下面任意一行后刷新页面（或 URL 加 ?aiMock=<场景>）：
//   localStorage.setItem('aiMock', 'chat-happy')  // 全流程：丢 URL→引导→贴凭据→进度→草稿→accept/contribute
//   localStorage.setItem('aiMock', 'chat-failed') // 贴凭据后失败（平静呈现 + 重试可用）
//   localStorage.setItem('aiMock', 'chat-409')    // 发起时 409：已有会话进行中
//   localStorage.setItem('aiMock', 'chat-list')   // 多会话：预置 ready/failed/accepted 三条历史 + 会话列表
//   localStorage.setItem('aiMock', 'unconfigured')// AI 未配置（页面横幅引导）
//   localStorage.setItem('aiMock', 'sites-userai')// 任务大厅/我的任务：自建站点与任务（source/verified）
//   localStorage.removeItem('aiMock')             // 关闭 mock，恢复真实接口
//
// 字段名与 API 契约一一对应，不许有任何出入：
//   GET  /api/settings/ai            -> {baseUrl, model, hasKey}
//   PUT  /api/settings/ai            body {baseUrl, apiKey, model}（apiKey 空串 = 不修改已存值）
//   POST /api/settings/ai/test       -> {ok, message, latencyMs}
//   POST /api/agent/chat             body {text} -> {id}（409 带运行中会话 id）
//   GET  /api/agent/chat/list        -> {sessions: [{id, title, status, stage, url, updatedAt, createdAt}]} 按 updatedAt 倒序
//   GET  /api/agent/chat/:id         -> {status, stage, messages, error?}
//   POST /api/agent/chat/:id/reply   body {text, credentials?} -> {ok}
//   POST /api/agent/chat/:id/accept  -> {ok, taskId}
//   POST /api/agent/chat/:id/contribute -> {ok, content}
//
// messages 元素：{role:'user'|'ai', text, at, kind?, step?, draft?}
//   kind=progress：进度窄条（step=步骤名，text=该步说明）
//   kind=draft：草稿卡（draft={yaml, lint, trial}）
//
// 后端就绪后：删掉本文件，并去掉 api.js 顶部对 mockReq 的引用即可。

const KEY = 'aiMock'
const LAST_CHAT_KEY = 'aiChatLast' // 聊天页「刷新回到最近会话」用的 localStorage 键，与 AiChat.vue 一致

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

// ---------------- 聊天会话 ----------------
// 步骤名与后端 app/internal/agent/types.go 的 Step* 常量保持一致
const CANON = ['访问站点', '分析页面', '探测接口', '生成规则草稿', '验证草稿', '产出报告']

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

const CONTRIBUTE_CONTENT = `【任务通投稿】Example 每日签到规则

# 由 AI 助手生成并试跑通过的接入规则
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
    as: 积分

说明：POST /api/checkin 即签到接口，响应 body 含 success 字段；
积分字段在 data.points。已在 2026-12 验证可用。`

// 从用户第一句话里抠出 URL（没有就用示例站）
function urlOf(text) {
  const m = String(text || '').match(/https?:\/\/[^\s，。,]+/i)
  return m ? m[0] : 'https://example.com'
}

const chats = {}
let chatSeq = 0
let runningExistId = '' // chat-409 场景里预置的「进行中」会话

function newChat(text) {
  const id = 'chat' + (++chatSeq) + '-' + (Date.now() % 100000)
  const now = Math.floor(Date.now() / 1000)
  chats[id] = {
    id,
    title: '',              // 会话列表里的标题；没给就用「host 接入会话」兜底
    scenario: scenarioOf(), // 创建时刻的场景；之后切场景不影响已存在的会话
    url: urlOf(text),
    t0: now,
    creds: false,
    replyAt: 0,
    retried: false,
    accepted: false,
    fixed: null // 开场白会话的一次性问答
  }
  return chats[id]
}

// 第一阶段（还没贴凭据）：1.5s 内 running，之后 waiting 等凭据
function chatMsgsBeforeCreds(c, now) {
  const el = now - c.t0
  const msgs = [
    { role: 'user', text: `帮我接入 ${c.url} 的签到`, at: c.t0 },
  ]
  if (el < 1.5) {
    msgs.push({ role: 'ai', text: `好嘞，我先去看看 ${c.url} 的页面结构…`, at: c.t0 + 1 })
    msgs.push({ role: 'ai', kind: 'progress', step: CANON[0], text: '进行中…', at: c.t0 + 1 })
    return { status: 'running', stage: 'visit', msgs }
  }
  msgs.push({ role: 'ai', text: `好嘞，我先去看看 ${c.url} 的页面结构…`, at: c.t0 + 1 })
  msgs.push({ role: 'ai', kind: 'progress', step: CANON[0], text: '返回 200，用时 1.1s', at: c.t0 + 2 })
  msgs.push({ role: 'ai', kind: 'progress', step: CANON[1], text: '识别到登录页与签到入口在 /user 页', at: c.t0 + 3 })
  msgs.push({
    role: 'ai',
    text: '需要这个站的登录凭据才能继续：把 Cookie 或账号密码贴到下面的输入框发我（选「凭据」模式），我来试登录并探测签到接口。',
    at: c.t0 + 4
  })
  return { status: 'waiting', stage: 'credentials', msgs }
}

// 第二阶段（贴过凭据）：2s 探测接口 → 4s 出草稿（ready）
// chat-failed 场景在 4s 时转 failed；点重试（reply）后按 happy 流程重跑
function chatMsgsAfterCreds(c, now) {
  const el2 = now - c.replyAt
  const base = chatMsgsBeforeCreds(c, c.t0 + 9).msgs // waiting 阶段的消息全部保留在前
  base.push({ role: 'user', text: c.credNote || '（已贴凭据：cookie）', at: c.replyAt })
  if (c.scenario === 'chat-failed' && el2 >= 4 && !c.retried) {
    base.push({ role: 'ai', text: '收到，正在试登录并探测签到接口…', at: c.replyAt + 1 })
    base.push({ role: 'ai', kind: 'progress', step: CANON[2], text: '防护页拿不到真实内容，无法继续分析', at: c.replyAt + 3 })
    return {
      status: 'failed',
      stage: 'probe',
      msgs: base,
      error: '站点被 Cloudflare 防护拦截（HTTP 403），AI 无法读取页面内容。建议：在「设置 → 连接」里配置代理后再试；或换个时段重试。'
    }
  }
  base.push({ role: 'ai', text: '收到，正在试登录并探测签到接口…', at: c.replyAt + 1 })
  if (el2 < 2) {
    base.push({ role: 'ai', kind: 'progress', step: CANON[2], text: '进行中…', at: c.replyAt + 1 })
    return { status: 'running', stage: 'probe', msgs: base }
  }
  if (el2 < 4) {
    base.push({ role: 'ai', kind: 'progress', step: CANON[2], text: '找到候选接口 POST /api/checkin（响应里有积分字段）', at: c.replyAt + 2 })
    base.push({ role: 'ai', kind: 'progress', step: CANON[3], text: '规则草稿 v1 已生成：1 个请求步骤 + 积分采集', at: c.replyAt + 3 })
    return { status: 'running', stage: 'draft', msgs: base }
  }
  base.push({ role: 'ai', kind: 'progress', step: CANON[2], text: '找到候选接口 POST /api/checkin（响应里有积分字段）', at: c.replyAt + 2 })
  base.push({ role: 'ai', kind: 'progress', step: CANON[3], text: '规则草稿 v1 已生成：1 个请求步骤 + 积分采集', at: c.replyAt + 3 })
  base.push({ role: 'ai', text: '草稿出来了，AI 的判断不一定全对，检查下面的规则和试跑结果再决定。', at: c.replyAt + 4 })
  base.push({ role: 'ai', kind: 'draft', draft: DRAFT_OK, at: c.replyAt + 4 })
  return { status: 'ready', stage: 'done', msgs: base }
}

function chatGet(id) {
  const c = chats[id]
  if (!c) return fail(404, '会话不存在或已过期')
  if (c.accepted) {
    const d = chatMsgsAfterCreds(c, c.replyAt + 10)
    return ok({ status: 'accepted', stage: 'accepted', messages: d.msgs }, 120)
  }
  if (c.fixed) return ok({ status: c.fixed.status, stage: 'answer', messages: c.fixed.messages }, 120)
  const now = Math.floor(Date.now() / 1000)
  const d = c.creds ? chatMsgsAfterCreds(c, now) : chatMsgsBeforeCreds(c, now)
  return ok({ status: d.status, stage: d.stage, messages: d.msgs, error: d.error }, 120)
}

function chatStart(b = {}) {
  const sc = scenarioOf()
  if (sc === 'chat-409') {
    // 预置一个进行中的会话，409 body 带它的 id，「继续那个会话」要能打开
    if (!runningExistId) runningExistId = newChat('帮我接入 https://example.com 的签到').id
    return fail(409, '已有会话进行中', { id: runningExistId })
  }
  const text = String(b.text || '').trim()
  if (!text) return fail(400, '消息不能为空')
  const c = newChat(text)
  // 没有 URL 的开场白：AI 回一句引导就停，等用户贴 URL
  if (!/https?:\/\//i.test(text)) {
    const now = Math.floor(Date.now() / 1000)
    c.fixed = {
      status: 'ready',
      messages: [
        { role: 'user', text, at: now },
        { role: 'ai', text: '把网站地址发我（https:// 开头），再告诉我你想干什么——签到、领积分还是保活。我会自己分析页面、找接口、生成接入规则，你只需要贴一次凭据。', at: now + 1 }
      ]
    }
  }
  return ok({ id: c.id }, 260)
}

function chatReply(id, b = {}) {
  const c = chats[id]
  if (!c) return fail(404, '会话不存在或已过期')
  const now = Math.floor(Date.now() / 1000)
  const credVal = b.credentials && (b.credentials.value || b.credentials.cookie || b.credentials.token)
  const text = String(b.text || '').trim()
  const combined = (text + ' ' + (credVal || '')).trim()
  if (c.fixed) {
    // 开场白会话：用户补了 URL 就转入正常探索流程；否则追问一次引导
    if (/https?:\/\//i.test(combined)) {
      c.fixed = null
      c.url = urlOf(combined)
      c.t0 = now
      return ok({ ok: true }, 200)
    }
    c.fixed.messages.push(
      { role: 'user', text: text || '（已贴凭据）', at: now },
      { role: 'ai', text: '还差一个网站地址：把 https:// 开头的站点链接发我就可以开始了。', at: now + 1 }
    )
    return ok({ ok: true }, 200)
  }
  if (!c.creds) {
    c.creds = true
    c.replyAt = now
    c.credNote = credVal ? `（已贴凭据：${String(credVal).slice(0, 24)}…）` : (text || '（已贴凭据）')
  } else {
    // 重试 / 追问：重跑第二阶段
    c.replyAt = now
    c.retried = true
  }
  return ok({ ok: true }, 200)
}

function chatAccept(id) {
  const c = chats[id]
  if (!c) return fail(404, '会话不存在或已过期')
  c.accepted = true
  return ok({ ok: true, taskId: 'task-mock-' + id.slice(-4) }, 300)
}

function chatContribute(id) {
  const c = chats[id]
  if (!c) return fail(404, '会话不存在或已过期')
  return ok({ ok: true, content: CONTRIBUTE_CONTENT }, 300)
}

// ---------------- 会话列表（多会话聊天） ----------------
// host 提取不用 new URL：Node 单测的 vm 沙箱里没有 URL 全局
function hostOf(url) {
  return String(url || '').replace(/^https?:\/\//i, '').split('/')[0] || '站点'
}

// 与 chatGet 同一套状态机，推导列表行的 status/stage
function sessionMeta(c, now) {
  if (c.accepted) return { status: 'accepted', stage: 'accepted' }
  if (c.fixed) return { status: c.fixed.status, stage: 'answer' }
  const d = c.creds ? chatMsgsAfterCreds(c, now) : chatMsgsBeforeCreds(c, now)
  return { status: d.status, stage: d.stage }
}

// chat-list 场景预置 3 条历史会话：ready / failed / accepted，updatedAt 各不相同（倒序排列）
let presetsLoaded = false
function ensurePresetChats() {
  if (presetsLoaded) return
  presetsLoaded = true
  const now = Math.floor(Date.now() / 1000)
  const mk = (url, title, status, ageSec) => {
    const c = newChat(`帮我接入 ${url} 的签到`)
    c.title = title
    c.creds = true
    c.t0 = now - ageSec - 300
    c.replyAt = now - ageSec
    if (status === 'failed') c.scenario = 'chat-failed' // 触发 chatMsgsAfterCreds 的 failed 分支
    if (status === 'accepted') c.accepted = true
  }
  mk('https://www.52pojie.cn/', '52pojie 每日签到', 'ready', 45)
  mk('https://demo.example.org', 'demo.example.org 领积分', 'failed', 3820)
  mk('https://bbs.example.net', '示例论坛保号', 'accepted', 86640)
}

function chatList() {
  const sc = scenarioOf()
  if (sc === 'chat-list') ensurePresetChats()
  const now = Math.floor(Date.now() / 1000)
  const sessions = Object.values(chats)
    // chat-list 场景要能看到全部（含其它场景建过的）；其它场景只列本场景的会话
    .filter(c => sc === 'chat-list' || c.scenario === sc)
    .map(c => {
      const meta = sessionMeta(c, now)
      return {
        id: c.id,
        title: c.title || (hostOf(c.url) + ' 接入会话'),
        status: meta.status,
        stage: meta.stage,
        url: c.url,
        updatedAt: c.accepted ? c.replyAt + 10 : (c.replyAt || c.t0),
        createdAt: c.t0
      }
    })
  sessions.sort((a, b) => b.updatedAt - a.updatedAt)
  return ok({ sessions }, 120)
}

// ---------------- 任务大厅：自建站点/任务（source + verified 字段） ----------------
function sitesList() {
  if (scenarioOf() !== 'sites-userai') return null // 只有这个场景才拦 /api/sites
  const now = Math.floor(Date.now() / 1000)
  return {
    sites: [
      { id: 'mock-userai-1', name: 'AI 接入的示例站', url: 'https://example.com', category: 'forum', categoryText: '论坛', hasTask: true, multiTask: false, source: 'user_ai', verified: false, lastStatus: 'success', lastMessage: 'AI 生成的任务第一次执行成功' },
      { id: 'mock-userai-2', name: 'AI 接入的已验证站', url: 'https://demo.example.org', category: 'forum', categoryText: '论坛', hasTask: true, multiTask: false, source: 'user_ai', verified: true, lastStatus: 'success', lastMessage: '已连续 7 天执行成功' },
      { id: 'mock-builtin-1', name: '内置示例论坛', url: 'https://bbs.example.net', category: 'forum', categoryText: '论坛', hasTask: true, multiTask: true, source: 'builtin', lastStatus: 'already', lastMessage: '' },
      { id: 'mock-rulesync-1', name: '规则库同步站', url: 'https://sync.example.io', category: 'other', categoryText: '其他', hasTask: false, multiTask: false, source: 'rulesync' }
    ],
    categories: [
      { key: 'forum', label: '论坛' },
      { key: 'other', label: '其他' }
    ],
    ts: now
  }
}

// 「我的任务」的自建任务（带 source/verified，前端据此渲染待验证/已验证徽标）
function tasksList() {
  if (scenarioOf() !== 'sites-userai') return null
  const now = Math.floor(Date.now() / 1000)
  return {
    tasks: [
      { id: 't-userai-1', siteId: 'mock-userai-1', taskKey: '每日签到', taskKind: 'checkin', name: 'AI 接入的示例站',
        enabled: true, lastStatus: 'success', okCount: 3, badCount: 0, nextRunAt: now + 3600, createdAt: now - 86400,
        lastMessage: 'AI 生成的任务第一次执行成功', source: 'user_ai', verified: false }
    ]
  }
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
  if (p === '/api/agent/chat' && method === 'POST') return chatStart(body)
  // 注意顺序：/list 必须在通配 /:id 之前，否则会被当成会话 id 去查
  if (p === '/api/agent/chat/list' && method === 'GET') return chatList()
  let m = p.match(/^\/api\/agent\/chat\/([^/]+)\/reply$/)
  if (m && method === 'POST') return chatReply(m[1], body)
  m = p.match(/^\/api\/agent\/chat\/([^/]+)\/accept$/)
  if (m && method === 'POST') return chatAccept(m[1])
  m = p.match(/^\/api\/agent\/chat\/([^/]+)\/contribute$/)
  if (m && method === 'POST') return chatContribute(m[1])
  m = p.match(/^\/api\/agent\/chat\/([^/]+)$/)
  if (m && method === 'GET') return chatGet(m[1])
  if (p === '/api/sites' && method === 'GET') {
    const d = sitesList()
    if (d) return ok(d, 120)
  }
  if (p === '/api/tasks' && method === 'GET') {
    const d = tasksList()
    if (d) return ok(d, 120)
  }
  return null // 其它路径不拦，继续走真实请求
}

// 导出给 Node 单测：真实 localStorage/location 不可用时也能驱动场景切换
export const __internals = { scenarioOf, LAST_CHAT_KEY }
