import { mockReq } from './aiMock'

const base = ''

// 默认 15s 超时：LLM 之外的接口都该在这个时间内回；超时/断网抛中文，页面直接 toast。
const REQ_TIMEOUT = 15000

async function req(method, path, body, opt = {}) {
  // AI 接入的后端在并行开发：localStorage 写了 aiMock=<场景> 时，AI 相关请求走假数据
  const mocked = mockReq(method, path, body)
  if (mocked) return mocked
  const ac = new AbortController()
  const timer = setTimeout(() => ac.abort(), opt.timeout || REQ_TIMEOUT)
  const o = { method, headers: {}, signal: ac.signal }
  if (body !== undefined) {
    o.headers['Content-Type'] = 'application/json'
    o.body = JSON.stringify(body)
  }
  // 路径一律按"相对当前页面"发：直连时页面在 /，解析成 /api/xxx；
  // 走飞牛网关时页面在 /app/renwutong/，自动解析成 /app/renwutong/api/xxx。
  // 用绝对路径 /api/xxx 的话，网关下会打到 fnOS 根，接口全 404、页面空白。
  const rel = String(path).replace(/^\/+/, '')
  let res
  let text
  try {
    res = await fetch(base + rel, o)
    text = await res.text()
  } catch (e) {
    if (e && e.name === 'AbortError') throw new Error('连接超时，请检查网络')
    throw new Error('无法连接服务')
  } finally {
    clearTimeout(timer)
  }
  let data = null
  try { data = text ? JSON.parse(text) : null } catch { data = { raw: text } }
  if (!res.ok) {
    const err = new Error((data && data.error) || `请求失败（${res.status}）`)
    // 调用方需要区分 409（凭据解不开）这类语义错误，不能只靠文案匹配
    err.status = res.status
    // 语义错误有时还要读 body（比如探索任务 409 时后端带回进行中任务的 id）
    err.data = data
    throw err
  }
  return data
}

export const api = {
  overview: () => req('GET', '/api/overview'),
  // 收益趋势（近 N 天，按天 × 币种 + 按站累计）
  rewardStats: (days = 30) => req('GET', `/api/stats/rewards?days=${days}`),
  sites: () => req('GET', '/api/sites'),
  site: (id) => req('GET', `/api/sites/${id}`),
  tasks: () => req('GET', '/api/tasks'),
  // 编辑弹层用：一次拿到 task / site / fields / specs / account(已绑定任务)
  taskEdit: (id) => req('GET', `/api/tasks/${id}/edit`),
  // 任务增删：只带真正变化的 key，name/window/runs 由后端按 key 落库
  taskBindings: (id, payload) => req('POST', `/api/tasks/${id}/task-bindings`, payload),
  taskTypes: () => taskTypes(),
  taskDetail: (id) => req('GET', `/api/tasks/${id}/detail`),
  createTask: (payload) => req('POST', '/api/tasks', payload),
  // WorkBuddy 保号站点：OAuth 扫码登录。start 拿 state+authUrl，poll 轮询登录结果。
  workbuddyLoginStart: () => req('POST', '/api/workbuddy/login/start', {}),
  workbuddyLoginPoll: (state) => req('POST', '/api/workbuddy/login/poll', { state }),
  patchTask: (id, payload) => req('PATCH', `/api/tasks/${id}`, payload),
  deleteTask: (id) => req('DELETE', `/api/tasks/${id}`),
  runNow: (id) => req('POST', `/api/tasks/${id}/run`),
  taskRuns: (id) => req('GET', `/api/tasks/${id}/runs`),
  runs: (limit = 30) => req('GET', `/api/runs?limit=${limit}`),
  live: () => req('GET', '/api/live'),
  // 实时日志页「程序运行日志」终端：容器内原始日志尾部 -> {lines: ["原始日志行",...], missing}
  // missing=true 表示当前环境没有日志文件（本地开发），前端显示提示行
  logsTail: (n) => req('GET', `/api/logs/tail?n=${n || 300}`),
  alerts: () => req('GET', '/api/alerts'),
  heatmap: (days = 60) => req('GET', `/api/heatmap?days=${days}`),
  rulesStatus: () => req('GET', '/api/rules/status'),
  rulesCheck: () => req('POST', '/api/rules/check'),
  rulesApply: () => req('POST', '/api/rules/apply'),
  // 上一版：每日比对 + 确认式更新。老三个接口保留，只为旧缓存 bundle 不打 404。
  rulesPending: () => req('GET', '/api/rules/pending'),
  rulesDailyCheck: (force) => req('POST', `/api/rules/daily-check${force ? '?force=1' : ''}`),
  rulesApplyPending: () => req('POST', '/api/rules/apply-pending', {}),
  rulesApplyProgress: () => req('GET', '/api/rules/apply-progress'),
  rulesDismiss: () => req('POST', '/api/rules/daily-dismiss', {}),
  updateCheck: () => req('GET', '/api/update/check'),
  updateApply: () => req('POST', '/api/update/apply', {}),
  updateStatus: () => req('GET', '/api/update/status'),
  verifyList: () => req('GET', '/api/verify/list'),
  verifyRun: (payload) => req('POST', '/api/verify/run', payload),
  settings: () => req('GET', '/api/settings'),
  saveSettings: (payload) => req('PUT', '/api/settings', payload),
  // ---- AI 助手（字段名以后端契约为准，不许改动） ----
  aiSettings: () => req('GET', '/api/settings/ai'),
  // apiKey 传空串 = 不修改已存值
  aiSaveSettings: (payload) => req('PUT', '/api/settings/ai', payload),
  aiTest: (payload) => req('POST', '/api/settings/ai/test', payload),
  // 拉模型列表 -> {ok, models:[...]} | {ok:false, message}；body {baseUrl, apiKey} 非空才覆盖已存配置（不落盘）
  aiModels: (payload) => req('POST', '/api/settings/ai/models', payload),
  // 清除已保存的 AI Key -> {ok}；之后 aiSettings().hasKey === false，baseUrl/model 不变
  aiKeyClear: () => req('DELETE', '/api/settings/ai/key'),
  // 发起会话：{text} -> {id}；text 不含 URL 也可（AI 闲聊引导）。
  // 409 = 仅当已有会话 running（body {error, id, runningId}）
  chatStart: (payload) => req('POST', '/api/agent/chat', payload),
  // {id, url, status, stage, messages, error?, taskId?, ruleId?, thinking?}
  //   status: running | waiting | ready | failed | accepted | idle
  //   messages: [{role:'ai'|'user', kind:'text'|'progress'|'draft'|'card', text, at, step?, draft?, card?}]
  //   thinking：仅处理中有值——当前这一步 LLM 正在输出的片段（思考链 / 正文尾部），前端实时展示
  chatGet: (id) => req('GET', `/api/agent/chat/${id}`),
  // 会话列表 -> {sessions: [{id, title, status, stage, url, updatedAt, createdAt}]}，按 updatedAt 倒序
  chatList: () => req('GET', '/api/agent/chat/list'),
  // {text, credentials?} -> {ok}；贴凭据时 credentials: {value: '整串'}，后端自动识别 Cookie
  chatReply: (id, payload) => req('POST', `/api/agent/chat/${id}/reply`, payload),
  // -> {ok, taskId, ruleId}
  chatAccept: (id) => req('POST', `/api/agent/chat/${id}/accept`, {}),
  // -> {ok, content}
  chatContribute: (id) => req('POST', `/api/agent/chat/${id}/contribute`, {}),
  // -> {ok}；running 中的会话后端返回错误
  chatDelete: (id) => req('DELETE', `/api/agent/chat/${id}`)
}

export function fmtTime(ts) {
  if (!ts) return '—'
  const d = new Date(ts * 1000)
  const p = (n) => String(n).padStart(2, '0')
  return `${d.getMonth() + 1}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

export function fmtRelative(ts) {
  if (!ts) return '—'
  const diff = ts * 1000 - Date.now()
  const abs = Math.abs(diff)
  const m = Math.round(abs / 60000)
  if (m < 1) return diff > 0 ? '即将执行' : '刚刚'
  if (m < 60) return diff > 0 ? `${m} 分钟后` : `${m} 分钟前`
  const h = Math.round(m / 60)
  if (h < 24) return diff > 0 ? `${h} 小时后` : `${h} 小时前`
  const d = Math.round(h / 24)
  return diff > 0 ? `${d} 天后` : `${d} 天前`
}

export const STATUS_META = {
  success: { text: '执行成功', tone: 'ok' },
  already: { text: '今日已完成', tone: 'ok' },
  not_login: { text: '凭据过期', tone: 'warn' },
  failed: { text: '失败', tone: 'bad' },
  manual: { text: '需要人工处理', tone: 'warn' },
  cred_unreadable: { text: '凭据不可解', tone: 'bad' },
  pending_confirm: { text: '待确认', tone: 'warn' },
  missed: { text: '未执行', tone: 'muted' },
  // 规则已下架不算故障：既不计成功也不计失败，只提示可删可等
  rule_missing: { text: '规则已下架', tone: 'muted' },
  running: { text: '执行中', tone: 'run' }
}

// 任务类型枚举在模块里缓存一次。文案与配色全部来自后端，
// 前端不维护第二份中文——后端改一个字这里自动跟着变。
let typesPromise = null
let typesList = []

export function taskTypes() {
  if (!typesPromise) {
    typesPromise = req('GET', '/api/task-types')
      .then(d => { typesList = d.types || []; return typesList })
      .catch(() => { typesPromise = null; return [] })
  }
  return typesPromise
}

// 已加载的类型表（同步读，供模板里直接取 tone）
export function typeMap() {
  const m = {}
  for (const t of typesList) m[t.type] = t
  return m
}

export function typeTone(type) {
  const t = typesList.find(x => x.type === type)
  return t ? t.tone : 'slate'
}

export function statusOf(s) {
  return STATUS_META[s] || { text: s || '—', tone: 'muted' }
}

// HTTP 页面下 navigator.clipboard 不可用（非安全上下文），
// 必须降级到 execCommand，否则点复制按钮毫无反应。
export async function copyText(text) {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch (e) { /* 落到下面的兜底 */ }
  const ta = document.createElement('textarea')
  ta.value = text
  ta.style.position = 'fixed'
  ta.style.top = '-1000px'
  ta.setAttribute('readonly', '')
  document.body.appendChild(ta)
  ta.select()
  ta.setSelectionRange(0, text.length)
  let ok = false
  try { ok = document.execCommand('copy') } catch (e) { ok = false }
  document.body.removeChild(ta)
  return ok
}
