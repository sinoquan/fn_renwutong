<script setup>
import { computed, onMounted, provide, reactive, ref, watch } from 'vue'
import Home from './views/Home.vue'
import Tasks from './views/Tasks.vue'
import Sites from './views/Sites.vue'
import Settings from './views/Settings.vue'
import Live from './views/Live.vue'
import ConfirmDialog from './components/ConfirmDialog.vue'
import Sync from './views/Sync.vue'
import About from './views/About.vue'
import Verify from './views/Verify.vue'
import AiChat from './views/AiChat.vue'
import RulesUpdateModal from './components/RulesUpdateModal.vue'
import { api } from './api'
import { clearTopbar, setTopbar, topbar, TOPBAR_KEY } from './topbar'
import {
  appVersion, applyPending, bootstrap, dismissPending, rulesState, setToast
} from './rulesAuto'

// 手机端（≤768）走底部 Tab；路由/页面逻辑不变，只是外壳换形态
const mq = window.matchMedia('(max-width: 768px)')
const isMobile = ref(mq.matches)
const onMq = (e) => { isMobile.value = e.matches }
if (mq.addEventListener) mq.addEventListener('change', onMq)
else mq.addListener(onMq)
provide('isMobile', isMobile)
const moreOpen = ref(false)

// ai 是流程页（不进桌面侧栏外的隐藏页）：#/ai/<会话id> 支持一级子路径，
// 刷新时地址栏带着会话 id，回到上次的聊天；不带 id 的 #/ai 是首屏引导。
const pages = ['home', 'ai', 'tasks', 'sites', 'verify', 'live', 'sync', 'settings', 'about']
function parseHash() {
  const seg = location.hash.replace(/^#\/?/, '').split('/')
  if (pages.includes(seg[0])) return { page: seg[0], param: seg.slice(1).join('/') }
  return null
}
const initRoute = parseHash()
const current = ref(initRoute ? initRoute.page : 'home')
const routeParam = ref(initRoute ? initRoute.param : '')
watch([current, routeParam], () => {
  // 只有 ai 需要把会话 id 编进 hash，其余页面维持 #/page
  location.hash = '#/' + current.value +
    (current.value === 'ai' && routeParam.value ? '/' + routeParam.value : '')
})
// 双向同步：之前只写了 current → hash，没听 hashchange，
// 结果浏览器后退/前进、以及手动改地址栏都不生效（URL 变了、页面不动）。
window.addEventListener('hashchange', () => {
  const h = parseHash()
  if (!h) return
  if (h.page !== current.value) { current.value = h.page; routeParam.value = h.param }
  else if (h.param !== routeParam.value) routeParam.value = h.param
})
const toasts = ref([])
const pendingTask = ref(null)
const pendingFilter = ref(null)
const navSeq = ref(0)

function onGo(page, taskId, filter) {
  // ai 的第二个参数是会话 id，写进 hash（其余页面沿用 pendingTask/filter）
  if (page === 'ai') routeParam.value = taskId || ''
  else {
    pendingTask.value = taskId || null
    pendingFilter.value = filter || null
  }
  current.value = page
  // 同一页重复跳转（比如连点两次「待处理」）watcher 不会触发，
  // 用一个自增序号把"这是一次新的跳转"表达出来。
  navSeq.value++
}
let seq = 0

// 把 toast 提成具名函数：一来 rulesAuto 需要注入同一份（setToast），
// 二来 provide 之后必须在同一作用域拿到函数本身，不能再内联。
const toast = (msg) => {
  const id = ++seq
  toasts.value.push({ id, msg })
  setTimeout(() => { toasts.value = toasts.value.filter(t => t.id !== id) }, 2400)
}

provide('toast', toast)

// 顶栏右侧按钮与副标题由页面声明：页面 onUnmounted 时自会 clear，
// 这里 provide 一份同一状态的 setter/clear，页面不用直接 import 单例。
provide(TOPBAR_KEY, { set: setTopbar, clear: clearTopbar, state: topbar })

// 打开页面：注入 toast + 向后端问一次「今天比对过没有 / 有没有待应用差异」。
// 命中日界守卫时零网络请求，弹窗由 rulesState.prompt 自动出现。
// 程序自更新：后端每天凌晨随机静默升级；这里只负责把"已就绪的新版本"显示出来。
// 不主动弹窗打扰，用户看到左下角的小标签自己决定什么时候点。
const up = reactive({ hasUpdate: false, latest: '', notes: '', error: '', canApply: false })
const upBusy = ref(false)
const upPct = ref(0)
const upPhase = ref('')

async function checkUpd() {
  try {
    const r = await api.updateCheck()
    up.hasUpdate = !!r.hasUpdate
    up.latest = r.latest || ''
    up.notes = r.notes || ''
    up.canApply = !!r.canApply
    up.error = r.error || ''
  } catch (e) { /* 检查失败不打扰用户 */ }
}

async function doUpgrade() {
  if (upBusy.value) return
  if (!up.canApply) { toast('当前运行方式不支持自升级，请用安装包覆盖'); return }
  upBusy.value = true
  upPct.value = 0
  upPhase.value = 'downloading'
  try {
    await api.updateApply()
  } catch (e) {
    toast(e.message || '升级失败')
    upBusy.value = false
    return
  }
  // 下载可能要几分钟（实测 11MB 在 33KB/s ~ 3.9MB/s 之间抖），
  // 这里只轮询进度，不阻塞界面。
  const t0 = Date.now()
  const poll = async () => {
    let st = null
    try { st = await api.updateStatus() } catch (e) { /* 重启瞬间拿不到，继续等 */ }
    if (st) {
      upPct.value = st.percent || 0
      upPhase.value = st.phase || ''
      if (st.phase === 'failed') {
        toast('升级失败：' + (st.error || '未知原因'))
        upBusy.value = false
        return
      }
      if (st.phase === 'restarting') {
        upPct.value = 100
        // 服务马上会退出，等它回来再刷新
        setTimeout(function waitBack() {
          fetch('./api/overview', { cache: 'no-store' })
            .then(() => location.reload())
            .catch(() => setTimeout(waitBack, 2000))
        }, 3000)
        return
      }
    }
    if (Date.now() - t0 > 35 * 60 * 1000) {
      toast('升级超时，请稍后在设置里重试或手动重启应用')
      upBusy.value = false
      return
    }
    setTimeout(poll, 2000)
  }
  setTimeout(poll, 1500)
}

onMounted(() => {
  setToast(toast)
  bootstrap()
  checkUpd()
})

// 菜单两组：组标题逐字照 PRD §3.1，项顺序 首页→AI 助手→我的任务→任务大厅→实时日志 /
// 关于我们→同步账号→设置（同步账号从原「账号」组挪进「其他」，放「设置」之前；图标/key/文案不动）。
// 图标 SVG 与上一版完全一致（C2 ④ 回归要求，一个字符都不改）。
const groups = [
  {
    title: '任务',
    items: [
      { key: 'home', label: '首页', icon: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M3 10.5 12 3l9 7.5"/><path d="M5.5 9.5V20h13V9.5"/></svg>' },
      { key: 'ai', label: 'AI 助手', icon: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M4 5.5h16v10.5H9.5L5.5 20v-4H4z"/><path d="M8 9.5h8M8 12.5h5"/></svg>' },
      { key: 'tasks', label: '我的任务', icon: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="m8 12 2.5 2.5L16 9"/></svg>' },
      { key: 'sites', label: '任务大厅', icon: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><circle cx="12" cy="12" r="8.5"/><path d="M3.5 12h17M12 3.5c2.5 2.4 2.5 14.1 0 17M12 3.5c-2.5 2.4-2.5 14.1 0 17"/></svg>' },
      { key: 'live', label: '实时日志', icon: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M4 5h16v14H4z"/><path d="m7 10 2.5 2L7 14"/><path d="M12.5 14H17"/></svg>' },
    ]
  },
  {
    title: '其他',
    items: [
      { key: 'about', label: '关于我们', icon: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><circle cx="12" cy="12" r="8.5"/><path d="M12 11v5"/><circle cx="12" cy="8" r=".6" fill="currentColor"/></svg>' },
      { key: 'sync', label: '同步账号', icon: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M20 12a8 8 0 0 1-13.7 5.6M4 12a8 8 0 0 1 13.7-5.6"/><path d="M17 3.5V8h-4.5M7 20.5V16h4.5"/></svg>' },
      { key: 'settings', label: '设置', icon: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.6 1.6 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.6 1.6 0 0 0-1.8-.3 1.6 1.6 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.6 1.6 0 0 0-1-1.5 1.6 1.6 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.6 1.6 0 0 0 .3-1.8 1.6 1.6 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.6 1.6 0 0 0 1.5-1 1.6 1.6 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.6 1.6 0 0 0 1.8.3h.1a1.6 1.6 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.6 1.6 0 0 0 1 1.5 1.6 1.6 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.6 1.6 0 0 0-.3 1.8v.1a1.6 1.6 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.6 1.6 0 0 0-1.5 1z"/></svg>' }
    ]
  }
]

const meta = {
  home: { title: '首页' },
  ai: { title: 'AI 助手' },
  tasks: { title: '我的任务' },
  sites: { title: '任务大厅' },
  live: { title: '实时日志' },
  verify: { title: '站点体检' },
  sync: { title: '同步账号' },
  settings: { title: '设置' },
  about: { title: '关于我们' }
}
const title = computed(() => meta[current.value].title)

// 手机端底部 4 个主入口 + 「更多」抽屉
const MOBILE_PRIMARY = ['home', 'tasks', 'sites', 'live']
const MOBILE_MORE = ['ai', 'verify', 'sync', 'settings', 'about']
const allItems = computed(() => groups.reduce((out, g) => out.concat(g.items), []))
const mobileTabs = computed(() => MOBILE_PRIMARY.map(k => allItems.value.find(n => n.key === k)).filter(Boolean))
const moreTabs = computed(() => MOBILE_MORE.map(k => allItems.value.find(n => n.key === k)).filter(Boolean))
</script>

<template>
  <div class="app">
    <aside class="sidebar">
      <nav class="nav">
        <div v-for="(g, gi) in groups" :key="gi" class="nav-group">
          <div v-if="g.title" class="nav-group-title">{{ g.title }}</div>
          <div v-for="n in g.items" :key="n.key" class="nav-item"
               :class="{ active: current === n.key }" @click="current = n.key">
            <span v-html="n.icon" style="display:flex"></span>
            <span class="txt">{{ n.label }}</span>
          </div>
        </div>
      </nav>
      <div class="sidebar-foot">
        <span>本地运行</span>
        <span style="display:inline-flex;align-items:center;gap:6px">
          <span>{{ appVersion ? 'v' + appVersion : '' }}</span>
          <span v-if="up.hasUpdate" class="ver-up" :title="up.notes || ('可升级到 v' + up.latest)" @click="doUpgrade">
            {{ upBusy ? (upPhase === 'restarting' ? '重启中' : '升级 ' + upPct + '%') : '可升级' }}
          </span>
        </span>
      </div>
    </aside>

    <div class="main">
      <div class="panel">
        <div class="topbar">
          <div class="tb-left">
            <div class="page-title">{{ title }}</div>
            <div v-if="topbar.sub" class="page-sub" v-html="topbar.sub"></div>
          </div>
          <div v-if="topbar.buttons.length" class="tb-right">
            <button v-for="(b, i) in topbar.buttons" :key="i" class="btn sm"
                    :class="{ primary: b.primary, danger: b.danger }"
                    :disabled="!!b.disabled" @click="b.onClick">
              <!-- 可选图标（内联 SVG，由页面自己给的固定字符串）+ 文案；手机端只留图标 -->
              <span v-if="b.icon" class="tb-btn-ico" v-html="b.icon"></span>
              <span class="tb-btn-lbl">{{ b.label }}</span>
            </button>
          </div>
        </div>
        <div class="content">
          <Home v-if="current === 'home'" @go="onGo" />
          <Tasks v-else-if="current === 'tasks'" :focus-task="pendingTask"
                 :initial-filter="pendingFilter" :nav-seq="navSeq" @go="onGo" />
          <Sites v-else-if="current === 'sites'" @go="onGo" />
          <AiChat v-else-if="current === 'ai'" :task-id="routeParam" @go="onGo" />
          <Live v-else-if="current === 'live'" />
            <Verify v-else-if="current === 'verify'" />
          <Sync v-else-if="current === 'sync'" />
          <About v-else-if="current === 'about'" />
          <Settings v-else @go="onGo" />
        </div>
      </div>
    </div>

    <!-- 全站只有这一个弹窗实例、一份状态机（rulesAuto） -->
    <RulesUpdateModal
      :open="rulesState.prompt"
      :pending="rulesState.snapshot ? rulesState.snapshot.pending : null"
      :busy="rulesState.busy"
      :progress="rulesState.progress"
      @apply="applyPending"
      @later="dismissPending"
    />

    <!-- 手机端底部 Tab（桌面隐藏）：4 个主入口 + 更多 -->
    <nav class="mtabs">
      <button v-for="t in mobileTabs" :key="t.key" class="mtab"
              :class="{ active: current === t.key }" @click="current = t.key">
        <span class="mt-i" v-html="t.icon"></span>
        <span class="mt-l">{{ t.label }}</span>
      </button>
      <button class="mtab" :class="{ active: moreOpen }" @click="moreOpen = !moreOpen">
        <span class="mt-i">
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
            <circle cx="5" cy="12" r="1.5" /><circle cx="12" cy="12" r="1.5" /><circle cx="19" cy="12" r="1.5" />
          </svg>
        </span>
        <span class="mt-l">更多</span>
      </button>
    </nav>
    <div v-if="moreOpen" class="msheet-mask" @click="moreOpen = false"></div>
    <div v-if="moreOpen" class="msheet">
      <button v-for="t in moreTabs" :key="t.key" class="msheet-item"
              @click="current = t.key; moreOpen = false">
        <span class="mt-i" v-html="t.icon"></span>{{ t.label }}
      </button>
    </div>

    <ConfirmDialog />
    <div class="toast-wrap">
      <div v-for="t in toasts" :key="t.id" class="toast">{{ t.msg }}</div>
    </div>
  </div>
</template>
