<script setup>
import { computed, inject, onMounted, ref, watch } from 'vue'
import { api } from '../api'
import { appVersion } from '../rulesAuto'
import { askConfirm } from '../confirm'
import ChannelIcon from '../components/ChannelIcon.vue'
import AddChannelDialog from '../components/AddChannelDialog.vue'

const toast = inject('toast')
const s = ref({
  concurrency: '2',
  notifyFailed: true,
  notifyWebhook: '',
  proxy: '',
  logRetention: '30',
  browserEnabled: false,
  version: ''
})
const emit = defineEmits(['go'])
const saving = ref(false)
const autoSaved = ref(false)
const testing = ref(false)
// 改动即存：代理是输入框，按字触发，用 700ms 防抖；首次加载不触发保存
let loaded = false
let saveTimer = null
// 代理测试结果就地展示，不再用 toast 一闪而过
const proxyTest = ref(null)
// 浏览器能力：来自 /api/overview 的 browser 块（后端"真起一次"才算 true）
const browserCap = ref(null)
const browserChecking = ref(false)

onMounted(async () => {
  try {
    s.value = { ...s.value, ...(await api.settings()) }
  } catch (e) { toast(e.message) }
  loaded = true
  loadBrowserCap()
})

// 「任务规则」区块已经删掉：规则条数/更新时间/立即更新在「任务大厅」顶栏都有，
// 设置里再放一份只会让人不知道该点哪个。规则更新的弹窗状态机仍由 rulesAuto 统一管。

// loadBrowserCap 读 /api/overview 里的 browser 块。
// 后端只有在"真的拉起一次浏览器并取回 DOM"后才会返回 capable=true，
// 所以这里显示的就是可信结果，不是猜的。
async function loadBrowserCap(force) {
  browserChecking.value = true
  try {
    // force=true 时带 ?probe=1：让后端丢弃缓存重新真起一次浏览器
    // （装完 chromium 不用重启进程；15 秒轮询路径绝不带这个参数）
    const r = await fetch('./api/overview' + (force ? '?probe=1' : '')).then(x => x.json())
    browserCap.value = r.browser || null
  } catch (e) {
    browserCap.value = null
  } finally {
    browserChecking.value = false
  }
}

// 浏览器开关只在点按钮时保存一次：下面的 deep watch 已经会对 s 的任何改动排队保存，
// 这里再 save() 会 PUT 两次。置位 skipSaveWatch 让随后那次 watch 跳过。
let skipSaveWatch = false
async function toggleBrowser() {
  skipSaveWatch = true
  s.value.browserEnabled = !s.value.browserEnabled
  await save()
  // 存完再探测：关掉时后端会直接报 browser_disabled
  loadBrowserCap()
}

async function save() {
  saving.value = true
  try {
    await api.saveSettings({
      autoUpdate: s.value.autoUpdate,
      updateTime: s.value.updateTime,
      concurrency: s.value.concurrency,
      proxy: s.value.proxy,
      logRetention: s.value.logRetention,
      browserEnabled: s.value.browserEnabled,
    })
    autoSaved.value = true
    setTimeout(() => { autoSaved.value = false }, 2000)
  } catch (e) {
    toast('保存失败：' + e.message)
  } finally {
    saving.value = false
  }
}

// 单个「保存设置」按钮改成改动即存：这个页面原来有两个保存按钮（全局 + 通知），
// 用户在通知区改完往下翻才能保存，很容易漏。现在改哪儿都立刻落库。
watch(s, () => {
  if (!loaded) return
  // toggleBrowser 已显式保存过这一次改动
  if (skipSaveWatch) { skipSaveWatch = false; return }
  clearTimeout(saveTimer)
  saveTimer = setTimeout(save, 700)
}, { deep: true })

// 通知的全局设置同样改动即存。
// 必须写在 notifyData 声明之后：watch 建立时会立刻执行一次 getter 收集依赖，
// 放在 const notifyData 前面会触发 TDZ（Cannot access 'notifyData' before initialization），
// 整个 setup 中断，静默时段 / 每小时上限 / 每日汇总的「改动即存」全部失效。
const notifyData = ref({ channels: [], settings: {}, metas: [], events: [] })
const openChannel = ref('')   // 当前展开配置的渠道 id
const addOpen = ref(false)    // 添加渠道弹窗
const adding = ref(false)     // 弹窗内「添加」提交中

watch(() => notifyData.value.settings, () => {
  if (!loaded) return
  clearTimeout(saveTimer)
  saveTimer = setTimeout(saveNotify, 700)
}, { deep: true })

// 强制重载：带上新参数，等于让浏览器/WebView 重新拉一次 index.html。
// 桌面客户端里没有 Ctrl+F5 的概念，升级后界面"看着没变"时点这个最省事。
function reloadUI() {
  const u = new URL(location.href)
  u.searchParams.set('v', Date.now().toString(36))
  location.replace(u.toString())
}

async function testProxy() {
  testing.value = true
  proxyTest.value = null
  try {
    const res = await fetch('./api/proxy/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ proxy: s.value.proxy })
    }).then(r => r.json())
    if (res.error) {
      proxyTest.value = { ok: false, text: res.error }
    } else {
      const ms = res.elapsedMs != null ? `${res.elapsedMs}ms` : '—'
      const ip = res.ip ? ` · 出口 IP ${res.ip}` : ''
      const via = res.via ? ` · 经 ${res.via}` : ''
      proxyTest.value = { ok: true, text: `连通正常 · ${ms}${ip}${via}` }
    }
  } catch (e) {
    proxyTest.value = { ok: false, text: '测试失败：' + (e.message || '请求出错') }
  } finally {
    testing.value = false
  }
}

const proxyHint = computed(() => s.value.proxy
  ? '所有任务的请求默认走这个代理。个别站点需要单独出口时，在任务大厅点开该站点单独设置。'
  : '留空表示直连。国内直连大部分站点没问题，被 Cloudflare 拦的站需要单独走代理。')

// 版本号只来自接口：优先用规则快照里的（与侧栏同源），页面还没拿到快照时用 settings 接口的值。
const shownVersion = computed(() => appVersion.value || s.value.version || '')

// ---------------- 通知 ----------------
// 渠道列表整体由后端下发（含每种渠道需要哪些字段、教程文案），前端只负责渲染，
// 这样以后加一个渠道只需要改后端 channelMetas()。
async function loadNotify() {
  try {
    const d = await fetch('./api/notify').then(r => r.json())
    // 兜底默认值：接口少给某个块时模板里的 v-model 不能因为 undefined 直接白屏
    notifyData.value = { channels: [], settings: {}, metas: [], events: [], ...(d || {}) }
  } catch (e) { /* 通知接口异常不该把整个设置页打挂 */ }
}
onMounted(loadNotify)

function metaOf(type) {
  return (notifyData.value.metas || []).find(m => m.type === type) || { fields: [], label: type, hint: '', tutorial: '' }
}

// Secret 类字段（sendkey/token/webhook/pass/key）后端下发的是脱敏串：前 6 位 + ***（如 SCT123***）。
// 用户没改就原样随 PUT 提交，后端自动还原成完整值；这里不做任何格式校验，只在脱敏串下方注明一句。
const MASKED_RE = /^.{0,6}\*{3}$/
function isMasked(v) { return MASKED_RE.test(String(v || '').trim()) }

// 一次 PUT 落库。channels 由调用方给：新增渠道时先把新数组拼好再存，
// 不能"先往列表里 push 一个空壳再保存"，那样点错一下就多一个空渠道。
async function saveNotifyWith(channels) {
  const r = await fetch('./api/notify', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ channels, settings: notifyData.value.settings })
  })
  if (!r.ok) {
    let msg = `保存失败（${r.status}）`
    try { const d = await r.json(); if (d && d.error) msg = d.error } catch (e) { /* 非 JSON 就沿用状态码 */ }
    throw new Error(msg)
  }
}

// 已有的「保存/启用/删除」沿用这个包装：失败只 toast，不把整个页面打挂
async function saveNotify() {
  try {
    await saveNotifyWith(notifyData.value.channels)
    return true
  } catch (e) {
    toast(e.message)
    return false
  }
}

async function saveAndToast() {
  if (await saveNotify()) toast('已保存')
}

async function toggleChannel(ch) {
  ch.enabled = !ch.enabled
  await saveNotify()
  toast(ch.enabled ? '已开启这个渠道' : '已关闭这个渠道')
}

// 弹窗点「添加」后才会走到这里：draft 是完整的 { type, name, config, events, verbosity }。
// 拼新数组 → 一次 PUT → reload → 展开新渠道的配置面板，方便用户马上核对/发测试。
async function addChannelDraft(draft) {
  adding.value = true
  try {
    await saveNotifyWith([...notifyData.value.channels, { id: '', enabled: true, ...draft }])
    await loadNotify()
    const list = notifyData.value.channels
    openChannel.value = list.length ? list[list.length - 1].id : ''
    addOpen.value = false
    toast('已添加，确认配置后点「保存」')
  } catch (e) {
    // 失败就留在弹窗里，用户填的东西不丢
    toast(e.message)
  } finally {
    adding.value = false
  }
}

// 导出成 JSON：换机或重装后一次导入，不用把 8 个渠道的 token 重新抄一遍
function exportNotify() {
  const blob = new Blob([JSON.stringify(notifyData.value.channels, null, 2)], { type: 'application/json' })
  const a = document.createElement('a')
  a.href = URL.createObjectURL(blob)
  a.download = 'renwutong-notify-' + new Date().toISOString().slice(0, 10) + '.json'
  a.click()
  URL.revokeObjectURL(a.href)
}

async function importNotify(e) {
  const f = e.target.files && e.target.files[0]
  if (!f) return
  try {
    const arr = JSON.parse(await f.text())
    if (!Array.isArray(arr)) throw new Error('格式不对：应该是渠道数组')
    notifyData.value.channels = arr
    await saveNotify()
    await loadNotify()
    toast(`已导入 ${arr.length} 个渠道`)
  } catch (err) {
    toast('导入失败：' + err.message)
  }
  e.target.value = ''
}

async function delChannel(idx) {
  const ch = notifyData.value.channels[idx]
  const ok = await askConfirm({
    title: '删除这个通知渠道？',
    message: `「${ch && (ch.name || ch.type)}」的配置（Webhook 地址、Token 等）会一起删掉。`,
    okText: '删除',
    danger: true
  })
  if (!ok) return
  notifyData.value.channels.splice(idx, 1)
  await saveNotify()
  toast('已删除')
}

async function testChannel(ch) {
  ch._testing = true
  ch._testMsg = ''
  try {
    const r = await fetch('./api/notify/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ channel: ch })
    }).then(x => x.json())
    ch._testOk = !r.error
    ch._testMsg = r.error ? r.error : '已发送，去手机上看看'
  } catch (e) {
    ch._testOk = false
    ch._testMsg = '发送失败：' + (e.message || '')
  } finally {
    ch._testing = false
  }
}

// ---------------- AI 配置 ----------------
// 与上面「改动即存」的全局设置刻意分开：API Key 有「留空 = 不修改已存值」的语义，
// 塞进 deep watch 自动保存会把空串当成"清空 Key"存进去，所以这块用显式「保存」按钮。
const ai = ref({ baseUrl: '', apiKey: '', model: '' })
const aiHas = ref({ hasKey: false })
const aiSaving = ref(false)
const aiTesting = ref(false)
const aiTestResult = ref(null)
const aiErr = ref('')
const aiClearing = ref(false)
// 模型列表：「获取模型」从 Base URL 拉回来，点一下填进模型名，不用去服务商文档里找再复制
const modelList = ref([])
const modelLoading = ref(false)
const modelErr = ref('')

onMounted(async () => {
  try {
    const d = await api.aiSettings()
    ai.value.baseUrl = d.baseUrl || ''
    ai.value.model = d.model || ''
    aiHas.value.hasKey = d.hasKey === true
    // 已经填过 Base URL 就顺手把模型列表拉回来（静默：拉不到不报错，用户点「获取模型」时才提示原因）
    if (ai.value.baseUrl) fetchModels(true)
  } catch (e) {
    aiErr.value = 'AI 配置读取失败：' + (e.message || '接口不可用')
  }
})

// silent=true：进页面时的自动拉取，失败不打扰；false：用户点了「获取模型」，失败要说明原因
async function fetchModels(silent) {
  if (modelLoading.value) return
  modelLoading.value = true
  if (!silent) modelErr.value = ''
  try {
    const r = await api.aiModels({ baseUrl: ai.value.baseUrl.trim(), apiKey: ai.value.apiKey })
    if (r && r.ok) {
      modelList.value = Array.isArray(r.models) ? r.models : []
      if (!modelList.value.length) modelErr.value = '这个服务返回了空的模型列表，请手动填写模型名'
    } else {
      modelList.value = []
      modelErr.value = (r && r.message) || '获取模型列表失败，请手动填写模型名'
    }
  } catch (e) {
    modelList.value = []
    modelErr.value = '获取失败：' + (e.message || '请求出错')
  } finally {
    modelLoading.value = false
  }
}
function pickModel(m) { ai.value.model = m }
// 换了 Base URL，旧列表就不对了，清掉等用户重新获取
watch(() => ai.value.baseUrl, () => { if (modelList.value.length) { modelList.value = []; modelErr.value = '' } })

async function saveAi() {
  aiSaving.value = true
  try {
    await api.aiSaveSettings({
      baseUrl: ai.value.baseUrl.trim(),
      apiKey: ai.value.apiKey,       // 空串 = 不修改已存值（契约）
      model: ai.value.model.trim()
    })
    ai.value.apiKey = ''
    const d = await api.aiSettings()
    aiHas.value.hasKey = d.hasKey === true
    toast('AI 配置已保存')
  } catch (e) {
    toast('保存失败：' + e.message)
  } finally {
    aiSaving.value = false
  }
}

// 清除已保存的 Key：saveAi 的契约是「apiKey 空串 = 不修改」，所以输入框留空永远清不掉，
// 必须单独走 DELETE。二次确认后发请求，成功再刷新 hasKey。
async function clearAiKey() {
  const ok = await askConfirm({
    title: '清除已保存的 API Key？',
    message: '清除后 AI 助手不能再用，直到重新填入新的 Key。Base URL 和模型名会保留。',
    okText: '清除',
    danger: true
  })
  if (!ok) return
  aiClearing.value = true
  try {
    // DELETE /api/settings/ai/key -> {ok}；走 api.js 与其它请求同一条路径
    await api.aiKeyClear()
    ai.value.apiKey = ''
    // 重新拉一遍：hasKey=false，baseUrl / model 保持不变
    const d = await api.aiSettings()
    aiHas.value.hasKey = d.hasKey === true
    ai.value.baseUrl = d.baseUrl || ai.value.baseUrl || ''
    ai.value.model = d.model || ai.value.model || ''
    toast('已清除 API Key')
  } catch (e) {
    toast(e.message)
  } finally {
    aiClearing.value = false
  }
}

async function testAi() {
  aiTesting.value = true
  aiTestResult.value = null
  try {
    const r = await api.aiTest({
      baseUrl: ai.value.baseUrl.trim(),
      apiKey: ai.value.apiKey,
      model: ai.value.model.trim()
    })
    aiTestResult.value = {
      ok: !!r.ok,
      text: (r.message || (r.ok ? '连接成功' : '连接失败')) +
        (r.latencyMs != null && r.latencyMs > 0 ? ` · ${r.latencyMs}ms` : '')
    }
  } catch (e) {
    aiTestResult.value = { ok: false, text: '测试失败：' + (e.message || '请求出错') }
  } finally {
    aiTesting.value = false
  }
}

</script>

<template>
  <div class="card card-pad" style="margin-bottom:12px">
    <div class="section-title with-icon" style="margin-top:0"><span class="t-ico"><svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c2.5 2.5 2.5 15 0 18M12 3c-2.5 2.5-2.5 15 0 18"/></svg></span>连接</div>
    <div class="setting-row">
      <div class="meta">
        <div class="name">全局代理</div>
        <div class="hint">{{ proxyHint }}</div>
      </div>
      <div style="display:flex;gap:6px;align-items:center">
        <input class="input" style="width:230px" v-model="s.proxy" placeholder="http://127.0.0.1:7890 或 socks5://…" />
        <button class="btn sm" :disabled="testing" @click="testProxy">{{ testing ? '测试中…' : '测试' }}</button>
      </div>
    </div>
    <!-- 测试结果就地显示：成功走绿色并带耗时，失败走红色带原因 -->
    <div v-if="proxyTest" class="proxy-result" :class="proxyTest.ok ? 'ok' : 'bad'">
      <span class="pr-dot"></span>{{ proxyTest.text }}
    </div>
  </div>

  <!-- AI 配置：配好后可在「任务大厅」/「我的任务」用「AI 帮我接入」 -->
  <div class="card card-pad" style="margin-bottom:12px">
    <div class="section-title with-icon" style="margin-top:0">
      <span class="t-ico"><svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M12 3l1.9 5.4L19.5 10l-5.6 1.6L12 17l-1.9-5.4L4.5 10l5.6-1.6z"/></svg></span>
      AI 配置
      <span style="margin-left:8px;font-size:11px;line-height:1;padding:3px 7px;border-radius:9px;background:var(--surface-2);color:var(--sub);font-weight:400">
        {{ aiHas.hasKey ? '已配置' : '未配置' }}
      </span>
    </div>
    <div class="hint" style="margin:-4px 0 12px">
      配好后可在「任务大厅」用「AI 帮我接入」：AI 访问站点、分析页面、生成接入规则并试跑。
      兼容 OpenAI 接口格式的服务商都可以（DeepSeek、Kimi、通义等）。
    </div>
    <div class="ai-form">
      <div class="field">
        <label>Base URL</label>
        <input class="input" v-model="ai.baseUrl" placeholder="https://api.deepseek.com/v1" />
      </div>
      <div class="field">
        <label>API Key</label>
        <div class="ai-key-row">
          <input class="input" type="password" v-model="ai.apiKey"
                 :placeholder="aiHas.hasKey ? '已配置，留空不修改' : 'sk-…'" />
          <button v-if="aiHas.hasKey" class="btn sm ghost" :disabled="aiClearing" @click="clearAiKey"
                  title="删除已保存的 Key">{{ aiClearing ? '清除中…' : '清除已保存的 Key' }}</button>
        </div>
      </div>
      <div class="field">
        <label>模型名</label>
        <div class="ai-key-row">
          <input class="input" v-model="ai.model" placeholder="deepseek-chat" />
          <button class="btn sm" :disabled="modelLoading || aiSaving" title="从 Base URL 拉取可用模型列表，点一下即可填入"
                  @click="fetchModels(false)">{{ modelLoading ? '获取中…' : '获取模型' }}</button>
        </div>
        <div v-if="modelErr" class="proxy-result bad" style="margin-top:6px"><span class="pr-dot"></span>{{ modelErr }}</div>
        <div v-if="modelList.length" class="ai-models">
          <span class="ai-models-label">{{ modelList.length }} 个可用模型，点选填入：</span>
          <button v-for="m in modelList" :key="m" type="button" class="chip" :class="{ active: m === ai.model }" @click="pickModel(m)">{{ m }}</button>
        </div>
      </div>
    </div>
    <div style="display:flex;gap:8px;align-items:center">
      <button class="btn sm primary" :disabled="aiSaving" @click="saveAi">{{ aiSaving ? '保存中…' : '保存' }}</button>
      <button class="btn sm" :disabled="aiSaving || aiTesting" @click="testAi">{{ aiTesting ? '测试中…' : '测试连接' }}</button>
    </div>
    <div v-if="aiTestResult" class="proxy-result" :class="aiTestResult.ok ? 'ok' : 'bad'" style="margin-top:8px">
      <span class="pr-dot"></span>{{ aiTestResult.text }}
    </div>
    <div v-if="aiErr" class="proxy-result bad" style="margin-top:8px">
      <span class="pr-dot"></span>{{ aiErr }}
    </div>
  </div>

  <div class="card card-pad" style="margin-bottom:12px">
    <div class="section-title with-icon" style="margin-top:0">
      <span class="t-ico"><svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="3" y="4" width="18" height="14" rx="2"/><path d="M3 9h18M8 21h8"/></svg></span>
      浏览器
      <span style="margin-left:8px;font-size:11px;line-height:1;padding:3px 7px;border-radius:9px;background:var(--surface-2);color:var(--sub);font-weight:400">
        {{ s.browserEnabled ? '已启用' : '未启用' }}
      </span>
    </div>
    <div class="hint" style="margin:-4px 0 12px">
      少数站点有 JS 防护，纯请求过不去，需要本机浏览器打开页面再判定。开启后会在需要时临时启动 Chromium，空闲 90 秒自动退出。
    </div>
    <div class="setting-row">
      <div class="meta">
        <div class="name">启用浏览器能力</div>
        <div class="desc">
          <template v-if="!s.browserEnabled">关闭时不启动任何浏览器进程，规则里的浏览器步骤会明确报「未启用」。</template>
          <template v-else-if="browserChecking">正在检测本机浏览器…</template>
          <template v-else-if="browserCap && browserCap.capable">
            可用：{{ browserCap.path }}（{{ browserCap.version }}）
          </template>
          <template v-else-if="browserCap">
            不可用：{{ browserCap.reason || '未知原因' }}。需要目标机安装 chromium，且可用内存 ≥ 1.2 GB。
          </template>
          <template v-else>尚未检测到结果。</template>
        </div>
      </div>
      <div style="display:flex;gap:8px;align-items:center">
        <button class="btn ghost sm" @click="loadBrowserCap(true)" :disabled="browserChecking">重新检测</button>
        <button class="btn" :class="{ ghost: !s.browserEnabled }" @click="toggleBrowser">
          {{ s.browserEnabled ? '停用' : '启用' }}
        </button>
      </div>
    </div>
    <div class="hint" style="margin:8px 0 0">
      注：浏览器以无沙箱模式运行（--no-sandbox），仅在本机回环地址上通信，不对外开放调试端口。
    </div>
  </div>

  <div class="card card-pad" style="margin-bottom:12px">
    <div class="section-title with-icon" style="margin-top:0">
      <span class="t-ico"><svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M18 8a6 6 0 1 0-12 0c0 7-3 8-3 8h18s-3-1-3-8"/><path d="M13.7 21a2 2 0 0 1-3.4 0"/></svg></span>
      推送
      <span style="margin-left:8px;font-size:11px;line-height:1;padding:3px 7px;border-radius:9px;background:var(--surface-2);color:var(--sub);font-weight:400">
        已启用 {{ notifyData.channels.filter(c => c.enabled).length }} / {{ notifyData.channels.length }} 个渠道
      </span>
    </div>
    <div class="hint" style="margin:-4px 0 12px">
      任务出问题时推到你手机上。默认什么都不推 —— 需要你自己加渠道、勾事件。同一任务同类问题 6 小时内只推一次，避免刷屏。
    </div>

    <!-- 渠道卡片 -->
    <div v-if="!notifyData.channels.length" class="empty" style="padding:18px">
      <div class="small">还没有通知渠道。点「+ 添加渠道」选一个：企业微信群机器人最省事，Telegram 最稳。</div>
    </div>
    <div v-for="(ch, idx) in notifyData.channels" :key="ch.id || idx" class="notify-card" :class="{ on: ch.enabled }">
      <div class="nc-head">
        <span class="nc-ico"><ChannelIcon :type="ch.type" :size="16" /></span>
        <div class="nc-meta">
          <div class="nc-name">{{ ch.name || metaOf(ch.type).label }}</div>
          <div class="nc-sub">{{ metaOf(ch.type).hint }}</div>
        </div>
        <span class="nc-state" :class="{ on: ch.enabled }">{{ ch.enabled ? '已开启' : '已关闭' }}</span>
        <button class="btn ghost sm" @click="toggleChannel(ch)">{{ ch.enabled ? '停用' : '启用' }}</button>
        <button class="btn ghost sm" @click="openChannel = openChannel === ch.id ? '' : ch.id">
          {{ openChannel === ch.id ? '收起' : '配置' }}
        </button>
      </div>

      <div v-if="openChannel === ch.id" class="nc-body">
        <div class="nc-tip">
          <b>怎么配：</b>{{ metaOf(ch.type).tutorial }}
        </div>
        <div v-for="f in metaOf(ch.type).fields" :key="f.key" class="field">
          <label>{{ f.label }}<span v-if="f.required" style="color:#d14343"> *</span></label>
          <input class="input" :type="f.secret ? 'password' : 'text'"
                 v-model="ch.config[f.key]" :placeholder="f.placeholder" autocomplete="new-password" />
          <div v-if="f.secret && isMasked(ch.config[f.key])" class="help nc-saved">已保存，留空则不修改（当前显示的是脱敏值）</div>
          <div v-if="f.help" class="help">{{ f.help }}</div>
        </div>

        <div class="nc-row">
          <span class="nc-label">什么时候通知</span>
          <label v-for="e in notifyData.events" :key="e.key" class="nc-check">
            <input type="checkbox" :value="e.key" v-model="ch.events" />
            <span :title="e.hint">{{ e.label }}</span>
          </label>
        </div>
        <div class="nc-row">
          <span class="nc-label">内容长度</span>
          <label class="nc-check"><input type="radio" value="brief" v-model="ch.verbosity" />简短（一行结论）</label>
          <label class="nc-check"><input type="radio" value="standard" v-model="ch.verbosity" />标准（带站点与原因）</label>
        </div>

        <div class="nc-actions">
          <button class="btn sm" :disabled="ch._testing" @click="testChannel(ch)">{{ ch._testing ? '发送中…' : '发一条测试' }}</button>
          <button class="btn sm primary" @click="saveAndToast">保存</button>
          <button class="btn sm ghost" style="margin-left:auto;color:#b33" @click="delChannel(idx)">删除这个渠道</button>
        </div>
        <div v-if="ch._testMsg" class="proxy-result" :class="ch._testOk ? 'ok' : 'bad'" style="margin-top:8px">
          <span class="pr-dot"></span>{{ ch._testMsg }}
        </div>
      </div>
    </div>

    <!-- 添加渠道 + 配置导出/导入（换机时不用重填 8 个渠道）。
         三个按钮单独一行，类型选择交给弹窗 —— 原来把 8 个卡片塞进这个 flex 里，
         卡片被挤成窄条，也是「点一下就建好一个空渠道」的来源。 -->
    <div class="nc-toolbar">
      <button class="btn sm" @click="addOpen = true">+ 添加渠道</button>
      <button class="btn sm ghost" :disabled="!notifyData.channels.length" @click="exportNotify">导出配置</button>
      <label class="btn sm ghost" style="margin:0;cursor:pointer">
        导入配置
        <input type="file" accept="application/json,.json" style="display:none" @change="importNotify" />
      </label>
    </div>

    <!-- 全局：静默时段 / 日报 / 限流 -->
    <div class="nc-global">
      <div class="setting-row">
        <div class="meta">
          <div class="name">静默时段</div>
          <div class="hint">这段时间不发通知（日报不受影响）。默认 23:00–07:00，避免半夜响。</div>
        </div>
        <div style="display:flex;align-items:center;gap:6px">
          <input class="input" style="width:88px" v-model="notifyData.settings.quietStart" placeholder="23:00" />
          <span class="muted">至</span>
          <input class="input" style="width:88px" v-model="notifyData.settings.quietEnd" placeholder="07:00" />
        </div>
      </div>
      <div class="setting-row">
        <div class="meta">
          <div class="name">每小时最多推送</div>
          <div class="hint">站点集体改版时会一次挂很多任务，限流比逐条发有用。</div>
        </div>
        <select class="select" style="width:110px" v-model.number="notifyData.settings.maxPerHour">
          <option :value="5">5 条</option><option :value="10">10 条</option>
          <option :value="20">20 条</option><option :value="50">50 条</option>
        </select>
      </div>
      <div class="setting-row">
        <div class="meta">
          <div class="name">每日汇总</div>
          <div class="hint">每天固定时间推一次「昨天怎么样」：执行次数、成功失败、失败最多的站点。</div>
        </div>
        <div style="display:flex;align-items:center;gap:8px">
          <input type="checkbox" v-model="notifyData.settings.dailyEnabled" />
          <input class="input" style="width:88px" v-model="notifyData.settings.dailyTime" :disabled="!notifyData.settings.dailyEnabled" placeholder="09:00" />
        </div>
      </div>
    </div>

    <AddChannelDialog
      v-if="addOpen"
      :metas="notifyData.metas"
      :events="notifyData.events"
      :busy="adding"
      @close="addOpen = false"
      @add="addChannelDraft"
    />
  </div>

  <div class="card card-pad" style="margin-bottom:12px">
    <div class="section-title with-icon" style="margin-top:0"><span class="t-ico"><svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M12 3 3 20h18z"/><path d="M12 9v5M12 17h.01"/></svg></span>系统</div>
    <div class="setting-row">
      <div class="meta">
        <div class="name">全局并发</div>
        <div class="hint">同时对外请求的任务数。调到 1 最保守，但任务多时会排队更久。</div>
      </div>
      <select class="select" style="width:100px" v-model="s.concurrency">
        <option value="1">1</option>
        <option value="2">2</option>
        <option value="3">3</option>
      </select>
    </div>
    <!-- 备份、日志保留、站点体检并进「系统」：它们和并发一样是程序级设置 -->
    <div class="setting-row">
      <div class="meta">
        <div class="name">备份</div>
        <div class="hint">导出「数据库快照 + 站点定义」，<b>不含密钥文件</b>。换机还原时必须同时提供 data/keyring，否则凭据全部不可解。</div>
      </div>
      <!-- 路径必须相对：绝对路径 /api/backup 在飞牛网关（页面在 /app/renwutong/）下会打到 fnOS 根 → 404 -->
      <a class="btn" href="./api/backup" download>导出备份</a>
    </div>
    <div class="setting-row">
      <div class="meta">
        <div class="name">日志保留</div>
        <div class="hint">超期自动清理，响应摘要硬截断 512 字节，避免日志把盘写满。</div>
      </div>
      <select class="select" style="width:110px" v-model="s.logRetention">
        <option value="7">7 天</option>
        <option value="30">30 天</option>
        <option value="90">90 天</option>
      </select>
    </div>
    <div class="setting-row">
      <div class="meta">
        <div class="name">刷新界面</div>
        <div class="hint">升级后页面看着没变化时点这里：会强制重新拉取前端文件，绕开客户端缓存。</div>
      </div>
      <button class="btn sm" @click="reloadUI">立即刷新</button>
    </div>
    <div class="setting-row">
      <div class="meta">
        <div class="name">站点体检</div>
        <div class="hint">看每个站点当前的状态：已验证 / 未接入 / 需处理，以及哪些站有可执行的任务入口。</div>
      </div>
      <button class="btn sm" @click="emit('go', 'verify')">打开站点体检</button>
    </div>
  </div>

  <div class="card card-pad">
    <div class="section-title with-icon" style="margin-top:0"><span class="t-ico"><svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><circle cx="12" cy="12" r="9"/><path d="M12 11v5"/><circle cx="12" cy="8" r=".6" fill="currentColor"/></svg></span>关于</div>
    <div class="setting-row">
      <div class="meta">
        <div class="name">任务通</div>
        <div class="hint">仅供个人学习与自用。请遵守各站点用户协议，账号异常风险自行承担。</div>
      </div>
      <span class="small muted">{{ shownVersion ? 'v' + shownVersion : '' }}</span>
    </div>
  </div>

  <div style="margin-top:12px;display:flex;justify-content:flex-end;align-items:center;gap:8px">
    <span v-if="autoSaved" class="small muted">已自动保存</span>
    <span v-else-if="saving" class="small muted">保存中…</span>
  </div>
</template>

<style scoped>
/* API Key / 模型名一行：输入框占满，按钮靠右；窄屏时按钮换行 */
.ai-key-row { display: flex; gap: 6px; align-items: center; }
.ai-key-row .input { flex: 1 1 0; min-width: 0; }
.nc-saved { color: var(--ok, #137a41); }
/* 模型列表：拉回来的模型名做成一排 chip，当前填的那个高亮 */
.ai-models { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; margin-top: 8px; }
.ai-models-label { font-size: 12px; color: var(--sub); margin-right: 2px; }
@media (max-width: 720px) {
  .ai-key-row { flex-wrap: wrap; }
  .ai-key-row .input { flex: 1 1 100%; }
}
</style>
