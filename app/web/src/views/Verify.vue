<script setup>
import { computed, inject, onMounted, onUnmounted, ref } from 'vue'
import { api } from '../api'
import SiteAvatar from '../components/SiteAvatar.vue'

const toast = inject('toast', () => {})
const items = ref([])
const stats = ref({ total: 0, verified: 0, pending: 0, blocked: 0, na: 0, checkin: 0, keepalive: 0, withTask: 0 })
const loading = ref(true)
const filter = ref('all')
const keyword = ref('')
const page = ref(1)
const PAGE_SIZE = 50
const selected = ref(new Set())
const busy = ref(false)
const polling = ref(0)
let timer = null

const CAT_LABEL = { pt: 'PT', community: '社区', forum: '论坛', media: '影视', cloud: '云盘', game: '游戏', ai: 'AI', tool: '工具', airport: '机场', other: '其他' }

// na = 不适用：kind=go 的站点由内置代码执行，不走「验证」这一套，不算 pending
const STATUS_TEXT = { verified: '已验证', pending: '未接入', blocked: '需处理', na: '不适用' }
const CAP_TEXT = { checkin: '任务接口', keepalive: '仅保活' }

const counts = computed(() => ({
  all: items.value.length,
  task: items.value.filter(i => i.hasTask).length,
  notask: items.value.filter(i => !i.hasTask).length,
  verified: items.value.filter(i => i.verifyStatus === 'verified').length,
  pending: items.value.filter(i => i.verifyStatus === 'pending').length,
  blocked: items.value.filter(i => i.verifyStatus === 'blocked').length,
  na: items.value.filter(i => i.verifyStatus === 'na').length
}))

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  return items.value.filter(i => {
    if (filter.value === 'task' && !i.hasTask) return false
    if (filter.value === 'notask' && i.hasTask) return false
    if (filter.value === 'verified' && i.verifyStatus !== 'verified') return false
    if (filter.value === 'pending' && i.verifyStatus !== 'pending') return false
    if (filter.value === 'blocked' && i.verifyStatus !== 'blocked') return false
    if (filter.value === 'na' && i.verifyStatus !== 'na') return false
    if (!kw) return true
    return [i.name, i.id, i.host, i.categoryText].join(' ').toLowerCase().includes(kw)
  })
})

const pages = computed(() => Math.max(1, Math.ceil(filtered.value.length / PAGE_SIZE)))
const pageList = computed(() => {
  const start = (page.value - 1) * PAGE_SIZE
  return filtered.value.slice(start, start + PAGE_SIZE)
})

function statusClass(s) {
  return { verified: 'vs-ok', pending: 'vs-idle', blocked: 'vs-warn', na: 'vs-na' }[s] || 'vs-idle'
}

function toggle(id) {
  const next = new Set(selected.value)
  next.has(id) ? next.delete(id) : next.add(id)
  selected.value = next
}

function togglePage() {
  const all = pageList.value.every(i => selected.value.has(i.id))
  const next = new Set(selected.value)
  for (const i of pageList.value) {
    all ? next.delete(i.id) : next.add(i.id)
  }
  selected.value = next
}

const pageAllChecked = computed(() => pageList.value.length > 0 && pageList.value.every(i => selected.value.has(i.id)))
const selectedHasTask = computed(() => [...selected.value].filter(id => items.value.find(i => i.id === id)?.hasTask))

async function load(silent = false) {
  if (!silent) loading.value = true
  try {
    const d = await api.verifyList()
    items.value = d.sites || []
    stats.value = d.stats || stats.value
  } catch (e) {
    if (!silent) toast('读取失败：' + e.message)
  } finally {
    loading.value = false
  }
}

async function runTask() {
  const ids = selectedHasTask.value
  if (!ids.length) { toast('选中的站点里没有已添加账号的，只能探测'); return }
  busy.value = true
  try {
    const d = await api.verifyRun({ mode: 'task', ids })
    // d.submitted 缺失时显示「—」，不能渲染成「已提交 undefined 个」
    toast(`已提交 ${d && d.submitted != null ? d.submitted : '—'} 个执行，结果会自动写回`)
    startPolling()
  } catch (e) {
    toast('提交失败：' + e.message)
  } finally {
    busy.value = false
  }
}

async function runProbe() {
  const ids = [...selected.value]
  if (!ids.length) { toast('先勾选站点'); return }
  busy.value = true
  try {
    const d = await api.verifyRun({ mode: 'probe', ids })
    toast(`探测完成：${(d.results || []).length} 个站点`)
    await load(true)
  } catch (e) {
    toast('探测失败：' + e.message)
  } finally {
    busy.value = false
  }
}

function startPolling() {
  polling.value = 12
  if (timer) clearInterval(timer)
  timer = setInterval(async () => {
    polling.value--
    await load(true)
    if (polling.value <= 0) {
      clearInterval(timer)
      timer = null
    }
  }, 5000)
}

onMounted(load)
onUnmounted(() => { if (timer) clearInterval(timer) })
</script>

<template>
  <div>
    <!-- 进度总览：把“已经能用的站点”摆在最前面 -->
    <div class="card card-pad verify-summary">
      <div class="vsum">
        <div class="vsum-num ok">{{ stats.verified }}</div>
        <div class="vsum-cap">已验证</div>
        <div class="vsum-hint">用真实账号跑通过</div>
      </div>
      <div class="vsum">
        <div class="vsum-num">{{ stats.pending }}</div>
        <div class="vsum-cap">未接入</div>
        <div class="vsum-hint">域名可达，还没加账号</div>
      </div>
      <div class="vsum">
        <div class="vsum-num warn">{{ stats.blocked }}</div>
        <div class="vsum-cap">需处理</div>
        <div class="vsum-hint">站点拦截或域名不可达</div>
      </div>
      <div class="vsum">
        <div class="vsum-num na">{{ stats.na || 0 }}</div>
        <div class="vsum-cap">不适用</div>
        <div class="vsum-hint">内置代码执行的站点，不走验证</div>
      </div>
      <div class="vsum">
        <div class="vsum-num">{{ stats.checkin }}</div>
        <div class="vsum-cap">有任务入口</div>
        <div class="vsum-hint">能真正执行任务，不只是保活</div>
      </div>
      <div class="vsum">
        <div class="vsum-num">{{ stats.total }}</div>
        <div class="vsum-cap">站点总数</div>
        <div class="vsum-hint">其中 {{ stats.withTask }} 个已添加账号</div>
      </div>
    </div>

    <div class="sites-toolbar">
      <div class="chips">
        <span class="chip" :class="{ active: filter === 'all' }" @click="filter = 'all'; page = 1">全部 {{ counts.all }}</span>
        <span class="chip" :class="{ active: filter === 'task' }" @click="filter = 'task'; page = 1">有账号 {{ counts.task }}</span>
        <span class="chip" :class="{ active: filter === 'notask' }" @click="filter = 'notask'; page = 1">无账号 {{ counts.notask }}</span>
        <span class="chip" :class="{ active: filter === 'verified' }" @click="filter = 'verified'; page = 1">已验证 {{ counts.verified }}</span>
        <span class="chip" :class="{ active: filter === 'pending' }" @click="filter = 'pending'; page = 1">未接入 {{ counts.pending }}</span>
        <span class="chip" :class="{ active: filter === 'blocked' }" @click="filter = 'blocked'; page = 1">需处理 {{ counts.blocked }}</span>
        <span class="chip" :class="{ active: filter === 'na' }" @click="filter = 'na'; page = 1">不适用 {{ counts.na }}</span>
      </div>
      <div class="toolbar-right">
        <input class="input" style="width:200px" v-model="keyword" @input="page = 1" placeholder="搜站点名或域名" />
      </div>
    </div>

    <div v-if="selected.size" class="verify-actions">
      <span class="small">已选 <b>{{ selected.size }}</b> 个站点，其中 {{ selectedHasTask.length }} 个已加账号</span>
      <div style="margin-left:auto;display:flex;gap:8px">
        <button class="btn sm" :disabled="busy" @click="runProbe">只探测（不验证任务）</button>
        <button class="btn sm primary" :disabled="busy || !selectedHasTask.length" @click="runTask">
          用账号执行 {{ selectedHasTask.length }} 个
        </button>
      </div>
    </div>

    <div v-if="polling > 0" class="verify-actions" style="background:#f2f7ff;border-color:#dbe8ff">
      <span class="small" style="color:#2b5fa8">正在等执行结果写入，每 5 秒刷新（剩余 {{ polling }} 次）</span>
    </div>

    <div class="card" style="overflow:hidden">
      <table class="table verify-table">
        <thead>
          <tr>
            <th style="width:36px">
              <input type="checkbox" :checked="pageAllChecked" @change="togglePage" />
            </th>
            <th>站点</th>
            <th style="width:70px">分类</th>
            <th style="width:86px">能力</th>
            <th style="width:80px">状态</th>
            <th>说明</th>
            <th style="width:76px">账号</th>
          </tr>
        </thead>
        <tbody>
          <!-- alive 三态：true / false / null（null = 还没巡检过），只有明确 false 才算失效 -->
          <tr v-for="i in pageList" :key="i.id" :class="{ 'row-off': i.alive === false }">
            <td>
              <input type="checkbox" :checked="selected.has(i.id)" @change="toggle(i.id)" />
            </td>
            <td>
              <div style="display:flex;align-items:center;gap:8px;min-width:0">
                <SiteAvatar :id="i.id" :name="i.name" :category="i.category" :size="22" />
                <div style="min-width:0">
                  <div class="nm">{{ i.name }}</div>
                  <div class="hd">{{ i.host || '—' }}</div>
                </div>
              </div>
            </td>
            <!-- 分类文案优先用后端下发的 categoryText（与「我的任务」同源），本地表只做兜底 -->
            <td><span class="small muted">{{ i.categoryText || CAT_LABEL[i.category] || i.category || '—' }}</span></td>
            <td>
              <span class="cap-tag" :class="{ keep: i.capability === 'keepalive' }">{{ CAP_TEXT[i.capability] }}</span>
            </td>
            <td>
              <span class="vs-tag" :class="statusClass(i.verifyStatus)">{{ STATUS_TEXT[i.verifyStatus] }}</span>
            </td>
            <td>
              <div class="vnote" :title="i.verifyNote || i.lastMessage || ''">
                {{ i.verifyNote || i.lastMessage || '—' }}
              </div>
            </td>
            <td>
              <span v-if="i.hasTask" class="small" :style="{ color: i.lastStatus === 'success' || i.lastStatus === 'already' ? 'var(--ok)' : (i.lastStatus ? 'var(--bad)' : 'var(--sub)') }">
                {{ i.lastStatus === 'success' || i.lastStatus === 'already' ? '已添加' : (i.lastStatus ? '有异常' : '未执行') }}
              </span>
              <span v-else class="small muted">—</span>
            </td>
          </tr>
        </tbody>
      </table>
      <div v-if="loading" class="empty"><div class="small">读取中…</div></div>
      <div v-else-if="!pageList.length" class="empty">
        <div class="big">这个筛选下没有站点</div>
        <div class="small">换个条件看看</div>
      </div>
    </div>

    <div v-if="pages > 1" class="pager">
      <button class="btn sm" :disabled="page <= 1" @click="page--">上一页</button>
      <span class="small muted">{{ page }} / {{ pages }}　共 {{ filtered.length }} 个</span>
      <button class="btn sm" :disabled="page >= pages" @click="page++">下一页</button>
    </div>

    <div class="verify-note">
      <b>怎么看这个页面：</b>
      <b>已验证</b> = 有用真实账号跑通过；<b>未接入</b> = 域名能打开，但你还没在这个站加账号；
      <b>需处理</b> = 站点拦截了普通请求或域名不可达；<b>不适用</b> = 内置代码执行的站点，没有可验证的任务接口。
      注意「能力」列：标<b>仅保活</b>的站点没有任务入口，只访问首页维持活跃，不会产生实际收益；
      标<b>任务接口</b>的才是真的调用了站点任务。
      站点被「用账号执行」成功一次后，状态会自动变成已验证，不用手工点。
    </div>
  </div>
</template>

<style scoped>
/* 统计卡从 5 张变 6 张（多了「不适用」）：栅格同步改成 6 列，窄屏折成 3 列 */
.verify-summary { grid-template-columns: repeat(6, minmax(0, 1fr)); }
.vsum-num.na { color: #6b7280; }
.vs-tag.vs-na { background: #f2f4f6; color: #8b919a; }
@media (max-width: 900px) {
  .verify-summary { grid-template-columns: repeat(3, minmax(0, 1fr)); }
}
</style>
