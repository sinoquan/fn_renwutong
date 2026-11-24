// 「我的任务」= 全宽四列表格（一行一个账号，账号下每条任务一行结果）+ 行内展开面板。
//
// 行单位是「账号」：站点/凭据/启停属于账号，任务与结果按任务分行 —— 这是 A 方案的版式，
// 一屏能扫十几行。点账号行 / 任意一条结果 → 在这一行下方展开该账号的 TAB 面板
// （一个任务一个 TAB，内容复用 TaskDetailPanel）；编辑仍走右侧编辑抽屉，
// 单条任务的完整详情抽屉保留，但改由双击任务行 / Enter 触发。
<script setup>
import { computed, inject, nextTick, onMounted, onUnmounted, reactive, ref, watch, watchEffect } from 'vue'
import { api, fmtRelative, statusOf, typeTone } from '../api'
import SiteAvatar from '../components/SiteAvatar.vue'
import TaskDetailPanel from '../components/TaskDetailPanel.vue'
import TaskInlinePanel from '../components/TaskInlinePanel.vue'
import EditTaskDrawer from '../components/EditTaskDrawer.vue'
import SiteDrawer from '../components/SiteDrawer.vue'
import { askConfirm } from '../confirm'
import { useTopbar } from '../topbar'

const props = defineProps({
  focusTask: { type: Number, default: null },
  initialFilter: { type: String, default: null },
  navSeq: { type: Number, default: 0 }
})
const emit = defineEmits(['go'])
const toast = inject('toast')
const tb = useTopbar()

// 规则已下架也算"需要处理"：它不是站点故障，但确实需要人做一次决定（清理或等规则）。
const BAD = ['failed', 'not_login', 'manual', 'cred_unreadable', 'rule_missing']

const STATUS = {
  success: { text: '成功', tone: 'ok' },
  already: { text: '今日已完成', tone: 'ok' },
  not_login: { text: '凭据过期', tone: 'warn' },
  manual: { text: '需要人工', tone: 'warn', title: '需要人工处理' },
  failed: { text: '失败', tone: 'bad' },
  cred_unreadable: { text: '凭据不可解', tone: 'bad' },
  rule_missing: { text: '规则已下架', tone: 'gray' },
  missed: { text: '未执行', tone: 'gray' },
  running: { text: '执行中', tone: 'warn' }
}

const CAT_LABEL = {
  pt: 'PT', community: '社区', forum: '论坛', media: '影视',
  cloud: '云盘', game: '游戏', ai: 'AI', tool: '工具', other: '其他'
}
const CAT_ORDER = ['pt', 'community', 'forum', 'media', 'cloud', 'game', 'ai', 'tool', 'other']

const tasks = ref([])
const sites = ref([])
const loading = ref(true)
const busy = reactive({})
const filter = ref('all')
const catFilter = ref('all')
const keyword = ref('')
const selectedId = ref(null)      // 当前任务（行内 TAB 与抽屉共用）
const expandedKey = ref(null)     // 行内展开的账号分组 key
const drawerOpen = ref(false)     // 右侧详情抽屉（由「编辑/双击行」触发，不再由点行触发）
const selKeys = ref([])           // 批量选择（按账号组 key）
const editing = ref(null)
const editingTasks = ref([])
const addingSiteId = ref('')
const typeReady = ref(false)
const menu = ref(null)
const focusTaskId = ref(null)
const pinnedKey = ref(null)
let wantFocus = null
let suppressFilterClear = false
let poll = null

// ---------- 执行控制台 ----------
// 点抽屉里的「立即执行」后，在动作条下方插一块终端样式的面板：走到哪一步、结果如何，
// 结束 1.5s 自动收起，只留一行灰字可以再展开。状态放在这里是因为 run 由这里发起。
const con = ref(null)          // { taskId, startedAt, lines:[{tone,text}], running, collapsed, summary }
const conEl = ref(null)
let liveToken = 0
const rowEls = new Map()

function setRowEl(key, el) {
  if (el) rowEls.set(key, el)
  else rowEls.delete(key)
}

// ---------- 数据 ----------
async function load() {
  try {
    const d = await api.tasks()
    tasks.value = d.tasks || []
  } catch (e) {
    toast(e.message)
  } finally {
    loading.value = false
  }
  // 选中/勾选的任务可能已被删除
  if (selectedId.value && !tasks.value.some(t => t.id === selectedId.value)) {
    selectedId.value = null
    drawerOpen.value = false
  }
  const alive = selKeys.value.filter(k => tasks.value.some(t => groupKeyOf(t) === k))
  if (alive.length !== selKeys.value.length) selKeys.value = alive
  if (wantFocus) await applyFocus()
}

async function loadSites() {
  try {
    const d = await api.sites()
    sites.value = d.sites || []
  } catch (e) { /* 拿不到就按 taskKey 字典序兜底 */ }
}

// 点空白处收起选中态与抽屉：之前只能靠点另一条来切换，
// 想「取消选中」得点同一条两次，很别扭。
function onDocPointerDown(e) {
  const el = e.target
  if (!(el instanceof Element)) return
  if (el.closest('.tw-grow') || el.closest('.tw-drawer') || el.closest('.tw-menu') || el.closest('.tw-xp')) return
  if (selectedId.value !== null) selectedId.value = null
  if (drawerOpen.value) drawerOpen.value = false
}

onMounted(async () => {
  document.addEventListener('pointerdown', onDocPointerDown)
  load()
  loadSites()
  poll = setInterval(load, 15000)
  window.addEventListener('click', closeMenu)
  window.addEventListener('keydown', onKeydown)
  await api.taskTypes()
  typeReady.value = true
})
onUnmounted(() => {
  document.removeEventListener('pointerdown', onDocPointerDown)
  clearInterval(poll)
  window.removeEventListener('click', closeMenu)
  window.removeEventListener('keydown', onKeydown)
  tb.clear(tbToken)
})

// 键盘：↓↑ 在可见列表里挪选中、Enter 开关抽屉、空格勾选账号、D 启停、Esc 关
// 输入框/下拉里一律不拦（否则搜索框打不了字）
function visibleTaskList() {
  const out = []
  for (const g of shownGroups.value) {
    for (const t of tasksOf(g)) out.push(t)
  }
  return out
}

function onKeydown(e) {
  const tag = ((e.target && e.target.tagName) || '').toLowerCase()
  if (tag === 'input' || tag === 'textarea' || tag === 'select' || (e.target && e.target.isContentEditable)) return

  if (e.key === 'Escape') {
    if (drawerOpen.value) { e.preventDefault(); closeDrawer() }
    return
  }

  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    const list = visibleTaskList()
    if (!list.length) return
    e.preventDefault()
    const down = e.key === 'ArrowDown'
    let idx = list.findIndex(t => t.id === selectedId.value)
    if (idx < 0) idx = down ? -1 : list.length
    const next = down ? Math.min(list.length - 1, idx + 1) : Math.max(0, idx - 1)
    if (next === idx) return          // 到头/到底就停住，不循环
    const t = list[next]
    selectTask(t)
    nextTick(() => {
      const el = rowEls.get(groupKeyOf(t))
      if (el) el.scrollIntoView({ block: 'nearest' })
    })
    return
  }

  if (e.key === 'Enter') {
    if (!selectedId.value) return
    e.preventDefault()
    drawerOpen.value = !drawerOpen.value
    return
  }

  if (e.key === ' ' || e.key === 'Spacebar') {
    if (!selected.value) return
    e.preventDefault()
    const g = groupOf(selected.value)
    if (g) toggleSel(g)
    return
  }

  if (e.key === 'd' || e.key === 'D') {
    if (e.ctrlKey || e.metaKey || e.altKey) return
    if (!selected.value) return
    e.preventDefault()
    toggleTask(selected.value)
  }
}

// ---------- 分组 ----------
const specIndex = computed(() => {
  const m = {}
  for (const s of sites.value) {
    const order = {}
    ;(s.tasks || []).forEach((sp, i) => { order[sp.key] = i })
    m[s.id] = { order, categoryText: s.categoryText || '' }
  }
  return m
})

// 分组键只认 siteId + accountKey。
// 这里**绝不能**用「空 key 回落到任务 id」兜底：后端在空指纹时刻意返回空串，
// 语义是"同一站点的任务合并成一组"。前端再拆开，等于把后端修好的分组又做回了
// "一条任务一个账号"。确实需要定位高亮时，按 key 为空禁用定位，而不是拆组。
function groupKeyOf(t) {
  return t.siteId + '|' + (t.accountKey || '')
}

function specOrder(siteId, key) {
  const s = specIndex.value[siteId]
  if (s && s.order[key] !== undefined) return s.order[key]
  return 1000
}

// 规则里的任务名五花八门（每日签到 / 签到 / 每日打卡 / 提醒签到 / 每日任务），
// 同一个「签到」动作被叫成五六种，列表里看着乱。这里统一成「签到」，
// 其余（领取积分 / 保号 / 模拟登录）保持原名，因为它们确实是不同的事。
const SIGN_ALIASES = new Set([
  '每日签到', '签到', '每日打卡', '每日打卡签到', '提醒签到', '每日任务', '每日任务签到', '打卡签到'
])
function specName(t) {
  const raw = t.specName || t.taskKindLabel || t.taskKey || '任务'
  return SIGN_ALIASES.has(raw) ? '签到' : raw
}

function cmpNum(a, b) {
  if (a === b) return 0
  return a < b ? -1 : 1
}

// 一条任务只归一个桶，优先级：已停用 > 异常 > 未执行 > 正常
function bucketOf(t) {
  if (!t.enabled) return 'off'
  if (BAD.includes(t.lastStatus)) return 'bad'
  if (!t.lastStatus) return 'idle'
  return 'ok'
}

// 需要处理区里：真失败在最前，规则下架最后（它不需要立刻动手）
function severity(t) {
  const b = bucketOf(t)
  if (b === 'off') return 6
  if (b === 'bad') {
    if (t.lastStatus === 'failed' || t.lastStatus === 'cred_unreadable') return 0
    if (t.lastStatus === 'not_login' || t.lastStatus === 'manual') return 1
    return 2
  }
  if (b === 'idle') return 3
  return 5
}

const rawGroups = computed(() => {
  const map = new Map()
  for (const t of tasks.value) {
    const key = groupKeyOf(t)
    let g = map.get(key)
    if (!g) {
      g = {
        key,
        siteId: t.siteId,
        siteName: t.siteName || t.siteId,
        category: t.category || 'other',
        tasks: [],
        createdAt: t.createdAt || 0,
        name: '',
        label: ''
      }
      map.set(key, g)
    }
    g.tasks.push(t)
    if (t.createdAt && (!g.createdAt || t.createdAt < g.createdAt)) g.createdAt = t.createdAt
    const nm = (t.name || '').trim()
    if (nm && !g.name) g.name = nm
  }

  const groups = Array.from(map.values())
  for (const g of groups) {
    // 组内顺序 = 站点 specs 声明顺序，两端账号顺序一致才扫得动
    g.tasks.sort((a, b) => {
      const d = specOrder(g.siteId, a.taskKey) - specOrder(g.siteId, b.taskKey)
      if (d) return d
      return String(a.taskKey).localeCompare(String(b.taskKey))
    })
    g.bad = g.tasks.some(t => bucketOf(t) === 'bad')
    g.enabled = g.tasks.some(t => t.enabled)
    g.ruleMissing = g.tasks.some(t => t.ruleMissing)
    g.sev = Math.min(...g.tasks.map(severity))
    g.nextAt = g.tasks.reduce((n, t) => {
      if (!t.nextRunAt) return n
      return n ? Math.min(n, t.nextRunAt) : t.nextRunAt
    }, 0)
    g.categoryText = (specIndex.value[g.siteId] || {}).categoryText || CAT_LABEL[g.category] || g.category
  }

  // 同站点多账号按创建时间编号，回落「账号 2」；与站点同名视为没单独起名
  const bySite = new Map()
  for (const g of groups) {
    if (!bySite.has(g.siteId)) bySite.set(g.siteId, [])
    bySite.get(g.siteId).push(g)
  }
  for (const list of bySite.values()) {
    list.sort((a, b) => (a.createdAt || 0) - (b.createdAt || 0))
    list.forEach((g, i) => {
      if (g.name && g.name !== g.siteName) g.label = g.name
      else if (list.length > 1) g.label = '账号 ' + (i + 1)
      else g.label = ''
      g.title = g.label ? `${g.siteName} | ${g.label}` : g.siteName
    })
  }
  return groups
})

// 排序：异常组优先 → 同站点账号相邻 → 组内最早 nextRunAt → 全停用落尾
const groups = computed(() => {
  const clusters = new Map()
  for (const g of rawGroups.value) {
    if (!clusters.has(g.siteId)) clusters.set(g.siteId, { siteId: g.siteId, items: [] })
    clusters.get(g.siteId).items.push(g)
  }
  const arr = Array.from(clusters.values()).map(c => ({
    ...c,
    bad: c.items.some(g => g.bad),
    next: c.items.reduce((n, g) => cmpNum(g.nextAt || Infinity, n) < 0 ? (g.nextAt || Infinity) : n, Infinity)
  }))
  arr.sort((a, b) => {
    if (a.bad !== b.bad) return a.bad ? -1 : 1
    const d = cmpNum(a.next, b.next)
    if (d) return d
    return String(a.items[0].siteName).localeCompare(String(b.items[0].siteName), 'zh')
  })
  for (const c of arr) {
    c.items.sort((a, b) => {
      if (a.bad !== b.bad) return a.bad ? -1 : 1
      return cmpNum(a.nextAt || Infinity, b.nextAt || Infinity) || cmpNum(a.createdAt || 0, b.createdAt || 0)
    })
  }
  return arr.reduce((out, c) => out.concat(c.items), [])
})

// ---------- 筛选 ----------
const counts = computed(() => {
  const c = { all: tasks.value.length, bad: 0, idle: 0, off: 0, ok: 0 }
  for (const t of tasks.value) c[bucketOf(t)]++
  return c
})

const filters = computed(() => [
  { key: 'all', label: '全部', count: counts.value.all },
  { key: 'bad', label: '异常', count: counts.value.bad },
  { key: 'idle', label: '未执行', count: counts.value.idle },
  { key: 'off', label: '停用', count: counts.value.off }
])

const catOptions = computed(() => {
  const m = {}
  for (const t of tasks.value) {
    const k = t.category || 'other'
    m[k] = (m[k] || 0) + 1
  }
  const out = []
  for (const k of CAT_ORDER) if (m[k]) out.push({ key: k, label: CAT_LABEL[k] || k, count: m[k] })
  for (const k of Object.keys(m)) if (!CAT_ORDER.includes(k)) out.push({ key: k, label: k, count: m[k] })
  return out
})

// 筛选状态下只显示"符合这个筛选"的任务行：一条停用的任务不该出现在「未执行」里
function tasksOf(g) {
  if (filter.value === 'all') return g.tasks
  return g.tasks.filter(t => bucketOf(t) === filter.value)
}

const filteredGroups = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  return groups.value.filter(g => {
    if (catFilter.value !== 'all' && (g.category || 'other') !== catFilter.value) return false
    if (!tasksOf(g).length) return false
    if (!kw) return true
    const hay = [g.siteName, g.siteId, g.label].concat(g.tasks.map(t => `${t.name || ''} ${t.taskKey} ${specName(t)}`))
      .join(' ').toLowerCase()
    return hay.includes(kw)
  })
})

const filteredKeys = computed(() => new Set(filteredGroups.value.map(g => g.key)))

// 首页点过来但目标不在筛选里 → 临时置顶，保证"点了就能看见"
const pinnedGroup = computed(() => {
  if (!pinnedKey.value || filteredKeys.value.has(pinnedKey.value)) return null
  return groups.value.find(g => g.key === pinnedKey.value) || null
})
const shownGroups = computed(() => {
  const list = filteredGroups.value
  const p = pinnedGroup.value
  return p ? [p].concat(list) : list
})
const needGroups = computed(() => shownGroups.value.filter(g => g.bad))
const okGroups = computed(() => shownGroups.value.filter(g => !g.bad && g.enabled))
// 全停用的账号组单独一节，不能混在「正常」里——否则一行灰色的「已停用」混在绿色成功里很别扭
const offGroups = computed(() => shownGroups.value.filter(g => !g.bad && !g.enabled))
const groupSections = computed(() => {
  const out = []
  if (okGroups.value.length) out.push({ key: "ok", title: "正常", cls: "", items: okGroups.value })
  if (offGroups.value.length) out.push({ key: "off", title: "已停用", cls: "off", items: offGroups.value })
  return out
})

// 首页定位命中的那一行（整行描边），同时命中的那条结果再单独加深
function isFocusRow(g) {
  return !!focusTaskId.value && g.tasks.some(t => t.id === focusTaskId.value)
}

function groupOf(t) {
  if (!t) return null
  return groups.value.find(g => g.key === groupKeyOf(t)) || null
}

const selected = computed(() => tasks.value.find(t => t.id === selectedId.value) || null)
// 当前选中任务所属的账号分组（抽屉用它渲染任务标签页与账号级操作）
const selectedGroup = computed(() => {
  const t = selected.value
  return t ? groupOf(t) : null
})
const selectedLabel = computed(() => {
  const g = selectedGroup.value
  return g && g.label && g.label !== g.siteName ? g.label : ''
})
const selectedCategory = computed(() => {
  const t = selected.value
  if (!t) return ''
  return (specIndex.value[t.siteId] || {}).categoryText || CAT_LABEL[t.category] || ''
})

// ---------- 顶栏 ----------
const failedCount = computed(() => tasks.value.filter(t => t.enabled && t.lastStatus === 'failed').length)
const tbToken = {}

watchEffect(() => {
  const sub = loading.value
    ? ''
    : `<b>${counts.value.all}</b> 条任务 · <b class="bad">${counts.value.bad}</b> 条待处理`
  tb.set({ sub, buttons: [] }, tbToken)
})

// ---------- 抽屉与定位 ----------
function closeDrawer() {
  drawerOpen.value = false
}

// 点一条任务行：展开它所属的账号，并把这一条设为选中的 TAB（不弹抽屉）
function selectTask(t) {
  if (!t) return
  if (focusTaskId.value && focusTaskId.value !== t.id) clearFocus()
  selectedId.value = t.id
  expandedKey.value = groupKeyOf(t)
}

// 双击任务行 / 键盘 Enter：仍然可以滑出右侧详情抽屉（编辑入口仍走抽屉里的按钮）
function openDetail(t) {
  if (!t) return
  selectedId.value = t.id
  drawerOpen.value = true
}

// 抽屉里的任务标签页：只切抽屉里的任务，不牵动行内展开状态
function selectInDrawer(t) {
  if (!t) return
  selectedId.value = t.id
  drawerOpen.value = true
}

// 点整行：优先打开这条账号"最该看"的那条任务（异常优先，其次第一条）
function primaryTaskOf(g) {
  const list = tasksOf(g)
  const bad = list.find(t => bucketOf(t) === 'bad')
  return bad || list[0] || g.tasks[0]
}

// 展开时选的 TAB 必须是"当前筛选下可见"的那条，否则 tab 区会落到第一项之外
function primaryVisibleTaskOf(g) {
  const list = tasksOf(g)
  return list.find(t => bucketOf(t) === 'bad') || list[0] || null
}

// 点账号行：同一行再点一次收起，换一行则切换
function selectGroup(g) {
  if (!g) return
  if (expandedKey.value === g.key) {
    expandedKey.value = null
    return
  }
  expandedKey.value = g.key
  const list = tasksOf(g)
  if (!list.some(t => t.id === selectedId.value)) {
    const p = primaryVisibleTaskOf(g)
    selectedId.value = p ? p.id : null
  }
}

function clearFocus() {
  focusTaskId.value = null
  pinnedKey.value = null
}

async function applyFocus() {
  const id = wantFocus
  if (!id) return
  const t = tasks.value.find(x => x.id === id)
  if (!t) return
  wantFocus = null
  selectedId.value = t.id
  // 新版：首页点「去处理」直接把这一行展开到对应任务的 TAB，不再弹抽屉
  expandedKey.value = groupKeyOf(t)
  // 空 accountKey（指纹算不出来）时，这一行的分组键在回填后会变，高亮钉上去只会指错行。
  // 所以只做"选中 + 滚到眼前 + 置顶保证可见"，不做常驻蓝框高亮。
  const canLocate = !!t.accountKey
  focusTaskId.value = canLocate ? id : null
  // 空 key 时仍钉住：它除了驱动滚动，还驱动「已跳转定位」旗标。
  // 框是状态、旗是事件：框要求"目标在当前视图里可见"，空 key 时未必可见（可能被 tab 桶过滤掉）；
  // 旗挂在账号行上，账号行一定在，所以旗成立。两件事能分开，根子在这里。
  // 回填后 pinnedKey 不再匹配任何组，旗标自然消失 —— 不留残留。
  // 因此"空 key 不画高亮"的准确含义是：不画常驻选中框，旗标保留（即使不回填也不该删旗）。
  pinnedKey.value = groupKeyOf(t)
  await nextTick()
  scrollTo(pinnedKey.value)
  setTimeout(() => scrollTo(pinnedKey.value), 80)
}

function scrollTo(key) {
  const el = rowEls.get(key)
  if (el && el.scrollIntoView) el.scrollIntoView({ block: 'center', behavior: 'smooth' })
}

watch(() => props.navSeq, async () => {
  suppressFilterClear = true
  filter.value = props.initialFilter || (props.focusTask ? 'bad' : 'all')
  catFilter.value = 'all'
  keyword.value = ''
  selKeys.value = []
  menu.value = null
  if (props.focusTask) {
    wantFocus = props.focusTask
    await applyFocus()
  } else {
    wantFocus = null
    clearFocus()
    drawerOpen.value = false
    expandedKey.value = null
  }
  await nextTick()
  suppressFilterClear = false
}, { immediate: true })

watch([filter, catFilter, keyword], () => {
  if (suppressFilterClear) return
  clearFocus()
})

// 抽屉换了一条任务：上一条的输出不能留在这一条下面
watch(selectedId, (id) => {
  if (con.value && con.value.taskId !== id) clearCon()
})

// 筛选/搜索/排序/删除让这个账号从列表里消失时，行都没了，展开状态跟着收起
watch(() => shownGroups.value.map(g => g.key).join('|'), () => {
  if (expandedKey.value && !shownGroups.value.some(g => g.key === expandedKey.value)) expandedKey.value = null
})

function setFilter(k) {
  if (filter.value === k) return
  filter.value = k
  selKeys.value = []
}

// ---------- 选择与批量（按账号） ----------
function toggleSel(g) {
  const i = selKeys.value.indexOf(g.key)
  if (i >= 0) selKeys.value.splice(i, 1)
  else selKeys.value.push(g.key)
}

// 按条件全选：选的是账号 key，不是任务 id
function selectAllFiltered() {
  selKeys.value = filteredGroups.value.map(g => g.key)
}

function selectAllNeed() {
  selKeys.value = needGroups.value.map(g => g.key)
}

function selTasks() {
  return tasks.value.filter(t => selKeys.value.includes(groupKeyOf(t)))
}

async function batchEnable(next) {
  const list = selTasks()
  if (!list.length) return
  let n = 0
  for (const t of list) {
    try { await api.patchTask(t.id, { enabled: next }); n++ } catch (e) { /* 单条失败不阻断 */ }
  }
  toast(next ? `已启用 ${n} 条` : `已停用 ${n} 条`)
  selKeys.value = []
  clearFocus()
  await load()
}

async function batchRemove() {
  const list = selTasks()
  if (!list.length) return
  const ok = await askConfirm({
    title: `删除选中的 ${selKeys.value.length} 个账号？`,
    message: `会一起删掉 ${list.length} 条任务：${list.map(specName).join('、')}`,
    detail: '已保存的凭据会一并删除，不可恢复。只想停掉的话用批量「停用」。',
    okText: '删除',
    danger: true
  })
  if (!ok) return
  let n = 0
  for (const t of list) {
    try { await api.deleteTask(t.id); n++ } catch (e) { /* 单条失败不阻断 */ }
  }
  toast(`已删除 ${n} 条任务`)
  selKeys.value = []
  if (list.some(t => t.id === selectedId.value)) { selectedId.value = null; drawerOpen.value = false }
  clearFocus()
  await load()
}

// ---------- 行操作 ----------
async function runGroup(g) {
  const list = g.tasks.filter(t => t.enabled && !t.ruleMissing)
  if (!list.length) {
    toast(g.tasks.some(t => t.enabled) ? '规则已下架，这条任务执行不了' : '这个账号的任务都停用了，先打开开关')
    return
  }
  busy[g.key] = true
  try {
    for (const t of list) await api.runNow(t.id)
    toast(list.length > 1 ? `已提交 ${list.length} 个任务，去「实时日志」看进度` : '已提交，去「实时日志」看进度')
    clearFocus()
    setTimeout(load, 2000)
    setTimeout(load, 6000)
  } catch (e) {
    toast(e.message)
  } finally {
    setTimeout(() => { busy[g.key] = false }, 1500)
  }
}

// 只跑这一条：先把这一行展开并切到这条任务的 TAB，控制台就显示在行内面板里，
// 否则用户看不到输出（双击行也会打开右侧抽屉，那条路径由抽屉自己渲染控制台）
function runOne(t) {
  selectTask(t)
  runTask(t)
}

function sleep(ms) { return new Promise(r => setTimeout(r, ms)) }

function hhmmss(sec) {
  const d = new Date((sec || Math.floor(Date.now() / 1000)) * 1000)
  const p = (n) => String(n).padStart(2, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

function pushCon(tone, text) {
  if (!con.value) return
  con.value.lines.push({ tone, text })
  nextTick(() => {
    const el = conEl.value
    if (el) el.scrollTop = el.scrollHeight
  })
}

function clearCon() {
  liveToken++          // 让还在跑的轮询自己退出
  con.value = null
}

function expandCon() {
  if (con.value) con.value.collapsed = false
}

function finishCon(ok, text) {
  if (!con.value) return
  con.value.running = false
  con.value.lines.push({ tone: ok ? 'ok' : 'bad', text })
  con.value.summary = `${hhmmss(Math.floor(Date.now() / 1000))} · ${ok ? '成功' : '失败'}`
  nextTick(() => {
    const el = conEl.value
    if (el) el.scrollTop = el.scrollHeight
  })
  setTimeout(() => { if (con.value) con.value.collapsed = true }, 1500)
}

// 一次执行 = 立刻插面板 + POST run + 每 300ms 问 /api/live 的 step
// 结束条件：POST 已返回且 live 里没有这个 taskId；或超过 120s。
async function runWithConsole(t) {
  const token = ++liveToken
  const startedAt = Math.floor(Date.now() / 1000)
  con.value = {
    taskId: t.id,
    startedAt,
    lines: [{ tone: 'start', text: `▸ 开始执行  ${hhmmss(startedAt)}` }],
    running: true,
    collapsed: false,
    summary: ''
  }
  await nextTick()
  const el0 = conEl.value
  if (el0) el0.scrollTop = el0.scrollHeight

  let postDone = false
  let postErr = null
  const post = api.runNow(t.id)
    .catch(e => { postErr = e })
    .then(() => { postDone = true })

  let lastStep = ''
  const t0 = Date.now()
  while (token === liveToken) {
    await sleep(300)
    if (token !== liveToken) return
    let item = null
    try {
      const d = await api.live()
      item = (d.running || []).find(r => r.taskId === t.id) || null
    } catch (e) { /* live 接口抖动不该打断面板 */ }
    // 后端还没上 step 字段时这里一直是空：面板照常走，只是少几行"正在执行"
    if (item && item.step && item.step !== lastStep) {
      lastStep = item.step
      pushCon('step', `· 正在执行：${item.step}`)
    }
    if (postDone && !item) break
    if (Date.now() - t0 > 120000) {
      finishCon(false, '✗ 超时未结束，稍后到「实时日志」看结果')
      return
    }
  }
  await post
  if (token !== liveToken) return

  if (postErr) { finishCon(false, '✗ ' + (postErr.message || '执行请求失败')); return }

  // 最终结果以 detail 的最近一次执行为准（rewards 也在这）
  let status = ''
  let message = ''
  let reward = ''
  try {
    const d = await api.taskDetail(t.id)
    const r = d && d.latestRun
    if (r) { status = r.status || ''; message = r.message || ''; reward = r.reward || '' }
  } catch (e) { /* 拿不到就按"已结束但无结果"处理 */ }

  if (status === 'success') {
    finishCon(true, '✓ 执行成功' + (reward ? ` · 获得 ${reward}` : ''))
  } else if (status === 'already') {
    finishCon(true, '✓ 今日已完成' + (reward ? ` · 获得 ${reward}` : ''))
  } else if (!status) {
    finishCon(false, '✗ 已结束，但没拿到执行结果，去「实时日志」看')
  } else {
    const label = (STATUS[status] || statusOf(status)).text
    finishCon(false, `✗ ${label}${message ? '：' + message : ''}`)
  }
}

async function runTask(t) {
  if (busy[t.id]) return
  busy[t.id] = true
  clearFocus()
  try {
    await runWithConsole(t)
  } finally {
    busy[t.id] = false
    setTimeout(load, 2000)
    setTimeout(load, 6000)
  }
}

async function toggleGroup(g) {
  // 「开」= 还有启用中的任务。不能只看 g.enabled 缓存字段：
  // 单条任务被停用后，账号开关必须是关的，否则界面在骗人。
  const anyOn = g.tasks.some(t => t.enabled)
  const next = !anyOn
  busy[g.key] = true
  try {
    for (const t of g.tasks) {
      if (t.enabled !== next) await api.patchTask(t.id, { enabled: next })
    }
    g.tasks.forEach(t => { t.enabled = next })
    g.enabled = next
    clearFocus()
    toast(next ? '已启用' : '已停用')
  } catch (e) {
    toast(e.message)
  } finally {
    busy[g.key] = false
  }
}

// 单条任务启停。账号级是 toggleGroup，这里只动这一条。
// 之前 @toggle 绑的是不存在的 toggleTask()，所以按钮点下去毫无反应（控制台报错）。
async function toggleTask(t) {
  if (!t) return
  const next = !t.enabled
  busy[t.id] = true
  try {
    await api.patchTask(t.id, { enabled: next })
    t.enabled = next
    const g = groupOf(t)
    if (g) syncGroupEnabled(g)
    clearFocus()
    toast(next ? '已启用这条任务' : '已停用这条任务')
    load()
  } catch (e) {
    toast(e.message)
  } finally {
    busy[t.id] = false
  }
}

// 账号的开关状态 = 这个账号下还有没有启用中的任务。
// 一条任务被单独停用后，账号开关要跟着关掉，否则界面在骗人。
function syncGroupEnabled(g) {
  if (!g) return
  g.enabled = g.tasks.some(t => t.enabled)
}

async function removeTask(t) {
  const ok = await askConfirm({
    title: `删除「${specName(t)}」这条任务？`,
    message: `站点：${t.siteName || t.siteId}`,
    detail: '这条任务的历史执行记录会一起清掉。',
    okText: '删除',
    danger: true
  })
  if (!ok) return
  busy[t.id] = true
  try {
    await api.deleteTask(t.id)
    if (selectedId.value === t.id) { selectedId.value = null; drawerOpen.value = false }
    clearFocus()
    toast('已删除')
    await load()
  } catch (e) {
    toast('删除失败：' + e.message)
  } finally {
    busy[t.id] = false
  }
}

async function removeGroup(g) {
  const names = g.tasks.map(specName)
  const ok = await askConfirm({
    title: `删除「${g.siteName}」这个账号？`,
    message: `会一起删掉 ${g.tasks.length} 条任务：${names.join('、')}`,
    detail: '已保存的凭据会一并删除，不可恢复。只想停掉的话用右边的开关。',
    okText: '删除账号',
    danger: true
  })
  if (!ok) return
  busy[g.key] = true
  let n = 0
  for (const t of g.tasks) {
    try { await api.deleteTask(t.id); n++ } catch (e) { /* 单条失败不阻断 */ }
  }
  busy[g.key] = false
  toast(`已删除 ${n} 条任务`)
  if (g.tasks.some(t => t.id === selectedId.value)) { selectedId.value = null; drawerOpen.value = false }
  clearFocus()
  await load()
}

async function cleanupMissing(g) {
  const ids = g.tasks.filter(t => t.ruleMissing).map(t => t.id)
  if (!ids.length) return
  const ok = await askConfirm({
    title: `清理 ${ids.length} 条已下架的任务？`,
    message: '这些任务的站点规则已经从规则库里移除，留着也不会执行。',
    detail: '删除后不可恢复；规则以后恢复的话需要重新添加。',
    okText: '清理',
    danger: true
  })
  if (!ok) return
  let n = 0
  for (const id of ids) {
    try { await api.deleteTask(id); n++ } catch (e) { /* 忽略 */ }
  }
  toast(`已清理 ${n} 条`)
  clearFocus()
  await load()
}

async function retryFailed() {
  try {
    const res = await fetch('/api/tasks/retry-failed', { method: 'POST' }).then(r => r.json())
    if (res.error) { toast(res.error); return }
    toast(`已提交 ${res.count} 个任务重试`)
    setTimeout(load, 2000)
  } catch (e) { toast('重试失败') }
}

// 行内「编辑」按钮：编辑这个账号的代表任务（凭据与时段）
// 抽屉里的「删除」：只删当前这条任务；这个账号下只有它一条时，等价于删账号。
// 抽屉是针对单条任务的，「删除」却把整个账号端掉会很意外。
function removeFromDrawer() {
  const t = selected.value
  if (!t) return
  const g = groupOf(t)
  if (g && g.tasks.length <= 1) removeGroup(g)
  else removeTask(t)
}

function editGroup(g) {
  const t = g && primaryTaskOf(g)
  if (t) openEdit(t)
}

function openEdit(t) {
  if (!t) return
  editing.value = t
  editingTasks.value = tasks.value.filter(x => groupKeyOf(x) === groupKeyOf(t))
  menu.value = null
}

function onEditSaved() {
  clearFocus()
  editing.value = null
  load()
}

function onAccountSaved() {
  clearFocus()
  addingSiteId.value = ''
  load()
}

// ---------- 「更多」菜单（账号级 + 该账号的代表任务） ----------
function openMenu(g, e) {
  if (!g) return
  const r = e && e.currentTarget ? e.currentTarget.getBoundingClientRect() : null
  menu.value = {
    group: g,
    task: primaryTaskOf(g),
    x: r ? Math.max(8, Math.min(window.innerWidth - 200, r.right - 184)) : 80,
    y: r ? Math.min(window.innerHeight - 210, r.bottom + 4) : 90
  }
}
function closeMenu() { menu.value = null }

function menuRun() { const g = menu.value && menu.value.group; menu.value = null; if (g) runGroup(g) }
function menuEdit() { const t = menu.value && menu.value.task; if (t) openEdit(t) }
function menuRemoveTask() { const t = menu.value && menu.value.task; menu.value = null; if (t) removeTask(t) }
function menuRemoveGroup() { const g = menu.value && menu.value.group; menu.value = null; if (g) removeGroup(g) }
function menuCleanup() { const g = menu.value && menu.value.group; menu.value = null; if (g) cleanupMissing(g) }

// ---------- 展示辅助 ----------
function toneOf(kind) {
  return typeReady.value ? typeTone(kind) : 'slate'
}

function statusOfTask(t) {
  if (t.ruleMissing) return { text: '规则已下架', tone: 'gray', title: '规则已下架' }
  if (!t.enabled) {
    if ((t.failDays || 0) >= 3) {
      return { text: '已自动暂停', tone: 'bad', title: `连续 ${t.failDays} 天失败，系统自动停用了这条任务` }
    }
    return { text: '已停用', tone: 'gray', title: '这条任务被单独停用了' }
  }
  if (!t.lastStatus) return { text: '未执行', tone: 'gray', title: '未执行' }
  const s = STATUS[t.lastStatus] || statusOf(t.lastStatus)
  return { text: s.text, tone: s.tone === 'muted' ? 'gray' : s.tone, title: s.title || s.text }
}

// 奖励是"这次动作的产出"：只有本次成功/今日已完成才配展示。
// 失败行挂一个历史奖励，会被读成"失败了还赚了 21 币"——语义矛盾比少显示更糟。
// （顺带：失败行本来就在跟摘要抢宽度，不渲染胶囊等于给摘要让出 96px。）
function showReward(t) {
  return !!t.lastReward && (t.lastStatus === 'success' || t.lastStatus === 'already')
}

// 结果条左侧 2px 色条与整行 3px 色条都用状态色
function toneOfTask(t) {
  if (t.ruleMissing) return 'idle'
  if (!t.enabled) return 'idle'
  const s = statusOfTask(t)
  if (s.tone === 'bad') return 'bad'
  if (s.tone === 'warn') return 'warn'
  if (!t.lastStatus) return 'idle'
  return 'ok'
}

function rowTone(g) {
  if (g.tasks.some(t => toneOfTask(t) === 'bad')) return 'bad'
  if (g.tasks.some(t => toneOfTask(t) === 'warn')) return 'warn'
  if (!g.enabled) return 'idle'
  return 'ok'
}

// 摘要只做两件事：有 primary 用 primary，否则原样用 lastMessage。不解释、不归因。
function summaryOf(t) {
  if (t.primary) return `${t.primary.label} ${t.primary.text}${t.primary.unit || ''}`
  return t.lastMessage || ''
}

function clockOf(ts) {
  if (!ts) return ''
  const d = new Date(ts * 1000)
  const p = (n) => String(n).padStart(2, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}`
}

function onEmptyGo() { emit('go', 'sites') }
</script>

<template>
  <div class="tasks-page">
    <!-- 筛选条：状态互斥 → 下划线 tab；分类 → 下拉 -->
    <div class="tw-top">
      <div class="filterbar">
        <div class="ftabs">
          <div v-for="f in filters" :key="f.key" class="ftab"
               :class="{ on: filter === f.key }" @click="setFilter(f.key)">
            {{ f.label }}<sup>{{ f.count }}</sup>
          </div>
        </div>
        <div class="filterbar-right">
          <button v-if="filter === 'bad' && failedCount" class="btn sm ghost" style="white-space:nowrap"
                  :title="`把这 ${failedCount} 条「执行失败」的任务立刻重跑一次（凭据失效、需人工的不在里面）`"
                  @click="retryFailed">
            重试这 {{ failedCount }} 条失败
          </button>
          <div class="fsearch">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2">
              <circle cx="11" cy="11" r="7" /><path d="M20 20l-3.5-3.5" />
            </svg>
            <input v-model="keyword" placeholder="搜索站点、账号或任务" />
          </div>
          <select class="fselect" v-model="catFilter">
            <option value="all">全部分类</option>
            <option v-for="c in catOptions" :key="c.key" :value="c.key">{{ c.label }} {{ c.count }}</option>
          </select>
        </div>
      </div>
      <div class="hline"></div>
    </div>

    <div class="tw-body">
      <div v-if="loading" class="empty" style="padding:32px">加载中…</div>
      <div v-else-if="!tasks.length" class="empty" style="padding:32px">
        <div class="big">还没有任务</div>
        <div class="small">去「任务大厅」挑一个站点，填上账号凭据就能开始</div>
        <div style="margin-top:12px"><button class="btn primary" @click="onEmptyGo">去任务大厅</button></div>
      </div>
      <div v-else-if="!shownGroups.length" class="empty" style="padding:32px">
        <div class="big">这个筛选下没有任务</div>
        <div class="small">换个状态或分类看看</div>
      </div>

      <template v-else>
        <div class="tw-thead">
          <div>站点 · 账号</div>
          <div>任务与结果</div>
          <div>下次执行</div>
          <div class="ta-r">操作</div>
        </div>

        <!-- 需要处理 -->
        <template v-if="needGroups.length">
          <div class="tw-sec need">
            <b>需要处理</b><span class="n">{{ needGroups.length }}</span><i class="bar"></i>
          </div>
          <template v-for="g in needGroups" :key="g.key">
          <div :ref="(el) => setRowEl(g.key, el)"
               class="tw-grow" :class="['t-' + rowTone(g), { off: !g.enabled, sel: selKeys.includes(g.key), 'hit-row': isFocusRow(g), open: expandedKey === g.key }]"
               @click="selectGroup(g)">
            <label class="tw-pick" @click.stop>
              <input type="checkbox" :checked="selKeys.includes(g.key)" @change="toggleSel(g)" />
            </label>
            <div class="tw-c-site">
              <SiteAvatar :id="g.siteId" :name="g.siteName" :category="g.category" :size="26" />
              <div class="site-body">
                <div class="site-line">
                  <span class="site-name" :title="g.title">{{ g.siteName }}</span>
                  <template v-if="g.label">
                    <span class="acct-sep">|</span>
                    <span class="acct-name" :title="g.title">{{ g.label }}</span>
                  </template>
                  <span v-if="!g.enabled" class="tw-flag off">停用</span>
                  <span v-if="g.ruleMissing" class="tw-flag miss">规则下架</span>
                  <span v-if="pinnedKey === g.key && !filteredKeys.has(g.key)" class="tw-flag pin">已跳转定位</span>
                </div>
                <div class="site-meta">{{ g.categoryText }} · {{ g.tasks.length }} 个任务</div>
              </div>
            </div>

            <div class="tw-c-res">
              <div v-for="t in tasksOf(g)" :key="t.id" class="tw-r"
                   :class="['t-' + toneOfTask(t), { cur: selectedId === t.id, hit: focusTaskId === t.id }]"
                   @click.stop="selectTask(t)" @dblclick.stop="openDetail(t)">
                <span v-if="specName(t) && specName(t) !== t.siteName" class="tw-tt" :class="'tt-' + toneOf(t.taskKind)" :title="specName(t)">{{ specName(t) }}</span>
                <span class="tw-out" :title="summaryOf(t)">{{ summaryOf(t) || '—' }}</span>
                <span v-if="showReward(t)" class="rw-chip" :title="t.lastReward">+ {{ t.lastReward }}</span>
                <span class="tw-st" :class="statusOfTask(t).tone" :title="statusOfTask(t).title">
                  <i class="dot"></i>{{ statusOfTask(t).text }}
                </span>
                <button class="tw-mini-run" :class="{ on: !!busy[t.id] }"
                        :disabled="busy[t.id] || !t.enabled || t.ruleMissing"
                        :title="`只执行「${specName(t)}」`"
                        @click.stop="runOne(t)">
                  <span v-if="busy[t.id]" class="spin-sm"></span>
                  <svg v-else width="11" height="11" viewBox="0 0 24 24" fill="currentColor"><path d="M8 5v14l11-7z" /></svg>
                </button>
                <span class="tw-cum" :title="`累计成功 ${t.okCount || 0} 次，失败 ${t.badCount || 0} 次`">
                  <b class="o">{{ t.okCount || 0 }}</b>/<b class="f">{{ t.badCount || 0 }}</b>
                </span>
              </div>
            </div>

            <div class="tw-c-next" :class="{ faint: !g.nextAt }">
              <template v-if="g.nextAt">
                {{ fmtRelative(g.nextAt) }}<div class="at">{{ clockOf(g.nextAt) }}</div>
              </template>
              <template v-else>—</template>
            </div>

            <div class="tw-c-act" @click.stop>
              <div class="tw-sw" :class="{ on: g.enabled, part: g.enabled && g.tasks.some(t => !t.enabled) }"
                   :title="g.enabled ? `停用这个账号下的 ${g.tasks.length} 条任务` : `启用这个账号下的 ${g.tasks.length} 条任务`"
                   @click="toggleGroup(g)"></div>
              <button class="icb run" :title="g.tasks.length > 1 ? `执行（${g.tasks.filter(t => t.enabled).length} 个任务）` : '执行'"
                      :disabled="busy[g.key] || !g.enabled" @click="runGroup(g)">
                <svg v-if="!busy[g.key]" width="15" height="15" viewBox="0 0 24 24" fill="currentColor"><path d="M8 5v14l11-7z" /></svg>
                <span v-else class="spin-sm"></span>
              </button>
              <button class="icb" title="编辑（凭据与时段）" @click="editGroup(g)">
                <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
                  <path d="M12 20h9" /><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z" />
                </svg>
              </button>
              <button class="icb del" title="删除这个账号及其任务" @click="removeGroup(g)">
                <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
                  <path d="M4 7h16" /><path d="M9 7V5a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2" />
                  <path d="M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12" /><path d="M10 11v6M14 11v6" />
                </svg>
              </button>
            </div>
          </div>

          <!-- 行内展开：TAB 数 = 这个账号的任务数，内容复用 TaskDetailPanel -->
          <TaskInlinePanel v-if="expandedKey === g.key"
                           :tasks="tasksOf(g)" :active-id="selectedId" :category-text="g.categoryText"
                           :busy="busy" :con="drawerOpen ? null : con"
                           @select="selectTask" @run="runTask" @toggle="toggleTask" @edit="openEdit"
                           @remove="removeTask" @toast="toast" @close="expandedKey = null" />
          </template>
        </template>

        <!-- 正常 / 已停用 -->
        <template v-for="sec in groupSections" :key="sec.key">
          <div class="tw-sec" :class="sec.cls">
            <b>{{ sec.title }}</b><span class="n">{{ sec.items.length }}</span><i class="bar"></i>
          </div>
          <template v-for="g in sec.items" :key="g.key">
          <div :ref="(el) => setRowEl(g.key, el)"
               class="tw-grow" :class="['t-' + rowTone(g), { off: !g.enabled, sel: selKeys.includes(g.key), 'hit-row': isFocusRow(g), open: expandedKey === g.key }]"
               @click="selectGroup(g)">
            <label class="tw-pick" @click.stop>
              <input type="checkbox" :checked="selKeys.includes(g.key)" @change="toggleSel(g)" />
            </label>
            <div class="tw-c-site">
              <SiteAvatar :id="g.siteId" :name="g.siteName" :category="g.category" :size="26" />
              <div class="site-body">
                <div class="site-line">
                  <span class="site-name" :title="g.title">{{ g.siteName }}</span>
                  <template v-if="g.label">
                    <span class="acct-sep">|</span>
                    <span class="acct-name" :title="g.title">{{ g.label }}</span>
                  </template>
                  <span v-if="!g.enabled" class="tw-flag off">停用</span>
                  <span v-if="g.ruleMissing" class="tw-flag miss">规则下架</span>
                  <span v-if="pinnedKey === g.key && !filteredKeys.has(g.key)" class="tw-flag pin">已跳转定位</span>
                </div>
                <div class="site-meta">{{ g.categoryText }} · {{ g.tasks.length }} 个任务</div>
              </div>
            </div>

            <div class="tw-c-res">
              <div v-for="t in tasksOf(g)" :key="t.id" class="tw-r"
                   :class="['t-' + toneOfTask(t), { cur: selectedId === t.id, hit: focusTaskId === t.id }]"
                   @click.stop="selectTask(t)" @dblclick.stop="openDetail(t)">
                <span v-if="specName(t) && specName(t) !== t.siteName" class="tw-tt" :class="'tt-' + toneOf(t.taskKind)" :title="specName(t)">{{ specName(t) }}</span>
                <span class="tw-out" :title="summaryOf(t)">{{ summaryOf(t) || '—' }}</span>
                <span v-if="showReward(t)" class="rw-chip" :title="t.lastReward">+ {{ t.lastReward }}</span>
                <span class="tw-st" :class="statusOfTask(t).tone" :title="statusOfTask(t).title">
                  <i class="dot"></i>{{ statusOfTask(t).text }}
                </span>
                <button class="tw-mini-run" :class="{ on: !!busy[t.id] }"
                        :disabled="busy[t.id] || !t.enabled || t.ruleMissing"
                        :title="`只执行「${specName(t)}」`"
                        @click.stop="runOne(t)">
                  <span v-if="busy[t.id]" class="spin-sm"></span>
                  <svg v-else width="11" height="11" viewBox="0 0 24 24" fill="currentColor"><path d="M8 5v14l11-7z" /></svg>
                </button>
                <span class="tw-cum" :title="`累计成功 ${t.okCount || 0} 次，失败 ${t.badCount || 0} 次`">
                  <b class="o">{{ t.okCount || 0 }}</b>/<b class="f">{{ t.badCount || 0 }}</b>
                </span>
              </div>
            </div>

            <div class="tw-c-next" :class="{ faint: !g.nextAt }">
              <template v-if="g.nextAt">
                {{ fmtRelative(g.nextAt) }}<div class="at">{{ clockOf(g.nextAt) }}</div>
              </template>
              <template v-else>—</template>
            </div>

            <div class="tw-c-act" @click.stop>
              <div class="tw-sw" :class="{ on: g.enabled, part: g.enabled && g.tasks.some(t => !t.enabled) }"
                   :title="g.enabled ? `停用这个账号下的 ${g.tasks.length} 条任务` : `启用这个账号下的 ${g.tasks.length} 条任务`"
                   @click="toggleGroup(g)"></div>
              <button class="icb run" :title="g.tasks.length > 1 ? `执行（${g.tasks.filter(t => t.enabled).length} 个任务）` : '执行'"
                      :disabled="busy[g.key] || !g.enabled" @click="runGroup(g)">
                <svg v-if="!busy[g.key]" width="15" height="15" viewBox="0 0 24 24" fill="currentColor"><path d="M8 5v14l11-7z" /></svg>
                <span v-else class="spin-sm"></span>
              </button>
              <button class="icb" title="编辑（凭据与时段）" @click="editGroup(g)">
                <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
                  <path d="M12 20h9" /><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z" />
                </svg>
              </button>
              <button class="icb del" title="删除这个账号及其任务" @click="removeGroup(g)">
                <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
                  <path d="M4 7h16" /><path d="M9 7V5a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2" />
                  <path d="M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12" /><path d="M10 11v6M14 11v6" />
                </svg>
              </button>
            </div>
          </div>

          <!-- 行内展开：TAB 数 = 这个账号的任务数，内容复用 TaskDetailPanel -->
          <TaskInlinePanel v-if="expandedKey === g.key"
                           :tasks="tasksOf(g)" :active-id="selectedId" :category-text="g.categoryText"
                           :busy="busy" :con="drawerOpen ? null : con"
                           @select="selectTask" @run="runTask" @toggle="toggleTask" @edit="openEdit"
                           @remove="removeTask" @toast="toast" @close="expandedKey = null" />
          </template>
        </template>

        <!-- 列表底部：极淡的总数提示。滚动条不明显时，这一行也在告诉用户
             "一共才这么多 / 下面还有"，避免误以为没显示全。 -->
        <div class="tw-foot">
          <span>共 {{ groups.length }} 个账号 · {{ tasks.length }} 个任务</span>
        </div>
      </template>
    </div>

    <!-- 批量条 -->
    <!-- 批量条：常显（否则一个都没选时点不到"全选"）；没选时只留两个全选入口 -->
    <div v-if="shownGroups.length" class="tw-selbar" :class="{ empty: !selKeys.length }">
      <span>已选 <span class="n">{{ selKeys.length }}</span> 个账号</span>
      <button class="btn sm ghost" @click="selectAllFiltered">全选筛选结果</button>
      <button class="btn sm ghost" @click="selectAllNeed">全选异常</button>
      <template v-if="selKeys.length">
        <button class="btn sm ghost" @click="batchEnable(true)">启用</button>
        <button class="btn sm ghost" @click="batchEnable(false)">停用</button>
        <button class="btn sm ghost del-text" @click="batchRemove">删除</button>
        <button class="btn sm ghost" style="margin-left:auto" @click="selKeys = []">取消</button>
      </template>
    </div>

    <!-- 右侧详情抽屉：保留给「双击任务行 / Enter」；日常看记录在行内 TAB 里 -->
    <div v-if="drawerOpen && selected" class="tw-scrim" @click.self="closeDrawer"></div>
    <aside v-if="drawerOpen && selected" class="tw-drawer" role="dialog" aria-modal="true">
      <!-- 抽屉头：站点 · 账号 + 账号级操作。任务级的操作在下面标签页里 -->
      <div class="dw-head">
        <SiteAvatar :id="selected.siteId" :name="selected.siteName" :category="selected.category" :size="30" />
        <div class="dw-htxt">
          <div class="dw-title">
            <span class="dw-name" :title="selected.siteName">{{ selected.siteName }}</span>
            <span v-if="selectedLabel" class="dw-acct">{{ selectedLabel }}</span>
            <span v-if="selectedGroup && !selectedGroup.tasks.some(t => t.enabled)" class="tw-flag off">已全部停用</span>
          </div>
          <div class="dw-sub">
            {{ selectedCategory }}
            <template v-if="selectedGroup"> · {{ selectedGroup.tasks.length }} 个任务</template>
          </div>
        </div>
        <div class="dw-acts">
          <div v-if="selectedGroup" class="tw-sw"
               :class="{ on: selectedGroup.tasks.some(t => t.enabled), part: selectedGroup.tasks.some(t => t.enabled) && selectedGroup.tasks.some(t => !t.enabled) }"
               :title="selectedGroup.tasks.some(t => t.enabled) ? '停用整个账号' : '启用整个账号'"
               @click="toggleGroup(selectedGroup)"></div>
          <button v-if="selectedGroup" class="dw-icb edit" title="编辑这个账号（凭据、任务、时段）"
                  @click="editGroup(selectedGroup)">
            <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
              <path d="M12 20h9" /><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z" />
            </svg>
          </button>
          <button v-if="selectedGroup && selectedGroup.tasks.length > 1" class="dw-icb del" title="删除整个账号及其任务"
                  @click="removeGroup(selectedGroup)">
            <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
              <path d="M4 7h16" /><path d="M9 7V5a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2" />
              <path d="M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12" /><path d="M10 11v6M14 11v6" />
            </svg>
          </button>
          <button class="dw-close" title="关闭（Esc）" @click="closeDrawer">关闭</button>
        </div>
      </div>

      <!-- 任务标签页：一个账号挂几条任务就有几个标签 -->
      <div v-if="selectedGroup && tasksOf(selectedGroup).length > 1" class="dw-tabs">
        <button v-for="t in tasksOf(selectedGroup)" :key="t.id"
                class="dw-tab" :class="['t-' + toneOfTask(t), { on: t.id === selected.id }]"
                :title="summaryOf(t) || specName(t)"
                @click.stop="selectInDrawer(t)">
          <i class="dot"></i>
          <span class="dw-tab-txt">{{ specName(t) && specName(t) !== selected.siteName ? specName(t) : '任务' }}</span>
          <span v-if="showReward(t)" class="dw-tab-rw">+{{ t.lastReward }}</span>
        </button>
      </div>

      <div class="dw-body">
        <TaskDetailPanel :key="selected.id" :task="selected" :category-text="selectedCategory" headless
                         :running="!!busy[selected.id]"
                         @toast="toast" @run="runTask(selected)" @refill="openEdit(selected)"
                         @edit="openEdit(selected)" @remove="removeFromDrawer" @toggle="toggleTask(selected)">
          <template #console>
            <div v-if="con && con.taskId === selected.id">
              <!-- 收起态：一行灰字，点一下把刚才那段输出重新展开 -->
              <div v-if="con.collapsed" class="tw-con-mini" @click="expandCon">
                上次执行 {{ con.summary }}
              </div>
              <div v-else ref="conEl" class="tw-con">
                <div v-for="(l, i) in con.lines" :key="i" class="tw-con-line" :class="l.tone">{{ l.text }}</div>
              </div>
            </div>
          </template>
        </TaskDetailPanel>
      </div>
    </aside>

    <!-- 行内「更多」 -->
    <div v-if="menu" class="tw-menu" :style="{ left: menu.x + 'px', top: menu.y + 'px' }" @click.stop>
      <button @click="menuRun">立即执行</button>
      <button @click="menuEdit">重新填写凭据 / 编辑时段</button>
      <button v-if="menu.group && menu.group.ruleMissing" @click="menuCleanup">清理已下架的任务</button>
      <div class="sep"></div>
      <button v-if="menu.group && menu.group.tasks.length > 1" class="danger" @click="menuRemoveTask">
        删除「{{ specName(menu.task) }}」这条任务
      </button>
      <button class="danger" @click="menuRemoveGroup">
        {{ menu.group && menu.group.tasks.length > 1 ? '删除这个账号及其任务' : '删除这条任务/账号' }}
      </button>
    </div>

    <EditTaskDrawer v-if="editing" :task="editing" :siblings="editingTasks"
                    @close="editing = null" @saved="onEditSaved" />
    <SiteDrawer v-if="addingSiteId" :prefill-site-id="addingSiteId"
                @close="addingSiteId = ''" @saved="onAccountSaved" />
  </div>
</template>

<style scoped>
/* 只放这一页自己的筛选条；表格/抽屉的类在 styles.css */
.filterbar { display: flex; align-items: center; gap: 16px; }
.ftabs { display: flex; align-items: stretch; gap: 22px; }
.ftab {
  position: relative; padding: 0 0 9px; font-size: 13px;
  color: var(--text-1); cursor: pointer; white-space: nowrap; user-select: none;
}
.ftab sup {
  font-size: 10.5px; color: var(--text-2); margin-left: 3px;
  top: -.5em; position: relative; font-variant-numeric: tabular-nums;
}
.ftab:hover { color: var(--text); }
.ftab.on { color: var(--brand); font-weight: 500; }
.ftab.on sup { color: var(--brand); }
.ftab.on::after {
  content: ""; position: absolute; left: 0; right: 0; bottom: 0;
  height: 2px; background: var(--brand); border-radius: 1px;
}
.filterbar-right { margin-left: auto; display: flex; align-items: center; gap: 8px; }
.fsearch { position: relative; width: 196px; }
.fsearch svg { position: absolute; left: 9px; top: 50%; transform: translateY(-50%); color: var(--text-2); }
.fsearch input {
  width: 100%; height: 32px; padding: 0 10px 0 30px;
  border: 1px solid var(--line-2); border-radius: 6px;
  font-size: 13px; font-family: inherit; color: var(--text); background: #fff; outline: none;
}
.fsearch input::placeholder { color: var(--text-2); }
.fsearch input:focus { border-color: var(--brand); }
.fselect {
  height: 32px; padding: 0 26px 0 10px;
  border: 1px solid var(--line-2); border-radius: 6px;
  background: #fff url("data:image/svg+xml;utf8,<svg xmlns='http://www.w3.org/2000/svg' width='12' height='12' viewBox='0 0 24 24' fill='none' stroke='%238B919A' stroke-width='2.4'><path d='M6 9l6 6 6-6'/></svg>") no-repeat right 8px center;
  font-size: 13px; font-family: inherit; color: var(--text);
  appearance: none; cursor: pointer; width: 140px; outline: none;
}
.fselect:focus { border-color: var(--brand); }
.hline { height: 1px; background: var(--line); margin: 0 0 2px; }

/* 展开着的账号行：底边框交给下面的行内面板，避免两条线叠在一起 */
.tw-grow.open { border-bottom-color: transparent; }
.tw-grow.open:hover { background: rgba(28, 28, 31, .015); }
</style>
