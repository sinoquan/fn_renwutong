// 「AI 助手」聊天页：像正常 AI 聊天框——多个任务就开多个会话，历史随时切回。
// 把网站丢给 AI，由它一步步引导贴凭据、展示进度与接入草稿，确认后加入「我的任务」或生成投稿。
//
// 路由：#/ai/<会话id>（App.vue 支持一级子路径）。无 id 时按 localStorage
// 最近会话恢复，刷新后回到上次的聊天。
// 行为：status=running/waiting 时 2s 轮询，ready/failed/accepted 停止。
//
// 设计基调：AI 成功率不会是 100%，failed 和「只能人工」都是正常产出，
// 平静呈现，不做成功庆祝 / 失败难堪的极端设计。
<script setup>
import { computed, inject, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, copyText, fmtRelative, fmtTime } from '../api'
import { askConfirm } from '../confirm'

const props = defineProps({
  taskId: { type: String, default: '' } // 会话 id（hash 子路径带进来）
})
const emit = defineEmits(['go'])
const toast = inject('toast')

// 「刷新回到最近会话」用的键，aiMock.js 注释里同款
const LAST_KEY = 'aiChatLast'

const aiCfg = ref(null)         // GET /api/settings/ai
const cfgErr = ref('')
const st = ref(null)            // 最近一次 GET /api/agent/chat/:id 的响应
const extraMsgs = ref([])       // 本地追加的消息（accept 确认气泡等），会话切换时清空
const acceptedLocal = ref(false)
const notFound = ref(false)
const pollErr = ref('')

const input = ref('')
const credMode = ref(false)     // 凭据模式：输入内容按 credentials 发送
const sending = ref(false)
const accepting = ref(false)
const yamlOpen = ref(false)     // 草稿 YAML 默认折叠，可展开
const copiedYaml = ref(false)
const contribOpen = ref(false)
const contribText = ref('')
const contribBusy = ref(false)
const copiedContrib = ref(false)
const busy409 = ref(null)       // 发起会话撞 409：{ id: 进行中会话 }

// ---- 多会话：会话条（标题 + 状态）与「历史」下拉 ----
const sessions = ref([])        // GET /api/agent/chat/list 的 sessions
const histOpen = ref(false)     // 历史下拉展开态

const scrollEl = ref(null)
const chatEnd = ref(null)
const inputEl = ref(null)

let timer = null
let stopped = false
let polling = false

const notConfigured = computed(() => !!(aiCfg.value && aiCfg.value.hasKey === false))
const running = computed(() => !!(st.value && st.value.status === 'running'))
const waiting = computed(() => !!(st.value && st.value.status === 'waiting'))
const failed = computed(() => !!(st.value && st.value.status === 'failed'))
const accepted = computed(() => acceptedLocal.value || !!(st.value && st.value.status === 'accepted'))
const hasSession = computed(() => !!props.taskId && !!st.value)
const msgs = computed(() => ((st.value && st.value.messages) || []).concat(extraMsgs.value))
const lastDraftMsg = computed(() => {
  for (let i = msgs.value.length - 1; i >= 0; i--) if (msgs.value[i].kind === 'draft') return msgs.value[i]
  return null
})

// 欢迎态示例 chips：点一下即发送。文案是给用户的引导——"给我一个网站告诉我你都要干嘛"
const CHIPS = [
  '帮我接入 https://www.52pojie.cn/ 的每日签到',
  '这个网站怎么自动签到',
  'https://example.com 每天领一次积分'
]

// 当前会话在列表里的元信息与标题（列表没回来/后端没给标题时，用第一条用户消息兜底）
const curSession = computed(() => sessions.value.find(s => s.id === props.taskId) || null)
const curTitle = computed(() => {
  if (!props.taskId) return '新对话'
  if (curSession.value && curSession.value.title) return curSession.value.title
  const u = ((st.value && st.value.messages) || []).find(m => m.role === 'user')
  if (u && u.text) return u.text.length > 26 ? u.text.slice(0, 26) + '…' : u.text
  return '新对话'
})

// 会话条状态徽标：running 转圈 / ready 绿 / failed 红 / waiting 橙
const SESS_BADGE = {
  running:  { cls: 'run',  text: '运行中' },
  waiting:  { cls: 'wait', text: '等凭据' },
  ready:    { cls: 'ok',   text: '已就绪' },
  failed:   { cls: 'bad',  text: '失败' },
  accepted: { cls: 'ok',   text: '已加入任务' }
}
const curBadge = computed(() => SESS_BADGE[(st.value && st.value.status)] || null)

// 历史行的小状态点颜色
function histDotCls(s) {
  const map = { running: 'run', waiting: 'wait', ready: 'ok', accepted: 'ok', failed: 'bad' }
  return map[s && s.status] || 'idle'
}

// 试跑结果五档配色（沿用 AiExplore 版）：success 绿 / already 蓝 / not_login 橙 / manual 黄 / failed 红
const TRIAL_META = {
  success:   { cls: 'ok',    text: '试跑通过' },
  already:   { cls: 'info',  text: '今天已经签过了' },
  not_login: { cls: 'warn2', text: '凭据可能过期' },
  manual:    { cls: 'manual', text: '这个站只能人工签到' },
  failed:    { cls: 'bad',   text: '试跑未通过' }
}
function trialMetaOf(draft) {
  const t = draft && draft.trial
  return TRIAL_META[t && t.status] || { cls: 'manual', text: t ? t.status : '—' }
}
function yamlLinesOf(m) { return ((m && m.draft && m.draft.yaml) || '').split('\n') }
function lintMapOf(m) {
  const map = {}
  for (const l of ((m && m.draft && m.draft.lint) || [])) if (l && l.line) map[l.line] = l.message
  return map
}
function lintListOf(m) { return (m && m.draft && m.draft.lint) || [] }

// 进度窄条的状态 icon：是最后一条消息且会话还在跑 → 转圈，否则 ✓
function stripLive(i) {
  return i === msgs.value.length - 1 && (running.value || waiting.value)
}

const inputDisabled = computed(() => notConfigured.value || running.value || sending.value)
const inputPlaceholder = computed(() => {
  if (notConfigured.value) return '先配置 AI 再开始'
  if (running.value) return 'AI 正在处理…'
  if (waiting.value) return 'AI 在等你贴凭据，直接粘贴 Cookie 或账号密码'
  if (failed.value) return '描述一下情况，或点「重试」让 AI 再试一次'
  return '输入消息，Enter 发送'
})

async function loadCfg() {
  try {
    aiCfg.value = await api.aiSettings()
  } catch (e) {
    cfgErr.value = e.message || '读取 AI 配置失败'
  }
}

// 会话列表：会话条标题与「历史」下拉的数据源。拉失败不拦聊天主流程。
async function loadSessions() {
  try {
    const d = await api.chatList()
    // 契约按 updatedAt 倒序，这里再兜底排一次，后端顺序不稳定时历史也不乱
    sessions.value = (Array.isArray(d.sessions) ? d.sessions : [])
      .slice().sort((a, b) => (b.updatedAt || 0) - (a.updatedAt || 0))
  } catch (e) { /* 列表拉不到就先用空列表 */ }
}

function scrollBottom() {
  nextTick(() => {
    if (chatEnd.value && chatEnd.value.scrollIntoView) {
      try { chatEnd.value.scrollIntoView({ block: 'end' }) } catch { /* jsdom/旧浏览器无参调用 */ }
    }
  })
}

async function tick() {
  if (stopped || polling || !props.taskId) return
  polling = true
  try {
    const d = await api.chatGet(props.taskId)
    st.value = d
    notFound.value = false
    pollErr.value = ''
    try { localStorage.setItem(LAST_KEY, props.taskId) } catch { /* 无痕模式等 */ }
    scrollBottom()
    if (!d || !d.status || ['ready', 'failed', 'accepted'].includes(d.status)) {
      loadSessions() // 到终态时顺手刷新历史列表的状态
      return
    }
  } catch (e) {
    if (e.status === 404) {
      // 会话可能已被清理：清掉「最近会话」，回到欢迎态
      notFound.value = true
      st.value = null
      try { localStorage.removeItem(LAST_KEY) } catch { /* 忽略 */ }
      return
    }
    pollErr.value = e.message || '查询会话失败'
    return
  } finally {
    polling = false
  }
  if (!stopped) timer = setTimeout(tick, 2000)
}

function refreshNow() {
  clearTimeout(timer)
  tick()
}

function resetSession() {
  clearTimeout(timer)
  st.value = null
  extraMsgs.value = []
  acceptedLocal.value = false
  notFound.value = false
  pollErr.value = ''
  busy409.value = null
  yamlOpen.value = false
  credMode.value = false
  histOpen.value = false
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
// 回到空会话时顺带重读 AI 配置——同页参数变化不会重新 onMounted，
// 用户在设置页改完配置回来时横幅要能消失。
watch(() => props.taskId, (v) => {
  resetSession()
  loadCfg()
  loadSessions()
  if (v) tick()
})

onUnmounted(() => {
  stopped = true
  clearTimeout(timer)
})

function autosize() {
  const el = inputEl.value
  if (!el) return
  el.style.height = 'auto'
  el.style.height = Math.min(el.scrollHeight, 140) + 'px'
}

function onKeydown(e) {
  if (e.key === 'Enter' && !e.shiftKey) {
    e.preventDefault()
    send()
  }
}

async function send() {
  const text = input.value.trim()
  if (!text || inputDisabled.value) return
  sending.value = true
  try {
    if (!props.taskId) {
      const r = await api.chatStart({ text })
      input.value = ''
      autosize()
      try { localStorage.setItem(LAST_KEY, r.id) } catch { /* 无痕模式等 */ }
      loadSessions() // 新会话立刻进历史列表
      emit('go', 'ai', r.id) // hash 变化触发 watch → 拉会话
      return
    }
    const payload = credMode.value ? { text: '', credentials: { value: text } } : { text }
    await api.chatReply(props.taskId, payload)
    input.value = ''
    autosize()
    refreshNow()
  } catch (e) {
    if (!props.taskId && e.status === 409 && e.data && e.data.id) {
      busy409.value = { id: e.data.id }
    } else {
      toast(e.message || '发送失败')
    }
  } finally {
    sending.value = false
  }
}

function sendChip(chip) {
  input.value = chip
  autosize()
  credMode.value = false
  send()
}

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
      message: '当前会话还在跑，新对话不会打断它',
      detail: '后台的会话会继续执行，随时可以从「历史」里回到它。',
      okText: '新开对话',
      cancelText: '留在当前会话'
    })
    if (!go) return
  }
  try { localStorage.removeItem(LAST_KEY) } catch { /* 忽略 */ }
  emit('go', 'ai', '')
}

// 历史/会话条切换：写进 hash，watch(taskId) 完成重置与加载
function openSession(id) {
  histOpen.value = false
  if (!id || id === props.taskId) return
  emit('go', 'ai', id)
}

// 失败后的「重试」：让 AI 再跑一次（reply 触发）
async function retry() {
  if (!props.taskId || sending.value) return
  sending.value = true
  try {
    await api.chatReply(props.taskId, { text: '重试' })
    refreshNow()
  } catch (e) {
    toast(e.message || '重试失败')
  } finally {
    sending.value = false
  }
}

async function copyYaml(m) {
  const okk = await copyText((m && m.draft && m.draft.yaml) || '')
  if (okk) {
    copiedYaml.value = true
    setTimeout(() => { copiedYaml.value = false }, 1600)
  } else {
    toast('复制失败，请手动选择文本复制')
  }
}

async function accept() {
  if (accepting.value || accepted.value || !props.taskId) return
  accepting.value = true
  try {
    await api.chatAccept(props.taskId)
    acceptedLocal.value = true
    extraMsgs.value.push({ role: 'ai', kind: 'confirm', at: Math.floor(Date.now() / 1000) })
    toast('已加入我的任务')
    scrollBottom()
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
    <!-- ① 未配置 AI：顶部横幅引导（不打断页面，输入框禁用） -->
    <div v-if="notConfigured" class="chat-banner">
      <span class="chat-banner-ico">
        <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
          <path d="M12 3l1.9 5.4L19.5 10l-5.6 1.6L12 17l-1.9-5.4L4.5 10l5.6-1.6z" />
        </svg>
      </span>
      <div class="chat-banner-main">
        <div class="chat-banner-title">先配置 AI 再开始</div>
        <div class="chat-banner-sub">
          到「设置 → AI 配置」填一次 Base URL、API Key 和模型名（如 deepseek-chat），
          AI 就能帮你分析站点、找接口、生成接入规则。
        </div>
        <div v-if="cfgErr" class="small muted">读取 AI 配置失败：{{ cfgErr }}</div>
      </div>
      <button class="btn sm primary" @click="emit('go', 'settings')">去设置 AI 配置</button>
    </div>

    <!-- ② 409：已有会话进行中 -->
    <div v-if="busy409" class="chat-banner conflict">
      <div class="chat-banner-main">
        <div class="chat-banner-title">已有会话进行中</div>
        <div class="chat-banner-sub">AI 一次只处理一个站点。可以先继续那个会话，等它结束后再发起新的。</div>
      </div>
      <button class="btn sm primary" @click="resume409">继续那个会话</button>
    </div>

    <!-- ③ 会话条：当前会话标题 + 状态，右侧 历史 / 新对话 -->
    <div class="chat-sessbar">
      <div class="chat-sess-cur">
        <span class="chat-sess-title">{{ curTitle }}</span>
        <span v-if="hasSession && curBadge" class="sess-badge" :class="curBadge.cls">
          <span v-if="running || waiting" class="ai-spin"></span>{{ curBadge.text }}
        </span>
      </div>
      <div class="chat-sess-acts">
        <button class="btn sm ghost" @click="histOpen = !histOpen">历史</button>
        <button class="btn sm ghost" @click="startNewChat">新对话</button>
      </div>
      <div v-if="histOpen" class="chat-hist-mask" @click="histOpen = false"></div>
      <div v-if="histOpen" class="chat-hist-panel">
        <div v-if="!sessions.length" class="chat-hist-empty">还没有历史会话，发第一条消息后会出现在这里</div>
        <button v-for="s in sessions" :key="s.id" class="chat-hist-item"
                :class="{ cur: s.id === taskId }" @click="openSession(s.id)">
          <span class="hdot" :class="histDotCls(s)"></span>
          <span class="hi-title">{{ s.title || '未命名会话' }}</span>
          <span class="hi-time">{{ fmtRelative(s.updatedAt) }}</span>
        </button>
      </div>
    </div>

    <!-- ④ 消息流 -->
    <div ref="scrollEl" class="chat-scroll">
      <!-- 欢迎态（空会话） -->
      <div v-if="!hasSession" class="chat-welcome">
        <div class="chat-welcome-ico">
          <svg width="26" height="26" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6">
            <path d="M4 5.5h16v10.5H9.5L5.5 20v-4H4z" />
            <path d="M8 9.5h8M8 12.5h5" />
          </svg>
        </div>
        <div class="chat-welcome-title">把站点网址发给我，再告诉我你想干什么——签到、领积分、保号都行，我帮你把任务建好。</div>
        <div class="chat-chips-row">
          <button v-for="c in CHIPS" :key="c" class="chat-chip" :disabled="notConfigured" @click="sendChip(c)">{{ c }}</button>
        </div>
        <div class="chat-welcome-hint">也可以问我别的站怎么接。AI 会自己分析页面、找接口、生成规则，你只需要贴一次凭据。</div>
        <div v-if="notFound" class="small muted" style="margin-top:10px">上次的会话已过期，开个新的吧。</div>
      </div>

      <template v-else>
        <div v-for="(m, i) in msgs" :key="i">
          <!-- 用户消息（右） -->
          <div v-if="m.role === 'user'" class="chat-row user">
            <div class="chat-bubble user">
              {{ m.text || '（已贴凭据）' }}
              <span class="chat-time">{{ fmtTime(m.at) }}</span>
            </div>
          </div>

          <!-- 进度窄条 -->
          <div v-else-if="m.kind === 'progress'" class="chat-row">
            <div class="chat-progress">
              <span class="ai-ico" :class="stripLive(i) ? 'running' : 'done'">
                <svg v-if="!stripLive(i)" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><path d="m5 13 4 4L19 7" /></svg>
                <span v-else class="ai-spin"></span>
              </span>
              <span class="cp-step">{{ m.step || '进行中' }}</span>
              <span class="cp-text">{{ m.text }}</span>
              <span v-if="m.at" class="cp-time">{{ fmtTime(m.at) }}</span>
            </div>
          </div>

          <!-- 草稿卡片 -->
          <div v-else-if="m.kind === 'draft'" class="chat-row">
            <div class="chat-draft">
              <div class="chat-draft-head">
                <span class="t-ico">
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7">
                    <path d="M12 3l1.9 5.4L19.5 10l-5.6 1.6L12 17l-1.9-5.4L4.5 10l5.6-1.6z" />
                  </svg>
                </span>
                接入草稿
                <button class="btn sm ghost" style="margin-left:auto" @click="yamlOpen = !yamlOpen">
                  {{ yamlOpen ? '收起规则' : '展开规则' }}
                </button>
                <button class="btn sm ghost" @click="copyYaml(m)">{{ copiedYaml ? '已复制' : '复制' }}</button>
              </div>
              <div class="hint" style="margin:6px 0 8px">AI 的判断不一定全对，检查规则和试跑结果再决定。</div>
              <!-- YAML：折叠时只显示前 4 行 -->
              <div class="ai-yaml-box">
                <pre class="ai-yaml"><span v-for="(ln, li) in (yamlOpen ? yamlLinesOf(m) : yamlLinesOf(m).slice(0, 4))" :key="li"
                    class="ai-yaml-line" :class="{ bad: !!lintMapOf(m)[li + 1] }"><span class="ai-yaml-no">{{ li + 1 }}</span><span class="ai-yaml-code">{{ ln || ' ' }}</span></span></pre>
                <button v-if="!yamlOpen && yamlLinesOf(m).length > 4" class="chat-yaml-fold" @click="yamlOpen = true">
                  展开全部 {{ yamlLinesOf(m).length }} 行
                </button>
              </div>
              <!-- lint -->
              <div style="margin-top:8px">
                <template v-if="lintListOf(m).length">
                  <div v-for="(l, li) in lintListOf(m)" :key="li" class="ai-lint-item">
                    <span class="no">第 {{ l.line }} 行</span>
                    <span>{{ l.message }}</span>
                  </div>
                </template>
                <div v-else class="ai-lint-empty">lint 检查无提示，草稿结构完整。</div>
              </div>
              <!-- 试跑结果 -->
              <div v-if="m.draft && m.draft.trial" class="ai-trial" :class="trialMetaOf(m.draft).cls" style="margin-top:10px">
                <div class="t1">
                  <span class="ai-trial-dot"></span>{{ trialMetaOf(m.draft).text }}
                  <span v-if="m.draft.trial.status && m.draft.trial.status !== trialMetaOf(m.draft).text"
                        class="ai-trial-tag">{{ m.draft.trial.status }}</span>
                </div>
                <div class="t2">{{ m.draft.trial.checkResult || '—' }}</div>
                <div v-if="m.draft.trial.detail" class="t3">{{ m.draft.trial.detail }}</div>
              </div>
              <!-- 草稿操作（只在最后一张草稿卡出现；加入后仍可生成投稿分享） -->
              <div v-if="m === lastDraftMsg" style="display:flex;gap:8px;margin-top:12px;flex-wrap:wrap">
                <button v-if="!accepted" class="btn primary" :disabled="accepting" @click="accept">
                  {{ accepting ? '加入中…' : '加入我的任务' }}
                </button>
                <button class="btn ghost" :disabled="contribBusy" @click="contribute">
                  {{ contribBusy ? '生成中…' : '生成投稿' }}
                </button>
              </div>
            </div>
          </div>

          <!-- 加入成功确认气泡（带跳转链接） -->
          <div v-else-if="m.kind === 'confirm'" class="chat-row">
            <div class="chat-bubble ai chat-confirm">
              <span class="cc-ico">
                <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><path d="m5 13 4 4L19 7" /></svg>
              </span>
              已加入「我的任务」，AI 生成的任务默认每天执行一次。
              <!-- button 而不是 a：无 href 的 a 在 jsdom/部分环境里点击会触发默认导航 -->
              <button class="cc-link" @click="emit('go', 'tasks')">去我的任务调整执行细节</button>
            </div>
          </div>

          <!-- 普通 AI 文本（左） -->
          <div v-else class="chat-row">
            <div class="chat-bubble ai">
              {{ m.text }}
              <span class="chat-time">{{ fmtTime(m.at) }}</span>
            </div>
          </div>
        </div>

        <!-- 失败：平静说清原因 + 重试 -->
        <div v-if="failed && st && st.error" class="ai-fail-card chat-fail">
          <div class="ai-fail-title">这次没能自动接入</div>
          <div class="ai-fail-msg">{{ st.error }}</div>
          <div class="ai-fail-hint">
            AI 探索不会每次都成功，这是正常情况。调整代理或换个时段后可以让 AI 重试。
          </div>
          <div style="display:flex;gap:8px;margin-top:12px">
            <button class="btn sm primary" :disabled="sending" @click="retry">重试</button>
            <button class="btn sm ghost" @click="emit('go', 'sites')">去任务大厅手动添加</button>
          </div>
        </div>

        <div v-if="pollErr" class="proxy-result bad" style="margin-top:10px">
          <span class="pr-dot"></span>{{ pollErr }}
        </div>
        <div ref="chatEnd"></div>
      </template>
    </div>

    <!-- ⑤ 输入区（sticky 吸底） -->
    <div class="chat-inputbar">
      <div class="chat-modes">
        <button class="chat-mode" :class="{ active: !credMode }" @click="credMode = false">消息</button>
        <button class="chat-mode" :class="{ active: credMode }" @click="credMode = true">凭据</button>
        <span class="chat-mode-hint">
          {{ credMode ? '凭据只发给站点本身，不进聊天记录存档' : (waiting ? '切换到「凭据」粘贴 Cookie 或账号密码' : '') }}
        </span>
      </div>
      <div class="chat-inputrow">
        <textarea ref="inputEl" v-model="input" class="chat-input" rows="1"
                  :disabled="inputDisabled" :placeholder="inputPlaceholder"
                  @keydown="onKeydown" @input="autosize"></textarea>
        <button class="btn primary chat-send" :disabled="inputDisabled || !input.trim()" @click="send">发送</button>
      </div>
    </div>

    <!-- ⑥ 生成投稿：内容可复制 -->
    <div v-if="contribOpen" class="nc-pick-mask" @click.self="contribOpen = false">
      <div class="nc-pick-box chat-contrib-box">
        <div class="nc-pick-head">
          <div class="nc-pick-title">投稿内容</div>
          <button class="nc-pick-x" @click="contribOpen = false">✕</button>
        </div>
        <div class="nc-pick-body">
          <div class="hint" style="margin-bottom:8px">确认没问题就可以分享到社区，帮其他用户少走弯路。</div>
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
