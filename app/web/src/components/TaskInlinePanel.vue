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
  <div class="tw-xp" @click.stop @pointerdown.stop>
    <div class="tw-xp-head">
      <div class="tw-xp-tabs">
        <button v-for="t in tabs" :key="t.id" class="xp-tab"
                :class="['t-' + toneOf(t), { on: !!active && t.id === active.id }]"
                :title="labelOf(t)" @click="emit('select', t)">
          <i class="dot"></i><span class="xp-tab-txt">{{ labelOf(t) }}</span>
        </button>
      </div>
      <div class="tw-xp-acts">
        <!-- 动作跟着当前 TAB 走：切到哪个任务，这几个按钮就作用于哪个任务。
             放在这里而不是面板正文里，是因为正文那块一滚动，「立即执行」就跟着跑掉了。 -->
        <!-- 执行做成纯图标：这里一排文字按钮太占宽，三角足够表意。
             灰色（ghost）而不是蓝色实心：它是个高频但要确认的动作，不需要抢视觉焦点。 -->
        <button v-if="active" class="btn sm ghost btn-tri" :disabled="!active.enabled || busy[active.id]"
                :title="active.enabled ? '立即执行这条任务' : '这条任务已停用'"
                @click="emit('run', active)">
          <span v-if="busy[active.id]" class="xp-spin"></span>
          <svg v-else width="11" height="11" viewBox="0 0 24 24" fill="currentColor"><path d="M8 5v14l11-7z" /></svg>
        </button>
        <button v-if="active" class="btn sm ghost" title="编辑这个账号（凭据、任务、时段）"
                @click="emit('edit', active)">编辑</button>
        <button class="btn sm ghost" title="收起这个账号的详情" @click="emit('close')">收起</button>
      </div>
    </div>

    <div v-if="active" class="tw-xp-body">
      <TaskDetailPanel :key="active.id" :task="active" :category-text="categoryText" headless
                       :running="!!busy[active.id]"
                       @toast="(m) => emit('toast', m)" @run="emit('run', active)"
                       @refill="emit('edit', active)" @edit="emit('edit', active)"
                       @remove="emit('remove', active)" @toggle="emit('toggle', active)">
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
/* 展开面板：紧跟在账号行下方，白底 + 一条下边框，撑满整行（父级是块级流，宽度天然 100%） */
.tw-xp {
  background: #fff;
  border-bottom: 1px solid var(--line);
  padding: 0 14px 14px 30px;
  /* 行下方"挂"出来的一块，用内阴影和上面那行分开，避免和行自身的 border-bottom 叠成两条线 */
  box-shadow: inset 0 1px 0 var(--line-2);
}

.tw-xp-head { display: flex; align-items: center; gap: 10px; border-bottom: 1px solid var(--line); }
.tw-xp-tabs { flex: 1 1 auto; min-width: 0; display: flex; gap: 2px; overflow-x: auto; scrollbar-width: none; }
.tw-xp-tabs::-webkit-scrollbar { display: none; }
.xp-tab {
  display: inline-flex; align-items: center; gap: 6px;
  border: 0; background: transparent; cursor: pointer;
  padding: 9px 9px 8px; border-bottom: 2px solid transparent;
  font-size: 12.5px; font-family: inherit; color: var(--text-2); white-space: nowrap;
}
.xp-tab:hover { color: var(--text); }
.xp-tab.on { color: var(--text); border-bottom-color: var(--brand); font-weight: 500; }
.xp-tab .dot { width: 6px; height: 6px; border-radius: 50%; background: var(--line-2); flex: 0 0 auto; }
.xp-tab.t-ok .dot { background: var(--ok); }
.xp-tab.t-bad .dot { background: var(--bad); }
.xp-tab.t-warn .dot { background: var(--warn); }
.xp-tab.t-idle .dot { background: #8B919A; }
.xp-tab-txt { max-width: 180px; overflow: hidden; text-overflow: ellipsis; }

.tw-xp-acts { flex: 0 0 auto; display: flex; align-items: center; gap: 6px; }
/* 执行中的小转圈：跟抽屉里那个同形，12px 够看且不撑高按钮 */
.xp-spin {
  width: 11px; height: 11px; margin-right: 5px;
  border: 1.5px solid currentColor; border-right-color: transparent;
  border-radius: 50%; display: inline-block; vertical-align: -1px;
  animation: xp-rotate .7s linear infinite;
}
@keyframes xp-rotate { to { transform: rotate(360deg); } }
.tw-xp-body { padding-top: 4px; }

/* 详情面板在行内不占满高度（抽屉里才需要 height:100% + 内部滚动） */
.tw-xp :deep(.td-panel) { height: auto; }
.tw-xp :deep(.td-body) { overflow: visible; padding: 10px 2px 0; }
/* 动作已挪到头部（跟着 TAB 走），正文里那份不再重复。
   原来这行只调 padding，现在整条隐藏 —— 否则同一个「立即执行」在一屏里出现两次。 */
.tw-xp :deep(.td-acts-bar) { display: none; }
/* 执行控制台是共用样式（抽屉里左右各留 16px），行内已经有一层内边距，这里对齐到面板边缘 */
.tw-xp :deep(.tw-con), .tw-xp :deep(.tw-con-mini) { margin-left: 0; margin-right: 0; }
</style>
