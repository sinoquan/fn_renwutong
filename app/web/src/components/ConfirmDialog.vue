<script setup>
// 小尺寸确认框：380px 宽，居中，Esc 取消 / Enter 确认。
// 只做一件事——把"要不要执行这个操作"问清楚，不承载表单。
//
// 键盘约定（2026-12 审计后调整）：
//   - 危险操作（danger）打开时焦点落在「取消」，普通操作落在「确认」；
//   - 焦点在「取消」上按 Enter 是取消，不是确认 —— 之前全局 Enter 一律确认，
//     焦点明明在取消上、按回车却把账号删了；
//   - Tab / Shift+Tab 只在对话框内循环（简单焦点陷阱），关掉后焦点还给打开它的元素。
import { nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { confirmState, settleConfirm } from '../confirm'

const okBtn = ref(null)
const cancelBtn = ref(null)
const box = ref(null)
let prevFocus = null

watch(() => confirmState.open, async (v) => {
  if (v) {
    prevFocus = typeof document !== 'undefined' ? document.activeElement : null
    await nextTick()
    const target = confirmState.danger ? cancelBtn.value : okBtn.value
    if (target) target.focus()
  } else if (prevFocus) {
    const el = prevFocus
    prevFocus = null
    // 关掉后把焦点还回去，键盘用户不会"丢"在页面某个未知位置
    if (el && typeof el.focus === 'function' && el.isConnected !== false) el.focus()
  }
})

// 对话框里可聚焦的元素（只有两个按钮，但按通用方式取，以后加输入框也不用改）
function focusables() {
  if (!box.value) return []
  return [...box.value.querySelectorAll('button, [href], input, select, textarea, [tabindex]:not([tabindex="-1"])')]
    .filter(el => !el.disabled)
}

function isCancelFocused() {
  return typeof document !== 'undefined' && document.activeElement === cancelBtn.value
}

// 键盘要挂 window：焦点可能在按钮上，挂遮罩 div 上不一定收得到
function onKey(e) {
  if (!confirmState.open) return
  if (e.key === 'Escape') { e.preventDefault(); settleConfirm(false) }
  else if (e.key === 'Enter') {
    e.preventDefault()
    // 焦点在「取消」上：回车就是取消，绝不能执行危险操作
    if (isCancelFocused()) settleConfirm(false)
    else settleConfirm(true)
  } else if (e.key === 'Tab') {
    const els = focusables()
    if (!els.length) return
    const first = els[0]
    const last = els[els.length - 1]
    const active = typeof document !== 'undefined' ? document.activeElement : null
    if (!active || !box.value.contains(active)) {
      e.preventDefault()
      ;(e.shiftKey ? last : first).focus()
    } else if (!e.shiftKey && active === last) {
      e.preventDefault()
      first.focus()
    } else if (e.shiftKey && active === first) {
      e.preventDefault()
      last.focus()
    }
  }
}
onMounted(() => window.addEventListener('keydown', onKey))
onUnmounted(() => window.removeEventListener('keydown', onKey))
</script>

<template>
  <div v-if="confirmState.open" class="confirm-mask" @click.self="settleConfirm(false)">
    <div ref="box" class="confirm-box" role="dialog" aria-modal="true" :aria-label="confirmState.title">
      <div class="confirm-title">{{ confirmState.title }}</div>
      <div v-if="confirmState.message" class="confirm-msg">{{ confirmState.message }}</div>
      <div v-if="confirmState.detail" class="confirm-detail">{{ confirmState.detail }}</div>
      <div class="confirm-foot">
        <button ref="cancelBtn" class="btn" @click="settleConfirm(false)">{{ confirmState.cancelText }}</button>
        <button ref="okBtn" class="btn primary" :class="{ danger: confirmState.danger }"
                @click="settleConfirm(true)">{{ confirmState.okText }}</button>
      </div>
    </div>
  </div>
</template>
