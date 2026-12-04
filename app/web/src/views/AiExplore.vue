// 「AI 帮我接入」进度页 + 草稿确认页（一个视图，两段流程）。
//
// 路由：#/ai-explore/<任务id>（App.vue 支持一级子路径）。
// 行为：2s 轮询 GET /api/agent/explore/:id，running 持续轮询，done/failed 停止；
// done 且带 draft 时展示规则 YAML（lint 错误行标红）+ 试跑结果卡 + 加入/放弃。
//
// 设计基调：AI 成功率不会是 100%，failed 和「只能人工」都是正常产出，
// 平静呈现，不做成功庆祝 / 失败难堪的极端设计。
<script setup>
import { computed, inject, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, copyText, fmtTime } from '../api'
import { askConfirm } from '../confirm'

const props = defineProps({
  taskId: { type: String, default: '' }
})
const emit = defineEmits(['go'])
const toast = inject('toast')

// 步骤名与后端 app/internal/agent/types.go 的 Step* 常量保持一致，
// 否则 running 期间占位名与已完成步骤的真实名会两套文案并存。
const CANON = ['访问站点', '分析页面', '探测接口', '生成规则草稿', '验证草稿', '产出报告']

const loading = ref(true)
const st = ref(null)            // 最近一次 GET /api/agent/explore/:id 的响应
const errMsg = ref('')
const aiCfg = ref(null)         // GET /api/settings/ai（判断有没有配置过 AI）
const cfgErr = ref('')
const accepting = ref(false)
const acceptUnsupported = ref(false)
const copied = ref(false)

let timer = null
let stopped = false
let polling = false

// 未配置 → 整页引导（优先于一切流程）
const notConfigured = computed(() => !!(aiCfg.value && aiCfg.value.hasKey === false))

const running = computed(() => !!(st.value && st.value.status === 'running'))
const failed = computed(() => !!(st.value && st.value.status === 'failed'))
const draft = computed(() => (st.value && st.value.draft) || null)

// 时间线：后端给的步骤在前，running 时按固定六步补灰色的「待执行」占位
const steps = computed(() => {
  const got = ((st.value && st.value.steps) || []).slice(0, 8)
  const out = got.map((s, i) => ({
    name: s.name || CANON[i] || `步骤 ${i + 1}`,
    status: s.status || 'done',
    detail: s.detail || '',
    at: s.at || null
  }))
  if (running.value) {
    for (let i = out.length; i < CANON.length; i++) {
      out.push({ name: CANON[i], status: 'pending', detail: '', at: null })
    }
  }
  return out
})

const yamlLines = computed(() => ((draft.value && draft.value.yaml) || '').split('\n'))
const lintMap = computed(() => {
  const m = {}
  for (const l of ((draft.value && draft.value.lint) || [])) {
    if (l && l.line) m[l.line] = l.message
  }
  return m
})
const lintList = computed(() => (draft.value && draft.value.lint) || [])

// 试跑结果的五档配色：success 绿 / already 蓝 / not_login 橙 / manual 黄 / failed 红
const TRIAL_META = {
  success:   { cls: 'ok',    text: '试跑通过' },
  already:   { cls: 'info',  text: '今天已经签过了' },
  not_login: { cls: 'warn2', text: '凭据可能过期' },
  manual:    { cls: 'manual', text: '这个站只能人工签到' },
  failed:    { cls: 'bad',   text: '试跑未通过' }
}
const trialMeta = computed(() => {
  const t = draft.value && draft.value.trial
  return TRIAL_META[t && t.status] || { cls: 'manual', text: t ? t.status : '—' }
})

async function loadCfg() {
  try {
    aiCfg.value = await api.aiSettings()
  } catch (e) {
    cfgErr.value = e.message || '读取 AI 配置失败'
  }
}

async function poll() {
  if (stopped || polling || !props.taskId) return
  polling = true
  try {
    const d = await api.aiExploreGet(props.taskId)
    st.value = d
    loading.value = false
    if (d && d.status && d.status !== 'running') return // done / failed：停止轮询
  } catch (e) {
    // 任务可能已被清理或后端还没起来：停下来，别无限报错
    errMsg.value = e.message || '查询探索进度失败'
    loading.value = false
    return
  } finally {
    polling = false
  }
  if (!stopped) timer = setTimeout(poll, 2000)
}

onMounted(() => {
  loadCfg()
  if (props.taskId) poll()
  else loading.value = false
})

// hash 里换了任务 id（少见，但后退/前进会触发）：重置状态重新轮询
watch(() => props.taskId, (v) => {
  clearTimeout(timer)
  st.value = null
  errMsg.value = ''
  loading.value = !v
  acceptUnsupported.value = false
  if (v) poll()
})

onUnmounted(() => {
  stopped = true
  clearTimeout(timer)
})

async function copyYaml() {
  const okk = await copyText((draft.value && draft.value.yaml) || '')
  if (okk) {
    copied.value = true
    setTimeout(() => { copied.value = false }, 1600)
  } else {
    toast('复制失败，请手动选择文本复制')
  }
}

async function accept() {
  if (accepting.value || acceptUnsupported.value) return
  accepting.value = true
  try {
    await api.aiExploreAccept(props.taskId)
    toast('已加入任务库')
    emit('go', 'tasks')
  } catch (e) {
    if (e.status === 404 || e.status === 501) {
      // P0 后端可能没实现：置灰 + tooltip，别让用户反复点
      acceptUnsupported.value = true
      toast('后端还没开放「加入任务库」，等下个版本')
    } else {
      toast(e.message || '加入失败')
    }
  } finally {
    accepting.value = false
  }
}

async function discard() {
  const okk = await askConfirm({
    title: '放弃这份草稿？',
    message: 'AI 产出的规则不会保存，站点也不会进入任务库。之后想接入可以随时重新发起。',
    okText: '放弃草稿'
  })
  if (!okk) return
  toast('已放弃，草稿未保存')
  emit('go', 'tasks')
}
</script>

<template>
  <div>
    <!-- ① 未配置 AI：整页引导去设置 -->
    <div v-if="notConfigured" class="card card-pad">
      <div class="ai-guide">
        <span class="ai-guide-ico">
          <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
            <path d="M12 3l1.9 5.4L19.5 10l-5.6 1.6L12 17l-1.9-5.4L4.5 10l5.6-1.6z" />
          </svg>
        </span>
        <div class="ai-guide-title">先配置 AI，再让它帮你接入站点</div>
        <div class="ai-guide-sub">
          到「设置 → AI 配置」填一次 Base URL、API Key 和模型名（如 deepseek-chat），
          之后就能一键发起探索：AI 访问站点、分析页面、生成接入规则并试跑。
        </div>
        <div v-if="cfgErr" class="small muted" style="margin-bottom:10px">读取 AI 配置失败：{{ cfgErr }}</div>
        <button class="btn sm primary" @click="emit('go', 'settings')">去设置 AI 配置</button>
      </div>
    </div>

    <!-- ② 没带任务 id：空态 -->
    <div v-else-if="!taskId" class="card card-pad">
      <div class="empty" style="padding:26px">
        <div class="big">没有进行中的 AI 接入任务</div>
        <div class="small">到「任务大厅」或「我的任务」页点「AI 帮我接入」发起探索。</div>
        <div style="margin-top:12px"><button class="btn sm" @click="emit('go', 'sites')">去任务大厅</button></div>
      </div>
    </div>

    <template v-else>
      <!-- ③ 状态头 + 步骤时间线 -->
      <div class="card card-pad" style="margin-bottom:12px">
        <div v-if="loading" class="empty" style="padding:22px">正在获取探索进度…</div>
        <template v-else>
          <div class="ai-run-head">
            <span v-if="running" class="ai-spin"></span>
            <span v-else class="ai-run-dot" :class="failed ? 'bad' : 'ok'"></span>
            <div class="ai-run-title">
              {{ running ? 'AI 正在探索这个站点…' : (failed ? '这次没能自动接入' : '探索完成') }}
            </div>
            <span class="ai-run-id">任务 {{ taskId }}</span>
          </div>
          <div class="hint" style="margin:4px 0 10px">
            {{ running
              ? '通常会花 1~2 分钟。可以先去忙别的，页面会自动刷新进度。'
              : (failed
                ? 'AI 探索不会每次都成功，这是正常情况，原因见下。'
                : 'AI 已经产出接入草稿，请在下方确认。') }}
          </div>
          <div class="ai-steps">
            <div v-for="(s, i) in steps" :key="i" class="ai-step" :class="s.status">
              <span class="ai-ico" :class="s.status">
                <svg v-if="s.status === 'done'" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><path d="m5 13 4 4L19 7" /></svg>
                <span v-else-if="s.status === 'running'" class="ai-spin"></span>
                <svg v-else-if="s.status === 'failed'" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3"><path d="M6 6l12 12M18 6 6 18" /></svg>
                <span v-else class="ai-ico-empty"></span>
              </span>
              <div class="ai-step-main">
                <div class="ai-step-name">{{ s.name }}</div>
                <div v-if="s.detail" class="ai-step-detail">{{ s.detail }}</div>
              </div>
              <span v-if="s.at" class="ai-step-time">{{ fmtTime(s.at) }}</span>
            </div>
          </div>
          <div v-if="errMsg" class="proxy-result bad" style="margin-top:10px">
            <span class="pr-dot"></span>{{ errMsg }}
          </div>
        </template>
      </div>

      <!-- ④ 失败：平静说清原因，给两条出路 -->
      <div v-if="failed && st && st.error" class="card card-pad" style="margin-bottom:12px">
        <div class="ai-fail-card">
          <div class="ai-fail-title">失败原因</div>
          <div class="ai-fail-msg">{{ st.error }}</div>
          <div class="ai-fail-hint">
            常见原因：站点有 Cloudflare 等防护、需要代理出口、页面结构特殊。
            调整后可以重新发起；「任务大厅」里手动添加始终可用。
          </div>
          <div style="display:flex;gap:8px;margin-top:12px">
            <button class="btn sm" @click="emit('go', 'sites')">返回任务大厅</button>
            <button class="btn sm ghost" @click="emit('go', 'tasks')">返回我的任务</button>
          </div>
        </div>
      </div>

      <!-- ⑤ 草稿确认：YAML + lint + 试跑 + 加入/放弃 -->
      <div v-if="draft" class="card card-pad">
        <div class="section-title with-icon" style="margin-top:0">
          <span class="t-ico">
            <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7">
              <path d="M12 3l1.9 5.4L19.5 10l-5.6 1.6L12 17l-1.9-5.4L4.5 10l5.6-1.6z" />
            </svg>
          </span>
          确认接入草稿
        </div>
        <div class="hint" style="margin:-2px 0 12px">
          AI 的判断不一定全对。检查下面的规则和试跑结果，确认没问题再加入任务库。
        </div>

        <!-- 规则 YAML：等宽 + 行号 + lint 错误行标红 + 可复制 -->
        <div class="ai-yaml-box">
          <div class="ai-yaml-head">
            <span class="ai-yaml-title">规则草稿（YAML）</span>
            <button class="btn sm ghost" @click="copyYaml">{{ copied ? '已复制' : '复制' }}</button>
          </div>
          <pre class="ai-yaml"><span v-for="(ln, i) in yamlLines" :key="i" class="ai-yaml-line" :class="{ bad: !!lintMap[i + 1] }"><span class="ai-yaml-no">{{ i + 1 }}</span><span class="ai-yaml-code">{{ ln || ' ' }}</span></span></pre>
        </div>

        <!-- lint 结果 -->
        <div style="margin-top:10px">
          <template v-if="lintList.length">
            <div v-for="(l, i) in lintList" :key="i" class="ai-lint-item">
              <span class="no">第 {{ l.line }} 行</span>
              <span>{{ l.message }}</span>
            </div>
          </template>
          <div v-else class="ai-lint-empty">lint 检查无提示，草稿结构完整。</div>
        </div>

        <!-- 试跑结果卡 -->
        <div v-if="draft.trial" class="ai-trial" :class="trialMeta.cls" style="margin-top:12px">
          <div class="t1">
            <span class="ai-trial-dot"></span>{{ trialMeta.text }}
            <span v-if="draft.trial.status && draft.trial.status !== trialMeta.text"
                  class="ai-trial-tag">{{ draft.trial.status }}</span>
          </div>
          <div class="t2">{{ draft.trial.checkResult || '—' }}</div>
          <div v-if="draft.trial.detail" class="t3">{{ draft.trial.detail }}</div>
        </div>
        <div v-else class="hint" style="margin-top:12px">本次探索没有附带试跑结果。</div>

        <div style="display:flex;gap:8px;margin-top:14px;align-items:center">
          <button class="btn primary" :disabled="accepting || acceptUnsupported"
                  :title="acceptUnsupported ? '后端还没有开放「加入任务库」，等下个版本' : ''"
                  @click="accept">
            {{ accepting ? '加入中…' : '加入任务库' }}
          </button>
          <button class="btn ghost" @click="discard">放弃</button>
          <span class="small muted" style="margin-left:auto">加入后到「我的任务」里调整执行时间等细节。</span>
        </div>
      </div>
    </template>
  </div>
</template>
