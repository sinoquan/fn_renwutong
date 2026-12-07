// 「AI 助手」聊天页：像 ChatGPT 那样的对话——发消息、看回复、贴凭据、确认草稿。
// 首屏是助手引导（头像 + 一句话 + 4 张示例卡），有会话后是消息流 + 固定在底部的输入区。
//
// 路由：#/ai/<会话id>（App.vue 支持一级子路径）。无 id 时按 localStorage
// 最近会话恢复，刷新后回到上次的聊天。
// 行为：status=running/waiting 时 2s 轮询，idle/ready/failed/accepted 停止。
//
// 设计基调：AI 成功率不会是 100%，failed 和「只能人工」都是正常产出，
// 平静呈现，不做成功庆祝 / 失败难堪的极端设计。
<script setup>
import { computed, inject, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { api, copyText, fmtRelative, fmtTime } from '../api'
import { askConfirm } from '../confirm'
import { useTopbar } from '../topbar'

// 助手头像（圆形底 + 内联 SVG 机器人），模板里多处复用
const AVATAR = '<span class="chat-avatar-in"><svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="8" width="16" height="11" rx="3"/><path d="M12 8V5"/><circle cx="12" cy="4" r="1"/><circle cx="9" cy="13" r="1" fill="currentColor" stroke="none"/><circle cx="15" cy="13" r="1" fill="currentColor" stroke="none"/><path d="M9.5 16.2c1.6 1 3.4 1 5 0"/></svg></span>'

const props = defineProps({
  taskId: { type: String, default: '' } // 会话 id（hash 子路径带进来）
})
const emit = defineEmits(['go'])
const toast = inject('toast')
const tb = useTopbar()
const tbToken = {}

// 「刷新回到最近会话」用的键，aiMock.js 注释里同款
const LAST_KEY = 'aiChatLast'
// 到这些状态就停轮询；waiting 仍在等后端，继续轮询
const STOP_STATUSES = ['idle', 'ready', 'failed', 'accepted']
const POLL_MS = 2000
const MAX_POLL_FAILS = 3

const aiCfg = ref(null)         // GET /api/settings/ai
const cfgErr = ref('')
const st = ref(null)            // 最近一次 GET /api/agent/chat/:id 的响应
const pendingMsgs = ref([])     // 本地回显的用户消息（服务端落盘后自动去掉）
const queue = ref([])           // AI 处理中时排队的消息，状态回到可输入时自动发出
const acceptedLocal = ref(false)
const localTaskId = ref('')
const notFound = ref(false)
const pollErr = ref('')
const busy409 = ref(null)       // 发起会话撞 409：{ id: 进行中会话 }

const input = ref('')
const credDismissed = ref('')   // 用户点 × 取消「Cookie 识别」时的输入内容（同一内容不再提示）
const sending = ref(false)
const accepting = ref(false)
const contribOpen = ref(false)
const contribText = ref('')
const contribBusy = ref(false)
const copiedContrib = ref(false)

// 折叠态：key → bool
const stepsOpen = ref({})       // 过程步骤组
const yamlOpen = ref({})        // 草稿 YAML
const techOpen = ref({})        // error card 技术详情
const copiedYaml = ref('')

// ---- 会话列表（顶栏「历史」下拉） ----
const sessions = ref([])        // GET /api/agent/chat/list 的 sessions
const histOpen = ref(false)
const deleting = ref({})        // id → bool

const scrollEl = ref(null)
const inputEl = ref(null)

let timer = null
let stopped = false
let polling = false
let pollFails = 0
let lastMsgCount = -1
let pendingSeq = 0
let keepHist = false       // 删除当前会话时历史下拉保持打开（方便连删）

const notConfigured = computed(() => !!(aiCfg.value && aiCfg.value.hasKey === false))
const status = computed(() => (st.value && st.value.status) || '')
const running = computed(() => status.value === 'running')
const waiting = computed(() => status.value === 'waiting')
const failed = computed(() => status.value === 'failed')
const serverMsgs = computed(() => (st.value && st.value.messages) || [])

// 服务端已落盘的用户消息数：本地回显以此为准对账
const serverUserCount = computed(() => serverMsgs.value.filter(m => m && m.role === 'user').length)
// 发送时刻记下当时的服务端用户消息数（排队的那条在真正发出时才记）；服务端多出一条就说明「我那句」已落盘
const livePending = computed(() => pendingMsgs.value.filter(p => p.before < 0 || serverUserCount.value <= p.before))
const msgs = computed(() => serverMsgs.value.concat(livePending.value.map(p => ({
  role: 'user', kind: 'text', text: p.cred ? '已发送凭据：' + credLabel(p.text) : p.text, at: p.at, local: true
}))))

// ---- 消息流分块：连续的 progress 折成一组步骤，其它一条一块 ----
// 失败时后端同时落两条：人话 text（进 LLM 历史）+ error 卡（给人看）。两条内容相同，
// 页面只显示卡片，紧跟在 error 卡前面的那条 text 不单独成块 —— 同一个错误不重复说两遍。
const isErrCard = (n) => !!(n && n.role === 'ai' && n.kind === 'card' && n.card && n.card.type === 'error')
const blocks = computed(() => {
  const out = []
  msgs.value.forEach((m, i) => {
    if (m && m.kind === 'progress') {
      const last = out[out.length - 1]
      if (last && last.type === 'steps' && last.end === i - 1) { last.steps.push(m); last.end = i }
      else out.push({ type: 'steps', key: 's' + i, steps: [m], end: i })
    } else if (m.role === 'user') out.push({ type: 'user', key: 'm' + i, m })
    else if (m.kind === 'draft') out.push({ type: 'draft', key: 'm' + i, m })
    else if (m.kind === 'card') out.push({ type: 'card', key: 'm' + i, m })
    else if (isErrCard(msgs.value[i + 1])) return
    else out.push({ type: 'ai', key: 'm' + i, m })
  })
  const last = out[out.length - 1]
  if (last && last.type === 'steps' && running.value) last.live = true
  return out
})
const lastDraftKey = computed(() => {
  for (let i = blocks.value.length - 1; i >= 0; i--) if (blocks.value[i].type === 'draft') return blocks.value[i].key
  return ''
})
// 有 accepted card（后端追加）或会话状态 accepted 或本地刚加入成功，草稿按钮都进入「已加入」
const accepted = computed(() => acceptedLocal.value || status.value === 'accepted' ||
  blocks.value.some(b => b.type === 'card' && b.m.card && b.m.card.type === 'accepted'))
const acceptedCard = computed(() => {
  for (let i = blocks.value.length - 1; i >= 0; i--) {
    const b = blocks.value[i]
    if (b.type === 'card' && b.m.card && b.m.card.type === 'accepted') return b.m
  }
  return null
})
const taskIdShown = computed(() => (acceptedCard.value && acceptedCard.value.card.taskId) || localTaskId.value || (st.value && st.value.taskId) || '')
// 「…」三点：AI 还在想（running 且最后一条不是用户消息、也不是正在滚动的步骤行）
const typing = computed(() => {
  if (!running.value) return false
  const ms = msgs.value
  if (!ms.length) return false
  const last = ms[ms.length - 1]
  return last.role !== 'user' && last.kind !== 'progress'
})
const showWelcome = computed(() => msgs.value.length === 0)

// 首屏示例卡：点一下即发送（文案就是给用户看的引导）
const CARDS = [
  '帮我打开 https://www.52pojie.cn/，做一个每日签到任务',
  'https://example.com 每天帮我领一次积分',
  '这个网站怎么自动签到？',
  '你能帮我做什么？'
]

// 当前会话标题：会话列表的 title → 第一条用户消息兜底 → 「新对话」
const curTitle = computed(() => {
  if (!props.taskId) return '新对话'
  const s = sessions.value.find(x => x.id === props.taskId)
  if (s && s.title) return s.title
  const u = serverMsgs.value.find(m => m && m.role === 'user')
  if (u && u.text) return u.text.length > 26 ? u.text.slice(0, 26) + '…' : u.text
  return '新对话'
})

// 历史行的小状态点颜色：绿（ready/accepted）红（failed）橙（waiting/running）灰（idle）
function histDotCls(s) {
  const map = { running: 'wait', waiting: 'wait', ready: 'ok', accepted: 'ok', failed: 'bad' }
  return map[s && s.status] || 'idle'
}

// 试跑结果五档配色：success 绿 / already 蓝 / not_login 橙 / manual 灰 / failed 红
const TRIAL_META = {
  success:   { cls: 'ok',    text: '试跑通过' },
  already:   { cls: 'info',  text: '今天已经签过了' },
  not_login: { cls: 'warn2', text: '凭据可能过期' },
  manual:    { cls: 'manual', text: '这个站只能人工签到' },
  failed:    { cls: 'bad',   text: '试跑未通过' }
}
function trialMetaOf(draft) {
  const t = draft && draft.trial
  return TRIAL_META[t && t.status] || { cls: 'manual', text: t ? t.status : '未试跑' }
}
function yamlLinesOf(m) { return ((m && m.draft && m.draft.yaml) || '').split('\n') }
function lintMapOf(m) {
  const map = {}
  for (const l of ((m && m.draft && m.draft.lint) || [])) if (l && l.line) map[l.line] = l.message
  return map
}
function lintListOf(m) { return (m && m.draft && m.draft.lint) || [] }
// 规则名 / 站点：优先从 YAML 里读，读不到用会话 url 兜底
function ruleNameOf(m) {
  const mm = ((m && m.draft && m.draft.yaml) || '').match(/^name:\s*(.+)$/m)
  return mm ? mm[1].trim().replace(/^["']|["']$/g, '') : '接入规则'
}
function siteOf() {
  const y = ((lastDraftM() && lastDraftM().draft && lastDraftM().draft.yaml) || '').match(/^site:\s*(\S+)/m)
  const u = (st.value && st.value.url) || ''
  const host = u.replace(/^https?:\/\//i, '').split('/')[0]
  return host || (y ? y[1] : '')
}
function lastDraftM() {
  for (const b of blocks.value) if (b.type === 'draft' && b.key === lastDraftKey.value) return b.m
  return null
}

// 步骤组摘要：「✓ 已分析站点 · 探测 3 个入口 · 生成规则」——按步骤名去重拼出来
function stepsSummary(b) {
  const names = []
  for (const s of b.steps) {
    const n = String(s.step || s.text || '处理').replace(/[…]+$/, '')
    if (!names.includes(n)) names.push(n)
  }
  const total = b.steps.length
  return (total > names.length ? `共 ${total} 步 · ` : '') + names.join(' · ')
}
function lastStepText(b) {
  const s = b.steps[b.steps.length - 1]
  return (s && (s.text || s.step)) || '处理中'
}

// ---- 基础 Markdown：粗体 / 行内代码 / 链接（含裸链接）/ 换行。先转义再替换，不引库 ----
function escHtml(s) {
  return String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')
}
function md(text) {
  const codes = []
  let out = escHtml(text).replace(/`([^`\n]+)`/g, (_, c) => { codes.push(c); return '\u0000' + (codes.length - 1) + '\u0000' })
  out = out.replace(/\*\*([^*\n]+)\*\*/g, '<b>$1</b>')
  out = out.replace(/\[([^\]\n]+)\]\((https?:\/\/[^\s)]+|#\/[^\s)]*)\)/g, '<a href="$2" target="_blank" rel="noopener">$1</a>')
  out = out.replace(/(?<!["=>])\bhttps?:\/\/[^\s<]+/g, '<a href="$&" target="_blank" rel="noopener">$&</a>')
  out = out.replace(/\u0000(\d+)\u0000/g, (_, n) => '<code>' + codes[n] + '</code>')
  return out.replace(/\n/g, '<br>')
}

// ---- Cookie 识别：含「;」且含「=」或长度 >200 → 输入框上方出标签，发送时走 credentials ----
function looksCred(t) {
  const s = String(t || '')
  return (s.includes(';') && s.includes('=')) || s.length > 200
}
function credLabel(t) {
  return /;\s*[^;=\s]+=[^;]*/.test(String(t || '')) || /^\s*cookie\s*[:=]/i.test(String(t || '')) ? 'Cookie' : '账号密码'
}
const credTag = computed(() => {
  const t = input.value.trim()
  return !!t && looksCred(t) && credDismissed.value !== t
})

const sendDisabled = computed(() => notConfigured.value || !input.value.trim())
const inputPlaceholder = computed(() => {
  if (waiting.value) return 'AI 在等你贴凭据，直接粘贴 Cookie 或账号密码'
  if (running.value) return 'AI 正在处理，你可以先输入，回车后会在它结束时发送'
  if (failed.value) return '描述一下情况，或点「重试」让 AI 再试一次'
  return '输入消息，Enter 发送，Shift+Enter 换行'
})

async function loadCfg() {
  try {
    aiCfg.value = await api.aiSettings()
  } catch (e) {
    cfgErr.value = e.message || '读取 AI 配置失败'
  }
}

// 会话列表：「历史」下拉与标题的数据源。拉失败不拦聊天主流程。
async function loadSessions() {
  try {
    const d = await api.chatList()
    sessions.value = (Array.isArray(d.sessions) ? d.sessions : [])
      .slice().sort((a, b) => (b.updatedAt || 0) - (a.updatedAt || 0))
  } catch (e) { /* 列表拉不到就先用空列表 */ }
}

// 顶栏：副标题 = 当前会话标题（v-html 渲染，必须转义）；右侧「历史」「新对话」两个图标按钮
watch(curTitle, (t) => {
  tb.set({
    sub: escHtml(t),
    buttons: [
      { label: '历史', icon: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M3.5 12a8.5 8.5 0 1 0 2.5-6"/><path d="M3.5 4v4.5H8"/><path d="M12 7.5V12l3 2"/></svg>', onClick: () => { histOpen.value = !histOpen.value } },
      { label: '新对话', icon: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 5v14M5 12h14"/></svg>', onClick: startNewChat }
    ]
  }, tbToken)
}, { immediate: true })

function scrollBottom(force) {
  const el = scrollEl.value
  if (!el) return
  if (!force && msgs.value.length === lastMsgCount) return // 轮询没新消息时不抢用户滚动位置
  lastMsgCount = msgs.value.length
  nextTick(() => { el.scrollTop = el.scrollHeight })
}

async function tick() {
  if (stopped || polling || !props.taskId) return
  const id = props.taskId
  polling = true
  try {
    const d = await api.chatGet(id)
    if (stopped || id !== props.taskId) return // 请求期间切了会话：丢弃旧响应
    st.value = d
    notFound.value = false
    pollErr.value = ''
    pollFails = 0
    try { localStorage.setItem(LAST_KEY, id) } catch { /* 无痕模式等 */ }
    scrollBottom()
    const settled = !d || !d.status || STOP_STATUSES.includes(d.status)
    if (settled) loadSessions() // 到稳定态时顺手刷新历史列表的状态
    if (settled || d.status === 'waiting') flushQueue() // 排队的消息在 AI 空下来时自动发
    if (settled) return
  } catch (e) {
    if (e.status === 404) {
      // 会话可能已被清理：清掉「最近会话」，回到欢迎态
      notFound.value = true
      st.value = null
      try { localStorage.removeItem(LAST_KEY) } catch { /* 忽略 */ }
      return
    }
    pollErr.value = e.message || '查询会话失败'
    if (++pollFails >= MAX_POLL_FAILS) return
  } finally {
    polling = false
  }
  if (stopped) return
  timer = setTimeout(tick, POLL_MS)
}

function refreshNow() {
  clearTimeout(timer)
  tick()
}

function resetSession(clearPending) {
  clearTimeout(timer)
  polling = false
  st.value = null
  acceptedLocal.value = false
  localTaskId.value = ''
  notFound.value = false
  pollErr.value = ''
  pollFails = 0
  busy409.value = null
  yamlOpen.value = {}
  techOpen.value = {}
  stepsOpen.value = {}
  copiedYaml.value = ''
  contribOpen.value = false
  lastMsgCount = -1
  if (clearPending) { pendingMsgs.value = []; queue.value = [] }
}

onMounted(() => {
  loadCfg()
  loadSessions()
  if (props.taskId) tick()
  else {
    // 刷新后按最近会话回到聊天
    let last = ''
    try { last = localStorage.getItem(LAST_KEY) || '' } catch { /* 忽略 */ }
    if (last) emit('go', 'ai', last)
  }
})

// hash 里换了会话 id（前进/后退/历史里点某条/继续那个会话）：重置后重新拉取。
// 从「无会话」到新 id 是刚发起的对话，本地回显要保留到服务端落盘。
// 回到空会话时顺带重读 AI 配置——同页参数变化不会重新 onMounted，
// 用户在设置页改完配置回来时提示要能消失。
watch(() => props.taskId, (v, old) => {
  resetSession(!!(v && old && v !== old))
  loadCfg()
  loadSessions()
  if (!keepHist) histOpen.value = false
  keepHist = false
  if (v) tick()
})

onUnmounted(() => {
  stopped = true
  clearTimeout(timer)
  tb.clear(tbToken)
})

function autosize() {
  const el = inputEl.value
  if (!el) return
  el.style.height = 'auto'
  el.style.height = Math.min(el.scrollHeight, 136) + 'px'
}

function onKeydown(e) {
  if (e.key === 'Enter' && !e.shiftKey) {
    e.preventDefault()
    send()
  }
}

function dismissCred() { credDismissed.value = input.value.trim() }

function send() {
  const text = input.value.trim()
  if (!text || notConfigured.value) return
  input.value = ''
  autosize()
  const asCred = looksCred(text) && credDismissed.value !== text
  submitText(text, asCred)
}

// 示例卡 / 重试等入口：一律按普通文本发
function sendCard(card) { submitText(card, false) }

// 本地立即回显：服务端还没落盘时先画一条半透明的用户气泡（pending）。
// AI 还在处理中就排队，状态回到可输入时自动发出。
function submitText(text, asCred) {
  const item = reactive({ key: 'p' + (++pendingSeq), text, cred: !!asCred, at: Math.floor(Date.now() / 1000), before: -1 })
  pendingMsgs.value.push(item)
  scrollBottom(true)
  if (sending.value || running.value || queue.value.length) { queue.value.push(item); return }
  deliver(item)
}

function unecho(key) {
  pendingMsgs.value = pendingMsgs.value.filter(p => p.key !== key)
}

async function deliver(item) {
  sending.value = true
  item.before = serverUserCount.value // 从现在起服务端多出一条用户消息，就算这句已落盘
  try {
    if (!props.taskId) {
      // 新会话：POST 建会话只能带 text；凭据类的第一句也先按文本发
      const r = await api.chatStart({ text: item.text })
      try { localStorage.setItem(LAST_KEY, r.id) } catch { /* 无痕模式等 */ }
      loadSessions() // 新会话立刻进历史列表
      emit('go', 'ai', r.id) // hash 变化触发 watch → 拉会话
      return
    }
    const payload = item.cred ? { text: '', credentials: { value: item.text } } : { text: item.text }
    await api.chatReply(props.taskId, payload)
    refreshNow()
  } catch (e) {
    unecho(item.key)
    queue.value = queue.value.filter(q => q.key !== item.key)
    if (!props.taskId && e.status === 409 && e.data && e.data.id) {
      busy409.value = { id: e.data.id }
    } else {
      toast(e.message || '发送失败')
    }
  } finally {
    sending.value = false
  }
}

// 排队：状态回到可输入（idle/waiting/ready/failed/accepted）且没有在途请求时自动发下一条
function flushQueue() {
  if (sending.value || !queue.value.length || !props.taskId) return
  if (!STOP_STATUSES.includes(status.value) && status.value !== 'waiting') return
  deliver(queue.value.shift())
}

function toggleSteps(key) { stepsOpen.value = { ...stepsOpen.value, [key]: !stepsOpen.value[key] } }
function toggleYaml(key) { yamlOpen.value = { ...yamlOpen.value, [key]: !yamlOpen.value[key] } }
function toggleTech(key) { techOpen.value = { ...techOpen.value, [key]: !techOpen.value[key] } }

function resume409() {
  const id = busy409.value && busy409.value.id
  busy409.value = null
  if (id) emit('go', 'ai', id)
}

// 「新对话」：回欢迎态，用户可以再发起一个站点的任务。
// 当前会话还在跑时先确认——后台那个不会被打断，随时可从「历史」切回去。
async function startNewChat() {
  histOpen.value = false
  if (running.value) {
    const go = await askConfirm({
      title: '新开对话',
      message: '当前对话还在处理，新对话不会打断它',
      detail: '后台的对话会继续执行，随时可以从「历史」里回到它。',
      okText: '新开对话',
      cancelText: '留在当前对话'
    })
    if (!go) return
  }
  try { localStorage.removeItem(LAST_KEY) } catch { /* 忽略 */ }
  resetSession(true)
  if (props.taskId) emit('go', 'ai', '')
}

// 历史切换：写进 hash，watch(taskId) 完成重置与加载
function openSession(id) {
  histOpen.value = false
  if (!id || id === props.taskId) return
  emit('go', 'ai', id)
}

// 历史项 hover 出现的 ×：确认后 DELETE；删的是当前会话则回欢迎态
async function removeSession(s) {
  const yes = await askConfirm({
    title: '删除对话',
    message: `删除「${s.title || '未命名会话'}」？`,
    detail: '对话记录删除后无法恢复；已经加入「我的任务」的不受影响。',
    okText: '删除',
    danger: true
  })
  if (!yes) return
  deleting.value = { ...deleting.value, [s.id]: true }
  try {
    await api.chatDelete(s.id)
    sessions.value = sessions.value.filter(x => x.id !== s.id)
    toast('已删除对话')
    if (s.id === props.taskId) {
      try { localStorage.removeItem(LAST_KEY) } catch { /* 忽略 */ }
      keepHist = true // 回欢迎态，但下拉不关，还能接着删
      emit('go', 'ai', '')
    }
  } catch (e) {
    // running 中后端返回 409：条目保留，提示稍后再删
    toast(e.status === 409 ? '会话正在处理，稍后再删' : (e.message || '删除失败'))
  } finally {
    const d = { ...deleting.value }
    delete d[s.id]
    deleting.value = d
  }
}

// error card 的「重试」：让 AI 再跑一次（按普通文本发送）
function retry() {
  submitText('重试', false)
}

async function copyYaml(m) {
  const okk = await copyText((m && m.draft && m.draft.yaml) || '')
  if (okk) {
    copiedYaml.value = lastDraftKey.value
    setTimeout(() => { copiedYaml.value = '' }, 1600)
  } else {
    toast('复制失败，请手动选择文本复制')
  }
}

async function accept() {
  if (accepting.value || accepted.value || !props.taskId) return
  accepting.value = true
  try {
    const r = await api.chatAccept(props.taskId)
    acceptedLocal.value = true
    localTaskId.value = (r && r.taskId) || ''
    toast('已加入我的任务')
    refreshNow() // 后端会追加 card type=accepted（绿色成功卡）并把 status 置 accepted
  } catch (e) {
    toast(e.message || '加入失败')
  } finally {
    accepting.value = false
  }
}

async function contribute() {
  if (contribBusy.value || !props.taskId) return
  contribBusy.value = true
  try {
    const r = await api.chatContribute(props.taskId)
    contribText.value = (r && r.content) || ''
    contribOpen.value = true
  } catch (e) {
    toast(e.message || '生成投稿失败')
  } finally {
    contribBusy.value = false
  }
}

async function copyContrib() {
  const okk = await copyText(contribText.value)
  if (okk) {
    copiedContrib.value = true
    setTimeout(() => { copiedContrib.value = false }, 1600)
  } else {
    toast('复制失败，请手动选择文本复制')
  }
}
</script>

<template>
  <div class="chat-page">
    <!-- ① 消息流（自己滚） -->
    <div ref="scrollEl" class="chat-scroll">
      <!-- 首屏引导：没有会话或会话里还没有消息 -->
      <div v-if="showWelcome" class="chat-hero">
        <div class="chat-hero-avatar">
          <svg width="34" height="34" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
            <rect x="4" y="8" width="16" height="11" rx="3" />
            <path d="M12 8V4.5M12 4.5h-2.5M9 4.5a1.2 1.2 0 1 0 0-.01" />
            <circle cx="9" cy="13" r="1" fill="currentColor" stroke="none" />
            <circle cx="15" cy="13" r="1" fill="currentColor" stroke="none" />
            <path d="M9.5 16.2c1.6 1 3.4 1 5 0" />
          </svg>
        </div>
        <div class="chat-hero-title">你好，我是任务通助手</div>
        <div class="chat-hero-sub">把网站发给我，告诉我你想自动做什么，我来帮你接入并建好任务。</div>
        <div class="chat-cards">
          <button v-for="(c, i) in CARDS" :key="c" class="chat-card" :disabled="notConfigured" @click="sendCard(c)">
            <span class="chat-card-ico">
              <svg v-if="i === 0" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="m8 12 2.5 2.5L16 9"/></svg>
              <svg v-else-if="i === 1" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M12 3l1.9 5.4L19.5 10l-5.6 1.6L12 17l-1.9-5.4L4.5 10l5.6-1.6z"/></svg>
              <svg v-else-if="i === 2" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><circle cx="12" cy="12" r="8.5"/><path d="M9.8 9.5a2.3 2.3 0 1 1 3.3 2.1c-.7.4-1.1.8-1.1 1.6"/><circle cx="12" cy="16.3" r=".7" fill="currentColor"/></svg>
              <svg v-else width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M4 5.5h16v10.5H9.5L5.5 20v-4H4z"/><path d="M8 9.5h8M8 12.5h5"/></svg>
            </span>
            <span class="chat-card-txt">{{ c }}</span>
          </button>
        </div>
        <div v-if="notFound" class="chat-hero-note">上次的会话已过期，开个新的吧。</div>
      </div>

      <!-- 409：已有会话正在处理 -->
      <div v-if="busy409" class="chat-notice">
        <div class="chat-notice-main">
          <div class="chat-notice-title">已有对话正在处理</div>
          <div class="chat-notice-sub">AI 一次只处理一个站点。可以先继续那个对话，等它结束后再发起新的。</div>
        </div>
        <button class="btn sm primary" @click="resume409">继续那个对话</button>
      </div>

      <template v-for="b in blocks" :key="b.key">
        <!-- 用户消息（右，品牌色） -->
        <div v-if="b.type === 'user'" class="chat-row user" :class="{ pending: b.m.local }">
          <div class="chat-bubble user"><span class="chat-bubble-text">{{ b.m.text || '（已贴凭据）' }}</span><span class="chat-time">{{ fmtTime(b.m.at) }}</span></div>
        </div>

        <!-- 过程步骤：连续的 progress 折成一行，可展开 -->
        <div v-else-if="b.type === 'steps'" class="chat-steps" :class="{ live: b.live, open: !!stepsOpen[b.key] }">
          <button class="chat-steps-head" @click="toggleSteps(b.key)">
            <span v-if="b.live" class="chat-spin"></span>
            <span v-else class="chat-steps-check">
              <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><path d="m5 13 4 4L19 7" /></svg>
            </span>
            <span v-if="b.live" class="chat-steps-live">正在处理：{{ lastStepText(b) }}<span class="chat-steps-n">（第 {{ b.steps.length }} 步）</span></span>
            <span v-else class="chat-steps-sum">{{ stepsSummary(b) }}</span>
            <span class="chat-steps-toggle">{{ stepsOpen[b.key] ? '收起' : '展开' }}</span>
          </button>
          <div v-if="stepsOpen[b.key]" class="chat-steps-list">
            <div v-for="(s, si) in b.steps" :key="si" class="chat-step">
              <span class="chat-step-n">{{ si + 1 }}</span>
              <span class="chat-step-name">{{ s.step || '处理' }}</span>
              <span class="chat-step-text">{{ s.text }}</span>
              <span v-if="s.at" class="chat-step-time">{{ fmtTime(s.at) }}</span>
            </div>
          </div>
        </div>

        <!-- 草稿卡 -->
        <div v-else-if="b.type === 'draft'" class="chat-row ai">
          <span class="chat-avatar" v-html="AVATAR"></span>
          <div class="chat-draft">
            <div class="chat-draft-head">
              <span class="chat-draft-ico">
                <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M12 3l1.9 5.4L19.5 10l-5.6 1.6L12 17l-1.9-5.4L4.5 10l5.6-1.6z"/></svg>
              </span>
              <span class="chat-draft-name">{{ ruleNameOf(b.m) }}</span>
              <span v-if="siteOf()" class="chat-draft-site">{{ siteOf() }}</span>
              <span class="chat-trial-badge" :class="trialMetaOf(b.m.draft).cls">{{ trialMetaOf(b.m.draft).text }}</span>
            </div>
            <div v-if="b.m.draft && b.m.draft.trial" class="chat-draft-conclusion">
              {{ b.m.draft.trial.checkResult || '试跑没有返回结论。' }}
              <div v-if="b.m.draft.trial.detail" class="chat-draft-detail">{{ b.m.draft.trial.detail }}</div>
            </div>
            <div class="chat-hint">AI 的判断不一定全对，检查规则和试跑结果再决定。</div>

            <div class="chat-draft-acts">
              <template v-if="b.key === lastDraftKey">
                <button v-if="!accepted" class="btn primary" :disabled="accepting" @click="accept">
                  {{ accepting ? '加入中…' : '加入我的任务' }}
                </button>
                <span v-else class="chat-accepted-btn">
                  <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><path d="m5 13 4 4L19 7" /></svg>
                  已加入
                  <button class="chat-link" @click="emit('go', 'tasks')">去我的任务</button>
                </span>
                <button class="btn ghost" :disabled="contribBusy" @click="contribute">{{ contribBusy ? '生成中…' : '生成投稿' }}</button>
              </template>
              <button class="btn ghost" style="margin-left:auto" @click="toggleYaml(b.key)">
                {{ yamlOpen[b.key] ? '收起规则' : '查看规则' }}
                <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" :style="{ transform: yamlOpen[b.key] ? 'rotate(180deg)' : '' }"><path d="m6 9 6 6 6-6"/></svg>
              </button>
            </div>

            <!-- 规则 YAML：默认折叠，展开后可复制，lint 标红的行底色标红 -->
            <div v-if="yamlOpen[b.key]" class="chat-yaml-box">
              <button class="chat-yaml-copy" @click="copyYaml(b.m)">{{ copiedYaml === b.key ? '已复制' : '复制' }}</button>
              <pre class="chat-yaml"><span v-for="(ln, li) in yamlLinesOf(b.m)" :key="li" class="chat-yaml-line"
                    :class="{ bad: !!lintMapOf(b.m)[li + 1] }"><span class="chat-yaml-no">{{ li + 1 }}</span><span class="chat-yaml-code">{{ ln || ' ' }}</span></span></pre>
            </div>
            <div v-if="yamlOpen[b.key]" class="chat-lint">
              <template v-if="lintListOf(b.m).length">
                <div v-for="(l, li) in lintListOf(b.m)" :key="li" class="chat-lint-item">
                  <span class="no">第 {{ l.line }} 行</span><span>{{ l.message }}</span>
                </div>
              </template>
              <div v-else class="chat-lint-empty">语法检查无提示，草稿结构完整。</div>
            </div>
          </div>
        </div>

        <!-- card：accepted 绿色成功卡 / error 失败卡 -->
        <div v-else-if="b.type === 'card' && b.m.card && b.m.card.type === 'accepted'" class="chat-row ai">
          <span class="chat-avatar" v-html="AVATAR"></span>
          <div class="chat-ok-card">
            <span class="chat-ok-ico"><svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><path d="m5 13 4 4L19 7" /></svg></span>
            <!-- 后端给的 text 是给人看的一句（含任务编号）；没有就按 card 拼一句 -->
            <span>{{ b.m.text || ('已加入任务' + (b.m.card.taskId ? ' #' + b.m.card.taskId : '')) }}</span>
            <button class="chat-link" @click="emit('go', 'tasks')">去我的任务调整</button>
          </div>
        </div>
        <div v-else-if="b.type === 'card' && b.m.card && b.m.card.type === 'error'" class="chat-row ai">
          <span class="chat-avatar" v-html="AVATAR"></span>
          <div class="chat-err-card">
            <div class="chat-err-main">
              <div class="chat-err-title">{{ b.m.card.title || '这次没能完成' }}</div>
              <div class="chat-err-detail">{{ b.m.card.detail || b.m.text || '' }}</div>
              <button v-if="b.m.card.technical" class="chat-err-toggle" @click="toggleTech(b.key)">
                {{ techOpen[b.key] ? '收起技术详情' : '技术详情' }}
              </button>
              <pre v-if="techOpen[b.key]" class="chat-err-tech">{{ b.m.card.technical }}</pre>
            </div>
            <button v-if="b.key === blocks[blocks.length - 1].key" class="btn sm" :disabled="sending" @click="retry">重试</button>
          </div>
        </div>

        <!-- 普通 AI 文本（左，带头像，基础 Markdown） -->
        <div v-else-if="b.type === 'ai'" class="chat-row ai">
          <span class="chat-avatar" v-html="AVATAR"></span>
          <div class="chat-bubble ai">
            <span v-html="md(b.m.text)"></span>
            <span class="chat-time">{{ fmtTime(b.m.at) }}</span>
          </div>
        </div>
      </template>

      <!-- AI 正在想：三点跳动 -->
      <div v-if="typing" class="chat-row ai">
        <span class="chat-avatar" v-html="AVATAR"></span>
        <div class="chat-bubble ai chat-typing"><span></span><span></span><span></span></div>
      </div>

      <div v-if="pollErr" class="chat-poll-err">
        {{ pollErr }}
        <button class="chat-link" @click="refreshNow">重新加载</button>
      </div>
    </div>

    <!-- ② 输入区（固定在底部，不随消息滚） -->
    <div class="chat-inputbar">
      <div v-if="notConfigured" class="chat-cfg">
        <span>还没有配置 AI，先去设置里填一下</span>
        <button class="chat-link" @click="emit('go', 'settings')">去设置</button>
        <span v-if="cfgErr" class="chat-cfg-err">{{ cfgErr }}</span>
      </div>
      <div v-if="credTag" class="chat-credtag">
        <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="5" y="10" width="14" height="10" rx="2"/><path d="M8 10V7.5a4 4 0 0 1 8 0V10"/></svg>
        检测到 Cookie，将作为凭据发送
        <button class="chat-credtag-x" title="按普通文本发送" @click="dismissCred">×</button>
      </div>
      <div v-else-if="queue.length" class="chat-cfg small">AI 处理中，已排队 {{ queue.length }} 条，结束后自动发送</div>
      <div class="chat-inputrow">
        <textarea ref="inputEl" v-model="input" class="chat-input" rows="1"
                  :placeholder="inputPlaceholder" @keydown="onKeydown" @input="autosize"></textarea>
        <button class="chat-send" :disabled="sendDisabled" title="发送（Enter）" @click="send">
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 19V5M5.5 11.5 12 5l6.5 6.5"/></svg>
        </button>
      </div>
    </div>

    <!-- ③ 历史下拉（贴在顶栏按钮下方） -->
    <div v-if="histOpen" class="chat-hist-mask" @click="histOpen = false"></div>
    <div v-if="histOpen" class="chat-hist-panel">
      <div class="chat-hist-head">历史对话</div>
      <div v-if="!sessions.length" class="chat-hist-empty">还没有对话</div>
      <div v-for="s in sessions" :key="s.id" class="chat-hist-item" :class="{ cur: s.id === taskId }"
           role="button" @click="openSession(s.id)">
        <span class="chat-dot" :class="histDotCls(s)"></span>
        <span class="chat-hist-title">{{ s.title || '未命名会话' }}</span>
        <span class="chat-hist-time">{{ fmtRelative(s.updatedAt) }}</span>
        <button class="chat-hist-del" title="删除对话" :disabled="!!deleting[s.id]" @click.stop="removeSession(s)">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M6 6l12 12M18 6 6 18"/></svg>
        </button>
      </div>
    </div>

    <!-- ④ 生成投稿：内容可复制 -->
    <div v-if="contribOpen" class="nc-pick-mask" @click.self="contribOpen = false">
      <div class="nc-pick-box chat-contrib-box">
        <div class="nc-pick-head">
          <div class="nc-pick-title">投稿内容</div>
          <button class="nc-pick-x" @click="contribOpen = false">✕</button>
        </div>
        <div class="nc-pick-body">
          <div class="chat-hint" style="margin-bottom:8px">确认没问题就可以分享到社区，帮其他用户少走弯路。</div>
          <textarea class="chat-contrib-text" readonly :value="contribText"></textarea>
        </div>
        <div class="nc-pick-foot">
          <button class="btn" @click="contribOpen = false">关闭</button>
          <button class="btn primary" @click="copyContrib">{{ copiedContrib ? '已复制' : '复制全文' }}</button>
        </div>
      </div>
    </div>
  </div>
</template>

