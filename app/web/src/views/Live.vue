<script setup>
import { computed, inject, onMounted, onUnmounted, ref, watchEffect } from 'vue'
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

async function pull() {
  try {
    const d = await api.live()
    running.value = d.running || []
    runs.value = d.runs || []
  } catch (e) {
    // 轮询失败不打扰用户，下一次继续
  }
}

onMounted(() => {
  pull()
  timer = setInterval(() => { if (!paused.value) pull() }, 2000)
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
        <span class="small muted">{{ r.siteName }}</span>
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

    <div class="sites-foot">
      每 2 秒自动刷新 · 最近 40 条 · {{ paused ? '已暂停' : '实时' }}
    </div>
  </div>
</template>
