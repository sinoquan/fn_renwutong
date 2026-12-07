// 账号编辑弹层：站点信息 → 账号名 → 任务勾选 → 凭据 → 待评估位 → 上次结果 → 危险区。
// 与「新增」等价（任务可增删），差异是凭据留空 = 不修改、底部多一个删除账号。
// 所有提交都是 diff：只下发用户真正动过的字段/任务。
<script setup>
import { computed, inject, nextTick, onMounted, reactive, ref } from 'vue'
import { api, typeTone } from '../api'
import { askConfirm } from '../confirm'
import SiteAvatar from './SiteAvatar.vue'

const props = defineProps({
  // 组内代表任务：编辑以它的「账号」为单位
  task: { type: Object, required: true },
  // 同组其它任务（来自 /api/tasks）：/edit 的 account.tasks 只有 key 和名字，
  // 没有时段与次数，基线要从列表数据里取才不会显示成类型默认值
  siblings: { type: Array, default: () => [] }
})
const emit = defineEmits(['close', 'saved'])
const toast = inject('toast')

const loading = ref(true)
const loadErr = ref('')
const data = ref(null)
const submitting = ref(false)
const errText = ref('')
const bound = reactive({})       // key -> { on, runs, ws, we, base* }
const values = ref({})           // 凭据（空 = 不改）
const name = ref('')
const nameBase = ref('')
const typeDefs = ref([])
const missingOn = reactive({})   // ruleMissing 的已绑定 key -> 当前是否仍勾着
const credErr = ref(false)       // 409：后端说这个账号的凭据解不开
const credBlock = ref(null)
// 凭据默认按密码显示（Cookie / 密码不该在屏幕上明文摊着）；每个字段独立记「显示明文」
const showCred = reactive({})
function toggleCred(k) { showCred[k] = !showCred[k] }

const presets = [
  { k: '08:00-22:00', short: '白天', label: '白天 08:00 – 22:00（推荐）' },
  { k: '03:00-05:00', short: '凌晨', label: '凌晨 03:00 – 05:00' },
  { k: '05:00-07:00', short: '清晨', label: '清晨 05:00 – 07:00' },
  { k: '09:00-11:00', short: '上午', label: '上午 09:00 – 11:00' },
  { k: '01:00-03:00', short: '深夜', label: '深夜 01:00 – 03:00' },
  { k: '09:00-18:00', short: '工作时段', label: '工作时段 09:00 – 18:00' },
  { k: '19:00-23:00', short: '晚上', label: '晚上 19:00 – 23:00' },
  { k: 'custom', short: '自定义', label: '自定义时间…' }
]

const sib = computed(() => {
  const m = {}
  for (const t of props.siblings) m[t.taskKey] = t
  return m
})
const site = computed(() => (data.value && data.value.site) || {})
const specs = computed(() => (data.value && data.value.specs) || [])
const fields = computed(() => (data.value && data.value.fields) || [])
const accountTasks = computed(() => (data.value && data.value.account && data.value.account.tasks) || [])
const boundIds = computed(() => {
  const m = {}
  for (const t of accountTasks.value) m[t.taskKey] = t.id
  return m
})
// 规则已下架但账号仍绑着的 key：只允许取消勾选，不允许再勾回来
const missingKeys = computed(() => accountTasks.value
  .filter(t => !specs.value.some(s => s.key === t.taskKey))
  .map(t => t.taskKey))

const host = computed(() => String(site.value.url || '').replace(/^https?:\/\//, '').replace(/\/$/, ''))
const siteURL = computed(() => site.value.url || (host.value ? 'https://' + host.value : ''))

function defOf(type) {
  return typeDefs.value.find(x => x.type === type) || null
}

function presetOf(ws, we) {
  const k = ws + '-' + we
  return presets.some(p => p.k === k) ? k : 'custom'
}

// 每个任务的「配置」是否展开。默认收起 —— 勾选即启用，不配置就用默认策略，
// 想看/改次数和时段才点「配置」。
const openCfg = reactive({})

function toggleCfg(k) {
  openCfg[k] = !openCfg[k]
}

// 收起后这一行显示的策略摘要，例如「白天 08:00–22:00 · 每天 1 次」
function summaryOf(key) {
  const b = bound[key]
  if (!b) return ''
  const p = presets.find(x => x.k === b.preset)
  const span = b.preset === 'custom' ? `${b.ws}–${b.we}` : b.preset.replace('-', '–')
  const head = p && p.k !== 'custom' ? p.short : '自定义'
  return `${head} ${span} · 每天 ${b.runs} 次`
}

// 勾选即启用；取消勾选同时收起配置面板，免得下次勾回来是展开状态
function onToggle(key) {
  if (!bound[key].on) openCfg[key] = false
}

onMounted(async () => {
  try {
    const [d, defs] = await Promise.all([api.taskEdit(props.task.id), api.taskTypes()])
    typeDefs.value = defs || []
    data.value = d
    name.value = d.task.name || ''
    nameBase.value = name.value
    for (const sp of specs.value) {
      const cur = accountTasks.value.find(t => t.taskKey === sp.key)
      const live = sib.value[sp.key]
      const def = defOf(sp.type)
      const dw = (def && def.defaultWindow) || ['08:00', '22:00']
      const ws = live && live.windowStart ? live.windowStart : (cur ? (cur.windowStart || d.task.windowStart || dw[0]) : dw[0])
      const we = live && live.windowEnd ? live.windowEnd : (cur ? (cur.windowEnd || d.task.windowEnd || dw[1]) : dw[1])
      const runs = live && live.runsPerDay ? live.runsPerDay : (cur ? (cur.runsPerDay || 1) : ((def && def.defaultRuns) || 1))
      bound[sp.key] = {
        on: !!cur,
        runs,
        ws,
        we,
        preset: presetOf(ws, we),
        baseOn: !!cur,
        baseRuns: runs,
        baseWs: ws,
        baseWe: we
      }
    }
    // 被编辑的那条任务：窗口/次数以列表里的真实值落在基线里
    const selfSpec = specs.value.find(s => s.key === d.task.taskKey)
    if (selfSpec && bound[selfSpec.key]) {
      const b = bound[selfSpec.key]
      const ws = d.task.windowStart || b.ws
      const we = d.task.windowEnd || b.we
      const runs = d.task.runsPerDay || 1
      Object.assign(b, { ws, we, runs, preset: presetOf(ws, we), baseWs: ws, baseWe: we, baseRuns: runs, on: true, baseOn: true })
    }
    for (const k of missingKeys.value) missingOn[k] = true
  } catch (e) {
    loadErr.value = e.message || '加载失败'
  } finally {
    loading.value = false
  }
})

function pickWin(b) {
  return b.preset === 'custom' ? [b.ws, b.we] : b.preset.split('-')
}

// 勾选时把 preset 同步成当前时段（自定义时段回到预设时也要跟手）
function onPreset(key) {
  const b = bound[key]
  if (b.preset !== 'custom') {
    const [ws, we] = b.preset.split('-')
    b.ws = ws
    b.we = we
  }
}

const addedKeys = computed(() => specs.value
  .filter(s => bound[s.key] && bound[s.key].on && !bound[s.key].baseOn)
  .map(s => s.key))
const removedKeys = computed(() => {
  const out = specs.value
    .filter(s => bound[s.key] && !bound[s.key].on && bound[s.key].baseOn)
    .map(s => s.key)
  for (const k of missingKeys.value) if (!missingOn[k]) out.push(k)
  return out
})
// 已绑定任务的时段/次数改动 → PATCH 对应 task
const schedChanged = computed(() => specs.value.filter(s => {
  const b = bound[s.key]
  if (!b || !b.on || !b.baseOn) return false
  return b.runs !== b.baseRuns || b.ws !== b.baseWs || b.we !== b.baseWe
}))

const boundSpecCount = computed(() => specs.value.filter(s => bound[s.key] && bound[s.key].on).length)
const missingOnCount = computed(() => missingKeys.value.filter(k => missingOn[k]).length)
// ruleMissing 的 key：已取消过就不能再勾回来；若是这个账号唯一还剩的任务，
// 也不让取消 —— 唯一的出口是底部的「删除这个账号」。
function missingLocked(k) {
  if (!missingOn[k]) return true
  return boundSpecCount.value === 0 && missingOnCount.value <= 1
}

const credDirty = computed(() => Object.keys(values.value).some(k => String(values.value[k] || '').trim() !== ''))
const nameDirty = computed(() => name.value.trim() !== nameBase.value)
const dirty = computed(() => credDirty.value || nameDirty.value ||
  addedKeys.value.length > 0 || removedKeys.value.length > 0 || schedChanged.value.length > 0)
const totalBound = computed(() => specs.value.filter(s => bound[s.key] && bound[s.key].on).length +
  missingKeys.value.filter(k => missingOn[k]).length)

const submitLabel = computed(() => {
  if (submitting.value) return '提交中…'
  if (!dirty.value) return '没有改动'
  const plus = addedKeys.value.length
  const minus = removedKeys.value.length
  if (!plus && !minus) return '保存'
  const parts = []
  if (plus) parts.push('+' + plus)
  if (minus) parts.push('-' + minus)
  return `更新任务（${parts.join(' ')}）`
})

async function submit() {
  if (!dirty.value || submitting.value) return
  if (totalBound.value === 0) { toast('至少要保留一个任务'); return }
  submitting.value = true
  errText.value = ''
  const failed = []
  try {
    // ① 任务增删
    if (addedKeys.value.length || removedKeys.value.length) {
      const body = {}
      if (addedKeys.value.length) {
        body.add = addedKeys.value.map(k => {
          const b = bound[k]
          const [ws, we] = pickWin(b)
          return { key: k, windowStart: ws, windowEnd: we, runsPerDay: Number(b.runs) || 1 }
        })
      }
      if (removedKeys.value.length) body.remove = removedKeys.value.slice()
      try {
        await api.taskBindings(props.task.id, body)
      } catch (e) {
        // 409 = 该账号某个字段解不开（多半是换机器/换密钥）。不是"提交失败"，
        // 是"先去重填 Cookie"。不重试、不吞提示，把用户送到凭据区。
        if (e.status === 409) {
          credErr.value = true
          errText.value = e.message
          submitting.value = false
          await focusCred()
          return
        }
        failed.push('任务增删：' + e.message)
      }
    }
    // ② 账号名：写在这个账号的每条任务上，否则组标题会随"哪条任务排在前面"漂移
    if (nameDirty.value) {
      for (const t of accountTasks.value) {
        try {
          await api.patchTask(t.id, { name: name.value.trim() })
        } catch (e) { failed.push('账号名：' + e.message) }
      }
    }
    // ③ 已绑定任务的时段/次数：逐条 PATCH，只带改过的三个字段
    for (const sp of schedChanged.value) {
      const b = bound[sp.key]
      const id = (sib.value[sp.key] || {}).id || boundIds.value[sp.key]
      if (!id) continue
      const [ws, we] = pickWin(b)
      try {
        await api.patchTask(id, { windowStart: ws, windowEnd: we, runsPerDay: Number(b.runs) || 1 })
      } catch (e) { failed.push(`${sp.name} 的时段/次数：${e.message}`) }
    }
    // ④ 凭据：留空不下发
    if (credDirty.value) {
      const body = {}
      for (const k of Object.keys(values.value)) {
        const v = String(values.value[k] || '')
        if (v.trim() !== '') body[k] = v
      }
      if (Object.keys(body).length) {
        try {
          await api.patchTask(props.task.id, { fields: body })
        } catch (e) { failed.push('凭据：' + e.message) }
      }
    }
  } finally {
    submitting.value = false
  }
  if (failed.length) {
    errText.value = '部分内容没保存成功：' + failed.join('；')
    return
  }
  toast('已保存')
  emit('saved')
}

async function focusCred() {
  await nextTick()
  if (credBlock.value) credBlock.value.scrollIntoView({ block: 'center', behavior: 'smooth' })
}

async function cancel() {
  if (dirty.value && !await askConfirm({
    title: '放弃未保存的修改？',
    message: '你改过账号名、任务勾选或凭据，关掉就都不会保存。',
    okText: '放弃修改',
    danger: true
  })) return
  emit('close')
}

const deleting = ref(false)
async function removeAccount() {
  const ids = accountTasks.value.map(t => t.id)
  const names = accountTasks.value.map(t => t.taskName || t.taskKey)
  if (!ids.length) return
  const ok = await askConfirm({
    title: `删除「${site.value.name}」这个账号？`,
    message: `会一起删掉 ${ids.length} 条任务：${names.join('、')}`,
    detail: '已保存的凭据会一并删除，不可恢复。',
    okText: '删除账号',
    danger: true
  })
  if (!ok) return
  deleting.value = true
  const failed = []
  for (const id of ids) {
    try { await api.deleteTask(id) } catch (e) { failed.push(e.message) }
  }
  deleting.value = false
  if (failed.length) { errText.value = '删除失败：' + failed.join('；'); return }
  toast('已删除账号')
  emit('saved')
  emit('close')
}
</script>

<template>
  <div class="drawer-mask" @click.self="cancel">
    <div class="drawer drawer-wide">
      <div class="drawer-head">
        <div style="display:flex;gap:10px;align-items:flex-start;min-width:0">
          <SiteAvatar v-if="site.id" :id="site.id" :name="site.name" :category="site.category" :size="34" />
          <div style="min-width:0">
            <div class="et-title">{{ site.name || '编辑账号' }}</div>
            <a v-if="siteURL" class="et-host" :href="siteURL" target="_blank" rel="noopener">{{ host }} ↗</a>
          </div>
        </div>
        <div style="display:flex;align-items:center;gap:8px">
          <a v-if="siteURL" class="btn ghost sm" :href="siteURL" target="_blank" rel="noopener">打开站点</a>
          <button class="btn ghost sm" @click="cancel">关闭</button>
        </div>
      </div>

      <div class="drawer-body">
        <div v-if="loading" class="empty" style="padding:28px">加载中…</div>
        <div v-else-if="loadErr" class="empty" style="padding:28px">
          <div class="big">打不开这条任务</div>
          <div class="small">{{ loadErr }}</div>
        </div>

        <template v-else>
          <div v-if="errText" class="et-err">{{ errText }}</div>

          <div class="drawer-block">
            <div class="drawer-block-title">① 账号名</div>
            <div class="field">
              <input class="input" v-model="name" placeholder="例如：主号 / 小号" />
              <div class="help">同一站点多个账号时用于区分。清空后将按单账号显示。</div>
            </div>
          </div>

          <div class="drawer-block">
            <div class="drawer-block-title">② 任务</div>

            <div class="task-pick">
              <div v-for="s in specs" :key="s.key" class="pick-card" :class="{ 'is-on': bound[s.key] && bound[s.key].on }">
                <label class="pick-row">
                  <input type="checkbox" class="pick-box" v-model="bound[s.key].on" @change="onToggle(s.key)" />
                  <span class="tt" :class="'tt-' + typeTone(s.type)">{{ s.typeLabel }}</span>
                  <div class="pick-main">
                    <!-- typeLabel 与 name 同名时（login 都叫「模拟登录」）只留左边彩色标签 -->
                    <div v-if="s.name !== s.typeLabel" class="pick-name">{{ s.name }}</div>
                    <div v-if="s.description" class="pick-desc">{{ s.description }}</div>
                    <!-- 收起状态只显示策略摘要：勾了就跑，不点配置不打扰 -->
                    <div v-if="bound[s.key] && bound[s.key].on && !openCfg[s.key]" class="pick-sum">{{ summaryOf(s.key) }}</div>
                  </div>
                  <button v-if="bound[s.key] && bound[s.key].on" type="button" class="pick-cfg"
                          @click.prevent.stop="toggleCfg(s.key)">{{ openCfg[s.key] ? '收起' : '配置' }}</button>
                  <span v-if="bound[s.key] && bound[s.key].on && bound[s.key].baseOn" class="pick-tag">已绑定</span>
                </label>

                <div v-if="bound[s.key] && bound[s.key].on && openCfg[s.key]" class="pick-rule">
                  <div class="pr-item">
                    <span class="pr-label">每天</span>
                    <select class="select pr-sel" v-model.number="bound[s.key].runs">
                      <option :value="1">1 次</option>
                      <option :value="2">2 次</option>
                      <option :value="3">3 次</option>
                      <option :value="4">4 次</option>
                    </select>
                  </div>
                  <div class="pr-item">
                    <span class="pr-label">时段</span>
                    <select class="select pr-sel" style="width:190px" v-model="bound[s.key].preset" @change="onPreset(s.key)">
                      <option v-for="p in presets" :key="p.k" :value="p.k">{{ p.label }}</option>
                    </select>
                  </div>
                  <div v-if="bound[s.key].preset === 'custom'" class="pr-item">
                    <input class="input pr-time" v-model="bound[s.key].ws" placeholder="08:00" />
                    <span class="muted">至</span>
                    <input class="input pr-time" v-model="bound[s.key].we" placeholder="22:00" />
                  </div>
                  <button type="button" class="btn ghost sm pr-ok" @click="openCfg[s.key] = false">保存</button>
                </div>
              </div>

              <!-- 规则已下架的已绑定任务：只读，只能取消勾选 -->
              <div v-for="k in missingKeys" :key="'m-' + k" class="pick-card is-miss">
                <label class="pick-row" :class="{ 'is-disabled': !missingOn[k] }">
                  <input type="checkbox" class="pick-box" v-model="missingOn[k]" :disabled="missingLocked(k)" />
                  <span class="tt tt-gray">已下架</span>
                  <div class="pick-main">
                    <div class="pick-name">{{ (accountTasks.find(t => t.taskKey === k) || {}).taskName || k }}</div>
                    <div class="pick-desc">规则已下架，仅可取消勾选；取消后保存即从账号中移除。</div>
                    <div v-if="missingOn[k] && boundSpecCount === 0 && missingOnCount <= 1" class="pick-desc">
                      这是这个账号唯一的一条任务，不能在这里取消。要删掉它，请用页面底部的「删除这个账号」。
                    </div>
                  </div>
                  <span class="pick-tag">规则缺失</span>
                </label>
              </div>
            </div>

            <div v-if="totalBound === 0" class="notice-soft" style="margin-top:10px">
              至少要保留一个任务。要停掉这个账号请用行内开关，要删除请用下面的删除。
            </div>
          </div>

          <div ref="credBlock" class="drawer-block" :class="{ 'et-cred-err': credErr }">
            <div class="drawer-block-title">③ 凭据（留空不修改）</div>
            <div v-if="credErr" class="et-cred-tip">这个账号的凭据解不开，把新的 Cookie 填进下面任意一个字段再保存即可。</div>
            <div v-for="f in fields" :key="f.key" class="field" :class="{ 'field-err': credErr }">
              <label>{{ f.label }}</label>
              <select v-if="f.type === 'select'" class="select" v-model="values[f.key]">
                <option value="">保持原值</option>
                <option v-for="o in (f.options || [])" :key="o" :value="o">{{ o }}</option>
              </select>
              <!-- 明文态：按字段原类型渲染（Cookie 这种长串用 textarea，带滚动） -->
              <textarea v-else-if="f.type === 'textarea' && showCred[f.key]" class="textarea et-cred-plain" v-model="values[f.key]" :placeholder="f.placeholder" @input="credErr = false"></textarea>
              <div v-else class="et-cred-wrap">
                <input class="input" type="password" autocomplete="new-password" spellcheck="false"
                       v-model="values[f.key]" :placeholder="f.placeholder || '保持原值'" @input="credErr = false" />
                <button type="button" class="et-eye" :title="showCred[f.key] ? '隐藏' : '显示'" :aria-label="showCred[f.key] ? '隐藏' : '显示'"
                        @click="toggleCred(f.key)">
                  <svg v-if="!showCred[f.key]" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M2 12s3.5-6.5 10-6.5S22 12 22 12s-3.5 6.5-10 6.5S2 12 2 12z"/><circle cx="12" cy="12" r="2.6"/></svg>
                  <svg v-else width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M2 12s3.5-6.5 10-6.5S22 12 22 12s-3.5 6.5-10 6.5S2 12 2 12z"/><circle cx="12" cy="12" r="2.6"/><path d="M4 4l16 16"/></svg>
                </button>
              </div>
              <div v-if="f.help" class="help">{{ f.help }}</div>
            </div>
          </div>

          <div v-if="data.task.lastMessage" class="drawer-block">
            <div class="drawer-block-title">上次执行结果</div>
            <div class="explain" :class="{ ok: data.task.lastStatus === 'success' || data.task.lastStatus === 'already' }">
              <div class="ex-main">{{ data.task.lastMessage }}</div>
              <div class="ex-todo" v-if="data.task.lastStatus === 'not_login'">Cookie 过期了，把上面新复制的 Cookie 填进去再保存</div>
              <div class="ex-todo" v-else-if="data.task.lastStatus === 'cred_unreadable'">密钥变了，需要重新填一次 Cookie</div>
              <div class="ex-todo" v-else-if="data.task.lastStatus === 'manual'">按上面的提示处理，或先跳过这个站点</div>
              <div class="ex-todo" v-else-if="data.task.lastStatus === 'failed'">可能是网络波动，保存后可以点执行再试一次</div>
            </div>
          </div>

          <div class="drawer-block et-danger">
            <button class="btn ghost sm et-del" :disabled="deleting" @click="removeAccount">
              {{ deleting ? '删除中…' : (accountTasks.length > 1 ? `删除这个账号及其 ${accountTasks.length} 条任务` : '删除这个账号') }}
            </button>
          </div>
        </template>
      </div>

      <div class="drawer-foot">
        <button class="btn" @click="cancel">取消</button>
        <button class="btn primary" :disabled="!dirty || submitting || totalBound === 0" @click="submit">
          {{ submitLabel }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.et-title { font-weight: 600; font-size: 15px; }
.et-host { font-size: 12px; color: var(--brand); text-decoration: none; }
.et-host:hover { text-decoration: underline; }
.et-cred-err { box-shadow: inset 0 0 0 1px rgba(219, 56, 44, .35); border-radius: 8px; }
.et-cred-tip { font-size: 12px; color: #b3261e; margin-bottom: 8px; line-height: 1.6; }
.field-err .input, .field-err .textarea, .field-err .select { border-color: #DB382C; }
.et-err {
  /* 提交失败/409 时页面会滚到凭据区，这条原因必须一直看得见 */
  position: sticky; top: 0; z-index: 3;
  background: #fdecea; color: #b3261e;
  border-radius: 6px; padding: 8px 10px; font-size: 12.5px;
  margin-bottom: 12px; line-height: 1.6;
  box-shadow: 0 2px 8px rgba(179, 38, 30, .12);
}
.pick-card.is-miss { background: var(--surface-2); }
/* 凭据：密码框 + 右侧「显示」眼睛 */
.et-cred-wrap { position: relative; }
.et-cred-wrap .input { width: 100%; padding-right: 34px; font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12.5px; }
.et-eye {
  position: absolute; right: 4px; top: 50%; transform: translateY(-50%);
  width: 26px; height: 26px; display: inline-flex; align-items: center; justify-content: center;
  border: 0; border-radius: 5px; background: transparent; color: #8b919a; cursor: pointer; padding: 0;
}
.et-eye:hover { background: var(--surface-2); color: var(--text-1); }
.field-err .et-cred-wrap .input { border-color: #DB382C; }
.et-cred-plain { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12.5px; }
.et-danger { padding-top: 2px; }
/* .btn.ghost 的灰色要压过去，危险区才是红的 */
.drawer .et-del { color: var(--bad); }
.drawer .et-del:hover { background: var(--bad-soft); color: var(--bad); }
</style>
