// 规则每日比对 / 确认式更新的前端状态机。
//
// 全站只有这一份弹窗状态（不要再和 Sites.vue 里那批 upd* 死代码混用）：
// App.vue 负责渲染弹窗，Sites.vue / Settings.vue 只负责触发 checkManual()。
//
// 为什么用模块级 reactive 而不是 props 传递：
//   - 弹窗挂在 App 根，任务大厅在路由内，两者隔着好几层；
//   - changed（本次更新过的站点 id）是纯视图态，生命周期 = 当前 SPA 会话，
//     切页面不丢、用户一动筛选就清、整页刷新自然重置。后端不落库（见设计 §5）。
import { computed, reactive } from 'vue'
import { api } from './api'

// 三条 toast 文案按 PRD §3.5 逐字写死，标点用全角，不要「顺手润色」。
const MSG_OK = (added, updated) => `规则已更新（新增 ${added} / 修改 ${updated}）`
const MSG_FAIL = '规则更新失败，请稍后再试'
const MSG_LATEST = (same) => `规则已是最新（${same} 条一致）`

export const rulesState = reactive({
  snapshot: null, // rulesSnapshot，来自后端四个接口中的任意一个
  prompt: false, // 是否弹窗
  busy: false, // 应用中的按钮态
  progress: { done: 0, total: 0 }, // 更新进度（后端逐条下载规则文件时上报）
  changed: [], // 本次已应用的站点 id，用于列表置顶（一次性，不持久化）
  rev: 0, // 每次应用 +1，Sites.vue 监听它重新 load()
  fallbackVersion: '' // bootstrap 失败时的版本兜底（来自 GET /api/settings）
})

// toast 由 App.vue 在 provide('toast', …) 之后注入，避免这里再 createApp 一套。
let toastFn = () => {}

export function setToast(fn) {
  if (typeof fn === 'function') toastFn = fn
}

// 侧栏 / 设置页 / 关于页的版本号统一吃接口，前端一个版本字符串都不许留。
export const appVersion = computed(
  () => rulesState.snapshot?.version || rulesState.fallbackVersion || ''
)
export const pendingOf = computed(() => rulesState.snapshot?.pending || null)

// applySnapshot 把接口返回的快照落到状态里。prompt 只由后端算（含「今天已拒绝」判断）。
function applySnapshot(snap) {
  if (!snap || typeof snap !== 'object') return
  rulesState.snapshot = snap
  rulesState.prompt = !!snap.prompt
}

// bootstrap 打开页面时调：不带 force，命中后端日界守卫就零网络请求。
// 自动路径必须静默：失败不弹窗、不 toast，原因留给设置页的 lastError。
export async function bootstrap() {
  try {
    applySnapshot(await api.rulesDailyCheck(false))
  } catch (e) {
    // 断网 / 服务刚启动时的失败不该打扰用户，但版本号不能因此变空白：
    // 退到 GET /api/settings 拿一次，保证侧栏与设置页仍有值（C1 ① 三处一致）。
    try {
      const st = await api.settings()
      rulesState.fallbackVersion = st?.version || ''
    } catch (e2) {
      // 连本地接口都不通，说明服务真的挂了，保持空白即可。
    }
  }
}

// checkManual 工具栏与设置页的「任务/规则更新」：force 跳过日界守卫，随时可触发。
export async function checkManual() {
  if (rulesState.busy) return null
  rulesState.busy = true
  try {
    const snap = await api.rulesDailyCheck(true)
    applySnapshot(snap)
    // 网络/解析失败后端仍返回 200，只在 lastError 里带原因：手动路径由前端 toast。
    if (snap && snap.lastError) {
      toastFn(MSG_FAIL)
      return snap
    }
    const p = snap?.pending
    const n = (p?.new || 0) + (p?.outdated || 0)
    if (!n) {
      // 无差异时后端不保留 pending（same 不在快照里），退用 ruleCount 作为「一致条数」。
      const same = p ? p.same || 0 : snap?.ruleCount || 0
      toastFn(MSG_LATEST(same))
    } else if (!rulesState.prompt) {
      // 用户**主动**点了「任务/规则更新」，就必须给出反馈。
      // 后端算 prompt 时会看「今天是否点过暂不更新」，手动路径下那个标记不该拦人：
      // 拦下去的结果是「有差异但既没弹窗也没 toast」，看起来就是按钮点了没反应。
      rulesState.prompt = true
    }
    // 有差异时不 toast：弹窗由 rulesState.prompt 自动出现。
    return snap
  } catch (e) {
    toastFn(MSG_FAIL)
    return null
  } finally {
    rulesState.busy = false
  }
}

// applyPending 用户点「立即更新」：落库差异项 → toast → 记录 changed 供列表置顶。
export async function applyPending() {
  if (rulesState.busy) return
  rulesState.busy = true
  rulesState.progress = { done: 0, total: 0 }
  // 更新是同步请求，但后端是逐条下载规则文件的，慢的时候十几秒没反应，
  // 用户会以为卡死。这里在等待期间轮询一次进度，让弹窗能显示「12/40」。
  let timer = 0
  const tick = async () => {
    try {
      const p = await api.rulesApplyProgress()
      if (p && p.total > 0) rulesState.progress = { done: p.done || 0, total: p.total }
    } catch (e) { /* 进度拿不到不影响主流程 */ }
  }
  timer = setInterval(tick, 300)
  tick()
  try {
    const res = await api.rulesApplyPending()
    rulesState.prompt = false
    if (!res || res.noop) return
    rulesState.changed = Array.isArray(res.changed) ? res.changed.slice() : []
    rulesState.rev++
    toastFn(MSG_OK(res.added || 0, res.updated || 0))
  } catch (e) {
    toastFn(MSG_FAIL)
  } finally {
    clearInterval(timer)
    rulesState.busy = false
    rulesState.progress = { done: 0, total: 0 }
  }
}

// dismissPending 用户点「暂不更新」：当天不再问，差异保留到下次打开。
export async function dismissPending() {
  rulesState.prompt = false
  try {
    applySnapshot(await api.rulesDismiss())
  } catch (e) {
    // 后端没写成功也不该把弹窗卡住，本地先关掉。
    rulesState.prompt = false
  }
}

// hasChanged 供 Sites.vue 的排序调用；读 rulesState.changed，
// 因此 groups 这个 computed 会自动依赖它，apply 后无需手动触发刷新。
export function hasChanged(id) {
  if (!id) return false
  return rulesState.changed.indexOf(String(id)) >= 0
}

// clearChanged 用户一动筛选就清：一次性语义（PRD C5 ⑥）。
// 刻意不 bump rev —— 那是「需要重新 load 列表」的信号，清排序不必再打一次接口。
export function clearChanged() {
  if (rulesState.changed.length) rulesState.changed = []
}
