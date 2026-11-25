<script setup>
// 规则更新确认弹窗。全站唯一实例，挂在 App.vue 根上。
// 样式复用 styles.css 里上一版删模板时留下的 .modal* / .upd-*（原本是孤儿 CSS），不再新写一套类名。
import { computed } from 'vue'

const props = defineProps({
  open: { type: Boolean, default: false },
  pending: { type: Object, default: null },
  busy: { type: Boolean, default: false },
  progress: { type: Object, default: () => ({ done: 0, total: 0 }) }
})
const emit = defineEmits(['apply', 'later'])

// 文案里的三个数字必须与后端 pending 一致（PRD §3.5）。
const total = computed(() => props.pending?.total || 0)
const newCount = computed(() => props.pending?.new || 0)
const outdatedCount = computed(() => props.pending?.outdated || 0)
const items = computed(() => props.pending?.items || [])

// 有 total 就用真进度；还没拿到就显示不确定态（来回滚动的条），
// 总之要让用户看到"在动"，而不是一个静止的弹窗。
const pct = computed(() => {
  const t = props.progress?.total || 0
  const d = props.progress?.done || 0
  if (!t) return 0
  return Math.min(100, Math.round(d * 100 / t))
})
const hasTotal = computed(() => (props.progress?.total || 0) > 0)
const stageText = computed(() => {
  if (!props.busy) return ''
  if (hasTotal.value) return `正在更新 ${props.progress.total} 条规则（${props.progress.done}/${props.progress.total}）`
  return '正在准备更新，请稍候…'
})

function stateText(it) {
  return it && it.state === 'new' ? '新增' : '修改'
}
</script>

<template>
  <div v-if="open && pending" class="modal-mask" @click.self="emit('later')">
    <div class="modal">
      <div class="modal-head">
        <div class="modal-title">发现新的任务规则</div>
      </div>
      <div class="modal-body">
        <div class="small muted">
          本次共 {{ total }} 个站点规则有变化，新增 {{ newCount }} 个、修改 {{ outdatedCount }} 个：
        </div>
        <div class="upd-list">
          <div v-for="it in items" :key="it.id" class="upd-line">
            <span class="upd-name">{{ it.name }}</span>
            <span class="upd-ver">· {{ stateText(it) }}</span>
          </div>
        </div>
      </div>
      <div v-if="busy" class="upd-progress">
        <div class="upd-progress-text">{{ stageText }}</div>
        <div class="upd-bar" :class="{ indet: !hasTotal }">
          <div class="upd-bar-fill" :style="hasTotal ? { width: pct + '%' } : {}"></div>
        </div>
      </div>
      <div class="modal-foot">
        <button class="btn" :disabled="busy" @click="emit('later')">暂不更新</button>
        <button class="btn primary" :disabled="busy" @click="emit('apply')">
          {{ busy ? '更新中…' : '立即更新' }}
        </button>
      </div>
    </div>
  </div>
</template>
