<script setup>
import { computed, inject, onMounted, onUnmounted, ref, watch, watchEffect } from 'vue'
import { api } from '../api'
import SiteAvatar from '../components/SiteAvatar.vue'
import SiteDrawer from '../components/SiteDrawer.vue'
import AiExploreDialog from '../components/AiExploreDialog.vue'
import { checkManual, clearChanged, hasChanged, rulesState } from '../rulesAuto'
import { useTopbar } from '../topbar'

const toast = inject('toast')
const isMobile = inject('isMobile', ref(false))
const emit = defineEmits(['go'])
const tb = useTopbar()
const tbToken = {}

const sites = ref([])
const cats = ref([])
const keyword = ref('')
const activeCat = ref('all')
const onlyMissing = ref(false)
const loading = ref(true)
const drawerSite = ref(null)
const expanded = ref({})
const searchInput = ref(null)

const ORDER = ['pt', 'community', 'forum', 'media', 'cloud', 'game', 'ai', 'tool', 'airport', 'other']
const PAGE = 12
const ABNORMAL = ['failed', 'not_login', 'manual', 'cred_unreadable']

async function load() {
  try {
    const d = await api.sites()
    sites.value = d.sites || []
    cats.value = (d.categories || []).filter(c => c.key !== 'all')
  } catch (e) {
    toast(e.message)
  } finally {
    loading.value = false
  }
}
onMounted(load)
onUnmounted(() => tb.clear(tbToken))

// 顶栏副标题：数字用真实数据算。
// 不再给「搜索站点」按钮 —— 搜索框输入即筛，多一个按钮只是挡视线。
watchEffect(() => {
  const total = sites.value.length
  const multi = sites.value.filter(s => s.multiTask).length
  // 规则状态挂在 snapshot 上（rulesState 本身只有 busy/rev 这些运行时字段），
  // 之前取 rulesState.lastUpdate 永远是 undefined，副标题一直显示「规则未更新」。
  const snap = rulesState.snapshot || {}
  const upd = snap.lastUpdate ? fmtAgo(snap.lastUpdate) : '未更新'
  tb.set({
    sub: `<b>${total}</b> 个站点 · <b>${multi}</b> 个支持多任务 · 规则 ${upd}`,
    buttons: []
  }, tbToken)
})

function focusSearch() {
  const el = searchInput.value
  if (el) { el.focus(); el.select() }
}

// 应用过一次规则更新后 rev 自增 → 重新拉列表（规则数量可能变了，注册表已热加载）。
watch(() => rulesState.rev, () => { load() })

// 「本次更新过的站点排最前」是一次性语义：用户一动筛选就清，恢复默认排序。
watch([activeCat, onlyMissing, keyword], () => { clearChanged() })

// 规则更新时间说成人话：刚更新过就写"刚刚"，超过一天直接写日期
function fmtAgo(ts) {
  const d = new Date(ts * 1000)
  const diff = (Date.now() - d.getTime()) / 1000
  if (diff < 60) return '刚刚更新'
  if (diff < 3600) return Math.floor(diff / 60) + ' 分钟前更新'
  if (diff < 86400) return Math.floor(diff / 3600) + ' 小时前更新'
  const p = (x) => String(x).padStart(2, '0')
  return `${d.getMonth() + 1}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())} 更新`
}

function hostOf(u) {
  return String(u || '').replace(/^https?:\/\//, '').replace(/\/.*$/, '')
}

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  return sites.value.filter(s => {
    if (activeCat.value !== 'all' && s.category !== activeCat.value) return false
    if (onlyMissing.value && s.hasTask) return false
    if (!kw) return true
    return (s.name + ' ' + hostOf(s.url) + ' ' + (s.id || '')).toLowerCase().includes(kw)
  })
})

const groups = computed(() => {
  const map = {}
  for (const s of filtered.value) {
    const k = s.category || 'other'
    if (!map[k]) map[k] = { key: k, label: s.categoryText || '其他', items: [], added: 0 }
    map[k].items.push(s)
    if (s.hasTask) map[k].added++
  }
  const out = []
  for (const k of ORDER) if (map[k]) out.push(map[k])
  for (const k of Object.keys(map)) if (!ORDER.includes(k)) out.push(map[k])

  for (const g of out) {
    // 三层排序：本次规则更新过的站点置顶 → 已添加的 → 按名称。
    // 置顶优先级高于 hasTask：用户刚点完「立即更新」，最想知道的是「哪几个站变了」。
    // hasChanged 读 rulesState.changed，因此这个 computed 会自动依赖它。
    g.items.sort((a, b) => {
      const pa = hasChanged(a.id) ? 0 : 1
      const pb = hasChanged(b.id) ? 0 : 1
      if (pa !== pb) return pa - pb
      if (!!a.hasTask !== !!b.hasTask) return a.hasTask ? -1 : 1
      return String(a.name).localeCompare(String(b.name), 'zh')
    })
    g.total = g.items.length
    // 选了分类 / 搜了关键词 / 只看未添加 —— 列表语义已经是"我要找的那一批"，
    // 这时再截断成前 N 个、还要再点一次「展开全部」就很别扭。
    // 只有默认「全部」状态才分页式折叠。
    const narrowed = activeCat.value !== 'all' || !!keyword.value.trim() || onlyMissing.value
    g.collapsible = !narrowed && g.items.length > PAGE
    g.visible = g.items.slice(0, (narrowed || expanded.value[g.key]) ? g.items.length : Math.min(PAGE, g.items.length))
  }
  return out
})

const totalAdded = computed(() => sites.value.filter(s => s.hasTask).length)

function toggleExpand(key) {
  const next = { ...expanded.value }
  next[key] = !next[key]
  expanded.value = next
}

function chipCount(key) {
  return key === 'all' ? sites.value.length : sites.value.filter(s => s.category === key).length
}

const GROUP_ICON = {
  pt: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M4 6h16v12H4z"/><path d="M8 10h8M8 14h5"/></svg>',
  forum: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M4 5h16v11H9l-4 3z"/></svg>',
  media: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="3" y="5" width="18" height="14" rx="2"/><path d="m10 9 5 3-5 3z"/></svg>',
  cloud: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M7 18a4 4 0 0 1 0-8 5 5 0 0 1 10 0 4 4 0 0 1 0 8z"/></svg>',
  game: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="3" y="7" width="18" height="10" rx="4"/><path d="M8 12h3M9.5 10.5v3M16 12h.01"/></svg>',
  ai: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="6" y="6" width="12" height="12" rx="3"/><path d="M12 3v3M12 18v3M3 12h3M18 12h3"/></svg>',
  tool: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M14 6a4 4 0 0 1 5 5l-7 7-3-3z"/><path d="M6 18l3-3"/></svg>',
  airport: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M22 2 11 13"/><path d="M22 2 15 22l-4-9-9-4z"/></svg>',
  other: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><circle cx="6" cy="12" r="1.6"/><circle cx="12" cy="12" r="1.6"/><circle cx="18" cy="12" r="1.6"/></svg>'
}

// 卡片上只放最有决策价值的一条：能不能用、需不需要处理。
// 已验证/需处理的优先级高于站点能力，因为用户扫列表时先想知道这个。
function tagText(s) {
  if (s.verifyStatus === 'blocked') return '需处理'
  if (s.verifyStatus === 'verified') return '已验证'
  if (s.capability === 'keepalive') return '仅保活'
  return '每日任务'
}

function tagClass(s) {
  if (s.verifyStatus === 'blocked') return 'warn'
  if (s.verifyStatus === 'verified') return 'ok'
  if (s.capability === 'keepalive') return 'idle'
  return 'idle'
}

function dotClass(t) {
  if (t === 'success' || t === 'already') return 'ok'
  if (ABNORMAL.includes(t)) return 'bad'
  return 'idle'
}

function openSite(s) { drawerSite.value = s }

// ---------- AI 帮我接入 ----------
const aiOpen = ref(false)
function onAiSubmitted(id) {
  aiOpen.value = false
  emit('go', 'ai-explore', id)
}
function goAiSettings() {
  aiOpen.value = false
  emit('go', 'settings')
}

function onSaved() {
  drawerSite.value = null
  load()
}
</script>

<template>
  <div>
    <div class="sites-toolbar">
      <div class="chips">
        <span class="chip" :class="{ active: activeCat === 'all' }" @click="activeCat = 'all'">
          <span>全部</span><span class="chip-n">{{ sites.length }}</span>
        </span>
        <span v-for="c in cats" :key="c.key" class="chip" :class="{ active: activeCat === c.key }"
              @click="activeCat = c.key">
          <span>{{ c.label }}</span><span class="chip-n">{{ chipCount(c.key) }}</span>
        </span>
      </div>
      <div class="toolbar-right">
        <button class="btn sm primary" @click="aiOpen = true">
          <span style="display:inline-flex;align-items:center;gap:5px">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M12 3l1.9 5.4L19.5 10l-5.6 1.6L12 17l-1.9-5.4L4.5 10l5.6-1.6z"/></svg>
            AI 帮我接入
          </span>
        </button>
        <input ref="searchInput" class="input" style="width:210px" v-model="keyword" :placeholder="isMobile ? '搜索站点' : '搜索站点或域名'" />
        <label class="check-lite">
          <input type="checkbox" v-model="onlyMissing" />
          <span>仅看未添加</span>
        </label>
        <button class="btn sm" :disabled="rulesState.busy" @click="checkManual">
          <span style="display:inline-flex;align-items:center;gap:5px">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9"><path d="M20 12a8 8 0 1 1-2.3-5.6"/><path d="M20 4v4h-4"/></svg>
            检查规则更新
          </span>
        </button>
      </div>
    </div>

    <div v-if="loading" class="empty">加载中…</div>
    <div v-else-if="!filtered.length" class="empty">
      <div class="big">没有匹配的站点</div>
      <div class="small">换个关键词，或把筛选切回「全部」</div>
    </div>

    <div v-for="g in groups" :key="g.key" class="site-group">
      <div class="group-head">
        <span class="g-ico" v-html="GROUP_ICON[g.key] || GROUP_ICON.other"></span>
        <span class="g-name">{{ g.label }}</span>
        <span class="g-count">{{ g.total }} 个 · 已添加 {{ g.added }}</span>
        <a v-if="g.collapsible" class="g-more" @click="toggleExpand(g.key)">
          {{ expanded[g.key] ? '收起' : `展开全部 ${g.total} 个` }}
        </a>
      </div>
      <div class="grid-lite">
        <div v-for="s in g.visible" :key="s.id" class="site-row" @click="openSite(s)">
          <SiteAvatar :id="s.id" :name="s.name" :category="s.category" :size="26" />
          <div class="row-meta">
            <div class="nm">
              <!-- 站点名可点：新窗口打开站点首页。颜色不变，@click.stop 防止连带打开抽屉 -->
              <a v-if="s.url" class="nm-link" :href="s.url" target="_blank" rel="noopener noreferrer"
                 :title="`打开 ${s.name}`" @click.stop>{{ s.name }}</a>
              <template v-else>{{ s.name }}</template>
            </div>
            <div class="hd">
              {{ hostOf(s.url) || '—' }}
              <span class="site-tag" :class="tagClass(s)">{{ tagText(s) }}</span>
            </div>
          </div>
          <i v-if="s.hasTask" class="dot" :class="dotClass(s.lastStatus)" :title="s.lastMessage || ''"></i>
          <button v-else class="plus" title="添加任务" @click.stop="openSite(s)">+</button>
        </div>
      </div>
    </div>

    <div v-if="!loading && filtered.length" class="sites-foot">
      共 {{ filtered.length }} 个站点，已添加 {{ totalAdded }} 个
    </div>

    <SiteDrawer
      v-if="drawerSite"
      :site="drawerSite"
      @close="drawerSite = null"
          @saved="onSaved"
          @go="(...a) => emit('go', ...a)"
    />

    <AiExploreDialog v-if="aiOpen"
                     @close="aiOpen = false"
                     @go-settings="goAiSettings"
                     @submitted="onAiSubmitted" />
  </div>
</template>
