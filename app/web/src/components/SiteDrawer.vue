// 新增账号抽屉。两种进入方式：
// ① 任务大厅里点站点卡片 —— 外部把完整站点对象传进来（site）；
// ② 我的任务里点「+ 小号」—— 只传 prefillSiteId，组件自己去问一次站点详情，
//    跳过选站点这一步，直接进「填凭据 + 选任务」。
<script setup>
import { computed, inject, onMounted, onUnmounted, reactive, ref } from 'vue'
import QRCode from 'qrcode'
import { api, typeTone } from '../api'
import SiteAvatar from './SiteAvatar.vue'

const props = defineProps({
  site: { type: Object, default: null },
  // 预填站点：只传站点 id，组件自己去问一次详情，跳过选站点这一步
  prefillSiteId: { type: String, default: '' },
  startForm: { type: Boolean, default: true }
})
const emit = defineEmits(['close', 'saved', 'go'])
const toast = inject('toast')

const fetched = ref(null)
const loadingSite = ref(false)
const isPrefill = computed(() => !props.site && !!props.prefillSiteId)
const site = computed(() => props.site || fetched.value || {
  id: '', name: '', fields: [], tasks: [], taskKeys: []
})

const values = ref({})
const taskName = ref('')
// 单任务站点的执行设置（保持与上一版一致：一套时段/次数）
const runsPerDay = ref(1)
const preset = ref('08:00-22:00')
const customStart = ref('08:00')
const customEnd = ref('22:00')

const presets = [
  { k: '08:00-22:00', short: '白天', label: '白天 08:00 – 22:00（推荐）' },
  { k: '03:00-05:00', short: '凌晨', label: '凌晨 03:00 – 05:00' },
  { k: '05:00-07:00', short: '清晨', label: '清晨 05:00 – 07:00' },
  { k: '09:00-11:00', short: '上午', label: '上午 09:00 – 11:00' },
  { k: '01:00-03:00', short: '深夜', label: '深夜 01:00 – 03:00' },
  { k: '09:00-18:00', short: '工作时段', label: '工作时段 09:00 – 18:00' },
  { k: '19:00-23:00', short: '晚上', label: '晚上 19:00 – 23:00' },
  { k: 'custom', short: '自定义', label: '自定义时间…' }
]

const simLogin = ref(false)
// 走代理：只有用户在抽屉里主动拨过这个开关，提交时才会 PATCH 站点代理。
// 之前每次创建任务都无条件 PATCH {proxy: useProxy ? '' : '@direct'}，默认 false →
// 用户在站点级单独配好的代理一加账号就被悄悄覆盖成直连。
const useProxy = ref(false)
let proxyTouched = false
const submitting = ref(false)
const showFullDesc = ref(false)
const typeDefs = ref([])

// WorkBuddy 保号站点：账号通过 OAuth 扫码登录添加（不手填 Cookie、不读文件）
const isWorkbuddy = computed(() => site.value.id === 'workbuddy')
const wbState = ref('')         // 当前这次扫码登录的 state（有 TTL，刷新二维码时换新）
const wbAuthUrl = ref('')       // 授权登录页 URL，渲染成二维码
const wbQrDataUrl = ref('')     // authUrl 生成的 base64 二维码图片
const wbLoggedIn = ref(false)   // 是否已登录（拿到 token）
const wbNickname = ref('')      // 登录账号昵称，仅用于展示
const wbLoading = ref(false)    // 生成二维码 / 生成状态中
const wbPollTimer = ref(null)   // 轮询定时器，onUnmounted 清理

// 站点声明的任务与"已添加"的 key 都来自 /api/sites（后端算好下发）。
const specs = computed(() => site.value.tasks || [])
const addedKeys = computed(() => site.value.taskKeys || [])
const multiTask = computed(() => specs.value.length > 1)
// 「其它账号已经有这个任务」只是提示，不影响可选项：
// /api/sites 的 taskKeys 是"这个站点下所有账号"的并集，用来限制新账号选择是错的
// —— 第二个账号本来就可以勾「模拟登录」，之前被这个并集禁掉了。
const addedElsewhere = (k) => addedKeys.value.includes(k)

// 站点自带「模拟登录」任务时，抽屉里那个开关就该消失 —— 否则同一个概念两处入口，
// 用户会以为开关也能触发登录任务，实际它只给签到类任务加预热。
const hasLoginTask = computed(() => specs.value.some(s => s.type === 'login'))

// picks: key -> { on, runs, preset, cs, ce }
const picks = reactive({})

function typeDef(t) { return typeDefs.value.find(x => x.type === t) || null }

// 按任务类型的默认值初始化一条任务的时段与次数。
// 不在预设列表里的时段必须落到"自定义"，否则会静默保留上一个站点的值
// （领积分 05:00–07:00 就这样跑错过一次，别退回去）。
function makePick(type) {
  const d = typeDef(type)
  const win = (d && d.defaultWindow) || ['08:00', '22:00']
  const k = win[0] + '-' + win[1]
  return {
    on: false,
    runs: (d && d.defaultRuns) || 1,
    preset: presets.some(p => p.k === k) ? k : 'custom',
    cs: win[0],
    ce: win[1]
  }
}

// 每个任务的「配置」是否展开。默认收起：勾选即启用，不配置就走默认策略。
const openCfg = reactive({})

function toggleCfg(k) {
  openCfg[k] = !openCfg[k]
}

// 勾选/取消：取消时顺手收起面板
function onToggle(s, on) {
  ensurePick(s).on = on
  if (!on) openCfg[s.key] = false
}

// 收起后显示的策略摘要，例如「白天 08:00–22:00 · 每天 1 次」
function summaryOf(k) {
  const p = picks[k]
  if (!p) return ''
  const item = presets.find(x => x.k === p.preset)
  const span = p.preset === 'custom' ? `${p.cs}–${p.ce}` : p.preset.replace('-', '–')
  const head = item && item.k !== 'custom' ? item.short : '自定义'
  return `${head} ${span} · 每天 ${p.runs} 次`
}

function ensurePick(s) {
  if (!picks[s.key]) picks[s.key] = makePick(s.type)
  return picks[s.key]
}

function pickWin(p) {
  return p.preset === 'custom' ? [p.cs, p.ce] : p.preset.split('-')
}

const selectedKeys = computed(() =>
  specs.value.filter(s => picks[s.key] && picks[s.key].on).map(s => s.key))

function initPicks() {
  if (!multiTask.value) return
  const av = specs.value
  if (!av.length) return
  // 默认只勾"站点推荐的默认任务"，其余让用户自己按需勾 —— 一进来全勾上
  // 会让保活/模拟登录被无意识地跑起来。
  const def = av.find(s => s.isDefault) || av[0]
  av.forEach(s => {
    const p = ensurePick(s)
    p.on = s.key === def.key
  })
}

// 停止并清空轮询定时器
function stopWbPoll() {
  if (wbPollTimer.value) {
    clearInterval(wbPollTimer.value)
    wbPollTimer.value = null
  }
}

// 发起一次扫码登录：拿 state + authUrl，渲染二维码，并启动轮询
async function startWbLogin() {
  stopWbPoll()
  wbLoggedIn.value = false
  wbNickname.value = ''
  wbLoading.value = true
  try {
    const d = await api.workbuddyLoginStart()
    wbState.value = d.state
    wbAuthUrl.value = d.authUrl
    wbQrDataUrl.value = await QRCode.toDataURL(d.authUrl, { margin: 1, width: 220 })
    startWbPoll()
  } catch (e) {
    toast(e.message)
  } finally {
    wbLoading.value = false
  }
}

// 轮询登录结果，直到返回非 pending（成功拿到 token）
function startWbPoll() {
  stopWbPoll()
  wbPollTimer.value = setInterval(async () => {
    try {
      const d = await api.workbuddyLoginPoll(wbState.value)
      if (d && !d.pending) {
        stopWbPoll()
        // token 是敏感凭据，只序列化进 values.token（keyring 加密），不在界面明文展示
        values.value.token = JSON.stringify({
          accessToken: d.accessToken,
          refreshToken: d.refreshToken,
          expiresAt: d.expiresAt,
          uid: d.uid,
          nickname: d.nickname,
          enterpriseId: d.enterpriseId
        })
        wbNickname.value = d.nickname || d.uid || ''
        wbLoggedIn.value = true
      }
    } catch (e) {
      // 轮询失败（如 state 过期、网络抖动）不打断用户，保留二维码可手动刷新
    }
  }, 2500)
}

async function loadPrefilled() {
  loadingSite.value = true
  try {
    const d = await api.site(props.prefillSiteId)
    const info = d.site || {}
    fetched.value = {
      ...info,
      fields: d.fields || [],
      categoryText: d.categoryText || '',
      tasks: d.tasks || [],
      taskKeys: [],
      hasTask: true
    }
  } catch (e) {
    toast(e.message)
    emit('close')
  } finally {
    loadingSite.value = false
  }
}

onMounted(async () => {
  if (!props.site && props.prefillSiteId) await loadPrefilled()
  typeDefs.value = await api.taskTypes()
  initPicks()
  if (isWorkbuddy.value) startWbLogin()
  if (!multiTask.value) {
    const td = typeDef(specs.value[0] ? specs.value[0].type : '')
    if (td) {
      runsPerDay.value = td.defaultRuns || 1
      const k = td.defaultWindow[0] + '-' + td.defaultWindow[1]
      if (presets.some(p => p.k === k)) {
        preset.value = k
      } else {
        preset.value = 'custom'
        customStart.value = td.defaultWindow[0]
        customEnd.value = td.defaultWindow[1]
      }
    }
  }
  if (!taskName.value) {
    taskName.value = site.value.name + (site.value.hasTask ? ' 账号2' : '')
  }
})

onUnmounted(() => {
  stopWbPoll()
})

// 把「能力 + 验证状态」翻成一句用户能懂的话，避免填完 Cookie 才发现这站没有可执行任务
const verifyTitle = computed(() => {
  if (site.value.verifyStatus === 'verified') return '已验证'
  if (site.value.verifyStatus === 'blocked') return '需处理'
  if (site.value.verifyStatus === 'na') return '不适用'
  return site.value.capability === 'keepalive' ? '仅能保活' : '未接入'
})

const verifyHint = computed(() => {
  const s = site.value
  if (s.verifyStatus === 'blocked') return s.verifyNote || '站点拦截了普通请求，需要浏览器才能通过'
  if (s.verifyStatus === 'verified') return '已经用真实账号跑通过，可以放心添加'
  if (s.verifyStatus === 'na') return '这个站点由内置代码执行，不走验证；填好凭据后直接执行即可'
  if (s.capability === 'keepalive') {
    return '这个站点没有任务入口，只会访问首页维持活跃，不会产生实际收益'
  }
  return '这个站域名可以访问，但你还没在这里加账号。填上凭据跑一次，成功就会变成已验证'
})

const verifyTone = computed(() => {
  if (site.value.verifyStatus === 'blocked') return 'warn'
  if (site.value.verifyStatus === 'verified') return 'ok'
  return 'idle'
})

const isPT = computed(() => site.value.category === 'pt')
const host = computed(() => String(site.value.url || '').replace(/^https?:\/\//, '').replace(/\/$/, ''))
const siteURL = computed(() => site.value.url || (host.value ? 'https://' + host.value : ''))
const exists = computed(() => !!site.value.hasTask)

// 单任务站点仍有"模拟登录"开关（规则里没有 login 任务，只能靠开关加预热）
const showSimSwitch = computed(() => !multiTask.value && isPT.value && !hasLoginTask.value)

function toggleProxy() {
  useProxy.value = !useProxy.value
  proxyTouched = true
}

function submit() {
  if (isWorkbuddy.value) {
    if (!wbLoggedIn.value || !String(values.value.token || '').trim()) { toast('请先扫码登录'); return }
  } else {
    const missing = (site.value.fields || []).filter(f => f.required && !String(values.value[f.key] || '').trim())
    if (missing.length) { toast(`请填写「${missing[0].label}」`); return }
  }
  if (multiTask.value && !selectedKeys.value.length) { toast('请至少勾选一个任务'); return }
  doSubmit()
}

async function doSubmit() {
  submitting.value = true
  try {
    // WorkBuddy 站点：账号凭据是扫码登录拿到的 token（JSON 字符串），只建一个 checkin 任务
    if (isWorkbuddy.value) {
      const res = await api.createTask({
        siteId: site.value.id,
        // 账号名用登录拿到的 nickname，方便用户在「我的任务」里区分
        name: wbNickname.value || site.value.name,
        fields: { token: values.value.token },
        simulateLogin: false
      })
      toast('已添加。可在「我的任务」立即执行一次')
      emit('saved')
      const newId = (res && (res.id || (Array.isArray(res.ids) && res.ids[0]))) || null
      if (newId) emit('go', 'tasks', newId, 'all')
      else emit('go', 'tasks')
      return
    }

    const payload = {
      siteId: site.value.id,
      name: taskName.value.trim() || site.value.name,
      fields: values.value,
      simulateLogin: showSimSwitch.value ? simLogin.value : false
    }
    if (multiTask.value) {
      // 每条任务带自己的时段与次数：保活适合一天多次、签到一天一次，
      // 共用一个值必然错一头。批次级的 window/runs 不再下发。
      payload.tasks = selectedKeys.value.map(k => {
        const p = picks[k]
        const [ws, we] = pickWin(p)
        return { key: k, windowStart: ws, windowEnd: we, runsPerDay: Number(p.runs) || 1 }
      })
    } else {
      payload.windowStart = preset.value === 'custom' ? customStart.value : preset.value.split('-')[0]
      payload.windowEnd = preset.value === 'custom' ? customEnd.value : preset.value.split('-')[1]
      payload.runsPerDay = runsPerDay.value
    }
    const res = await api.createTask(payload)
    // 代理是站点级设置：仅当用户动过开关才写；开 = 跟随全局代理（空串），关 = 直连。
    // 不动就保持站点原有配置。失败要告诉用户，不能静默吞掉。
    if (proxyTouched) {
      try {
        const r = await fetch(`./api/sites/${site.value.id}`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ proxy: useProxy.value ? '' : '@direct' })
        })
        if (!r.ok) {
          let msg = `代理设置未保存（${r.status}）`
          try { const d = await r.json(); if (d && d.error) msg = '代理设置未保存：' + d.error } catch (e) { /* 非 JSON 沿用状态码 */ }
          toast(msg)
        }
      } catch (e) {
        toast('代理设置未保存：' + (e.message || '请求出错'))
      }
    }
    const n = multiTask.value ? selectedKeys.value.length : 1
    toast(n > 1 ? `已添加 ${n} 个任务，可在「我的任务」立即执行` : '已添加。可在「我的任务」立即执行一次')
    emit('saved')
    // 直接把用户带到「我的任务」并定位到刚建的那条：新加的任务排在列表哪个位置
    // 用户是猜不到的，不给定位就等于"加完了找不到"。
    const newId = (res && (res.id || (Array.isArray(res.ids) && res.ids[0]))) || null
    if (newId) emit('go', 'tasks', newId, 'all')
  } catch (e) {
    toast(e.message)
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div class="drawer-mask" @click.self="emit('close')">
    <div class="drawer drawer-wide">
      <div class="drawer-head">
        <div style="display:flex;gap:10px;align-items:flex-start;min-width:0">
          <SiteAvatar v-if="site.id" :id="site.id" :name="site.name" :category="site.category" :size="34" />
          <div style="min-width:0">
            <div style="font-weight:600;font-size:15px">{{ site.name || '加载中…' }}</div>
            <a v-if="siteURL" :href="siteURL" target="_blank" rel="noopener"
               style="font-size:12px;color:var(--brand);text-decoration:none">
              {{ host }} ↗
            </a>
          </div>
        </div>
        <button class="btn ghost sm" @click="emit('close')">关闭</button>
      </div>

      <div class="drawer-body">
        <div v-if="loadingSite" class="empty" style="padding:28px">加载中…</div>

        <template v-else>
          <div v-if="isPrefill" class="notice-soft">
            在「{{ site.name }}」下再加一个账号。凭据只属于这个账号，和已有账号互不影响。
          </div>

          <div class="drawer-block">
            <div class="small" style="color:#5b626c;line-height:1.7">
              {{ site.summary || '暂无简介' }}
              <a v-if="site.description" href="javascript:void(0)" style="margin-left:4px" @click="showFullDesc = !showFullDesc">
                {{ showFullDesc ? '收起' : '更多' }}
              </a>
            </div>
            <div v-if="showFullDesc" class="small" style="white-space:pre-wrap;margin-top:8px;color:#6b7280">{{ site.description }}</div>

            <div class="verify-strip" :class="verifyTone">
              <b>{{ verifyTitle }}</b>
              <span>{{ verifyHint }}</span>
            </div>
          </div>

          <div v-if="exists" class="notice-soft">
            这个站点已经有账号了。同一站点可以加多个账号，下面填的是<b>新增账号</b>的凭据，
            任务可以任意选 —— 不受已有账号影响。
          </div>

          <div class="drawer-block">
            <div class="drawer-block-title">① 账号凭据</div>

            <!-- WorkBuddy 保号站点：OAuth 扫码登录，拿到 token 自动回填，不手填凭据 -->
            <template v-if="isWorkbuddy">
              <div v-if="wbLoggedIn" class="wb-logged">
                <div class="wb-ok">已登录：{{ wbNickname }}</div>
                <div class="help">凭据已安全保存，无需手输。下方任务区可勾选「签到」。</div>
              </div>
              <template v-else>
                <div class="wb-qr">
                  <div v-if="wbLoading && !wbQrDataUrl" class="empty" style="padding:20px">生成二维码中…</div>
                  <img v-else-if="wbQrDataUrl" :src="wbQrDataUrl" alt="WorkBuddy 登录二维码" class="wb-qr-img" />
                </div>
                <div class="help" style="text-align:center">用 WorkBuddy 扫码登录，成功后自动填入凭据</div>
                <button type="button" class="btn ghost sm" style="margin:8px auto 0;display:block" @click="startWbLogin">刷新二维码</button>
              </template>
            </template>

            <template v-else>
              <div v-for="f in site.fields" :key="f.key" class="field">
                <label>{{ f.label }}<span v-if="f.required" style="color:var(--bad)"> *</span></label>
                <textarea v-if="f.type === 'textarea'" class="textarea" v-model="values[f.key]" :placeholder="f.placeholder"></textarea>
                <select v-else-if="f.type === 'select'" class="select" v-model="values[f.key]">
                  <option value="">请选择</option>
                  <option v-for="o in (f.options || [])" :key="o" :value="o">{{ o }}</option>
                </select>
                <!-- type 之前没绑定，声明成 password 的字段（cookie、站点密码）一直明文显示 -->
                <input v-else class="input" :type="f.type === 'password' ? 'password' : 'text'"
                       v-model="values[f.key]" :placeholder="f.placeholder || ''" autocomplete="off" />
                <div v-if="f.help" class="help">{{ f.help }}</div>
              </div>
            </template>
          </div>

          <!-- 多任务站点：勾选要跑哪几个，每条单独配次数与时段 -->
          <div v-if="multiTask" class="drawer-block">
            <div class="drawer-block-title">② 选择任务</div>
            <div class="task-pick">
              <div v-for="s in specs" :key="s.key" class="pick-card"
                   :class="{ 'is-on': picks[s.key] && picks[s.key].on }">
                <label class="pick-row">
                  <input type="checkbox" class="pick-box"
                         :checked="!!(picks[s.key] && picks[s.key].on)"
                         @change="onToggle(s, $event.target.checked)" />
                  <span class="tt" :class="'tt-' + typeTone(s.type)">{{ s.typeLabel }}</span>
                  <div class="pick-main">
                    <div class="pick-name">{{ s.name }}</div>
                    <div v-if="s.description" class="pick-desc">{{ s.description }}</div>
                    <div v-if="picks[s.key] && picks[s.key].on && !openCfg[s.key]" class="pick-sum">
                      {{ summaryOf(s.key) }}
                    </div>
                  </div>
                  <button v-if="picks[s.key] && picks[s.key].on" type="button" class="pick-cfg"
                          @click.prevent.stop="toggleCfg(s.key)">{{ openCfg[s.key] ? '收起' : '配置' }}</button>
                  <span v-if="addedElsewhere(s.key)" class="pick-tag">其它账号已有</span>
                </label>
                <div v-if="picks[s.key] && picks[s.key].on && openCfg[s.key]" class="pick-rule">
                  <div class="pr-item">
                    <span class="pr-label">每天</span>
                    <select class="select pr-sel" v-model.number="picks[s.key].runs">
                      <option :value="1">1 次</option>
                      <option :value="2">2 次</option>
                      <option :value="3">3 次</option>
                      <option :value="4">4 次</option>
                    </select>
                  </div>
                  <div class="pr-item">
                    <span class="pr-label">时段</span>
                    <select class="select pr-sel" style="width:190px" v-model="picks[s.key].preset">
                      <option v-for="p in presets" :key="p.k" :value="p.k">{{ p.label }}</option>
                    </select>
                  </div>
                  <div v-if="picks[s.key].preset === 'custom'" class="pr-item">
                    <input class="input pr-time" v-model="picks[s.key].cs" placeholder="08:00" />
                    <span class="muted">至</span>
                    <input class="input pr-time" v-model="picks[s.key].ce" placeholder="22:00" />
                  </div>
                  <button type="button" class="btn ghost sm pr-ok" @click="openCfg[s.key] = false">保存</button>
                </div>
              </div>
            </div>
          </div>

          <div class="drawer-block">
            <div class="drawer-block-title">{{ multiTask ? '③ 账号与网络' : '② 执行时段与次数' }}</div>

            <div v-if="!isWorkbuddy" class="field">
              <label>账号名</label>
              <input class="input" v-model="taskName" placeholder="便于区分多个账号，例如：主号 / 小号" />
              <div class="help">同一站点可以有多个账号，这个名字只用于你自己区分。</div>
            </div>

            <template v-if="!multiTask">
              <div class="field">
                <label>执行时段</label>
                <select class="select" v-model="preset">
                  <option v-for="p in presets" :key="p.k" :value="p.k">{{ p.label }}</option>
                </select>
                <div v-if="preset === 'custom'" style="display:flex;gap:8px;align-items:center;margin-top:8px">
                  <input class="input" style="width:104px" v-model="customStart" placeholder="03:00" />
                  <span class="muted">至</span>
                  <input class="input" style="width:104px" v-model="customEnd" placeholder="05:00" />
                </div>
                <div class="help">任务会在这个时段内随机挑时间执行，不会每天固定同一秒。</div>
              </div>

              <div class="field">
                <label>每天执行次数</label>
                <select class="select" style="width:150px" v-model.number="runsPerDay">
                  <option :value="1">1 次（多数站点够用）</option>
                  <option :value="2">2 次</option>
                  <option :value="3">3 次</option>
                  <option :value="4">4 次</option>
                </select>
                <div class="help">在时段内均分成几段各跑一次；次数越多越分散，也越容易被站点注意。</div>
              </div>
            </template>

            <div v-if="showSimSwitch" class="rule-row">
              <div class="rule-meta">
                <div class="rule-name">模拟登录</div>
                <div class="rule-hint">像真人一样先打开站点首页、停一下再执行，降低被判定为脚本的概率。PT 站建议开启。</div>
              </div>
              <div class="switch" :class="{ on: simLogin }" @click="simLogin = !simLogin"></div>
            </div>

            <div class="rule-row">
              <div class="rule-meta">
                <div class="rule-name">走代理</div>
                <div class="rule-hint">默认关闭。站点被拦截或你的网络直连不畅时再打开。不动这个开关就不会改动该站点已有的代理设置。</div>
              </div>
              <div class="switch" :class="{ on: useProxy }" role="switch" :aria-checked="useProxy ? 'true' : 'false'" tabindex="0"
                   @click="toggleProxy" @keydown.enter.prevent="toggleProxy" @keydown.space.prevent="toggleProxy"></div>
            </div>
          </div>
        </template>
      </div>

      <div class="drawer-foot">
        <button class="btn" @click="emit('close')">取消</button>
        <button class="btn primary" :disabled="submitting || loadingSite" @click="submit">
          {{ submitting ? '添加中…' : (isWorkbuddy ? '添加账号' : (multiTask ? (selectedKeys.length > 1 ? `添加 ${selectedKeys.length} 个任务` : '添加任务') : (exists ? '再添加一个账号' : '添加任务'))) }}
        </button>
      </div>
    </div>
  </div>
</template>
