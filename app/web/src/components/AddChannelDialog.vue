// 「添加通知渠道」两步弹窗：选类型 → 填配置。
// 关键约束：组件本身不发任何写请求，只有点「添加」时把完整草稿 emit 给父组件，
// 由父组件一次 PUT 写库 —— 取消/点遮罩/按 Esc 都不会留下一个空渠道。
<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue'
import ChannelIcon from './ChannelIcon.vue'

const props = defineProps({
  metas: { type: Array, default: () => [] },
  events: { type: Array, default: () => [] },
  busy: { type: Boolean, default: false }
})
const emit = defineEmits(['close', 'add'])

const step = ref('pick')          // pick | config
const type = ref('')
const config = ref({})
const picked = ref([])            // 勾选的事件
const verbosity = ref('standard')
const err = ref('')

const meta = computed(() => props.metas.find(m => m.type === type.value) || null)

function defaultEvents() {
  // 默认只勾「执行失败 / 凭据失效」：这两类是真正需要人动手的
  const has = (k) => props.events.some(e => e.key === k)
  return ['failed', 'notlogin'].filter(has)
}

function choose(m) {
  type.value = m.type
  config.value = {}
  picked.value = defaultEvents()
  verbosity.value = 'standard'
  err.value = ''
  step.value = 'config'
}

function back() {
  step.value = 'pick'
  err.value = ''
}

function submit() {
  if (props.busy) return
  const m = meta.value
  if (!m) return
  const missing = (m.fields || []).find(f => f.required && !String(config.value[f.key] || '').trim())
  if (missing) {
    err.value = `请填写「${missing.label}」`
    return
  }
  if (!picked.value.length) {
    err.value = '至少勾选一个「什么时候通知」的事件'
    return
  }
  err.value = ''
  emit('add', {
    type: m.type,
    name: m.label,
    config: { ...config.value },
    events: picked.value.slice(),
    verbosity: verbosity.value
  })
}

function requestClose() {
  if (props.busy) return
  emit('close')
}

function onKey(e) {
  if (e.key === 'Escape') { e.preventDefault(); requestClose() }
}
onMounted(() => window.addEventListener('keydown', onKey))
onUnmounted(() => window.removeEventListener('keydown', onKey))
</script>

<template>
  <div class="nc-pick-mask" @click.self="requestClose">
    <div class="nc-pick-box" role="dialog" aria-modal="true">
      <div class="nc-pick-head">
        <span v-if="step === 'config' && meta" class="nc-pick-ico"><ChannelIcon :type="meta.type" :size="18" /></span>
        <div class="nc-pick-title">
          {{ step === 'pick' ? '选择渠道类型' : '配置「' + meta.label + '」' }}
        </div>
        <button class="nc-pick-x" title="关闭" @click="requestClose">
          <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
            <path d="M6 6l12 12M18 6L6 18" />
          </svg>
        </button>
      </div>

      <div class="nc-pick-body">
        <!-- 第一步：8 个类型，两列 -->
        <div v-if="step === 'pick'" class="nc-types">
          <div v-for="m in metas" :key="m.type" class="nc-type" @click="choose(m)">
            <span class="nc-type-ico"><ChannelIcon :type="m.type" :size="22" /></span>
            <div class="nc-type-body">
              <div class="nc-type-name">{{ m.label }}</div>
              <div class="nc-type-hint">{{ m.hint }}</div>
            </div>
          </div>
        </div>

        <!-- 第二步：教程 + 字段 + 事件 + 长度 -->
        <template v-else-if="meta">
          <div class="nc-tip"><b>怎么配：</b>{{ meta.tutorial }}</div>

          <div v-for="f in meta.fields" :key="f.key" class="field">
            <label>{{ f.label }}<span v-if="f.required" class="nc-req"> *</span></label>
            <input class="input" :type="f.secret ? 'password' : 'text'"
                   v-model="config[f.key]" :placeholder="f.placeholder" @input="err = ''" />
            <div v-if="f.help" class="help">{{ f.help }}</div>
          </div>

          <div class="nc-row">
            <span class="nc-label">什么时候通知</span>
            <label v-for="e in events" :key="e.key" class="nc-check">
              <input type="checkbox" :value="e.key" v-model="picked" />
              <span :title="e.hint">{{ e.label }}</span>
            </label>
          </div>

          <div class="nc-row">
            <span class="nc-label">内容长度</span>
            <label class="nc-check"><input type="radio" value="brief" v-model="verbosity" />简短（一行结论）</label>
            <label class="nc-check"><input type="radio" value="standard" v-model="verbosity" />标准（带站点与原因）</label>
          </div>
        </template>

        <div v-if="err" class="nc-pick-err">{{ err }}</div>
      </div>

      <div class="nc-pick-foot">
        <button v-if="step === 'config'" class="btn sm ghost" :disabled="busy" @click="back">返回</button>
        <span class="nc-pick-spacer"></span>
        <button class="btn sm" :disabled="busy" @click="requestClose">取消</button>
        <button v-if="step === 'config'" class="btn sm primary" :disabled="busy" @click="submit">
          {{ busy ? '添加中…' : '添加' }}
        </button>
      </div>
    </div>
  </div>
</template>
