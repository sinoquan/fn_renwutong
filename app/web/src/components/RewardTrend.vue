<script setup>
// 收益趋势：手写 SVG 柱状图，不引图表库。
// 数据来自 /api/stats/rewards，按「币种」切换；只有 >=2 天有数据时才渲染。
import { computed, ref, watch } from 'vue'

const props = defineProps({
  days: { type: Number, default: 30 },
  series: { type: Array, default: () => [] },
  bySite: { type: Array, default: () => [] }
})

function pad(n) { return String(n).padStart(2, '0') }
function ymd(d) { return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}` }

const activeUnit = ref('')

// 横轴只画"真的有数据的这段区间"：应用是新装的，前面 27 天全是 0，
// 按固定 30 天画会变成一条 0 值横线，看着像图坏了。
function parseDay(s) {
  const [y, m, d] = String(s).split('-').map(Number)
  return new Date(y, (m || 1) - 1, d || 1)
}
const dayList = computed(() => {
  const days = props.series.filter(r => r.unit === activeUnit.value && (Number(r.earn) || 0) > 0).map(r => r.day).sort()
  if (!days.length) return []
  const from = parseDay(days[0])
  const to = parseDay(days[days.length - 1])
  const out = []
  for (let d = new Date(from); d <= to; d.setDate(d.getDate() + 1)) out.push(ymd(d))
  return out
})
const rangeText = computed(() => {
  const list = dayList.value
  if (!list.length) return ''
  if (list.length === 1) return list[0].slice(5)
  return `${list[0].slice(5)} ~ ${list[list.length - 1].slice(5)}（${list.length} 天）`
})

// 币种及其总量（多的排前面）
// 默认选中优先级：PT 用户最关心魔力，不该因为论坛积分总量大就先显示积分
const UNIT_PRIORITY = ['魔力', '憨豆', '积分', '论坛币', '九零币', '金币', '鸿鹄币', '经验']
function prio(u) { const i = UNIT_PRIORITY.indexOf(u); return i < 0 ? 99 : i }

const units = computed(() => {
  const total = new Map()
  const days = new Map()
  for (const r of props.series) {
    const n = Number(r.earn) || 0
    if (n <= 0) continue
    total.set(r.unit, (total.get(r.unit) || 0) + n)
    if (!days.has(r.unit)) days.set(r.unit, new Set())
    days.get(r.unit).add(r.day)
  }
  // 只有 1 天数据的币种不放进 tab：点过去只有一根柱子，跟"图坏了"没区别
  return Array.from(total.entries())
    .filter(([u]) => (days.get(u) || new Set()).size >= 2)
    .sort((a, b) => (prio(a[0]) - prio(b[0])) || (b[1] - a[1]))
    .map(([u]) => u)
})

// 币种列表变化时（首次加载 / 数据刷新）保证选中的仍然有效
watch(units, (u) => { if (!u.includes(activeUnit.value)) activeUnit.value = u[0] || '' }, { immediate: true })

// 当天该币种的收益
const dayMap = computed(() => {
  const m = {}
  for (const r of props.series) {
    if (r.unit !== activeUnit.value) continue
    m[r.day] = (m[r.day] || 0) + (Number(r.earn) || 0)
  }
  return m
})
const vals = computed(() => dayList.value.map(d => dayMap.value[d] || 0))
const maxVal = computed(() => Math.max(1, ...vals.value))
const hasData = computed(() => vals.value.filter(v => v > 0).length >= 2)
const total = computed(() => vals.value.reduce((a, b) => a + b, 0))
const activeDays = computed(() => vals.value.filter(v => v > 0).length)
const avg = computed(() => (activeDays.value ? Math.round(total.value / activeDays.value) : 0))
const best = computed(() => {
  let idx = 0
  vals.value.forEach((v, i) => { if (v > vals.value[idx]) idx = i })
  return { day: dayList.value[idx], val: vals.value[idx] }
})

const topSites = computed(() => props.bySite
  .filter(s => s.unit === activeUnit.value)
  .slice()
  .sort((a, b) => (b.total || 0) - (a.total || 0))
  .slice(0, 3))

function fmtNum(n) {
  const v = Number(n) || 0
  const s = Math.abs(v - Math.round(v)) < 1e-9 ? String(Math.round(v)) : v.toFixed(2).replace(/\.?0+$/, '')
  return s.replace(/\B(?=(\d{3})+(?!\d))/g, ',')
}
function dayLabel(d) { return d.slice(5).replace('-', '-') }

function colorOf(u) {
  if (u === '魔力') return 'var(--brand)'
  if (u === '憨豆') return '#B87400'
  return '#8A8F99'
}

// 悬停：整列一个透明热区，位置按百分比定位 tooltip
const hover = ref(-1)
const tip = computed(() => {
  if (hover.value < 0) return null
  const day = dayList.value[hover.value]
  const earn = vals.value[hover.value] || 0
  const sites = (props.series.find(r => r.day === day && r.unit === activeUnit.value) || {}).sites || 0
  return { day, earn, sites, left: ((hover.value + 0.5) / dayList.value.length) * 100 }
})

// 柱子：viewBox 900×120，柱宽按天数据均分
const bars = computed(() => {
  const n = dayList.value.length || 1
  const bw = 900 / n
  return vals.value.map((v, i) => {
    if (v <= 0) return null          // 0 值不画柱子，避免连成一条"断线"般的横线
    const h = Math.max(2, (v / maxVal.value) * 96)
    return { x: i * bw + bw * 0.18, y: 110 - h, w: bw * 0.64, h, v, i }
  }).filter(Boolean)
})
</script>

<template>
  <div v-if="hasData" class="trend">
    <div class="tr-head">
      <div class="tr-units">
        <button v-for="u in units" :key="u" class="tr-unit" :class="{ on: u === activeUnit }"
                :style="{ '--c': colorOf(u) }" @click="activeUnit = u">{{ u }}</button>
      </div>
      <div class="tr-range" v-if="rangeText">{{ rangeText }}</div>
    </div>

    <div class="tr-chart" @mouseleave="hover = -1">
      <svg viewBox="0 0 900 120" preserveAspectRatio="none" class="tr-svg" aria-hidden="true">
        <line x1="0" y1="110" x2="900" y2="110" stroke="rgba(28,28,31,.12)" stroke-width="1" vector-effect="non-scaling-stroke" />
        <rect v-for="b in bars" :key="b.i" :x="b.x" :y="b.y" :width="b.w" :height="b.h"
              :fill="colorOf(activeUnit)" :opacity="hover === -1 || hover === b.i ? .85 : .35" rx="1.5" />
      </svg>
      <!-- 透明热区：每列覆盖整个高度，便于触摸/鼠标命中 -->
      <div class="tr-hits">
        <span v-for="(d, i) in dayList" :key="d" class="tr-hit"
              @mouseenter="hover = i" @touchstart.passive="hover = i" @click="hover = i"></span>
      </div>
      <div v-if="tip" class="tr-tip" :style="{ left: tip.left + '%' }">
        <b>{{ tip.day }}</b>
        <span>{{ activeUnit }} +{{ fmtNum(tip.earn) }}<template v-if="tip.sites"> · {{ tip.sites }} 个站</template></span>
      </div>
      <div class="tr-axis">
        <span v-for="(d, i) in dayList" :key="d" :class="{ edge: i === 0 || i === dayList.length - 1 }">{{ dayLabel(d) }}</span>
      </div>
    </div>

    <div class="tr-foot">
      <span>合计 <b>+{{ fmtNum(total) }}</b> {{ activeUnit }}</span>
      <span>日均 <b>{{ fmtNum(avg) }}</b></span>
      <span v-if="best.val">最高 {{ best.day.slice(5) }}（{{ fmtNum(best.val) }}）</span>
    </div>
    <div v-if="topSites.length" class="tr-sites">
      贡献最多（{{ activeUnit }}）：<template v-for="(s, i) in topSites" :key="s.siteId"><span v-if="i"> · </span>{{ s.name }} <b>{{ fmtNum(s.total) }}</b></template>
    </div>
  </div>
</template>

<style scoped>
.trend { margin-top: 4px; }

.tr-head { display: flex; align-items: center; gap: 10px; margin-bottom: 8px; flex-wrap: wrap; }
.tr-units { display: flex; gap: 4px; flex-wrap: wrap; }
.tr-range { margin-left: auto; font-size: 11.5px; color: var(--text-2); font-variant-numeric: tabular-nums; }
.tr-unit {
  border: 0; background: transparent; cursor: pointer; font-family: inherit;
  font-size: 12px; color: var(--text-2); padding: 3px 9px; border-radius: 999px;
}
.tr-unit:hover { color: var(--text); background: var(--fill-0); }
.tr-unit.on { color: #fff; background: var(--c); }

.tr-chart { position: relative; }
.tr-svg { display: block; width: 100%; height: 120px; }
.tr-hits { position: absolute; inset: 0; display: flex; }
.tr-hit { flex: 1 1 0; min-width: 0; cursor: crosshair; }
.tr-tip {
  position: absolute; top: -2px; transform: translate(-50%, -100%);
  background: #1C1C1F; color: #fff; border-radius: 6px; padding: 5px 9px;
  font-size: 11.5px; line-height: 1.5; white-space: nowrap; pointer-events: none;
  display: flex; flex-direction: column; gap: 1px; z-index: 3;
}
.tr-tip b { font-weight: 600; }
.tr-axis { display: flex; margin-top: 4px; }
.tr-axis span {
  flex: 1 1 0; min-width: 0; text-align: center; font-size: 10px; color: var(--text-2);
  visibility: hidden; white-space: nowrap;
}
.tr-axis span.edge { visibility: visible; }
.tr-axis span:first-child { text-align: left; }
.tr-axis span:last-child { text-align: right; }
.tr-foot { display: flex; gap: 14px; flex-wrap: wrap; font-size: 12px; color: var(--text-2); margin-top: 6px; }
.tr-foot b { color: var(--text); font-weight: 600; font-variant-numeric: tabular-nums; }
.tr-sites { font-size: 11.5px; color: var(--text-2); margin-top: 4px; }
.tr-sites b { color: var(--text-1); font-weight: 500; font-variant-numeric: tabular-nums; }

@media (max-width: 768px) {
  .tr-svg { height: 80px; }
}
</style>
