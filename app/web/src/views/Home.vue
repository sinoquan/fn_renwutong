<script setup>
import { computed, inject, onMounted, onUnmounted, ref } from 'vue'
import { api, fmtRelative, fmtTime, statusOf } from '../api'
import SiteAvatar from '../components/SiteAvatar.vue'

const emit = defineEmits(['go'])
const toast = inject('toast')
const data = ref(null)
const loading = ref(true)
const expanded = ref(null)
const rawId = ref(null)
const alerts = ref([])
let timer = null

// ---- 数据切片：后端字段缺失时给零值兜底，模板里就不用到处写可选链 ----
const stats = computed(() => (data.value && data.value.stats) || {
  total: 0, success: 0, failed: 0, pending: 0, enabledTasks: 0, badTasks: 0
})
const sites = computed(() => (data.value && data.value.sites) || {
  total: 0, verified: 0, pending: 0, blocked: 0, checkin: 0, keepalive: 0
})
const recent = computed(() => (data.value && data.value.recent) || [])

// 「待处理」= 有几条任务需要人处理（凭据失效 / 失败 / 需人工），
// 与「我的任务 → 异常」同一口径，点过去数量才对得上。
// 今天失败了几次是另一回事，那个在「今日进度」里。
const badTasks = computed(() => stats.value.badTasks || 0)
const remain = computed(() => Math.max((stats.value.total || 0) - (stats.value.success || 0), 0))

async function load() {
  try {
    data.value = await api.overview()
  } catch (e) {
    toast(e.message)
  } finally {
    loading.value = false
  }
}

// 告警条跟主轮询同频（15 秒）。
async function loadAlerts() {
  try { const a = await api.alerts(); alerts.value = a.alerts || [] } catch (e) { /* 忽略 */ }
}
onMounted(() => {
  load(); loadAlerts()
  timer = setInterval(() => { load(); loadAlerts() }, 15000)
})
onUnmounted(() => {
  clearInterval(timer)
})

function fmtNum(n) {
  return (Number(n) || 0).toLocaleString('en-US')
}

// 列表里的时间是「几点几分」；跨天了才补上日期，保持 56px 列宽不被撑开
function fmtClock(ts) {
  if (!ts) return '—'
  const d = new Date(ts * 1000)
  const now = new Date()
  const p = (n) => String(n).padStart(2, '0')
  const sameDay = d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() && d.getDate() === now.getDate()
  return sameDay ? `${p(d.getHours())}:${p(d.getMinutes())}` : `${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

function pct(s) {
  if (!s || !s.total) return 0
  return Math.round((s.success / s.total) * 100)
}

// 告警条里的原因文案：技术状态翻成人话
function reasonOf(a) {
  switch (a.status) {
    case 'not_login': return '登录失效，需更新 Cookie'
    case 'manual': return '需要人工处理'
    case 'cred_unreadable': return '凭据不可解'
    default: return a.message || '需要处理'
  }
}

// 徽章配色：A 稿的 5 种（绿底 / 绿描边 / 红底 / 橙底 / 橙描边）
function badgeCls(status) {
  switch (status) {
    case 'success': return 'b-ok'
    case 'already': return 'b-already'
    case 'not_login': return 'b-warn'
    case 'pending_confirm': return 'b-warn'
    case 'manual': return 'b-warn2'
    case 'failed': return 'b-bad'
    case 'cred_unreadable': return 'b-bad'
    default: return 'b-muted'
  }
}

function badgeText(status) {
  return statusOf(status).text
}

function toggleRow(id) {
  expanded.value = expanded.value === id ? null : id
  // 换了一条就收起上一条的原始响应，避免展开状态串行
  rawId.value = null
}

function toggleRaw(id) {
  rawId.value = rawId.value === id ? null : id
}

// 把技术状态翻成「人话 + 下一步该做什么」
function explain(r) {
  const detail = (r.detail || '').toLowerCase()
  if (detail.includes('just a moment') || detail.includes('cloudflare')) {
    return {
      done: false,
      what: '站点开启了 Cloudflare 防护，普通请求被挡在门外',
      todo: '复制浏览器里完整 Cookie（必须带 cf_clearance）并关闭该站点代理，或改用首页保号'
    }
  }
  switch (r.status) {
    case 'success':
      return { done: true, what: '这次执行成功了，不用管', todo: '' }
    case 'already':
      return { done: true, what: '今天已经签过，站点直接告诉我们的', todo: '' }
    case 'not_login':
      return { done: false, what: '登录态失效了，站点认不出你', todo: '点「编辑」重新粘贴这个站点的 Cookie' }
    case 'cred_unreadable':
      return { done: false, what: '凭据解不开了，通常是换过机器或密钥文件变了', todo: '点「编辑」重新填一次 Cookie' }
    case 'manual':
      return { done: false, what: r.message || '这个站点需要人工处理', todo: '点「编辑」看看说明，或按提示手动处理' }
    case 'failed':
      return { done: false, what: '这次没成功，可能有网络波动', todo: '系统会在 10 分钟后自动再试一次；连续失败就检查站点是否改版' }
    default:
      return { done: false, what: r.message || '未知状态', todo: '' }
  }
}

// 内联 SVG，不引图标库
const ico = {
  warn: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M12 3.5 21 20H3z"/><path d="M12 9v5"/><circle cx="12" cy="17" r=".7" fill="currentColor" stroke="none"/></svg>',
  arrow: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9"><path d="M7 17 17 7M9 7h8v8"/></svg>',
  chev: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="m6 9 6 6 6-6"/></svg>'
}
</script>

<template>
  <div class="home">
    <div v-if="loading" class="muted small">加载中…</div>

    <template v-else-if="data">
      <!-- ① 告警条：0 条时整块不占位 -->
      <section v-if="alerts.length" class="alert" aria-label="需要你处理的任务">
        <div class="alert-head">
          <span class="alert-ico" v-html="ico.warn"></span>
          <span class="alert-title">需要你处理</span>
          <span class="alert-count">{{ alerts.length }} 个任务</span>
          <span class="alert-all" @click="emit('go', 'tasks', null, 'bad')">查看全部 →</span>
        </div>
        <div class="alert-grid">
          <div v-for="a in alerts.slice(0, 6)" :key="a.taskId" class="alert-item"
               :title="(a.name || a.siteId) + ' · ' + reasonOf(a)"
               @click="emit('go', 'tasks', a.taskId)">
            <span class="a-name">{{ a.name || a.siteId }}</span>
            <span class="a-reason">{{ reasonOf(a) }}</span>
            <span class="a-go">去处理 →</span>
          </div>
        </div>
      </section>

      <!-- ② 概览带 -->
      <section class="overview">
        <div class="ov-item">
          <div class="ov-label">今日进度</div>
          <div class="ov-value">
            {{ stats.success }}<span class="ov-sub">/ {{ stats.total || 0 }}</span>
          </div>
          <div class="ov-note">
            成功率 {{ pct(stats) }}%<template v-if="stats.total > 0"> · 剩余 {{ remain }}</template>
          </div>
        </div>
        <div class="ov-item action" role="button" tabindex="0"
             :title="badTasks ? '查看 ' + badTasks + ' 条异常任务' : '暂无异常任务'"
             @click="emit('go', 'tasks', null, 'bad')"
             @keydown.enter.prevent="emit('go', 'tasks', null, 'bad')"
             @keydown.space.prevent="emit('go', 'tasks', null, 'bad')">
          <span class="ov-arrow" v-html="ico.arrow"></span>
          <div class="ov-label">待处理</div>
          <div class="ov-value bad">{{ badTasks }}</div>
          <div class="ov-note">凭据失效 / 失败 / 需人工</div>
        </div>
        <div class="ov-item">
          <div class="ov-label">下次执行</div>
          <div class="next-time">{{ data.nextRunAt ? fmtTime(data.nextRunAt) : '—' }}</div>
          <div class="ov-note">{{ data.nextRunAt ? fmtRelative(data.nextRunAt) : '暂无启用任务' }}</div>
        </div>
      </section>

      <!-- ③ 一张大卡片，内部三段 -->
      <section class="card">
        <!-- 任务覆盖度 -->
        <div class="block">
          <div class="block-head">
            <span class="block-title">任务覆盖度</span>
            <span class="block-right">
              共 <b>{{ sites.total }}</b> 个站点 · <b>{{ sites.checkin }}</b> 个可执行真实任务
            </span>
          </div>
          <div class="cov-bar">
            <i class="cov-ok" :style="{ flex: sites.verified || 0 }"></i>
            <i class="cov-idle" :style="{ flex: sites.pending || 0 }"></i>
            <i class="cov-bad" :style="{ flex: sites.blocked || 0 }"></i>
          </div>
          <div class="legend">
            <span><i class="dot" style="background:var(--ok)"></i>已验证 <b>{{ sites.verified }}</b></span>
            <span><i class="dot" style="background:rgba(28,28,31,.18)"></i>未接入 <b>{{ sites.pending }}</b></span>
            <span><i class="dot" style="background:var(--bad)"></i>需处理 <b>{{ sites.blocked }}</b></span>
          </div>
        </div>

        <!-- 最近执行 -->
        <div class="block">
          <div class="block-head">
            <span class="block-title">最近执行</span>
            <span class="block-hint">点一行展开，看它这次到底发生了什么</span>
          </div>

          <div v-if="!recent.length" class="rec-empty">
            <div class="re-title">还没有执行记录</div>
            <div class="re-hint">去任务大厅挑一个站点，填上凭据就能开始</div>
            <button class="btn primary" style="margin-top:12px" @click="emit('go', 'sites')">去站点库</button>
          </div>

          <div v-else class="rec-list">
            <div v-for="r in recent" :key="r.id" class="rec-item" :class="{ open: expanded === r.id }">
              <div class="rec-row" role="button" tabindex="0"
                   @click="toggleRow(r.id)"
                   @keydown.enter.prevent="toggleRow(r.id)"
                   @keydown.space.prevent="toggleRow(r.id)">
                <SiteAvatar :id="r.siteId" :name="r.siteName" :size="28" />
                <div style="min-width:0">
                  <div class="rec-name">{{ r.siteName }}</div>
                  <div class="rec-msg">{{ r.message }}</div>
                </div>
                <span class="badge" :class="badgeCls(r.status)">
                  <i class="bd"></i>{{ badgeText(r.status) }}
                </span>
                <span class="rec-time">{{ fmtClock(r.startedAt) }}</span>
                <span class="chev" v-html="ico.chev"></span>
              </div>

              <div v-if="expanded === r.id" class="rec-detail">
                <div class="explain" :class="{ ok: explain(r).done }">
                  <div class="ex-main">{{ explain(r).what }}</div>
                  <div v-if="explain(r).todo" class="ex-todo">下一步：{{ explain(r).todo }}</div>
                </div>
                <div class="ex-meta">
                  <span>{{ fmtClock(r.startedAt) }} · 耗时 {{ r.durationMs }}ms</span>
                  <a v-if="r.detail" href="javascript:void(0)" @click.stop.prevent="toggleRaw(r.id)">
                    {{ rawId === r.id ? '收起原始响应' : '查看原始响应' }}
                  </a>
                </div>
                <pre v-if="r.detail && rawId === r.id" class="raw">{{ r.detail }}</pre>
              </div>
            </div>
          </div>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
/* A 稿的分区卡片首页。类名、间距、配色逐段对齐设计真源，不要自己发挥。
   这四个语义色只在首页局部覆盖：#009E61 / #FFA100 / #DB382C 属于 A 稿配色，
   改全局会连带影响其它 7 个页面，所以在 .home 作用域内重定义。 */
.home {
  --ok: #009E61;
  --warn: #FFA100;
  --bad: #DB382C;
}

/* ---------- 告警条 ---------- */
.alert {
  background: rgba(219, 56, 44, .08);
  border-left: 3px solid var(--bad);
  border-radius: 6px;
  padding: 10px 14px;
}
.alert-head { display: flex; align-items: center; gap: 8px; }
.alert-ico { display: flex; color: var(--bad); }
/* 全局 .alert-title 是旧告警条的样式（display:flex + margin-bottom），这里显式复位 */
.alert-title {
  display: block; margin: 0;
  font-size: 13px; font-weight: 600; color: var(--bad);
}
.alert-count {
  font-size: 12px; line-height: 18px; color: var(--bad);
  background: rgba(219, 56, 44, .1); border-radius: 3px; padding: 0 6px;
}
.alert-all { margin-left: auto; font-size: 12px; color: var(--bad); cursor: pointer; }
.alert-all:hover { text-decoration: underline; }
.alert-grid {
  display: grid; grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 0 24px; margin-top: 6px;
}
/* 项间红系分隔线用 border-top 实现：第一行不留线，其余每项自带线上线，
   这样不管几条告警（3 的整数倍与否）都不会像 :nth-last-child 那样丢中间那行的线。 */
.alert-item {
  display: flex; align-items: center; gap: 6px; min-width: 0;
  padding: 3px 0; font-size: 12px; cursor: pointer;
  border-top: 1px solid rgba(219, 56, 44, .1);
}
.alert-item:nth-child(-n+3) { border-top: 0; }
.a-name {
  font-weight: 600; color: var(--text);
  white-space: nowrap; max-width: 46%; overflow: hidden; text-overflow: ellipsis;
}
.a-reason { color: var(--text-1); flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.a-go { color: var(--bad); white-space: nowrap; }

/* ---------- 概览带 ---------- */
.overview {
  display: grid; grid-template-columns: 1.5fr 1fr 1.2fr;
  margin-top: 16px;
  /* A 稿这里的 --bg 是内容白；本项目的 --bg 仍是旧外壳灰，所以显式用白 */
  background: var(--bg-content);
  border: 1px solid var(--line);
  border-radius: var(--r-lg);
  padding: 16px 0;
}
.ov-item { padding: 0 22px; min-width: 0; position: relative; }
.ov-item + .ov-item { border-left: 1px solid var(--line); }
.ov-label { font-size: 12px; color: var(--text-2); }
.ov-value {
  display: flex; align-items: baseline; gap: 6px; margin-top: 6px;
  font-size: 38px; font-weight: 600; line-height: 1.1; letter-spacing: -1px;
  font-variant-numeric: tabular-nums;
}
.ov-sub { font-size: 16px; font-weight: 400; color: var(--text-2); letter-spacing: 0; }
.ov-value.bad { color: var(--bad); }
.ov-note { font-size: 12px; color: var(--text-1); margin-top: 4px; }
.next-time {
  font-size: 22px; font-weight: 600; letter-spacing: -.3px; margin-top: 8px;
  font-variant-numeric: tabular-nums;
}
.ov-item.action { cursor: pointer; border-radius: 6px; transition: background .12s; }
.ov-item.action:hover { background: var(--fill-0); }
.ov-arrow {
  position: absolute; top: 12px; right: 12px; display: flex;
  color: var(--text-2); transition: color .12s, transform .12s;
}
.ov-item.action:hover .ov-arrow { color: var(--brand); transform: translate(1px, -1px); }

/* ---------- 分区卡片 ---------- */
.card {
  margin-top: 16px;
  background: var(--bg-content);
  border: 1px solid var(--line);
  border-radius: var(--r-lg);
  overflow: hidden;
  box-shadow: none;
}
.block { padding: 18px 20px; }
.block + .block { border-top: 1px solid var(--line); }
.block-head { display: flex; align-items: baseline; gap: 10px; margin-bottom: 12px; }
.block-title { font-size: 14px; font-weight: 600; color: var(--text); }
.block-hint { font-size: 12px; color: var(--text-2); }
.block-right { margin-left: auto; font-size: 12px; color: var(--text-2); }
.block-right b { color: var(--text); font-weight: 600; font-variant-numeric: tabular-nums; }

/* 覆盖度 */
.cov-bar {
  display: flex; height: 8px; border-radius: 4px;
  overflow: hidden; background: var(--fill-1); gap: 2px;
}
.cov-bar i { display: block; height: 100%; }
.cov-ok { background: var(--ok); }
.cov-idle { background: rgba(28, 28, 31, .18); }
.cov-bad { background: var(--bad); }
.legend {
  display: flex; flex-wrap: wrap; gap: 20px; margin-top: 10px;
  font-size: 12px; color: var(--text-1);
}
.legend span { display: inline-flex; align-items: center; gap: 6px; }
.legend b { color: var(--text); font-weight: 600; font-variant-numeric: tabular-nums; }
.dot { width: 7px; height: 7px; border-radius: 50%; flex: 0 0 auto; }


/* 最近执行 */
.rec-list { display: flex; flex-direction: column; }
.rec-item + .rec-item { border-top: 1px solid var(--line); }
.rec-row {
  display: grid; grid-template-columns: 28px minmax(0, 1fr) auto 56px 14px;
  align-items: center; gap: 10px; padding: 9px 0;
  cursor: pointer; transition: background .12s;
}
.rec-row:hover { background: var(--fill-0); }
.rec-name {
  font-size: 13px; font-weight: 500; color: var(--text);
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.rec-msg {
  font-size: 12px; color: var(--text-2); line-height: 1.4;
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.rec-time { font-size: 12px; color: var(--text-2); text-align: right; font-variant-numeric: tabular-nums; }
.chev { display: flex; color: var(--text-2); transition: transform .16s; }
.rec-item.open .chev { transform: rotate(180deg); }

.badge {
  display: inline-flex; align-items: center; gap: 4px;
  font-size: 12px; line-height: 1.6; padding: 1px 7px;
  border-radius: var(--r-sm); white-space: nowrap;
}
.badge .bd { width: 5px; height: 5px; border-radius: 50%; background: currentColor; }
.b-ok { background: rgba(0, 158, 97, .1); color: var(--ok); }
.b-already { background: transparent; color: var(--ok); border: 1px solid rgba(0, 158, 97, .35); }
.b-bad { background: rgba(219, 56, 44, .1); color: var(--bad); }
.b-warn { background: rgba(255, 161, 0, .12); color: #B87400; }
.b-warn2 { background: transparent; color: #B87400; border: 1px solid rgba(255, 161, 0, .45); }
.b-warn .bd, .b-warn2 .bd { background: var(--warn); }
.b-muted { background: var(--fill-1); color: var(--text-2); }

.rec-detail { padding: 0 0 12px 38px; }
.explain {
  background: var(--fill-0);
  border-left: 2px solid var(--warn);
  border-radius: 0 6px 6px 0;
  padding: 10px 12px;
}
.explain.ok { border-left-color: var(--ok); }
.ex-main { font-size: 13px; color: var(--text); }
.ex-todo { font-size: 12px; color: var(--text-1); margin-top: 4px; }
.ex-meta {
  display: flex; align-items: center; gap: 12px; margin-top: 8px;
  font-size: 12px; color: var(--text-2);
}
.ex-meta a { margin-left: auto; color: var(--brand); text-decoration: none; cursor: pointer; }
.ex-meta a:hover { text-decoration: underline; }
.raw {
  margin: 8px 0 0; padding: 10px 12px;
  background: var(--fill-0); border-radius: 6px;
  font-family: ui-monospace, SFMono-Regular, Consolas, monospace;
  font-size: 11px; line-height: 1.55; color: var(--text-1);
  white-space: pre-wrap; word-break: break-all;
  max-height: 150px; overflow: auto;
}

/* 空状态 */
.rec-empty { text-align: center; padding: 26px 0 10px; }
.re-title { font-size: 14px; font-weight: 600; color: var(--text); }
.re-hint { font-size: 12px; color: var(--text-2); margin-top: 4px; }

/* 窄窗口：告警条两列、数字降一档、热力图格子缩到 12px */
@media (max-width: 1080px) {
  .alert-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .alert-item:nth-child(-n+3) { border-top: 1px solid rgba(219, 56, 44, .1); }
  .alert-item:nth-child(-n+2) { border-top: 0; }
  .ov-item { padding: 0 16px; }
  .ov-value { font-size: 32px; }
}
</style>
