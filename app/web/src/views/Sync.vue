<script setup>
import { computed, inject, onMounted, ref } from 'vue'
import { api, copyText } from '../api'

const toast = inject('toast')
const origin = location.origin
const saving = ref(false)
const syncing = ref(false)
const lastResult = ref('')
const showHelp = ref(false)

const s = ref({
  cookiecloudEnabled: true,
  cookiecloudServer: '',
  cookiecloudKey: '',
  cookiecloudPassword: '',
  cookiecloudCron: 'off',
  cookiecloudBlacklist: '',
  cookiecloudHeader: ''
})

onMounted(async () => {
  try {
    const d = await api.settings()
    s.value = {
      cookiecloudEnabled: d.cookiecloudEnabled !== false,
      cookiecloudServer: d.cookiecloudServer || origin + '/cc',
      cookiecloudKey: d.cookiecloudKey || '',
      cookiecloudPassword: d.cookiecloudPassword || '',
      // 默认值与上面的初始值统一为 off（之前这里回落成 daily，两处不一致）
      cookiecloudCron: d.cookiecloudCron || 'off',
      cookiecloudBlacklist: d.cookiecloudBlacklist || '',
      cookiecloudHeader: d.cookiecloudHeader || ''
    }
  } catch (e) { toast(e.message) }
})

const localURL = computed(() => origin + '/cc')

// 返回是否真的存成功，调用方（syncNow）据此决定要不要继续
async function save(silent) {
  saving.value = true
  try {
    await api.saveSettings({
      cookiecloudEnabled: s.value.cookiecloudEnabled,
      cookiecloudServer: s.value.cookiecloudServer,
      cookiecloudKey: s.value.cookiecloudKey,
      cookiecloudPassword: s.value.cookiecloudPassword,
      cookiecloudCron: s.value.cookiecloudCron,
      cookiecloudBlacklist: s.value.cookiecloudBlacklist,
      cookiecloudHeader: s.value.cookiecloudHeader
    })
    if (!silent) toast('已保存')
    return true
  } catch (e) {
    toast(e.message)
    return false
  } finally { saving.value = false }
}

// 顶部「启用本地 CookieCloud 服务」开关：切换即存，不用再往下找保存按钮。
// 存失败时把开关拨回去，界面状态与后端保持一致。
async function toggleEnabled() {
  const before = s.value.cookiecloudEnabled
  s.value.cookiecloudEnabled = !before
  if (!(await save(false))) s.value.cookiecloudEnabled = before
}

async function syncNow() {
  if (!s.value.cookiecloudKey || !s.value.cookiecloudPassword) {
    toast('先填用户 KEY 和解密秘钥')
    return
  }
  // 设置没存成功就不往下同步：否则会用旧的 KEY/秘钥去拉，报一个看不懂的错
  if (!(await save(true))) return
  syncing.value = true
  lastResult.value = ''
  try {
    const r = await fetch('./api/cc/sync', { method: 'POST' }).then(async x => {
      const j = await x.json()
      if (!x.ok) throw new Error(j.error || '同步失败')
      return j
    })
    lastResult.value = r.updated > 0 ? `已更新 ${r.updated} 个任务的 Cookie` : '没有需要更新的任务'
    toast(lastResult.value)
  } catch (e) {
    lastResult.value = '失败：' + e.message
    toast(e.message)
  } finally { syncing.value = false }
}

async function copyURL() {
  const ok = await copyText(localURL.value)
  toast(ok ? '已复制：' + localURL.value : '复制失败，请手动选中复制')
}
</script>

<template>
  <div style="max-width:760px">
    <div class="card card-pad" style="margin-bottom:12px">
      <div class="rule-row" style="padding-top:0">
        <div class="rule-meta">
          <div class="rule-name">启用本地 CookieCloud 服务</div>
          <div class="rule-hint">浏览器扩展把 Cookie 加密后传到这里，任务执行时自动取用。开关切换后立即保存。</div>
        </div>
        <div class="switch" :class="{ on: s.cookiecloudEnabled }" role="switch" :aria-checked="s.cookiecloudEnabled ? 'true' : 'false'" tabindex="0"
             @click="toggleEnabled" @keydown.enter.prevent="toggleEnabled" @keydown.space.prevent="toggleEnabled"></div>
      </div>
      <div v-if="s.cookiecloudEnabled" class="sync-url">
        <code>{{ localURL }}</code>
        <button class="btn sm" @click="copyURL">复制地址</button>

      </div>


    </div>

    <div class="card card-pad" style="margin-bottom:12px">
      <div class="form-grid">
        <div class="field span2">
          <label>服务器地址</label>
          <input class="input" v-model="s.cookiecloudServer" :placeholder="localURL" />
        </div>
        <div class="field">
          <label>用户 KEY</label>
          <input class="input" v-model="s.cookiecloudKey" placeholder="扩展生成" />
        </div>
        <div class="field">
          <label>解密秘钥</label>
          <input class="input" type="password" v-model="s.cookiecloudPassword" placeholder="扩展生成的密码" />
        </div>
        <div class="field">
          <label>自动同步</label>
          <select class="select" v-model="s.cookiecloudCron">
            <option value="off">关闭</option>
            <option value="daily">每天</option>
            <option value="weekly">每周</option>
          </select>
        </div>
        <div class="field">
          <label>黑名单</label>
          <input class="input" v-model="s.cookiecloudBlacklist" placeholder="google.com, github.com" />
        </div>
        <div class="field span2">
          <label>上传认证 Header<span class="muted small" style="font-weight:400">（可选）</span></label>
          <input class="input" v-model="s.cookiecloudHeader" placeholder="X-CookieCloud-Auth: 你的口令" />
        </div>
      </div>

      <div style="display:flex;align-items:center;gap:10px;margin-top:4px">
        <button class="btn primary" :disabled="syncing" @click="syncNow">{{ syncing ? '同步中…' : '立即同步' }}</button>
        <button class="btn" :disabled="saving" @click="save(false)">保存</button>
        <span v-if="lastResult" class="small" style="color:#2b5fa8">{{ lastResult }}</span>
      </div>
    </div>

    <div class="card card-pad" style="margin-bottom:12px">
      <div class="about-h">使用说明</div>
      <ol class="about-list" style="padding-left:18px;line-height:2">
        <li>安装扩展：<a href="https://github.com/easychen/CookieCloud/releases" target="_blank" rel="noopener">CookieCloud Releases</a>，Chrome / Edge / Firefox 都支持。</li>
        <li>打开扩展设置，里面会显示两串东西：<b>用户 KEY</b> 和 <b>密码</b>（有的版本叫「端到端加密密码」）。把这两串分别填到上面的输入框。</li>
        <li>扩展里的<b>服务器地址</b>填上面复制到的那串 <code>{{ localURL }}</code>，保存后点扩展里的「手动同步」。</li>
        <li>回到本页点「立即同步」，看到「已更新 N 个任务的 Cookie」就说明通了。</li>
        <li>之后建议把「自动同步」设成每天：你在浏览器里重新登录过站点，第二天任务会自动用上新 Cookie，不用再管。</li>
      </ol>
    </div>

    <div class="card card-pad">
      <div class="small" style="color:#5b626c;line-height:1.9">
        Cookie 在浏览器里就用秘钥加密，上传和存储的都是密文，没有秘钥解不开。
        解密只在本机内存里做，不写日志、不发往任何外部地址。
      </div>
    </div>
  </div>
</template>
