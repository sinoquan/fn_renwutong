<script setup>
import { computed, ref, watch } from 'vue'

const props = defineProps({
  id: { type: String, required: true },
  name: { type: String, default: '' },
  category: { type: String, default: 'pt' },
  size: { type: Number, default: 28 }
})

const failed = ref(false)
watch(() => props.id, () => { failed.value = false })

const initial = computed(() => (props.name || '?').slice(0, 1))
const style = computed(() => ({
  width: props.size + 'px',
  height: props.size + 'px',
  flexBasis: props.size + 'px',
  fontSize: Math.round(props.size * 0.42) + 'px'
}))
</script>

<template>
  <div class="avatar" :class="'c-' + category" :style="style">
    <img v-if="!failed" :src="'./api/icon/' + id" alt="" loading="lazy" @error="failed = true" />
    <span v-else>{{ initial }}</span>
  </div>
</template>
