// AI 助手聊天页的 mock 数据层（后端并行开发期间，前端用它自测）。
//
// 用法：浏览器控制台执行下面任意一行后刷新页面（或 URL 加 ?aiMock=<场景>）：
//   localStorage.setItem('aiMock', 'chat-happy')  // 全流程：丢 URL→引导→贴凭据→进度→草稿→accept/contribute
//   localStorage.setItem('aiMock', 'chat-failed') // 贴凭据后失败：AI 人话 text + error card（technical 折叠）；重试可恢复
//   localStorage.setItem('aiMock', 'chat-idle')   // 纯对话：预置一条 idle 会话（只有首条 AI 引导语）
//   localStorage.setItem('aiMock', 'chat-409')    // 发起时 409：已有会话 running（body 带 id/runningId）
//   localStorage.setItem('aiMock', 'chat-list')   // 多会话：预置 ready/failed/accepted/idle 四条历史 + 会话列表（可删除）
//   localStorage.setItem('aiMock', 'unconfigured')// AI 未配置（输入框上方内联提示 + 去设置）
//   localStorage.setItem('aiMock', 'chat-resume') // 回到 AI 页自动接上：预置一条一直 running 的会话（带 thinking）
//   localStorage.setItem('aiMock', 'sites-userai')// 任务大厅/我的任务：自建站点与任务（source/verified）
//   localStorage.removeItem('aiMock')             // 关闭 mock，恢复真实接口
//
// 通用流程（除 chat-409 外都能走）：
//   ① 首句不含 URL → idle，AI 问网址；补 URL → 进入探索
//   ② 含 URL → running（访问站点/分析页面，running 期间带 thinking）→ 1.5s 后 waiting 等凭据
//   ③ reply 带整串 Cookie（credentials.value 含 ";" 和 "="）→ 用户消息记为「Cookie」→ 探测 → 4s 出草稿 ready
//   ④ accept → accepted + 追加 card{type:'accepted'}
//   ⑤ DELETE /api/agent/chat/:id → {ok}；running 中返回 409
//
// 字段名与 API 契约一一对应，不许有任何出入：
//   GET  /api/settings/ai            -> {baseUrl, model, hasKey}
//   PUT  /api/settings/ai            body {baseUrl, apiKey, model}（apiKey 空串 = 不修改已存值）
//   POST /api/settings/ai/test       -> {ok, message, latencyMs}
//   POST /api/settings/ai/models    body {baseUrl?, apiKey?} -> {ok, models:[...]} | {ok:false, message}（不落盘）
//   POST /api/agent/chat             body {text} -> {id}（409 body {error, id, runningId}）
//   GET  /api/agent/chat/list        -> {sessions: [{id, title, status, stage, url, updatedAt, createdAt}]} 按 updatedAt 倒序
//   GET  /api/agent/chat/:id         -> {id, url, status, stage, messages, error?, taskId?, ruleId?, thinking?}
//     thinking：仅 running 时有值（当前这一步 LLM 正在输出的片段），其它状态不下发
//   POST /api/agent/chat/:id/reply   body {text, credentials?:{name:value}} -> {ok}
//   POST /api/agent/chat/:id/accept  -> {ok, taskId, ruleId}
//   POST /api/agent/chat/:id/contribute -> {ok, content}
//   DELETE /api/agent/chat/:id       -> {ok}
//
// messages 元素：{role:'ai'|'user', kind:'text'|'progress'|'draft'|'card', text, at, step?, draft?, card?}
//   kind=progress：过程步骤（step=步骤名，text=该步说明），前端把连续的折叠成一行
//   kind=draft：草稿卡（draft={yaml, lint:[{line,message}], trial:{status, checkResult, detail?}}）
//   kind=card：card={type:'accepted', taskId, ruleId} | {type:'error', title, detail, technical}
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

// 模型列表：与后端 handleAIModels 同语义——baseUrl 非空才覆盖已存配置、不落盘；
// 服务不支持 /models（404/405）时 ok=false + 人话提示；成功/失败都是 HTTP 200
function aiModels(b = {}) {
  const baseUrl = typeof b.baseUrl === 'string' && b.baseUrl.trim() ? b.baseUrl.trim() : aiCfg.baseUrl
  if (scenarioOf() === 'unconfigured' || !baseUrl) return { ok: false, message: '未配置 Base URL，请先填写并保存' }
  if (baseUrl.includes('bad')) return { ok: false, message: '这个 AI 服务不支持列出模型，请手动填写模型名' }
  return { ok: true, models: ['deepseek-chat', 'deepseek-reasoner', 'qwen3-32b'] }
}

// ---------------- 聊天会话 ----------------
// 步骤名与后端 app/internal/agent/types.go 的 Step* 常量保持一致
const CANON = ['访问站点', '分析页面', '探测接口', '生成规则草稿', '验证草稿', '产出报告']
const nowSec = () => Math.floor(Date.now() / 1000)
const ai = (text, at) => ({ role: 'ai', kind: 'text', text, at })
const prog = (step, text, at) => ({ role: 'ai', kind: 'progress', step, text, at })
const user = (text, at) => ({ role: 'user', kind: 'text', text, at })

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

// 从用户第一句话里抠出 URL（没有就返回空串：此时 AI 先问网址）
function urlOf(text) {
  const m = String(text || '').match(/https?:\/\/[^\s，。,]+/i)
  return m ? m[0] : ''
}

// host 提取不用 new URL：Node 单测的 vm 沙箱里没有 URL 全局
function hostOf(url) {
  return String(url || '').replace(/^https?:\/\//i, '').split('/')[0] || '站点'
}

// 后端「自动识别 Cookie」：整串里既有 ";" 又有 "="，或是 cookie= 开头，都按 Cookie 记
function credKindOf(v) {
  const s = String(v || '')
  return (/;\s*[^;=]+=/.test(s) || /^\s*(cookie| Cookie)\s*[:=]/i.test(s)) ? 'Cookie' : '账号密码'
}

const chats = {}
let chatSeq = 0
let taskSeq = 7
let runningExistId = '' // chat-409 场景里预置的「进行中」会话
let resumeChatId = ''   // chat-resume 场景里预置的「一直处理中」会话

// chat-resume：预置一条停在「访问站点」这一步、一直 running 的会话（holdRunning），
// 用来验证「回到 AI 页自动接上进行中的对话」；创建时刻往前拨 50 秒，页面能显示「已用 50 秒」
function ensureResumeChat() {
  if (resumeChatId || scenarioOf() !== 'chat-resume') return
  const c = newChat('帮我接入 https://resume.example.com 的每日签到')
  c.holdRunning = true
  c.title = 'resume.example.com 接入会话'
  c.t0 = nowSec() - 50
  resumeChatId = c.id
}

// running 期间实时下发的 thinking：按这一步开始后的秒数慢慢变长，模拟流式输出
const THINK_HEAD = '先看看首页有没有签到入口的链接。'
const THINK_TAIL = '页面里有「用户中心」的导航，签到按钮一般在 /user 页面里，先去那里找找签到表单的字段名。'
function thinkingOf(c, now) {
  const el = now - (c.holdRunning ? c.t0 + 1 : c.t0)
  return el < 3 ? THINK_HEAD : THINK_HEAD + THINK_TAIL
}

function newChat(text) {
  const id = 'chat' + (++chatSeq) + '-' + (Date.now() % 100000)
  chats[id] = {
    id,
    title: '',              // 会话列表里的标题；没给就用第一条用户消息 / host 兜底
    scenario: scenarioOf(), // 创建时刻的场景；之后切场景不影响已存在的会话
    url: urlOf(text),       // 空串 = 还没拿到网址（idle 纯对话）
    firstText: String(text || ''),
    t0: nowSec(),           // 探索起点（拿到 URL 的时刻）
    creds: false,
    credNote: '',
    replyAt: 0,             // 贴凭据 / 重试的时刻
    retried: false,
    accepted: false,
    taskId: '',
    extra: [],              // idle 阶段的追问记录 [{user, ai, at}]
    texts: []               // 探索阶段用户追加的文本消息（重试等），按真实后端那样落盘在消息流里
  }
  return chats[id]
}

function touch(c) { c.t0 = nowSec() }

// ① 纯对话（没网址）：AI 问网址后 idle 等输入
function idleState(c) {
  const msgs = [user(c.firstText, c.t0 - 1), ai('把网站地址发我（https:// 开头），再告诉我你想干什么——签到、领积分还是保活。我会自己分析页面、找接口、生成接入规则，你只需要贴一次凭据。', c.t0)]
  for (const x of c.extra) msgs.push(user(x.user, x.at), ai(x.ai, x.at))
  return { status: 'idle', stage: 'ask_url', msgs }
}

// ② 探索前半段（有网址、没凭据）：1.5s 内 running，之后 waiting 等凭据
function beforeCreds(c, now) {
  const el = now - c.t0
  const msgs = [user(c.firstText, c.t0 - 1)]
  msgs.push(ai('好嘞，我先去看看 ' + c.url + ' 的页面结构…', c.t0 + 1))
  if (el < 1.5 || c.holdRunning) {
    msgs.push(prog(CANON[0], '正在访问站点…', c.t0 + 1))
    return { status: 'running', stage: 'visit', msgs, thinking: thinkingOf(c, now) }
  }
  msgs.push(prog(CANON[0], '返回 200，用时 1.1s', c.t0 + 2))
  msgs.push(prog(CANON[1], '识别到登录页与签到入口在 /user 页', c.t0 + 3))
  msgs.push(ai('需要这个站的登录凭据才能继续：把 **Cookie** 或账号密码直接贴到下面的输入框发我，我来试登录并探测签到接口。不会保存到对话记录里。', c.t0 + 4))
  return { status: 'waiting', stage: 'credentials', msgs }
}

// ③ 贴过凭据：2s 探测 → 4s 出草稿（ready）
// chat-failed 场景在 4s 时转 failed：AI text 是人话 + card{type:'error'}，顶层 error 是技术细节；重试后按 happy 重跑
function afterCreds(c, now) {
  const el2 = now - c.replyAt
  const msgs = beforeCreds(c, c.t0 + 9).msgs
  msgs.push(user(c.credNote, c.replyAt))
  for (const t of c.texts) msgs.push(user(t.text, t.at))
  msgs.push(ai(c.texts.length ? '好，我再试一次…' : '收到，正在试登录并探测签到接口…', c.replyAt + 1))
  if (el2 < 2) {
    msgs.push(prog(CANON[2], '正在探测候选入口…', c.replyAt + 1))
    return { status: 'running', stage: 'probe', msgs, thinking: '用刚才拿到的 Cookie 请求 /user 页，看看返回的 HTML 里有没有签到按钮和接口地址。' }
  }
  msgs.push(prog(CANON[2], '找到候选接口 POST /api/checkin（响应里有积分字段）', c.replyAt + 2))
  if (c.scenario === 'chat-failed' && el2 >= 4 && !c.retried) {
    msgs.push(prog(CANON[2], '防护页拿不到真实内容，无法继续分析', c.replyAt + 3))
    // 与后端一致：失败时 text 与 error 卡的 detail 是同一段人话（text 进 LLM 历史，页面只显示卡片）
    const detail = '这个网站把我的访问拦在了验证页，拿不到登录后的真实内容，所以没法分析签到接口。配置代理或换个时段再试通常能过。'
    msgs.push(ai(detail, c.replyAt + 4))
    msgs.push({
      role: 'ai', kind: 'card', text: '', at: c.replyAt + 4,
      card: {
        type: 'error',
        title: '站点有防护验证，暂时读不到页面',
        detail,
        technical: 'GET https://demo.example.org/ -> 403 Cloudflare Challenge (cf-mitigated: challenge)\npage fetch failed: exit status 1\nLLM response head: "<!DOCTYPE html><html lang=\\"en-US\\"><head><title>Just a moment...</title>"\nJSON 解析失败: invalid character \'<\' looking for beginning of value'
      }
    })
    return { status: 'failed', stage: 'probe', msgs, error: 'GET / -> 403 Cloudflare Challenge; page fetch failed; JSON 解析失败: invalid character \'<\'' }
  }
  if (el2 < 4) {
    msgs.push(prog(CANON[3], '正在生成规则草稿…', c.replyAt + 3))
    return { status: 'running', stage: 'draft', msgs, thinking: '签到接口是 POST /api/checkin，需要带 Cookie。reward 从响应的 data.points 取。' }
  }
  msgs.push(prog(CANON[3], '规则草稿 v1 已生成：1 个请求步骤 + 积分采集', c.replyAt + 3))
  msgs.push(prog(CANON[4], '语法检查通过，试跑 1 次成功', c.replyAt + 4))
  msgs.push(ai('草稿出来了，我试着跑了一遍是成功的。AI 的判断不一定全对，检查下面的规则和试跑结果再决定要不要加入。', c.replyAt + 4))
  msgs.push({ role: 'ai', kind: 'draft', text: '', at: c.replyAt + 4, draft: DRAFT_OK })
  return { status: 'ready', stage: 'done', msgs }
}

function stateOf(c, now) {
  if (!c.url) return idleState(c)
  if (!c.creds) return beforeCreds(c, now)
  return afterCreds(c, now)
}

function chatGet(id) {
  ensureResumeChat()
  const c = chats[id]
  if (!c) return fail(404, '会话不存在或已过期')
  const d = stateOf(c, nowSec())
  if (c.accepted) {
    d.status = 'accepted'
    d.stage = 'accepted'
    // 与后端一致：accepted 卡只出这一条，text 是给人看的一句（含任务编号），ruleId 只在 card 里
    d.msgs = d.msgs.concat([{
      role: 'ai', kind: 'card', text: `已加入「我的任务」，并创建了每日任务 #${c.taskId}`, at: c.replyAt + 10,
      card: { type: 'accepted', taskId: c.taskId, ruleId: c.ruleId }
    }])
  }
  // thinking 只在处理中下发（与后端 chatView.Thinking `json:"thinking,omitempty"` 一致）
  if (d.status !== 'running' || !d.thinking) delete d.thinking
  return ok({ id: c.id, url: c.url, status: d.status, stage: d.stage, messages: d.msgs, error: d.error, taskId: c.taskId || undefined, ruleId: c.ruleId || undefined, ...(d.thinking ? { thinking: d.thinking } : {}) }, 120)
}

function chatStart(b = {}) {
  const sc = scenarioOf()
  if (sc === 'chat-409') {
    // 预置一个 running 的会话，409 body 带它的 id/runningId，「继续那个会话」要能打开
    if (!runningExistId) runningExistId = newChat('帮我接入 https://example.com 的签到').id
    return fail(409, '已有会话正在处理，等它结束或继续那个会话', { id: runningExistId, runningId: runningExistId })
  }
  const text = String(b.text || '').trim()
  if (!text) return fail(400, '消息不能为空')
  const c = newChat(text)
  // 不含 URL 也能建会话：AI 回一句引导就 idle（纯对话等待输入）
  return ok({ id: c.id }, 260)
}

function chatReply(id, b = {}) {
  const c = chats[id]
  if (!c) return fail(404, '会话不存在或已过期')
  const now = nowSec()
  const credObj = b.credentials || {}
  const credName = Object.keys(credObj)[0] || ''
  const credVal = credObj.value || credObj.cookie || credObj.token || ''
  const text = String(b.text || '').trim()
  if (!c.url) {
    // idle 纯对话：补了 URL 就转入探索；否则追问一次
    const got = urlOf(text)
    if (got) {
      c.url = got
      c.firstText = text
      touch(c)
      return ok({ ok: true }, 200)
    }
    c.extra.push({
      user: text || '（已发送凭据）', ai: '还差一个网站地址：把 https:// 开头的站点链接发我就可以开始了。', at: now
    })
    return ok({ ok: true }, 200)
  }
  if (credVal) {
    c.creds = true
    c.replyAt = now
    c.credNote = `已发送凭据：${credKindOf(credVal)}` // 凭据原文不进消息，只记类型
    return ok({ ok: true }, 200)
  }
  if (!c.creds) {
    // 文本里直接带了凭据样的内容：按凭据处理（与后端「自动识别 Cookie」一致）
    c.creds = true
    c.replyAt = now
    c.credNote = `已发送凭据：${credKindOf(text)}`
  } else {
    // 重试 / 追问 / 排队发来的消息：先落盘用户消息，再重跑后半段
    c.texts.push({ text, at: now })
    c.replyAt = now
    c.retried = true
  }
  return ok({ ok: true }, 200)
}

function chatAccept(id) {
  const c = chats[id]
  if (!c) return fail(404, '会话不存在或已过期')
  if (c.accepted) return ok({ ok: true, taskId: c.taskId, ruleId: c.ruleId }, 100)
  c.accepted = true
  c.taskId = String(++taskSeq)
  c.ruleId = 'rule-mock-' + c.taskId
  return ok({ ok: true, taskId: c.taskId, ruleId: c.ruleId }, 300)
}

function chatContribute(id) {
  const c = chats[id]
  if (!c) return fail(404, '会话不存在或已过期')
  return ok({ ok: true, content: CONTRIBUTE_CONTENT }, 300)
}

function chatDelete(id) {
  const c = chats[id]
  if (!c) return fail(404, '会话不存在或已过期')
  const d = stateOf(c, nowSec())
  if (d.status === 'running') return fail(409, '对话还在处理中，结束后才能删除')
  delete chats[id]
  return ok({ ok: true }, 150)
}

// ---------------- 会话列表（多会话聊天） ----------------
// 与 chatGet 同一套状态机，推导列表行的 status/stage
function sessionMeta(c, now) {
  if (c.accepted) return { status: 'accepted', stage: 'accepted' }
  const d = stateOf(c, now)
  return { status: d.status, stage: d.stage }
}

// chat-list 场景预置 4 条历史会话：ready / failed / accepted / idle，updatedAt 各不相同（倒序排列）
let presetsLoaded = false
function ensurePresetChats() {
  if (presetsLoaded) return
  presetsLoaded = true
  const now = nowSec()
  const mk = (url, title, status, ageSec) => {
    const c = newChat(`帮我接入 ${url} 的签到`)
    c.title = title
    if (status === 'idle') { c.url = ''; c.firstText = '这个网站怎么自动签到？'; return c }
    c.creds = true
    c.credNote = '已发送凭据：Cookie'
    c.t0 = now - ageSec - 300
    c.replyAt = now - ageSec
    if (status === 'failed') c.scenario = 'chat-failed' // 触发 afterCreds 的 failed 分支
    if (status === 'accepted') { c.accepted = true; c.taskId = String(++taskSeq); c.ruleId = 'rule-mock-' + c.taskId }
    return c
  }
  mk('https://www.52pojie.cn/', '52pojie 每日签到', 'ready', 45)
  mk('https://demo.example.org', 'demo.example.org 领积分', 'failed', 3820)
  mk('https://bbs.example.net', '示例论坛保号', 'accepted', 86640)
  const idle = mk('', '这个网站怎么自动签到？', 'idle', 7200)
  idle.t0 = now - 7200
  idle.presetIdle = true // chat-idle 场景的列表只列这一条
}

function chatList() {
  const sc = scenarioOf()
  if (sc === 'chat-list' || sc === 'chat-idle') ensurePresetChats()
  if (sc === 'chat-resume') ensureResumeChat()
  const now = nowSec()
  const sessions = Object.values(chats)
    // chat-list 列出全部（含预置的四条）；chat-idle 只列预置的 idle；其它场景只列本场景的会话
    .filter(c => sc === 'chat-list' ? true : (sc === 'chat-idle' ? c.presetIdle === true : c.scenario === sc))
    .map(c => {
      const meta = sessionMeta(c, now)
      const first = (c.firstText || '').replace(/\s+/g, ' ')
      return {
        id: c.id,
        title: c.title || (c.url ? hostOf(c.url) + ' 接入会话' : (first.length > 24 ? first.slice(0, 24) + '…' : first) || '新对话'),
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
  const now = nowSec()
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
  const now = nowSec()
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
  if (p === '/api/settings/ai/models' && method === 'POST') return ok(aiModels(body), 420)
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
  if (m && method === 'DELETE') return chatDelete(m[1])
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
export const __internals = { scenarioOf, credKindOf }
