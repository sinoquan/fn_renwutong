// 通知渠道图标。列表卡片和「添加渠道」弹窗共用这一份，别再各自复制一套 SVG。
// 渠道类型由后端下发（metas[].type），这里只按类型选图形，未知类型回落到通用圆加号。
<script setup>
defineProps({
  type: { type: String, default: '' },
  size: { type: Number, default: 16 }
})
</script>

<template>
  <svg v-if="type === 'wecom' || type === 'dingtalk' || type === 'feishu'"
       :width="size" :height="size" viewBox="0 0 24 24" fill="none"
       stroke="currentColor" stroke-width="1.8" aria-hidden="true">
    <path d="M4 5h16v11H9l-4 3z" /><path d="M8 9h8M8 12h5" />
  </svg>
  <svg v-else-if="type === 'telegram'" :width="size" :height="size" viewBox="0 0 24 24"
       fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
    <path d="m4 12 16-7-4 15-4-6z" /><path d="m12 14 4-3" />
  </svg>
  <svg v-else-if="type === 'bark'" :width="size" :height="size" viewBox="0 0 24 24"
       fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
    <rect x="7" y="2" width="10" height="20" rx="2" /><path d="M11 18h2" />
  </svg>
  <svg v-else-if="type === 'smtp'" :width="size" :height="size" viewBox="0 0 24 24"
       fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
    <rect x="3" y="5" width="18" height="14" rx="2" /><path d="m3 7 9 6 9-6" />
  </svg>
  <svg v-else-if="type === 'webhook'" :width="size" :height="size" viewBox="0 0 24 24"
       fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
    <path d="M10 13a5 5 0 0 0 7 0l2-2a5 5 0 0 0-7-7l-1 1" />
    <path d="M14 11a5 5 0 0 0-7 0l-2 2a5 5 0 0 0 7 7l1-1" />
  </svg>
  <svg v-else :width="size" :height="size" viewBox="0 0 24 24" fill="none"
       stroke="currentColor" stroke-width="1.8" aria-hidden="true">
    <circle cx="12" cy="12" r="9" /><path d="M8 12h8M12 8v8" />
  </svg>
</template>
