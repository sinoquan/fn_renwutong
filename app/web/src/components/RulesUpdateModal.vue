<script setup>
// 规则更新确认弹窗。全站唯一实例，挂在 App.vue 根上。
// 样式复用 styles.css 里上一版删模板时留下的 .modal* / .upd-*（原本是孤儿 CSS），不再新写一套类名。
import { computed } from 'vue'

const props = defineProps({
  open: { type: Boolean, default: false },
  pending: { type: Object, default: null },
  busy: { type: Boolean, default: false }
})
const emit = defineEmits(['apply', 'later'])

// 文案里的三个数字必须与后端 pending 一致（PRD §3.5）。
const total = computed(() => props.pending?.total || 0)
const newCount = computed(() => props.pending?.new || 0)
const outdatedCount = computed(() => props.pending?.outdated || 0)
const items = computed(() => props.pending?.items || [])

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
      <div class="modal-foot">
        <button class="btn" @click="emit('later')">暂不更新</button>
        <button class="btn primary" :disabled="busy" @click="emit('apply')">立即更新</button>
      </div>
    </div>
  </div>
</template>
