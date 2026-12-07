<script setup>
// 任务详情：一屏看完，不再分标签页。
//
// 设计原则：
//   1. 先说"现在到底怎么了"，用大白话说清楚卡在哪一步、你能做什么；
//   2. 再说数据（本次结果 / 调度 / 最近执行）；
//   3. 原始响应折在每条执行记录里，谁需要谁展开 —— 不占主视图。
import { computed, onMounted, ref, watch } from 'vue'
import { api, copyText, fmtRelative, fmtTime, statusOf, typeTone } from '../api'
import SiteAvatar from './SiteAvatar.vue'

const props = defineProps({
  // headless：抽屉自己渲染头部（站点/账号 + 任务标签页），组件不再重复画一遍
  headless: { type: Boolean, default: false },
  task: { type: Object, required: true },
  // 分类文案由列表页传进来（任务接口只给 category key）
  categoryText: { type: String, default: '' },
  // 窄屏时详情在抽屉里，需要右上角关闭
  closable: { type: Boolean, default: false },
  // 正在执行：动作条的按钮转 spinner 并禁用（执行状态在列表页，这里只接收）
  running: { type: Boolean, default: false },
  // 站点地址（B 稿右下角那张小卡）
  siteUrl: { type: String, default: '' }
})
// 动作全部上抛：面板不知道列表怎么开编辑弹层、怎么批量刷新
const emit = defineEmits(['toast', 'run', 'refill', 'more', 'edit', 'remove', 'toggle', 'close'])

const loading = ref(true)
const detail = ref(null)
const copied = ref(false)
const openRun = ref(0)        // 哪一组执行记录展开着
const openItem = ref(0)       // 组内哪一条的原文展开着
const showRaw = ref(false)    // 结果字段的原始匹配值

async function load() {
  loading.value = true
  try {
    detail.value = await api.taskDetail(props.task.id)
  } catch (e) {
    detail.value = null
    emit('toast', e.message)
  } finally {
    loading.value = false
  }
}
onMounted(load)
// 切换到另一条任务：上一条展开着的「更早记录 / 某组原文 / 字段明细」全部收回，
// 否则新任务的详情会带着旧任务的展开态，看着像数据串了。
watch(() => props.task.id, () => {
  showHist.value = false
  openRun.value = 0
  openItem.value = 0
  showRaw.value = false
  return load()
})

const spec = computed(() => detail.value && detail.value.spec)
const resultSpecs = computed(() => (spec.value && spec.value.result) || [])
const stats = computed(() => (detail.value && detail.value.stats7d) || { ok: 0, bad: 0, rate: 0 })
const runs = computed(() => (detail.value && detail.value.runs) || [])
const latestRun = computed(() => (detail.value && detail.value.latestRun) || null)
const latestSuccess = computed(() => (detail.value && detail.value.latestSuccess) || null)
const prevSuccess = computed(() => (detail.value && detail.value.prevSuccess) || null)
const ruleMissing = computed(() => !!props.task.ruleMissing || (detail.value && !detail.value.spec))

function keyed(list) {
  const m = {}
  for (const v of (list || [])) m[v.key] = v
  return m
}
const curMap = computed(() => keyed(latestSuccess.value && latestSuccess.value.results))
const prevMap = computed(() => keyed(prevSuccess.value && prevSuccess.value.results))

const primarySpec = computed(() => resultSpecs.value.find(r => r.primary) || null)
const headline = computed(() => {
  if (primarySpec.value) return primarySpec.value
  for (const r of resultSpecs.value) {
    if (curMap.value[r.key]) return r
  }
  return null
})
const otherSpecs = computed(() => resultSpecs.value.filter(r => r !== headline.value))

// ---------------------------------------------------------------- 大白话解释
// 把「状态 + 后端返回的原话 + 响应摘要」翻成人话：发生了什么、卡在哪一步、你能做什么。
// 后端 res.Message 本来就是写给人看的，但它有个通病 —— 只说了"什么错"，
// 没告诉用户"错在哪、接下来点哪儿"，所以这里补上后两段。

function pickWhere(detail) {
  if (!detail) return ''
  const url = detail.match(/https?:\/\/[^\s\]"'）)]+/)
  const code = detail.match(/HTTP\s+(\d{3})/)
  const parts = []
  if (code) parts.push('站点返回 HTTP ' + code[1])
  if (url) parts.push(url[0])
  return parts.join(' · ')
}

function explain(status, message, detail) {
  const msg = message || ''
  const where = pickWhere(detail)

  if (status === 'success') {
    return {
      tone: 'ok', title: '这次跑通了',
      what: msg && msg !== '执行成功' ? msg : '请求发出去、站点也正常回应了，不用管。',
      where, todo: ''
    }
  }
  if (status === 'already') {
    return {
      tone: 'ok', title: '今天已经做过了',
      what: '站点告诉我们今天已经完成过一次，不需要重复做，这是正常情况。',
      where, todo: ''
    }
  }
  if (status === 'not_login') {
    return {
      tone: 'bad', title: 'Cookie 过期了，站点不认你的登录状态',
      what: '请求发出去了，但站点把我们当成了没登录的游客 —— 说明这个站点保存的 Cookie 已经失效。',
      where,
      todo: '点这一行右侧的「编辑」，重新粘贴这个站点最新的 Cookie（浏览器登录后按 F12 复制 Request Headers 里整串 Cookie）。'
    }
  }
  if (status === 'cred_unreadable') {
    return {
      tone: 'bad', title: '保存的 Cookie 解不开了',
      what: '不是账号的问题：加密用的密钥文件和当初不是同一个（换过机器、重装过、或 data/keyring 丢了）。',
      where,
      todo: '同样点「编辑」重新填一次 Cookie 即可；如果想以后不再出现，请把 data/keyring 一起备份。'
    }
  }
  if (status === 'rule_missing') {
    return {
      tone: 'idle', title: '这个站点的规则已经下架了',
      what: '规则库里已经没有这个站点，任务跑不了，但也没有报错 —— 只是什么都不做。',
      where, todo: '点这一行旁边的「清理」把它删掉，或者等规则恢复后再加回来。'
    }
  }
  if (status === 'manual') {
    if (/前后端分离|不含登录态|数据接口/.test(msg)) {
      return {
        tone: 'warn', title: '这个站点的页面是"空壳"，看不出成功没成功',
        what: '站点用前端框架渲染（Vue/React 这类），首页 HTML 里根本没有登录态和签到信息，规则拿到的是一张空页面，没法判断结果。',
        where,
        todo: '这类站需要单独适配它的数据接口，目前只能先停掉；想确认它到底正常不正常，用浏览器手动打开看一眼最准。'
      }
    }
    if (/滑块|滑动|验证码|人机/.test(msg)) {
      return {
        tone: 'warn', title: '这一步要你手动点一下',
        what: '站点在这步放了滑块 / 验证码 / 纯前端页面，程序发请求做不到。',
        where, todo: '点上面的站点地址去操作一次就行。这条任务只负责提醒，不会真的发请求。'
      }
    }
    if (/cloudflare|just a moment|防护/i.test(msg)) {
      return {
        tone: 'warn', title: '被站点的 Cloudflare 防护挡住了',
        what: '站点开了 Cloudflare 的浏览器校验，把自动请求当成了机器人。',
        where,
        todo: '在浏览器里正常打开一次这个站点，把带 cf_clearance 的完整 Cookie 重新填进来；同时让这个站不要走代理（IP 和 Cookie 必须对得上）。'
      }
    }
    if (/403|拒绝了请求/.test(msg)) {
      return {
        tone: 'warn', title: '站点直接拒绝了请求（403）',
        what: '站点识别出这不是浏览器发来的请求，或者你的 IP 被这个站限制了。',
        where,
        todo: '优先换一份真实浏览器的完整 Cookie；还不行就在任务大厅点开这个站点，把「走代理」反过来设一次（原来直连就试代理，原来代理就试直连）。'
      }
    }
    return {
      tone: 'warn', title: '站点回了一个我们没预料到的东西',
      what: msg || '程序按规则发完了请求，但站点的反应不在预期之内。',
      where,
      todo: '展开下面最近一次的「看原文」，看最后几步请求返回了什么；多数情况是站点改版，等规则更新即可。'
    }
  }
  if (status === 'failed') {
    if (/网络|超时|timeout|connection|TLS|dial|refused/i.test(msg)) {
      return {
        tone: 'bad', title: '连不上站点，是网络问题不是账号问题',
        what: msg || '请求还没到站点就失败了。',
        where,
        todo: '系统会在 10 分钟后自动重试一次；一直这样就检查这台机器的网络或代理能不能打开这个站点。'
      }
    }
    if (/未匹配到预期结果/.test(msg)) {
      return {
        tone: 'bad', title: '页面能打开，但没看到"签到成功"这类字样',
        what: '请求发出去、站点也回应了，只是返回的内容和规则预期的不一样 —— 通常是站点改版了。',
        where,
        todo: '先去任务大厅点「检查规则更新」；更新完还这样，就是这条规则真失效了，需要等规则作者修。'
      }
    }
    if (/站点已下架/.test(msg)) {
      return {
        tone: 'idle', title: '站点已从规则库移除', what: msg, where,
        todo: '可以删掉这条任务。'
      }
    }
    return {
      tone: 'bad', title: '这次没成功',
      what: msg || '站点返回了一个我们没预料到的结果。',
      where, todo: '看下面的执行记录里最后一条的原文，通常能看出来卡在哪。'
    }
  }
  return {
    tone: 'idle', title: '还没有执行过',
    what: '这条任务刚加上，或者还没到它的执行时间。',
    where: '',
    todo: '想立刻试一次的话，点上面的「立即执行」。'
  }
}

// 详情里的状态 pill 用短状态词（与列表一致），不写整句
const pillText = computed(() => {
  const t = props.task
  if (t.ruleMissing) return '规则已下架'
  if (!t.enabled) return (t.failDays || 0) >= 3 ? '已自动暂停' : '已停用'
  if (!t.lastStatus) return '未执行'
  return (STATUS_TEXT[t.lastStatus] || '未知')
})
const STATUS_TEXT = {
  success: '成功', already: '今日已完成', not_login: '凭据过期',
  manual: '需要人工', failed: '失败', cred_unreadable: '凭据不可解',
  rule_missing: '规则已下架', missed: '未执行', running: '执行中'
}

// 标题行的小徽标：先看"能不能跑"，再看上次结果
const headStatus = computed(() => {
  const t = props.task
  if (t.ruleMissing) return { text: '规则已下架', tone: 'idle' }
  if (!t.enabled) return { text: (t.failDays || 0) >= 3 ? '已自动暂停' : '已停用', tone: 'idle' }
  if (!t.lastStatus) return { text: '未执行', tone: 'idle' }
  const s = statusOf(t.lastStatus)
  return { text: s.text, tone: s.tone === 'muted' ? 'idle' : s.tone }
})

// 状态行右侧三件套：时间 / HTTP 码 / 耗时（B 稿那一行）
const lastAtText = computed(() => {
  const r = latestRun.value
  if (!r) return ''
  return fmtTime(r.startedAt)
})
// 详情里的位置字段是「站点返回 HTTP 200 · https://xxx」这种整句，
// 但状态行已经有 HTTP 码了，这里只取 URL 拼到同一行末尾，把原来单独占一行的
// 「响应位置 / 出错位置」压掉。
const whereUrl = computed(() => {
  const w = (dx.value && dx.value.where) || ''
  const m = w.match(/https?:\/\/[^\s·)）]+/)
  return m ? m[0] : ''
})
const whereHost = computed(() => {
  const u = whereUrl.value
  if (!u) return ''
  try { return new URL(u).host } catch (e) { return u.replace(/^https?:\/\//, '') }
})

const lastHttp = computed(() => {
  const d = (latestRun.value && latestRun.value.detail) || ''
  const m = d.match(/HTTP\s+(\d{3})/)
  return m ? m[1] : ''
})
const lastDur = computed(() => {
  const r = latestRun.value
  if (!r || !r.durationMs) return ''
  return (r.durationMs / 1000).toFixed(1) + 's'
})
const siteHost = computed(() => String(props.siteUrl || '').replace(/^https?:\/\//, '').replace(/\/$/, ''))
const taskTitle = computed(() => props.task.specName || props.task.taskKindLabel || props.task.taskKey || '任务')

// 顶部状况条用最近一次执行来判断；没有执行记录就按"未执行"说
// 奖励挂在"最近一次成功"上，所以最近一次不是成功时必须写「上次」，
// 否则会出现"这次没成功 · 本次获得 九零币 21"这种自相矛盾的话。
const latestIsOk = computed(() => {
  const r = latestRun.value
  return !!r && (r.status === 'success' || r.status === 'already')
})
// 各站对「魔力」的叫法不一样：观众是爆米花、DICMusic 是积分，其余大多就叫魔力。
// 后端返回的奖励有的自带单位（"700 个魔力" "金币 20"），有的只有数字（"3,294,073.6"），
// 纯数字的在这里补上该站点的叫法，避免列表里全是没头没尾的数字。
// 2026-11-30 全量审计过每个站点的页面原文：agsvpt 叫冰晶、ptlgs 叫工分、
// springsunday 叫茉莉；其余裸数字站点的页面都是「魔力值」——默认魔力是对的。
const MAGIC_NAME = { audiences: '爆米花', dicmusic: '积分', 'qd-90wd': '九零币', hhanclub: '憨豆', agsvpt: '冰晶', ptlgs: '工分', springsunday: '茉莉', 'qd-tpl-51066': '金币', 'qd-invites-fun': '药丸', 'qd-33iq': '学识', 'qd-mc': '知识碎片' }
// 流量站点：lastReward 是本次获得的流量字节数，按 1024 进制转成人可读单位。
// 与 Tasks.vue::fmtTrafficBytes、Home.vue::splitTraffic、后端 rewards.go::formatTrafficBytes 一致。
const TRAFFIC_SITES = new Set(['qd-tpl-89910'])
function fmtTrafficBytes(n) {
  if (!Number.isFinite(n) || n < 0) return ''
  if (n >= 1024 ** 3) return Math.round(n / 1024 ** 3 * 100) / 100 + ' GB'
  if (n >= 1024 ** 2) return Math.round(n / 1024 ** 2 * 100) / 100 + ' MB'
  if (n >= 1024) return Math.round(n / 1024 * 100) / 100 + ' KB'
  return n + ' B'
}
function rewardText(t) {
  const raw = String((t && t.lastReward) || '').trim()
  if (!raw) return ''
  if (/[\u4e00-\u9fa5]/.test(raw)) return raw
  const siteId = String((t && t.siteId) || '')
  // 流量站点：raw 是纯字节数，换成人可读的单位
  if (TRAFFIC_SITES.has(siteId) && /^\d+$/.test(raw)) {
    const s = fmtTrafficBytes(Number(raw))
    if (s) return s
  }
  // 论坛（qd-*）返回的是积分/经验，不是魔力——与 Home.vue、后端 stats 的规则保持一致
  const unit = MAGIC_NAME[siteId] || (siteId.startsWith('qd-') ? '积分' : '魔力')
  return raw + ' ' + unit
}

const dx = computed(() => {
  const r = latestRun.value
  if (!r) {
    return explain(ruleMissing.value ? 'rule_missing' : '', '', '')
  }
  return explain(r.status, r.message, r.detail)
})

// 成功态只留一行：状态 + 时间 + HTTP 码，不再解释"跑通了、不用管"。
// 失败/需人工/idle 仍然走上面 explain() 的完整说明。
// 历史记录默认收起：常见情况是每天一条，展开就够看一眼；
// 20 条全铺出来会把真正要看的那行挤走。
const showHist = ref(false)
const okLabel = computed(() => (latestRun.value && latestRun.value.status === 'already' ? '已完成' : '成功'))
const okAt = computed(() => (latestRun.value && latestRun.value.startedAt ? fmtTime(latestRun.value.startedAt) : ''))
const okCode = computed(() => {
  const d = (latestRun.value && latestRun.value.detail) || ''
  const m = d.match(/HTTP\s+(\d{3})/)
  return m ? 'HTTP ' + m[1] : ''
})
const okDur = computed(() => {
  const d = latestRun.value && latestRun.value.durationMs
  return d ? d + 'ms' : ''
})

// 连续相同「状态 + 文案」的执行记录合并成一条。
// 凭据失效时一天能攒十几条一模一样的记录，逐条列出来只会把真正有用的首条挤走。
const runGroups = computed(() => {
  const out = []
  for (const r of runs.value) {
    const last = out[out.length - 1]
    if (last && last.status === r.status && last.message === r.message) {
      last.items.push(r)
    } else {
      out.push({ id: r.id, status: r.status, message: r.message, items: [r] })
    }
  }
  return out
})

function runWhy(r) {
  const e = explain(r.status, r.message, r.detail)
  if (e.tone === 'ok') return ''
  return e.title + (e.what ? '：' + e.what : '')
}

function toggleRun(id) {
  openRun.value = openRun.value === id ? 0 : id
  openItem.value = 0
}

// ---------------------------------------------------------------- 展示辅助
function fmtNum(n) {
  if (n === null || n === undefined) return ''
  const abs = Math.abs(n)
  const s = Math.abs(n - Math.round(n)) < 1e-9
    ? String(Math.round(n))
    : String(Number(n.toFixed(abs < 10 ? 2 : 0)))
  return (n < 0 ? '-' : '') + s.replace('-', '')
}

function fmtValue(item, v) {
  if (!v) return ''
  if (!v.hasNum) return v.text || '—'
  switch (item && item.type) {
    case 'money': return '¥' + fmtNum(v.num)
    case 'percent': return fmtNum(v.num) + '%'
    case 'duration': return v.text || fmtNum(v.num)
    default: return fmtNum(v.num)
  }
}

function unitOf(item) {
  return (item && item.unit) || ''
}

async function copyRaw() {
  const text = (latestRun.value && latestRun.value.detail) || ''
  if (!text) return
  copied.value = await copyText(text)
  setTimeout(() => { copied.value = false }, 1600)
}
</script>

<template>
  <div class="td-panel" :class="{ compact: closable }" @click.stop>
    <!-- 标题行：站点 · 任务 + 状态 + 三个动作。动作只是上抛事件，
         编辑弹层/执行/菜单由列表页统一处理，抽屉和右栏才能共用这一份。 -->
    <div v-if="!headless" class="td-head">
      <SiteAvatar :id="task.siteId" :name="task.siteName" :category="task.category" :size="32" />
      <div class="td-htxt">
        <div class="td-title">
          <span class="td-name" :title="task.siteName + ' · ' + taskTitle">{{ task.siteName }} · {{ taskTitle }}</span>
          <span class="td-badge" :class="headStatus.tone">{{ headStatus.text }}</span>
        </div>
        <div class="td-sub">
          <span v-if="categoryText">{{ categoryText }}</span>
          <span v-if="task.nextRunAt">下次 {{ fmtRelative(task.nextRunAt) }}</span>
          <span v-else>未安排下次执行</span>
          <span>累计 {{ task.okCount || 0 }} 成功 / {{ task.badCount || 0 }} 失败</span>
          <span v-if="task.failDays" class="td-fail">连续失败 {{ task.failDays }} 天</span>
        </div>
      </div>
      <button v-if="closable" class="td-close" title="关闭" @click="emit('close')">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M6 6l12 12M18 6L6 18"/></svg>
      </button>
    </div>

    <!-- 动作条：只放"这条任务"自己的动作。
         编辑/删除是账号级的，放在抽屉头部，不要在这里重复。 -->
    <div class="td-acts-bar">
      <button class="btn sm primary" :disabled="!task.enabled || task.ruleMissing || running" @click="emit('run')">
        <span v-if="running" class="td-spin"></span>{{ running ? '执行中…' : '立即执行' }}
      </button>
      <button v-if="task.enabled" class="btn sm" @click="emit('toggle')">停用</button>
      <span v-if="task.ruleMissing" class="td-acts-hint">规则已下架，无法执行</span>
      <span v-else-if="!task.enabled" class="td-acts-hint">这条任务已停用，恢复用上面的账号开关或勾选后批量启用</span>
    </div>

    <!-- 执行控制台：由列表页通过插槽塞进来（run 的调用方在那边） -->
    <slot name="console"></slot>

    <div class="td-body">
    <div v-if="loading" class="empty" style="padding:18px">加载中…</div>

    <template v-else>
      <!-- ① 状态行：一行说清「现在什么状态 · 上次什么时候 · HTTP · 耗时」
           成功态也是这一行，不再展开成一大块说明（B 稿要求紧凑）。 -->
      <div class="b-line">
        <span class="b-pill" :class="dx.tone">{{ pillText }}</span>
        <span v-if="lastAtText">{{ lastAtText }}</span>
        <!-- 成功必然是 200，这行不再重复；只有出错时才把码露出来 -->
        <span v-if="lastHttp && dx.tone !== 'ok'">HTTP {{ lastHttp }}</span>
        <span v-if="lastDur">耗时 {{ lastDur }}</span>
        <a v-if="whereUrl" class="b-url" :href="whereUrl" target="_blank" rel="noopener" :title="whereUrl">{{ whereHost }}</a>
        <span v-if="dx.tone !== 'ok' && latestRun && latestRun.message" class="b-why" :title="latestRun.message">
          {{ latestRun.message }}
        </span>
      </div>

      <div class="b-grid">
        <div class="b-main">
          <!-- ② 三栏数据：下次执行 / 连续成功 / 累计 -->
          <div class="b-stats">
            <div class="b-stat">
              <div class="k">下次执行</div>
              <div class="v">{{ fmtRelative(props.task.nextRunAt) }}</div>
              <div class="s">{{ props.task.nextRunAt ? fmtTime(props.task.nextRunAt) : '未安排' }}</div>
            </div>
            <div class="b-stat">
              <div class="k">连续成功</div>
              <div class="v">{{ props.task.successDays || 0 }} 天</div>
              <div class="s">近 7 天 {{ Math.round((stats.rate || 0) * 100) }}%</div>
            </div>
            <div class="b-stat">
              <div class="k">成功 / 失败</div>
              <div class="v">{{ props.task.okCount || 0 }} / {{ props.task.badCount || 0 }}</div>
              <div class="s">共 {{ runs.length }} 次记录</div>
            </div>
          </div>

          <!-- ③ 本次结果：一行主数值 + 奖励，另附字段明细入口（不占大块） -->
          <div v-if="latestSuccess && (headline || latestSuccess.reward)" class="b-res">
            <template v-if="headline && curMap[headline.key]">
              <span class="k">{{ headline.label }}</span>
              <span class="v">{{ fmtValue(headline, curMap[headline.key]) }}<i>{{ unitOf(headline) }}</i></span>
            </template>
            <span v-if="latestSuccess.reward && (latestRun && (latestRun.status === 'success' || latestRun.status === 'already'))"
                  class="rw-chip" :title="rewardText({ siteId: task.siteId, lastReward: latestSuccess.reward })">{{ task.taskKind === 'login' ? '余额 ' : '+ ' }}{{ rewardText({ siteId: task.siteId, lastReward: latestSuccess.reward }) }}</span>
            <button v-if="latestSuccess.results && latestSuccess.results.length" class="b-rawlink" @click="showRaw = !showRaw">
              {{ showRaw ? '收起字段明细' : '看字段明细' }}
            </button>
          </div>
          <div v-if="showRaw && latestSuccess && latestSuccess.results && latestSuccess.results.length" class="raw-table">
            <div class="raw-tr raw-th"><span>字段</span><span>本次值</span><span>原始匹配</span></div>
            <div v-for="v in latestSuccess.results" :key="v.key" class="raw-tr">
              <span>{{ (resultSpecs.find(r => r.key === v.key) || {}).label || v.key }}</span>
              <span>{{ v.text || '—' }}</span>
              <span class="muted">{{ v.raw || '—' }}</span>
            </div>
          </div>

          <!-- ④ 更早的记录：默认收起，点开看每次的状态与原文 -->
          <div v-if="runs.length >= 2" class="b-hist" :class="{ open: showHist }">
            <button class="b-hist-toggle" @click="showHist = !showHist">
              更早的记录 {{ runs.length }} 次
              <span class="cv">
                <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="m6 9 6 6 6-6" /></svg>
              </span>
            </button>
            <div v-if="showHist" class="b-hist-list">
              <div v-for="g in runGroups" :key="g.id" class="dx-run">
                <div class="dx-run-row" @click="toggleRun(g.id)">
                  <span class="badge" :class="statusOf(g.status).tone" style="font-size:11px">
                    <i class="bdot"></i>{{ statusOf(g.status).text }}
                  </span>
                  <span v-if="g.items[0].reward && (g.status === 'success' || g.status === 'already')"
                        class="rw-chip" :title="g.items[0].reward">{{ rewardText({ siteId: task.siteId, lastReward: g.items[0].reward }) }}</span>
                  <span v-if="g.items.length > 1" class="dx-run-times">×{{ g.items.length }}</span>
                  <span class="dx-run-at">{{ fmtTime(g.items[0].startedAt) }}</span>
                  <span class="dx-run-meta">{{ g.items[0].trigger === 'manual' ? '手动' : '定时' }} · {{ g.items[0].durationMs }}ms</span>
                  <span v-if="g.message && g.message !== statusOf(g.status).text && !/^执行成功$/.test(g.message)"
                        class="dx-run-msg" :title="g.message">{{ g.message }}</span>
                  <span class="dx-run-more">{{ openRun === g.id ? '收起' : (g.items.length > 1 ? '展开' : '看原文') }}</span>
                </div>
                <div v-if="openRun === g.id" class="dx-run-detail">
                  <div v-if="runWhy(g.items[0])" class="dx-run-why">{{ runWhy(g.items[0]) }}</div>
                  <template v-if="g.items.length > 1">
                    <div v-for="r in g.items" :key="r.id" class="dx-run-item">
                      <span class="dx-run-item-at">{{ fmtTime(r.startedAt) }}</span>
                      <span class="dx-run-item-meta">{{ r.trigger === 'manual' ? '手动' : '定时' }} · {{ r.durationMs }}ms</span>
                      <span class="dx-run-more" @click.stop="openItem = openItem === r.id ? 0 : r.id">
                        {{ openItem === r.id ? '收起原文' : '看原文' }}
                      </span>
                    </div>
                    <pre v-if="openItem" class="run-detail" style="max-height:240px;overflow:auto">{{
                      (g.items.find(x => x.id === openItem) || {}).detail || '（这次没有保留响应摘要）'
                    }}</pre>
                  </template>
                  <pre v-else class="run-detail" style="max-height:240px;overflow:auto">{{ g.items[0].detail || '（这条没有保留响应摘要）' }}</pre>
                </div>
              </div>
              <div v-if="runs.length >= 20" class="dx-empty">只显示最近 20 条</div>
            </div>
          </div>
        </div>

      </div>
    </template>
    </div>
  </div>
</template>
