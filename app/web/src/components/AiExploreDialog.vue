// 「AI 帮我接入」发起弹窗：站点 URL + 凭据键值表单 + 可选备注。
// 提交走 POST /api/agent/explore，成功后把探索任务 id 交给父组件跳进度页。
// 未配置 AI（hasKey=false）时不显示表单，引导去设置页。
<script setup>
import { onMounted, onUnmounted, ref } from 'vue'
import { api } from '../api'

const emit = defineEmits(['close', 'submitted', 'go-settings'])

const checking = ref(true)
const hasKey = ref(null)                 // null = 还没查到配置
const url = ref('')
const note = ref('')
const creds = ref([{ name: 'cookie', value: '' }])
const busy = ref(false)
const err = ref('')
const dupId = ref('')                    // 409 时后端若带回进行中任务的 id，给「查看进度」用

onMounted(async () => {
  try {
    const d = await api.aiSettings()
    hasKey.value = d.hasKey === true
  } catch { hasKey.value = null }
  checking.value = false
})

function addRow() { creds.value.push({ name: '', value: '' }) }

function delRow(i) {
  if (creds.value.length > 1) creds.value.splice(i, 1)
}

async function submit() {
  if (busy.value) return
  const u = url.value.trim()
  if (!/^https?:\/\/.+/i.test(u)) { err.value = '请填写站点地址（以 http(s):// 开头）'; return }
  // 契约：credentials 是 {名称: 值} 的对象；空行跳过，写了一半的行算填错
  const credentials = {}
  for (const c of creds.value) {
    const k = String(c.name || '').trim()
    const v = String(c.value || '')
    if (!k && !v) continue
    if (!k || !v) { err.value = '凭据的名称和值要成对填写，不需要的那一行点 × 删掉'; return }
    credentials[k] = v
  }
  err.value = ''
  busy.value = true
  try {
    const r = await api.aiExploreStart({ url: u, credentials, note: note.value.trim() })
    emit('submitted', r.id)
  } catch (e) {
    if (e.status === 409) {
      dupId.value = (e.data && e.data.id) ? String(e.data.id) : ''
      err.value = e.message || '已有探索任务在跑，等它结束再发新的'
    } else {
      err.value = e.message || '提交失败'
    }
  } finally {
    busy.value = false
  }
}

function requestClose() {
  if (busy.value) return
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
    <div class="nc-pick-box ai-box" role="dialog" aria-modal="true">
      <div class="nc-pick-head">
        <span class="nc-pick-ico">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
            <path d="M12 3l1.9 5.4L19.5 10l-5.6 1.6L12 17l-1.9-5.4L4.5 10l5.6-1.6z" />
          </svg>
        </span>
        <div class="nc-pick-title">AI 帮我接入站点</div>
        <button class="nc-pick-x" title="关闭" @click="requestClose">
          <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
            <path d="M6 6l12 12M18 6L6 18" />
          </svg>
        </button>
      </div>

      <div class="nc-pick-body">
        <!-- 未配置 AI：先去设置页，不显示表单 -->
        <div v-if="!checking && hasKey === false" class="ai-guide-sm">
          <div class="ai-guide-sm-title">还没有配置 AI</div>
          <div class="ai-guide-sm-sub">
            AI 接入需要一个模型接口。先到「设置 → AI 配置」填好 Base URL、API Key 和模型名（如 deepseek-chat），再回来发起探索。
          </div>
          <button class="btn sm primary" @click="emit('go-settings')">去设置 AI 配置</button>
        </div>

        <template v-else>
          <div class="hint" style="margin:0 0 12px">
            填站点地址和登录凭据，AI 会访问站点、分析页面、生成接入规则并试跑一次，通常 1~2 分钟出结果。
          </div>

          <div class="field">
            <label>站点地址</label>
            <input class="input" v-model="url" placeholder="https://example.com" @input="err = ''" />
          </div>

          <div class="field" style="margin-bottom:8px">
            <div class="ai-cred-label">
              <span>登录凭据 <i class="ai-cred-i">（名称 + 值）</i></span>
              <button class="ai-cred-add" @click="addRow">+ 加一行</button>
            </div>
            <div v-for="(c, i) in creds" :key="i" class="ai-cred-row">
              <input class="input ai-cred-name" v-model="c.name" list="ai-cred-names"
                     placeholder="cookie" @input="err = ''" />
              <input class="input" v-model="c.value" placeholder="值" @input="err = ''" />
              <button v-if="creds.length > 1" class="ai-cred-del" title="删除这一行" @click="delRow(i)">
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                  <path d="M6 6l12 12M18 6L6 18" />
                </svg>
              </button>
              <span v-else class="ai-cred-hold"></span>
            </div>
            <datalist id="ai-cred-names">
              <option value="cookie" />
              <option value="token" />
              <option value="authorization" />
            </datalist>
            <div class="help">常用名称：cookie、token、authorization。凭据只保存在本机。</div>
          </div>

          <div class="field">
            <label>给 AI 的备注 <i class="ai-cred-i">（可选）</i></label>
            <textarea class="input ai-note" rows="2" v-model="note"
                      placeholder="例如：签到入口在会员中心，每天只能签一次"></textarea>
          </div>
        </template>

        <div v-if="err" class="nc-pick-err">
          {{ err }}
          <button v-if="dupId" class="btn sm" style="margin-top:8px" @click="emit('submitted', dupId)">
            查看进行中的任务
          </button>
        </div>
      </div>

      <div class="nc-pick-foot">
        <span class="nc-pick-spacer"></span>
        <button class="btn sm" :disabled="busy" @click="requestClose">取消</button>
        <button class="btn sm primary" :disabled="busy || hasKey === false" @click="submit">
          {{ busy ? '提交中…' : '开始探索' }}
        </button>
      </div>
    </div>
  </div>
</template>
