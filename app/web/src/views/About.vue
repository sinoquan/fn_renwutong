<script setup>
import { inject, onMounted, ref } from 'vue'
import { api, copyText } from '../api'

const toast = inject('toast')
const version = ref('')
const qq = '2291230560'
const qqChat = `https://wpa.qq.com/msgrd?v=3&uin=${qq}&site=qq&menu=yes`
const wechatOK = ref(true)
const alipayOK = ref(true)

onMounted(async () => {
  try {
    const s = await api.settings()
    version.value = s.version || ''
  } catch (e) { /* 忽略 */ }
})

async function copyQQ() {
  const ok = await copyText(qq)
  toast(ok ? '已复制：' + qq : '复制失败，请手动选中')
}

const features = ['PT 保号', '多账号', '模拟登录', '失败重试', '实时日志', '站点巡检', 'CookieCloud 同步']
</script>

<template>
  <div class="about">
    <div class="card card-pad about-hero">
      <img :src="'logo.png'" alt="任务通" class="about-logo" />
      <div style="min-width:0">
        <div class="about-name">任务通 <span class="about-ver">{{ version || '开发版' }}</span></div>
        <div class="about-desc">
          把散落在各个网站的日常任务收进一个地方：PT 保号、论坛打卡、云盘签到、游戏领奖、AI 平台额度，
          一次配好，每天自动跑。
        </div>
        <div class="about-desc" style="margin-top:6px">
          支持模拟登录降低风控、失败自动重试、实时日志、每周站点巡检、CookieCloud 一键同步凭据。
          所有账号信息用本机主密钥加密，只存在你的 NAS 上，不上传任何服务器。
        </div>
        <div class="feat-row">
          <span v-for="f in features" :key="f" class="feat">{{ f }}</span>
        </div>
      </div>
    </div>

    <div class="card card-pad">
      <div class="about-row">
        <div>
          <div class="about-label">作者 QQ</div>
          <div class="about-value">{{ qq }}</div>
        </div>
        <div style="display:flex;gap:8px">
          <button class="btn sm" @click="copyQQ">复制</button>
          <a class="btn sm primary" :href="qqChat" target="_blank" rel="noopener">发起会话</a>
        </div>
      </div>
      <div class="about-row">
        <div>
          <div class="about-label">QQ 群</div>
          <div class="about-value small muted">待补充，可先加作者 QQ</div>
        </div>
      </div>
      <div class="about-row">
        <div>
          <div class="about-label">问题反馈</div>
          <div class="about-value small muted">请附站点名和失败提示，方便定位</div>
        </div>
      </div>
    </div>

    <div class="card card-pad">
      <div class="about-h">赞助</div>
      <div class="donate-story">
        <p>本软件完全免费、无内购的：没有会员、没有广告。所有账号凭据只加密保存在你自己的 NAS 上，不经过任何服务器。</p>
        <p>如果它对你有用，可以请小女子喝杯咖啡。你的支持，会变成下一个版本的更新。</p>
      </div>
      <div class="donate-codes">
        <div class="donate-item">
          <div class="donate-frame">
            <img v-if="wechatOK" :src="'/donate/wechat.png'" alt="微信" @error="wechatOK = false" />
            <div v-else class="donate-placeholder">微信<br /><span class="small">未放置图片</span></div>
          </div>
          <div class="donate-cap">微信</div>
        </div>
        <div class="donate-item">
          <div class="donate-frame">
            <img v-if="alipayOK" :src="'/donate/alipay.png'" alt="支付宝" @error="alipayOK = false" />
            <div v-else class="donate-placeholder">支付宝<br /><span class="small">未放置图片</span></div>
          </div>
          <div class="donate-cap">支付宝</div>
        </div>
      </div>
    </div>
  </div>
</template>
