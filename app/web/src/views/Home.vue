<script setup>
// 首页 = 今日运行报告（B 稿 home-v2-b-report）。
//
// 数据全部来自现有接口：
//   /api/overview  → 今日成功/失败、站点健康、下次执行、规则版本、最近执行
//   /api/tasks     → 分类体检、收益汇总、失败原因（前端聚合，不改后端）
//   /api/alerts    → 需要人处理的清单
import { computed, inject, onMounted, onUnmounted, ref } from 'vue'
import { api, fmtRelative, statusOf } from '../api'
import RewardTrend from '../components/RewardTrend.vue'
import { rulesState } from '../rulesAuto'

const emit = defineEmits(['go'])
const toast = inject('toast')

const data = ref(null)
const tasks = ref([])
const trend = ref(null)   // 收益趋势：接口没就绪时为 null，整块不渲染
const alerts = ref([])
const loading = ref(true)
const loadErr = ref(false)   // overview 拉取失败且手上没有任何旧数据：整页显示错误态
const runAllBusy = ref(false)
let timer = null

async function load() {
  try {
    data.value = await api.overview()
    loadErr.value = false
  } catch (e) {
    // 手上还有上一轮数据就只 toast，别把页面清空；什么都没有才进入错误态
    loadErr.value = !data.value
    toast(e.message)
  } finally {
    loading.value = false
  }
}
async function loadTasks() {
  try {
    const d = await api.tasks()
    tasks.value = d.tasks || []
  } catch (e) { /* 首页不因任务接口抖动而白屏 */ }
}
async function loadTrend() {
  try { trend.value = await api.rewardStats(30) } catch (e) { trend.value = null }
}

async function loadAlerts() {
  try {
    const a = await api.alerts()
    alerts.value = a.alerts || []
  } catch (e) { /* 忽略 */ }
}

onMounted(() => {
  load(); loadTasks(); loadAlerts(); loadTrend()
  timer = setInterval(() => { load(); loadTasks(); loadAlerts() }, 15000)
})
onUnmounted(() => clearInterval(timer))

// 错误态的「重试」：四个接口一起重来，并重新进入加载态
function retryAll() {
  loading.value = true
  load(); loadTasks(); loadAlerts(); loadTrend()
}

// ---------------- 基础切片 ----------------
const stats = computed(() => (data.value && data.value.stats) || {
  total: 0, success: 0, failed: 0, pending: 0, enabledTasks: 0, badTasks: 0
})
const sites = computed(() => (data.value && data.value.sites) || {
  total: 0, verified: 0, pending: 0, blocked: 0, checkin: 0, keepalive: 0
})
const recent = computed(() => (data.value && data.value.recent) || [])
const ruleVersion = computed(() => (data.value && data.value.ruleVersion) || '')
// 规则库条数来自规则快照（overview 里没有这个字段），拿不到就整段不显示
const ruleCount = computed(() => (rulesState.snapshot && rulesState.snapshot.ruleCount) || 0)

// 口径统一到「任务状态」，不再用 stats 里那套"今日执行次数"：
// stats.total/success/failed 是今天跑了几次（80/71/9），而用户看到的是 72 条任务，
// 两套数字混在一起会出现「9 条失败但只列出 4 条」「合计 80 任务但其实只有 72 条」。
const BAD_STATES = ['failed', 'not_login', 'manual', 'cred_unreadable']
const taskTotal = computed(() => tasks.value.length)
const successCount = computed(() => tasks.value.filter(t => t.lastStatus === 'success' || t.lastStatus === 'already').length)
const failCount = computed(() => tasks.value.filter(t => t.enabled && BAD_STATES.includes(t.lastStatus)).length)
const idleCount = computed(() => Math.max(taskTotal.value - successCount.value - failCount.value, 0))
const rate = computed(() => (taskTotal.value ? (successCount.value / taskTotal.value) * 100 : 0))
const rateText = computed(() => rate.value.toFixed(1) + '%')

// 需要处理的：与「我的任务 → 异常」同一口径（后端 badTasks）
const pendingCount = computed(() => stats.value.badTasks || 0)

const BAD = new Set(['failed', 'not_login', 'manual', 'cred_unreadable'])
function isBad(t) { return t.enabled && BAD.has(t.lastStatus) }

const badTasks = computed(() => tasks.value.filter(isBad))
const badSites = computed(() => new Set(badTasks.value.map(t => t.siteId)).size)
// 规则库 553 条 ≠ 用户站点数。用户站点数 = 各分类行 siteCount 之和（54），
// 之前直接拿 sites.total 当站点数，大卡上就出现「553 个站点里 550 个正常」。
const ownSiteCount = computed(() => catRows.value.reduce((n, r) => n + r.siteCount, 0))

const healthSites = computed(() => Math.max(ownSiteCount.value - badSites.value, 0))

// ---------------- 顶栏 chips ----------------
const browserChip = computed(() => {
  const b = data.value && data.value.browser
  if (!b) return ''
  if (b.capable === false) return 'Chromium 不可用'
  // 完整串是「155.0.8059.79 built on Debian GNU/Linux 12 (bookworm)」，
  // 页头 chip 放不下也没必要，只留主版本号。
  const major = String(b.version || '').match(/(\d+)\.\d+/)
  return major ? `Chromium ${major[1]}` : (b.version ? 'Chromium' : 'Chromium')
})
const sidecarChip = computed(() => {
  const s = data.value && data.value.sidecar
  if (!s) return ''
  if (!s.enabled) return 'Sidecar 未启用'
  const n = s.limit || 2
  return s.available ? `Sidecar ${n}/${n}` : 'Sidecar 不可用'
})

// ---------------- 下次执行 ----------------
function pad(n) { return String(n).padStart(2, '0') }
const nextRun = computed(() => {
  const ts = data.value && data.value.nextRunAt
  if (!ts) return { main: '—', sub: '暂无启用任务' }
  const d = new Date(ts * 1000)
  const now = new Date()
  const dayDiff = Math.floor((new Date(d.getFullYear(), d.getMonth(), d.getDate()) - new Date(now.getFullYear(), now.getMonth(), now.getDate())) / 86400000)
  const day = dayDiff === 0 ? '今天' : dayDiff === 1 ? '明天' : `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
  const diffSec = ts - Math.floor(Date.now() / 1000)
  let sub = ''
  if (diffSec > 0 && diffSec < 3600) sub = `约 ${Math.max(1, Math.round(diffSec / 60))} 分钟后`
  else if (diffSec >= 3600 && diffSec <= 86400) sub = `约 ${Math.round(diffSec / 3600)} 小时后`
  else if (diffSec > 86400) sub = `${Math.ceil(diffSec / 86400)} 天后`
  return { main: `${day} ${pad(d.getHours())}:${pad(d.getMinutes())}`, sub }
})

// ---------------- 失败原因分布 ----------------
const CAT_LABEL = { pt: 'PT', community: '社区', forum: '论坛', media: '影视', cloud: '云盘', game: '游戏', ai: 'AI', tool: '工具', airport: '机场', other: '其他' }
function catKey(t) {
  if (t.category === 'pt') return 'pt'
  if (t.category === 'forum' || t.category === 'community') return 'forum'
  return 'other'
}

function reasonBucket(t) {
  const msg = String(t.lastMessage || '')
  if (t.lastStatus === 'not_login' || /凭据|Cookie|cookie/.test(msg)) return 'login'
  if (t.lastStatus === 'manual') return 'manual'
  if (/超时|timeout|网络请求失败|网络|connection|refused/i.test(msg)) return 'net'
  if (/未匹配|改版/.test(msg)) return 'changed'
  return 'other'
}
const REASON_LABEL = { login: '凭据过期', manual: '需要人工', net: '网络超时', changed: '站点改版', other: '其他' }
const failReasons = computed(() => {
  const m = {}
  for (const t of tasks.value) {
    if (!t.enabled) continue
    if (t.lastStatus !== 'failed' && t.lastStatus !== 'not_login' && t.lastStatus !== 'manual' && t.lastStatus !== 'cred_unreadable') continue
    const k = reasonBucket(t)
    m[k] = (m[k] || 0) + 1
  }
  return Object.keys(REASON_LABEL)
    .filter(k => m[k])
    .map(k => ({ key: k, label: REASON_LABEL[k], n: m[k] }))
})
const failTotal = computed(() => failReasons.value.reduce((n, r) => n + r.n, 0))

// ---------------- 分类体检 ----------------
const catRows = computed(() => {
  const map = new Map()
  for (const t of tasks.value) {
    const k = catKey(t)
    if (!map.has(k)) map.set(k, { key: k, label: CAT_LABEL[k] || k, sites: new Set(), tasks: 0, ok: 0, bad: 0, badSites: new Set() })
    const row = map.get(k)
    row.sites.add(t.siteId)
    row.tasks++
    if (t.lastStatus === 'success' || t.lastStatus === 'already') row.ok++
    else if (t.enabled && BAD.has(t.lastStatus)) { row.bad++; row.badSites.add(t.siteId) }
  }
  const order = ['pt', 'forum', 'other']
  return order.filter(k => map.has(k)).map(k => {
    const r = map.get(k)
    const total = r.tasks
    return {
      ...r,
      siteCount: r.sites.size,
      badSiteCount: r.badSites.size,
      okSites: r.sites.size - r.badSites.size,
      rate: total ? (r.ok / total) * 100 : 0
    }
  })
})

// ---------------- 收益汇总（按币种，不跨币种相加） ----------------
// lastReward 形如「九零币 21」「魔力 3.2」；模拟登录的那条其实是账号余额，单独归入「余额」
// 各站对"魔力"的叫法不同；后端有的返回带单位（"九零币 21"）、有的只返回裸数字（"70"）
// 2026-11-30 全量审计：agsvpt=冰晶、ptlgs=工分、springsunday=茉莉（核对过页面原文），
// 与后端 rewards.go 的 rewardMagicNames 保持一致。
const MAGIC_NAME = { audiences: '爆米花', dicmusic: '积分', hhanclub: '憨豆', 'qd-90wd': '九零币', agsvpt: '冰晶', ptlgs: '工分', springsunday: '茉莉', 'qd-tpl-51066': '金币', 'qd-invites-fun': '药丸', 'qd-33iq': '学识', 'qd-mc': '知识碎片' }
// 流量站点：reward 是本次获得的流量字节数，按 1024 进制换成 GB/MB/KB/B。
// 与 Tasks.vue / TaskDetailPanel.vue / 后端 rewards.go::formatTrafficBytes 保持同一取整规则。
function splitTraffic(n) {
  if (!Number.isFinite(n) || n < 0) return null
  if (n >= 1024 ** 3) return { unit: 'GB', amount: Math.round(n / 1024 ** 3 * 100) / 100 }
  if (n >= 1024 ** 2) return { unit: 'MB', amount: Math.round(n / 1024 ** 2 * 100) / 100 }
  if (n >= 1024) return { unit: 'KB', amount: Math.round(n / 1024 * 100) / 100 }
  return { unit: 'B', amount: n }
}
function parseReward(s, siteId) {
  const m = String(s || '').match(/^(.*?)\s*([\d,]+(?:\.\d+)?)\s*$/)
  if (!m) return null
  let unit = (m[1] || '').replace(/[+＋]\s*$/, '').trim()
  const amount = Number(m[2].replace(/,/g, ''))
  if (!Number.isFinite(amount)) return null
  // 流量站点：裸数字是字节数，先换成人类可读单位（单独成类，不跨币种相加）
  if (!unit && siteId === 'qd-tpl-89910') return splitTraffic(amount)
  // 裸数字（PT 站最常见）：按站点补单位。论坛（qd-*）返回的是积分/经验，不是魔力——
  // 这条规则后端也有，两边必须一致，否则前端算「魔力」、后端算「积分」，
  // 余额会挂错行（表现为「积分 +5,146 余额 3,287」这种今天赚的比余额还多的怪现象）。
  if (!unit) unit = MAGIC_NAME[siteId] || (String(siteId || '').startsWith('qd-') ? '积分' : '魔力')
  unit = unit.replace(/值$/, '')       // 魔力值 → 魔力
  return { unit, amount }
}
const rewardAll = computed(() => {
  const map = new Map()
  for (const t of tasks.value) {
    if (t.lastStatus !== 'success' && t.lastStatus !== 'already') continue
    const r = parseReward(t.lastReward, t.siteId)
    if (!r) continue
    if (!map.has(r.unit)) map.set(r.unit, { unit: r.unit, earn: 0, balance: 0, sites: new Set(), balSites: new Set() })
    const row = map.get(r.unit)
    const isBalance = t.taskKind === 'login'   // 登录任务读到的是余额，不是本次产出
    if (isBalance) { row.balance += r.amount; row.balSites.add(t.siteId) }
    else { row.earn += r.amount; row.sites.add(t.siteId) }
  }
  return Array.from(map.values()).sort((a, b) => b.earn - a.earn)
})
// 只有余额、今天没进账的类目（DICMusic 只有 3,287 积分余额）不该混在「今天赚了什么」里——
// 它会显示成「积分 — 0 个站」，读起来像出错。这类单独收到底部一行灰字。
// 各币种的"账号余额"：仍然来自 tasks[].lastReward 里 login 任务，是另一个语义，不走后端过滤
const balanceByUnit = computed(() => {
  const m = {}
  for (const r of rewardAll.value) {
    if (r.balance <= 0) continue
    // 余额和"今天有收益的站"完全没交集时，这个余额来自今天没跑的站，
    // 挂在这一行会显示成「积分 +5,146（1 个站）余额合计 3,287」——
    // 今天赚的比账号里还多，看着像 bug。这种情况不显示余额。
    const hasOverlap = r.sites.size === 0 || [...r.balSites].some(s => r.sites.has(s))
    if (hasOverlap) m[r.unit] = (m[r.unit] || 0) + r.balance
  }
  return m
})

// 02「今天赚了什么」改成和 03 同源：/api/stats/rewards 里 day 最大的那天。
// 两边原来各算各的（前端聚合 tasks vs 后端统计），同一个"魔力"能差 5 倍。
const todayRows = computed(() => {
  const series = (trend.value && trend.value.series) || []
  if (!series.length) return []
  const today = series.reduce((m, p) => (p.day > m ? p.day : m), '')
  const map = new Map()
  for (const p of series) {
    if (p.day !== today) continue
    const earn = Number(p.earn) || 0
    if (earn <= 0) continue
    const row = map.get(p.unit) || { unit: p.unit, earn: 0, sites: 0 }
    row.earn += earn
    row.sites = Math.max(row.sites, Number(p.sites) || 0)
    map.set(p.unit, row)
  }
  return Array.from(map.values())
    .sort((a, b) => b.earn - a.earn)
    .map(r => ({ ...r, balance: balanceByUnit.value[r.unit] || 0 }))
})

const rewardRows = computed(() => todayRows.value)
// 「今日无新增」只能列今天真没进账的币种。
// rewardAll 是前端按 lastReward 聚合的旧口径，它的 earn 和 todayRows（后端口径）不一定一致，
// 所以在这里显式排除「今天已经有收益」的币种，避免同时出现
// 「积分 +5,146」和「今日无新增：积分余额 3,287」这种自相矛盾。
const balanceOnlyRows = computed(() => {
  const earnedToday = new Set(rewardRows.value.map(r => r.unit))
  return rewardAll.value.filter(r => r.balance > 0 && !earnedToday.has(r.unit) && r.earn <= 0)
})
const rewardKinds = computed(() => rewardRows.value.length)

function fmtNum(n) {
  const v = Number(n) || 0
  const s = Math.abs(v - Math.round(v)) < 1e-9 ? String(Math.round(v)) : v.toFixed(2).replace(/\.?0+$/, '')
  return s.replace(/\B(?=(\d{3})+(?!\d))/g, ',')
}
function sitesHint(row) {
  const names = tasks.value
    .filter(t => t.lastStatus === 'success' || t.lastStatus === 'already')
    .filter(t => { const r = parseReward(t.lastReward); return r && r.unit === row.unit && t.taskKind !== 'login' })
    .map(t => t.siteName)
  return Array.from(new Set(names)).join('、')
}

// 趋势块只在"至少两天有收益"时出现：一天的数据画出来是根孤零零的柱子，没有意义
const trendDays = computed(() => {
  const set = new Set()
  for (const r of (trend.value && trend.value.series) || []) {
    if ((Number(r.earn) || 0) > 0) set.add(r.day)
  }
  return set.size
})
const showTrend = computed(() => !!trend.value && trendDays.value >= 2)

// ---------------- 最近执行 ----------------
const recentRows = computed(() => recent.value.slice(0, 10))
function clock(ts) {
  if (!ts) return '—'
  const d = new Date(ts * 1000)
  const now = new Date()
  const same = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()
  return same ? `${pad(d.getHours())}:${pad(d.getMinutes())}` : `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}
function badgeCls(status) {
  if (status === 'success' || status === 'already') return 'ok'
  if (status === 'failed' || status === 'cred_unreadable') return 'bad'
  if (status === 'manual' || status === 'not_login') return 'warn'
  return 'muted'
}
const recentRange = computed(() => {
  const list = recentRows.value
  if (!list.length) return ''
  const a = clock(list[list.length - 1].startedAt)
  const b = clock(list[0].startedAt)
  return a === b ? a : `${a} – ${b}`
})

// ---------------- 交互 ----------------
function goTasks(taskId, filter) { emit('go', 'tasks', taskId || null, filter || null) }

async function runAll() {
  const list = tasks.value.filter(t => t.enabled && !t.ruleMissing)
  if (!list.length) { toast('没有可执行的任务'); return }
  runAllBusy.value = true
  let n = 0
  for (const t of list) {
    try { await api.runNow(t.id); n++ } catch (e) { /* 单条失败不阻断 */ }
  }
  runAllBusy.value = false
  toast(`已提交 ${n} 条任务`)
  setTimeout(load, 2000)
}

function siteNamesOf(list) {
  return Array.from(new Set(list.map(t => t.siteName))).join('、')
}
</script>

<template>
  <div class="home">
    <div v-if="loading" class="muted small">加载中…</div>

    <!-- overview 失败且没有旧数据：给出明确的错误态 + 重试，而不是只 toast 一下留一页空白 -->
    <div v-else-if="loadErr && !data" class="home-err">
      <div class="home-err-title">首页数据加载失败</div>
      <div class="home-err-sub">连不上后端接口（/api/overview）。多半是服务刚重启或网络抖动，稍后会自动重试。</div>
      <button class="btn primary" @click="retryAll">重试</button>
    </div>

    <template v-else-if="data">
      <!-- 页头：标题 + 日期 + 规则/浏览器/Sidecar + 执行全部 -->
      <div class="page-head">
        <div>
          <div class="ph-title">今日运行报告</div>
          <div class="ph-sub">
            {{ new Date().toLocaleDateString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', weekday: 'short' }) }}
            · 最近执行 {{ recentRows.length ? clock(recentRows[0].startedAt) : '—' }}
          </div>
        </div>
        <div class="ph-actions">
          <span v-if="ruleVersion" class="chip"><i class="dot"></i>规则 {{ ruleVersion }}</span>
          <span v-if="browserChip" class="chip">{{ browserChip }}</span>
          <span v-if="sidecarChip" class="chip">{{ sidecarChip }}</span>
          <button class="btn primary" :disabled="runAllBusy" @click="runAll">
            <span v-if="runAllBusy" class="spin-sm"></span>
            <svg v-else width="12" height="12" viewBox="0 0 24 24" fill="currentColor"><path d="M8 5v14l11-7z" /></svg>
            执行全部
          </button>
        </div>
      </div>

      <!-- 大状态卡 -->
      <section class="hero">
        <div>
          <div class="hero-status">
            <span class="badge" :class="pendingCount ? 'warn' : 'ok'">
              <i class="bd"></i>{{ pendingCount ? '需要你处理' : '整体健康' }}
            </span>
            <a v-if="pendingCount" class="pending" @click="goTasks(null, 'bad')">{{ pendingCount }} 条任务</a>
            <span v-else class="pending ok-text">全部正常</span>
          </div>
          <div class="hero-num">
            <a class="n" :title="`查看全部 ${taskTotal} 条任务`" @click="goTasks(null, null)">{{ successCount }}</a>
            <span class="d">/ {{ taskTotal }}</span>
            <span class="u">成功</span>
            <span class="d pct">{{ rateText }}</span>
          </div>
          <div class="hero-sub">
            {{ ownSiteCount }} 个站点里 <b class="hl ok">{{ healthSites }} 个正常</b>；
            <b class="hl bad">{{ failTotal }} 条任务需要处理</b><template v-if="badSites && badSites !== failTotal">（涉及 <b class="hl warn">{{ badSites }} 个站</b>）</template>，其余会在下一轮自动重试。
            今天到账 <b class="hl brand">{{ rewardKinds }} 类收益</b><template v-if="rewardRows.length">：<b v-for="(r, i) in rewardRows.slice(0, 2)" :key="r.unit" class="hl ok">{{ i ? '、' : '' }}{{ r.unit }} +{{ fmtNum(r.earn) }}</b></template>。
          </div>
          <!-- 补 ①：下次执行（B 稿没有，用户每天关心） -->
          <div class="hero-next">
            <span class="k">下次执行</span>
            <span class="v">{{ nextRun.main }}</span>
            <span v-if="nextRun.sub" class="s">{{ nextRun.sub }}</span>
          </div>
        </div>

        <div class="hero-right">
          <div class="h-bar">
            <i class="ok" :style="{ width: rate + '%' }"></i>
            <i class="bad" :style="{ width: (100 - rate - (idleCount / Math.max(taskTotal, 1)) * 100) + '%' }"></i>
          </div>
          <div class="h-legend">
            <span><i style="background:var(--ok)"></i>{{ successCount }} 成功</span>
            <span><i style="background:var(--bad)"></i>{{ failCount }} 失败</span>
            <span><i style="background:var(--fill-1)"></i>{{ idleCount }} 未执行</span>
          </div>
          <div class="h-health">
            站点健康 <b>{{ healthSites }} / {{ ownSiteCount }}</b> ·
            待处理 <a class="bad" @click="goTasks(null, 'bad')"><b>{{ pendingCount }}</b></a> 条任务
          </div>
        </div>
      </section>

      <!-- 补 ②：失败原因分布 -->
      <div v-if="failReasons.length" class="fail-row">
        <span class="fr-lead">{{ failTotal }} 条失败：</span>
        <a v-for="r in failReasons" :key="r.key" class="fr-tag" :title="`查看「${r.label}」的任务`"
           @click="goTasks(null, 'bad')">{{ r.label }} <b>{{ r.n }}</b></a>
      </div>

      <!-- 01 各类站点体检 -->
      <section class="sec">
        <div class="sec-head">
          <span class="sec-no">01</span><span class="sec-title">各类站点体检</span>
          <span class="sec-sub">按任务统计 · 站点健康单列</span>
          <span class="sec-right">合计 {{ ownSiteCount }} 站 / {{ taskTotal }} 任务</span>
        </div>
        <table class="report-table">
          <colgroup><col style="width:13%"><col style="width:9%"><col style="width:9%"><col style="width:9%"><col style="width:9%"><col style="width:22%"><col></colgroup>
          <thead><tr><th>类别</th><th>站点</th><th>任务</th><th>成功</th><th>失败</th><th>成功率</th><th>站点健康</th></tr></thead>
          <tbody>
            <tr v-for="r in catRows" :key="r.key">
              <td>
                <div class="cat-cell">
                  <span class="cat-dot" :style="{ background: r.key === 'pt' ? 'var(--brand)' : r.key === 'forum' ? 'var(--violet)' : '#B9BEC7' }"></span>
                  {{ r.label }}
                </div>
              </td>
              <td data-label="站点"><a class="num-link" @click="goTasks(null, null)">{{ r.siteCount }}</a></td>
              <td data-label="任务">{{ r.tasks }}</td>
              <td data-label="成功" class="ok-t">{{ r.ok }}</td>
              <td data-label="失败" class="bad-t">{{ r.bad }}</td>
              <td data-label="成功率">
                <div class="rate-cell">
                  <span class="mini-bar">
                    <i class="ok" :style="{ width: r.rate + '%' }"></i>
                    <i class="bad" :style="{ width: (100 - r.rate) + '%' }"></i>
                  </span>{{ r.rate.toFixed(1) }}%
                </div>
              </td>
              <td data-label="站点健康" class="health-cell">
                <b>{{ r.okSites }} 正常</b>
                <template v-if="r.badSiteCount"> · {{ r.badSiteCount }} 待处理 <a @click="goTasks(null, 'bad')">去处理 →</a></template>
                <template v-else> · 0 待处理</template>
              </td>
            </tr>
            <tr class="total">
              <td>合计</td>
              <td><a class="num-link" @click="goTasks(null, null)">{{ ownSiteCount }}</a></td>
              <td>{{ taskTotal }}</td>
              <td class="ok-t">{{ successCount }}</td>
              <td class="bad-t"><a class="num-link bad-t" @click="goTasks(null, 'bad')">{{ failCount }}</a></td>
              <td>
                <div class="rate-cell">
                  <span class="mini-bar"><i class="ok" :style="{ width: rate + '%' }"></i><i class="bad" :style="{ width: (100 - rate) + '%' }"></i></span>{{ rateText }}
                </div>
              </td>
              <td data-label="站点健康" class="health-cell"><b>{{ healthSites }} 正常</b> · <a class="num-link" @click="goTasks(null, 'bad')">{{ pendingCount }} 待处理</a></td>
            </tr>
          </tbody>
        </table>
      </section>

      <!-- 02 今天赚了什么 -->
      <section class="sec">
        <div class="sec-head">
          <span class="sec-no">02</span><span class="sec-title">今天赚了什么</span>
          <span class="sec-sub">按币种分列 · 不跨币种合计</span>
          <span class="sec-right">{{ rewardKinds }} 类收益</span>
        </div>
        <div v-if="!rewardRows.length" class="empty-line">今天还没有读到收益（站点没返回奖励文案）</div>
        <div v-else class="ledger">
          <div v-for="r in rewardRows" :key="r.unit" class="led">
            <span class="name">{{ r.unit }}</span>
            <span class="val" :class="r.unit === '魔力' ? 'green' : (r.unit === '憨豆' ? 'amber' : '')">
              {{ r.earn ? '+' + fmtNum(r.earn) : '—' }}
            </span>
            <span class="note" :title="sitesHint(r)">{{ r.sites }} 个站</span>
            <div v-if="r.balance" class="bal">余额合计 {{ fmtNum(r.balance) }}</div>
          </div>
        </div>
        <div v-if="balanceOnlyRows.length" class="ledger-note">
          今日无新增：{{ balanceOnlyRows.map(r => `${r.unit}余额 ${fmtNum(r.balance)}`).join(' · ') }}
        </div>
      </section>

      <!-- 03 收益趋势（后端接口没就绪时整块不出现） -->
      <section v-if="showTrend" class="sec">
        <div class="sec-head">
          <span class="sec-no">03</span><span class="sec-title">收益趋势</span>
          <span class="sec-sub">按币种切换 · 不跨币种合计</span>
        </div>
        <RewardTrend :days="trend.days || 30" :series="trend.series || []" :by-site="trend.bySite || []" />
      </section>

      <!-- 04 需要你看一下的站 -->
      <section class="sec">
        <div class="sec-head">
          <span class="sec-no">04</span><span class="sec-title">需要你看一下的 {{ badSites }} 个站</span>
          <span class="sec-sub">其余失败会自动重试</span>
          <span class="sec-right"><a @click="goTasks(null, 'bad')">全部异常 →</a></span>
        </div>
        <div v-if="!alerts.length" class="empty-line">没有需要处理的站点，保持住。</div>
        <div v-else>
          <div v-for="a in alerts.slice(0, 6)" :key="a.taskId" class="anom" @click="goTasks(a.taskId, 'bad')">
            <span class="anom-bar" :class="{ bad: a.status === 'failed' || a.status === 'cred_unreadable' }"></span>
            <a class="anom-site" :title="a.name || a.siteId">{{ a.name || a.siteId }}</a>
            <span class="anom-tag">{{ a.status === 'not_login' ? '凭据' : a.status === 'manual' ? '人工' : '失败' }}</span>
            <span class="anom-reason" :title="a.message">{{ a.message || a.reason || '需要处理' }}</span>
            <a class="anom-go">去处理 →</a>
          </div>
        </div>
      </section>

      <!-- 04 最近执行 -->
      <section class="sec">
        <div class="sec-head">
          <span class="sec-no">05</span><span class="sec-title">最近执行</span>
          <span class="sec-sub">{{ recentRange }}</span>
          <!-- 不写「最近 N 条」：这里只截了前 10 条，写条数会被读成「一共只有 N 条」 -->
          <span class="sec-right"><a @click="goTasks(null, null)">查看全部 →</a></span>
        </div>
        <table class="recent-table">
          <colgroup><col style="width:22%"><col><col style="width:96px"><col style="width:64px"></colgroup>
          <thead><tr><th>站点</th><th>结果</th><th>状态</th><th>时间</th></tr></thead>
          <tbody>
            <!-- 点一条历史：落到「全部」筛选再定位，否则 success 那条会被「异常」筛掉、看起来没跳过去 -->
            <tr v-for="r in recentRows" :key="r.id" @click="goTasks(r.taskId, 'all')">
              <td><a class="rec-site" :title="r.siteName">{{ r.siteName }}</a></td>
              <td class="rec-msg" :title="r.message">{{ r.message }}</td>
              <td><span class="badge small" :class="badgeCls(r.status)"><i class="bd"></i>{{ statusOf(r.status).text }}</span></td>
              <td class="rec-time">{{ clock(r.startedAt) }}</td>
            </tr>
          </tbody>
        </table>
        <div v-if="!recentRows.length" class="empty-line">还没有执行记录</div>
      </section>

      <!-- 页脚：规则库状态 -->
      <div class="foot">
        <span v-if="ruleCount">规则库 <b>{{ ruleCount }}</b> 条</span>
        <span>覆盖 <b>{{ sites.total }}</b> 个站点</span>
        <span>已验证 <b>{{ sites.verified }}</b> 个</span>
        <span v-if="ruleVersion">更新于 <b>{{ ruleVersion }}</b></span>
        <span v-if="browserChip">{{ browserChip }}</span>
        <span v-if="sidecarChip">{{ sidecarChip }}</span>
      </div>
    </template>
  </div>
</template>

<style scoped>
/* B 稿（健康报告）逐段搬：间距、字号、配色都按设计真源，不自己发挥。
   语义色只在首页局部覆盖，避免影响其它页面。 */
.home {
  --ok: #009E61;
  --warn: #FFA100;
  --warn-ink: #B87400;
  --bad: #DB382C;
  --violet: #7a5af8;
  max-width: 1160px;
  margin: 0 auto;
}

/* 页头 */
.page-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; flex-wrap: wrap; }
.ph-title { font-size: 23px; font-weight: 600; letter-spacing: -.3px; }
.ph-sub { font-size: 12.5px; color: var(--text-2); margin-top: 5px; }
.ph-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.chip {
  display: inline-flex; align-items: center; gap: 5px; height: 26px; padding: 0 9px;
  border: 1px solid var(--line); border-radius: 6px; background: #fff;
  font-size: 11.5px; color: var(--text-1); white-space: nowrap;
}
.chip .dot { width: 6px; height: 6px; border-radius: 50%; background: var(--ok); flex: 0 0 auto; }

/* 错误态：与 hero 同宽同圆角，文案 + 重试 */
.home-err {
  margin-top: 18px; padding: 40px 24px; text-align: center;
  border: 1px solid var(--line); border-radius: 12px; background: #fff;
}
.home-err-title { font-size: 15px; font-weight: 600; color: var(--text); }
.home-err-sub { font-size: 12.5px; color: var(--text-2); margin: 8px 0 16px; line-height: 1.6; }

/* Hero */
.hero {
  display: grid; grid-template-columns: minmax(0, 1fr) 340px; gap: 32px;
  background: #F2FAF5; border-left: 3px solid var(--ok); border-radius: 12px;
  padding: 22px 26px; margin-top: 18px;
}
.hero-status { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.badge {
  display: inline-flex; align-items: center; gap: 5px;
  font-size: 11.5px; line-height: 20px; padding: 0 8px; border-radius: 3px;
  font-weight: 500; white-space: nowrap;
}
.badge .bd { width: 5px; height: 5px; border-radius: 50%; background: currentColor; flex: 0 0 auto; }
.badge.ok { color: var(--ok); background: rgba(0, 158, 97, .12); }
.badge.warn { color: var(--warn-ink); background: rgba(255, 161, 0, .16); }
.badge.bad { color: var(--bad); background: rgba(219, 56, 44, .12); }
.badge.muted { color: var(--text-2); background: var(--fill-1); }
.badge.small { font-size: 11px; }
.hero-status .pending { font-size: 12px; color: var(--warn-ink); font-weight: 500; cursor: pointer; }
.hero-status .pending:hover { text-decoration: underline; }
.hero-status .ok-text { color: var(--ok); cursor: default; }
.hero-num { display: flex; align-items: baseline; gap: 8px; margin-top: 12px; font-variant-numeric: tabular-nums; }
.hero-num .n { font-size: 58px; font-weight: 600; line-height: 1; letter-spacing: -2.5px; color: var(--text); cursor: pointer; }
.hero-num .n:hover { color: var(--brand); }
.hero-num .d { font-size: 22px; color: var(--text-2); font-weight: 400; }
.hero-num .pct { font-size: 18px; margin-left: 10px; }
.hero-num .u { font-size: 14px; color: var(--text-1); margin-left: 4px; }
.hero-sub { font-size: 13px; color: var(--text-1); line-height: 1.7; margin-top: 12px; max-width: 720px; }
.hero-sub b { color: var(--text); font-weight: 600; }
/* 收益项「单位 + 数字」整体不拆行，避免「憨豆 / +125」被劈开 */
.hero-sub .hl { white-space: nowrap; }
.hero-sub .rw-inline { white-space: nowrap; }
.hero-next { display: flex; align-items: baseline; gap: 8px; margin-top: 14px; font-size: 12.5px; color: var(--text-2); }
.hero-next .k { color: var(--text-2); }
.hero-next .v { font-size: 15px; font-weight: 600; color: var(--text); font-variant-numeric: tabular-nums; }
.hero-next .s { color: var(--text-2); }
.hero-right { display: flex; flex-direction: column; justify-content: center; }
.h-bar { display: flex; height: 10px; border-radius: 5px; overflow: hidden; background: var(--fill-1); }
.h-bar i { display: block; height: 100%; }
.h-bar .ok { background: var(--ok); }
.h-bar .bad { background: var(--bad); }
.h-legend { display: flex; flex-wrap: wrap; gap: 14px; margin-top: 9px; font-size: 11.5px; color: var(--text-2); }
.h-legend span { display: inline-flex; align-items: center; gap: 5px; }
.h-legend i { width: 7px; height: 7px; border-radius: 50%; flex: 0 0 auto; }
.h-health {
  font-size: 12px; color: var(--text-1); margin-top: 16px; padding-top: 13px;
  border-top: 1px solid rgba(0, 158, 97, .2); line-height: 1.7;
}
.h-health b { font-weight: 600; color: var(--text); }
.h-health .bad { color: var(--bad); cursor: pointer; }
.h-health .bad b { color: var(--bad); }

/* 失败原因分布 */
.fail-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-top: 14px; font-size: 12px; color: var(--text-2); }
.fr-lead { color: var(--text-1); font-weight: 500; }
.fr-tag {
  display: inline-flex; align-items: center; gap: 4px;
  padding: 2px 8px; border-radius: 999px; background: var(--fill-0);
  color: var(--text-1); cursor: pointer; text-decoration: none;
}
.fr-tag b { color: var(--bad); font-weight: 600; }
.fr-tag:hover { background: rgba(219, 56, 44, .08); }

/* Sections */
.sec { margin-top: 30px; }
.sec-head { display: flex; align-items: baseline; gap: 10px; padding-bottom: 9px; border-bottom: 1px solid var(--line); }
.sec-no { font-size: 11px; font-weight: 600; letter-spacing: 1.4px; color: var(--brand); }
.sec-title { font-size: 16px; font-weight: 600; letter-spacing: -.1px; }
.sec-sub { font-size: 12px; color: var(--text-2); }
.sec-right { margin-left: auto; font-size: 11.5px; color: var(--text-2); }
.sec-right a { color: var(--brand); text-decoration: none; cursor: pointer; }
.sec-right a:hover { text-decoration: underline; }

/* 体检表 */
.report-table { width: 100%; border-collapse: collapse; table-layout: fixed; margin-top: 2px; }
.report-table th {
  height: 34px; padding: 0 10px; text-align: left; font-size: 11.5px; font-weight: 500;
  color: var(--text-2); background: var(--fill-0); border-bottom: 1px solid var(--line);
}
.report-table td {
  height: 50px; padding: 0 10px; border-bottom: 1px solid var(--line);
  font-size: 13px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
}
.report-table tr:last-child td { border-bottom: 0; }
.report-table .total td { background: #FAFAFB; font-weight: 600; height: 42px; }
.cat-cell { display: flex; align-items: center; gap: 8px; }
.cat-dot { width: 8px; height: 8px; border-radius: 50%; flex: 0 0 auto; }
.rate-cell { display: flex; align-items: center; gap: 9px; }
.mini-bar { width: 72px; height: 6px; border-radius: 3px; background: var(--fill-1); overflow: hidden; display: flex; flex: 0 0 auto; }
.mini-bar i { display: block; height: 100%; }
.mini-bar .ok { background: var(--ok); }
.mini-bar .bad { background: var(--bad); }
.ok-t { color: var(--ok); font-weight: 500; }
.bad-t { color: var(--bad); font-weight: 500; }
.health-cell { font-size: 12px; color: var(--text-2); }
.health-cell b { font-weight: 600; color: var(--text); }
.health-cell a { color: var(--bad); text-decoration: none; margin-left: 8px; cursor: pointer; }
.health-cell a:hover { text-decoration: underline; }
.num-link { color: inherit; text-decoration: none; cursor: pointer; }
.num-link:hover { color: var(--brand); }

/* 收益 */
.ledger { display: grid; grid-template-columns: 1fr 1fr; gap: 0 44px; margin-top: 4px; }
.led { position: relative; display: flex; align-items: baseline; gap: 10px; padding: 12px 0; border-bottom: 1px solid var(--line); }
.led .name { font-size: 13px; color: var(--text-1); width: 64px; flex: 0 0 auto; }
.led .val { font-size: 18px; font-weight: 600; font-variant-numeric: tabular-nums; }
.led .val.green { color: var(--ok); }
.led .val.amber { color: var(--warn-ink); }
.led .note { font-size: 11.5px; color: var(--text-2); margin-left: auto; text-align: right; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.led .bal { position: absolute; left: 74px; bottom: 2px; font-size: 11px; color: var(--text-2); }
.ledger .led:nth-last-child(-n+2) { border-bottom: 0; }

/* 异常 */
.anom { display: flex; align-items: center; gap: 12px; padding: 13px 0; border-bottom: 1px solid var(--line); min-width: 0; cursor: pointer; }
.anom:last-child { border-bottom: 0; }
.anom:hover { background: rgba(28, 28, 31, .015); }
.anom-bar { width: 3px; height: 26px; border-radius: 2px; background: var(--warn); flex: 0 0 auto; }
.anom-bar.bad { background: var(--bad); }
.anom-site { font-size: 13.5px; font-weight: 600; width: 130px; flex: 0 0 auto; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--text); }
.anom:hover .anom-site { color: var(--brand); }
.anom-tag { font-size: 10px; line-height: 17px; padding: 0 5px; border-radius: 3px; background: var(--fill-0); color: var(--text-2); flex: 0 0 auto; }
.anom-reason { font-size: 12.5px; color: var(--text-2); flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.anom-go { font-size: 12px; color: var(--bad); white-space: nowrap; text-decoration: none; flex: 0 0 auto; }
.anom:hover .anom-go { text-decoration: underline; }

/* 最近执行 */
.recent-table { width: 100%; border-collapse: collapse; table-layout: fixed; }
.recent-table th {
  height: 32px; padding: 0 8px; text-align: left; font-size: 11.5px; font-weight: 500;
  color: var(--text-2); background: var(--fill-0); border-bottom: 1px solid var(--line);
}
.recent-table td {
  height: 32px; padding: 0 8px; border-bottom: 1px solid var(--line);
  font-size: 12px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
}
.recent-table tr:last-child td { border-bottom: 0; }
.recent-table tbody tr { cursor: pointer; }
.recent-table tbody tr:hover { background: rgba(28, 28, 31, .02); }
.rec-site { font-weight: 500; color: var(--text); text-decoration: none; }
.recent-table tr:hover .rec-site { color: var(--brand); }
.rec-msg { color: var(--text-2); }
.rec-time { color: var(--text-2); font-variant-numeric: tabular-nums; }

.empty-line { padding: 18px 0; font-size: 12px; color: var(--text-2); }
.foot {
  margin-top: 28px; padding-top: 14px; border-top: 1px solid var(--line);
  font-size: 11px; color: var(--text-2); display: flex; gap: 14px; flex-wrap: wrap;
}
.foot b { color: var(--text-1); font-weight: 500; }

@media (max-width: 1080px) {
  .hero { grid-template-columns: 1fr; gap: 20px; }
  .ledger { grid-template-columns: 1fr; }
  .ledger .led:nth-last-child(-n+2) { border-bottom: 1px solid var(--line); }
  .ledger .led:last-child { border-bottom: 0; }
}
</style>
