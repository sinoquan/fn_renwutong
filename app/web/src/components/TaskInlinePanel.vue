<script setup>
// 行内展开面板：一条账号行下面展开的 TAB 区。
//
// 一个账号挂几条任务就有几个 TAB（异常任务排在前面），TAB 内容直接复用
// TaskDetailPanel —— 执行记录的合并/折叠/原文都在里面，这里不重写。
// 组件只负责「分 TAB + 头部两个按钮（编辑 / 收起）」，动作全部上抛给列表页。
import { computed, nextTick, ref, watch } from 'vue'
import TaskDetailPanel from './TaskDetailPanel.vue'

const props = defineProps({
  // 当前账号下"筛选后可见"的任务（顺序即组内顺序）
  tasks: { type: Array, default: () => [] },
  // 当前选中的任务 id；为空时回落到第一个 TAB
  activeId: { type: Number, default: null },
  categoryText: { type: String, default: '' },
  siteUrl: { type: String, default: '' },
  // 执行中标记（任务 id → bool），由列表页维护
  busy: { type: Object, default: () => ({}) },
  // 执行控制台状态，结构和抽屉里插槽用的一致；为 null 时不显示
  con: { type: Object, default: null }
})
const emit = defineEmits(['select', 'run', 'toggle', 'edit', 'remove', 'toast', 'close'])

// 与列表页 toneOfTask 同一套语义：失败红、需人工/凭据过期黄、成功绿、其它灰
function toneOf(t) {
  if (!t) return 'idle'
  if (t.ruleMissing || !t.enabled) return 'idle'
  const s = t.lastStatus
  if (s === 'failed' || s === 'cred_unreadable') return 'bad'
  if (s === 'not_login' || s === 'manual') return 'warn'
  if (!s) return 'idle'
  return 'ok'
}

// 与「我的任务」列表保持同一套归一化：签到类任务名统一显示「签到」
const SIGN_ALIASES = new Set(['每日签到','签到','每日打卡','每日打卡签到','提醒签到','每日任务','每日任务签到','打卡签到'])
function labelOf(t) {
  const raw = t.specName || t.taskKindLabel || t.taskKey || '任务'
  return SIGN_ALIASES.has(raw) ? '签到' : raw
}

// 异常任务优先，其余保持组内原顺序（分两趟收集，稳定，不重排正常项）
const tabs = computed(() => {
  const bad = []
  const rest = []
  for (const t of props.tasks) (toneOf(t) === 'bad' ? bad : rest).push(t)
  return bad.concat(rest)
})

const active = computed(() => tabs.value.find(t => t.id === props.activeId) || tabs.value[0] || null)

// 控制台自己滚到底：插槽内容渲染在本组件里，父组件的 conEl 指不到这里
const conEl = ref(null)
watch(() => (props.con && props.con.lines ? props.con.lines.length : 0), () => {
  nextTick(() => {
    if (conEl.value) conEl.value.scrollTop = conEl.value.scrollHeight
  })
})
</script>

<template>
  <div class="row-detail" @click.stop @pointerdown.stop>
    <!-- TAB：一个账号挂几条任务就有几个（异常任务排前面），点哪个下面就看哪个 -->
    <div v-if="tabs.length > 1" class="tabs">
      <button v-for="t in tabs" :key="t.id" class="tab"
              :class="['t-' + toneOf(t), { active: !!active && t.id === active.id }]"
              :title="labelOf(t)" @click="emit('select', t)">
        {{ labelOf(t) }}<i class="d" :class="toneOf(t)"></i>
      </button>
    </div>

    <div v-if="active" class="xp-body">
      <TaskDetailPanel :key="active.id" :task="active" :category-text="categoryText" :site-url="siteUrl"
                       headless :running="!!busy[active.id]"
                       @toast="(m) => emit('toast', m)" @run="emit('run', active)"
                       @refill="emit('edit', active)" @edit="emit('edit', active)"
                       @remove="emit('remove', active)" @toggle="emit('toggle', active)"
                       @close="emit('close')">
        <template #console>
          <div v-if="con && con.taskId === active.id">
            <div v-if="con.collapsed" class="tw-con-mini" @click="con.collapsed = false">
              上次执行 {{ con.summary }}
            </div>
            <div v-else ref="conEl" class="tw-con">
              <div v-for="(l, i) in con.lines" :key="i" class="tw-con-line" :class="l.tone">{{ l.text }}</div>
            </div>
          </div>
        </template>
      </TaskDetailPanel>
    </div>
  </div>
</template>

<style scoped>
/* 展开区外壳：灰底圆角框由 .row-wrap.open 提供，这里只负责内边距与分隔线（B 稿 .row-detail） */
.row-detail {
  background: transparent;
  border-top: 1px solid var(--line);
  padding: 12px 16px 14px 50px;
}

/* TAB：B 稿的"下划线 + 状态点"，选中项品牌色加粗 */
.tabs { display: flex; gap: 4px; border-bottom: 1px solid var(--line); margin-bottom: 10px; flex-wrap: wrap; }
.tab {
  border: 0; border-bottom: 2px solid transparent; background: none;
  padding: 5px 2px 7px; margin-right: 14px;
  font-size: 12.5px; font-family: inherit; color: var(--text-2); cursor: pointer;
  display: flex; align-items: center; gap: 6px; white-space: nowrap;
}
.tab:hover { color: var(--text); }
.tab.active { color: var(--brand); border-bottom-color: var(--brand); font-weight: 600; }
.tab .d { width: 6px; height: 6px; border-radius: 50%; background: #8A8F99; flex: 0 0 auto; }
.tab.t-ok .d { background: var(--ok); }
.tab.t-bad .d { background: var(--bad); }
.tab.t-warn .d { background: var(--warn); }
.tab.t-idle .d { background: #8A8F99; }

.xp-body { padding-top: 2px; }

/* 详情组件在行内不占满高度；动作已挪到详情右下角卡片，这里不再有独立动作条 */
:deep(.td-panel) { height: auto; }
:deep(.td-body) { overflow: visible; padding: 0; }
:deep(.td-acts-bar) { display: none; }
:deep(.tw-con), :deep(.tw-con-mini) { margin-left: 0; margin-right: 0; }
</style>
