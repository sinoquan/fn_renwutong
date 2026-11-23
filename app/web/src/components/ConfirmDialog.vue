<script setup>
// 小尺寸确认框：380px 宽，居中，Esc 取消 / Enter 确认。
// 只做一件事——把"要不要执行这个操作"问清楚，不承载表单。
import { nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { confirmState, settleConfirm } from '../confirm'

const okBtn = ref(null)

watch(() => confirmState.open, async (v) => {
  if (v) {
    await nextTick()
    if (okBtn.value) okBtn.value.focus()
  }
})

// 键盘要挂 window：焦点可能在按钮上，挂遮罩 div 上不一定收得到
function onKey(e) {
  if (!confirmState.open) return
  if (e.key === 'Escape') { e.preventDefault(); settleConfirm(false) }
  else if (e.key === 'Enter') { e.preventDefault(); settleConfirm(true) }
}
onMounted(() => window.addEventListener('keydown', onKey))
onUnmounted(() => window.removeEventListener('keydown', onKey))
</script>

<template>
  <div v-if="confirmState.open" class="confirm-mask" @click.self="settleConfirm(false)">
    <div class="confirm-box" role="dialog" aria-modal="true">
      <div class="confirm-title">{{ confirmState.title }}</div>
      <div v-if="confirmState.message" class="confirm-msg">{{ confirmState.message }}</div>
      <div v-if="confirmState.detail" class="confirm-detail">{{ confirmState.detail }}</div>
      <div class="confirm-foot">
        <button class="btn" @click="settleConfirm(false)">{{ confirmState.cancelText }}</button>
        <button ref="okBtn" class="btn primary" :class="{ danger: confirmState.danger }"
                @click="settleConfirm(true)">{{ confirmState.okText }}</button>
      </div>
    </div>
  </div>
</template>
