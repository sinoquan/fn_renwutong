<script setup>
import { computed, inject, nextTick, onMounted, onUnmounted, ref, watch, watchEffect } from 'vue'
import { api, fmtTime, statusOf } from '../api'
import { useTopbar } from '../topbar'

const toast = inject('toast')
const tb = useTopbar()
const tbToken = {}
const running = ref([])
const runs = ref([])
const paused = ref(false)
const onlyError = ref(false)
let timer = null
// 连续失败计数：前两次静默（多半是抖动），连续 3 次才在页顶亮一条「连接中断」，
// 成功一次就熄灭 —— 之前接口挂了页面只是停在那不动，用户看不出是卡了还是没任务。
const failStreak = ref(0)

async function pull() {
  try {
    const d = await api.live()
    running.value = d.running || []
    runs.value = d.runs || []
    failStreak.value = 0
  } catch (e) {
    failStreak.value++
    // 单次失败不打扰用户，下一次继续；连续失败由页顶细条提示
  }
}

// ---- 程序运行日志（黑底终端）：看引擎在干嘛、怎么干。
// 与上面的执行列表共用同一个 2s 定时器，暂停时同样不拉。 ----
const logLines = ref([])
const logMissing = ref(false)
const logFollow = ref(true) // 用户滚动位置距底部 < 40px 视为"跟着看"，新输出自动滚到底
const logEl = ref(null)

async function pullLogs() {
  try {
    const d = await api.logsTail(300)
    logLines.value = d.lines || []
    logMissing.value = !!d.missing
  } catch (e) {
    // 终端轮询失败不打扰用户，保留上一次内容
  }
}

function onLogScroll() {
  const el = logEl.value
  if (!el) return
  logFollow.value = el.scrollTop + el.clientHeight >= el.scrollHeight - 40
}

watch(logLines, () => {
  nextTick(() => {
    const el = logEl.value
    if (el && logFollow.value) el.scrollTop = el.scrollHeight
  })
})

// 行着色只做关键词分段，不做完整语法高亮：
// 行首时间戳灰 #8B949E、含「 ERROR 」红 #F85149、「 WARN 」黄 #D29922、其余默认 #C9D1D9
const LOG_TS_RE = /^(\[\d{4}-\d{2}-\d{2}([ T]\d{2}:\d{2}(:\d{2})?)?\]|\d{4}[-/.]\d{2}[-/.]\d{2}([ T]\d{2}:\d{2}(:\d{2})?)?Z?|\d{2}:\d{2}(:\d{2})?)\s?/
function logSegs(line) {
  const segs = []
  let rest = String(line)
  const m = rest.match(LOG_TS_RE)
  if (m && m[0]) {
    segs.push({ text: m[0], cls: 'ts' })
    rest = rest.slice(m[0].length)
  }
  // 带捕获组的 split：分隔符（关键词含两侧空格）保留在结果里
  for (const p of rest.split(/( ERROR | WARN )/)) {
    if (!p) continue
    segs.push({ text: p, cls: p === ' ERROR ' ? 'err' : p === ' WARN ' ? 'warn' : '' })
  }
  return segs.length ? segs : [{ text: ' ', cls: '' }]
}

onMounted(() => {
  pull()
  pullLogs()
  timer = setInterval(() => { if (!paused.value) { pull(); pullLogs() } }, 2000)
})
onUnmounted(() => {
  clearInterval(timer)
  tb.clear(tbToken)
})

// 顶栏：副标题说明刷新节奏，右侧只放「暂停/继续」；「只看异常」是筛选，留在内容区
watchEffect(() => {
  tb.set({
    sub: '每 2 秒刷新',
    buttons: [{ label: paused.value ? '继续' : '暂停', onClick: () => { paused.value = !paused.value } }]
  }, tbToken)
})

const BAD = ['failed', 'not_login', 'manual', 'cred_unreadable']

const list = computed(() => {
  if (!onlyError.value) return runs.value
  return runs.value.filter(r => BAD.includes(r.status))
})

const errCount = computed(() => runs.value.filter(r => BAD.includes(r.status)).length)

function secondsAgo(ts) {
  if (!ts) return ''
  const s = Math.max(0, Math.round(Date.now() / 1000 - ts))
  if (s < 60) return s + ' 秒前'
  if (s < 3600) return Math.round(s / 60) + ' 分钟前'
  return Math.round(s / 3600) + ' 小时前'
}
// 第二行只放"有信息量"的话：状态标签已经写了成功/已完成/失败，再重复一遍就是噪音
const GENERIC_MSG = new Set(['执行成功', '成功', '执行完成', '完成', '今日已完成', '已签到', '已签', '失败', '执行失败'])
function showMsg(r) {
  const m = (r.message || '').trim()
  if (!m) return false
  if (m === statusOf(r.status).text) return false
  return !GENERIC_MSG.has(m)
}
</script>

<template>
  <div>
    <div v-if="failStreak >= 3" class="live-conn" role="status">
      <span class="pulse"></span>
      实时数据连接中断，正在重试
      <span class="small">已连续失败 {{ failStreak }} 次 · 每 2 秒自动重试</span>
    </div>

    <div class="live-head">
      <div class="live-running">
        <span class="pulse" :class="{ active: running.length > 0 }"></span>
        <span v-if="running.length">{{ running.length }} 个任务正在执行</span>
        <span v-else>当前没有任务在执行</span>
      </div>
      <label class="check-lite">
        <input type="checkbox" v-model="onlyError" />
        <span>只看异常（{{ errCount }}）</span>
      </label>
    </div>

    <div v-if="running.length" class="live-running-list">
      <div v-for="r in running" :key="r.taskId" class="live-run-item">
        <span class="spin"></span>
        <span class="nm">{{ r.name || r.siteName }}</span>
        <!-- 任务名与站点名相同时不再重复第二段 -->
        <span v-if="r.name && r.name !== r.siteName" class="small muted">{{ r.siteName }}</span>
      </div>
    </div>

    <div class="card" style="overflow:hidden">
      <div class="live-log">
        <div v-for="r in list" :key="r.id" class="live-line" :class="{ bad: BAD.includes(r.status) }">
          <span class="t">{{ fmtTime(r.startedAt) }}</span>
          <span class="badge" :class="statusOf(r.status).tone" style="font-size:11px">
            <i class="bdot"></i>{{ statusOf(r.status).text }}
          </span>
          <span class="nm">{{ r.siteName }}</span>
          <!-- 第二行只放"有信息量"的话：和状态标签一模一样（执行成功/今日已完成/失败）就不再重复一遍 -->
          <span v-if="showMsg(r)" class="msg">{{ r.message }}</span>
          <span class="d">{{ r.durationMs }}ms</span>
        </div>
      </div>
      <div v-if="!list.length" class="empty" style="padding:36px">
        <div class="big">还没有执行记录</div>
        <div class="small">任务到点会自动执行，也可以去「我的任务」手动跑一次</div>
      </div>
    </div>

    <!-- 程序运行日志：黑底终端，颜色写死不跟主题 -->
    <div class="section-title">
      <span>程序运行日志</span>
      <span class="term-sub">容器内实时输出 · 每 2 秒刷新</span>
    </div>
    <div class="term-card">
      <div ref="logEl" class="term-body" @scroll="onLogScroll">
        <div v-if="logMissing" class="term-missing">（本地开发环境无运行日志）</div>
        <template v-else>
          <div v-for="(ln, i) in logLines" :key="i" class="term-line"><template v-if="ln"><span v-for="(s, si) in logSegs(ln)" :key="si" :class="s.cls">{{ s.text }}</span></template></div>
          <div v-if="!logLines.length" class="term-missing">（暂无输出）</div>
        </template>
      </div>
    </div>

    <div class="sites-foot">
      每 2 秒自动刷新 · 最近 {{ runs.length }} 条 · {{ paused ? '已暂停' : '实时' }}
    </div>
  </div>
</template>

<style scoped>
/* 连接中断细条：贴在页顶，红底浅色，不遮挡内容 */
.live-conn {
  display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
  margin: 0 0 10px; padding: 7px 12px;
  border: 1px solid rgba(219, 56, 44, .3); border-radius: 8px;
  background: #fdeeee; color: #a32020; font-size: 12.5px;
}
.live-conn .pulse { flex: 0 0 auto; }
</style>
