// 「AI 助手」聊天页 UI 端到端自测：jsdom 加载 dist 产物（真实构建包），
// AI 接口走 aiMock 场景，断言聊天全流程 + 409 冲突 + 失败重试 + 未配置横幅 + 自建标签。
// 运行：node app/web/scripts/ai-ui-test.mjs  （先 npm run build，且根目录 npm i --no-save jsdom）
import fs from 'node:fs'
import path from 'node:path'
import { JSDOM, VirtualConsole } from 'jsdom'

const web = path.resolve(import.meta.dirname, '..')
const html = fs.readFileSync(path.join(web, 'dist/index.html'), 'utf8')
  .replace(/<script[^>]*type="module"[^>]*><\/script>/, '')
const bundle = fs.readFileSync(path.join(web, 'dist', fs.readFileSync(path.join(web, 'dist/index.html'), 'utf8').match(/assets\/index-[^"]+\.js/)[0]), 'utf8')

let pass = 0, failCount = 0
const assert = (name, cond, extra) => {
  if (cond) { pass++; console.log('  ok -', name) }
  else { failCount++; console.log('  FAIL -', name, extra !== undefined ? String(extra).slice(0, 300) : '') }
}
const sleep = (ms) => new Promise(r => setTimeout(r, ms))

const vc = new VirtualConsole()
const windowErrors = []
vc.on('jsdomError', (e) => { const m = String(e && e.message || e) + ' || ' + String(e && e.detail && e.detail.stack || '').split('\n').slice(0, 6).join(' ~ '); windowErrors.push(m); console.log('    [jsdom-err]', m.slice(0, 500)) })
vc.on('error', (m) => windowErrors.push(String(m)))
for (const k of ['log', 'warn', 'info', 'debug', 'error']) {
  vc.on(k, (...a) => {
    const s = a.map(x => String(x)).join(' ').slice(0, 600)
    if (/ initialization|Vue warn|error|Error|failed/i.test(s)) console.log('    [app-' + k + ']', s)
  })
}

const dom = new JSDOM(html, {
  url: 'http://localhost/',
  runScripts: 'dangerously',
  pretendToBeVisual: true,
  virtualConsole: vc,
  beforeParse(window) {
    // App.vue 顶层 matchMedia；聊天页/任务页可能用 scrollIntoView
    window.matchMedia = (q) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} })
    window.HTMLElement.prototype.scrollIntoView = function () {}
    // 所有真实后端接口都回空对象；AI 接口在 api.js 里先被 aiMock 拦下，走不到这里
    window.fetch = (input) => Promise.resolve({ ok: true, status: 200, text: async () => JSON.stringify({}) })
  }
})
const { window } = dom
const doc = window.document
window.addEventListener('error', (e) => { windowErrors.push('window.onerror: ' + e.message); console.log('    [err-stack]', e.error && e.error.stack ? e.error.stack.split('\n').slice(0, 8).join(' ~ ') : '') })
window.addEventListener('unhandledrejection', (e) => {
  const r = e.reason
  windowErrors.push('unhandledrejection: ' + (r && r.message || r))
  console.log('    [rej-stack]', r && r.stack ? String(r.stack).split('\n').slice(0, 8).join(' ~ ') : String(r).slice(0, 200))
})
window.addEventListener('hashchange', () => console.log('    [hash] ->', window.location.hash))

window.eval(bundle)

const text = () => doc.body.textContent
const find = (re, sel = 'button, a, span.chip') => [...doc.querySelectorAll(sel)].find(el => re.test((el.textContent || '').trim()))
function setVal(el, v) {
  el.value = v
  el.dispatchEvent(new window.Event('input', { bubbles: true }))
}
const setScenario = (v) => window.localStorage.setItem('aiMock', v)
const chatInput = () => doc.querySelector('.chat-input')
async function nav(hash) {
  window.location.hash = hash
  await sleep(450)
}
async function typeAndSend(msg) {
  setVal(chatInput(), msg)
  await sleep(80) // 等 Vue 把「发送」按钮从禁用态刷出来，否则同步 click 会被吞
  doc.querySelector('.chat-send').click()
  await sleep(700)
}

async function main() {
  await sleep(700) // 等首次挂载
  window.localStorage.removeItem('aiChatLast')

  // ---------- ① 导航：AI 助手在「首页」之后第二位 ----------
  const navItems = [...doc.querySelectorAll('.nav-item')]
  assert('侧栏第二项是 AI 助手', navItems.length >= 2 && navItems[1].textContent.trim().includes('AI 助手'), navItems.slice(0, 3).map(n => n.textContent.trim()))
  setScenario('chat-happy')

  // ---------- ② 欢迎态 ----------
  await nav('#/ai')
  assert('欢迎态大字', /把网站地址丢给我，我来帮你接入签到/.test(text()), text().slice(0, 200))
  assert('示例 chips', doc.querySelectorAll('.chat-chip').length === 3, doc.querySelectorAll('.chat-chip').length)
  assert('欢迎提示', /也可以问我别的站怎么接/.test(text()))

  // ---------- ③ 丢 URL → 开场引导 → 进度 ----------
  await typeAndSend('帮我接入 https://site-happy.example 的签到')
  assert('发起后进入会话 hash', /^#\/ai\/.+/.test(window.location.hash), window.location.hash)
  assert('用户气泡在右侧', !!doc.querySelector('.chat-bubble.user'), '')
  assert('AI 开场引导', /好嘞，我先去看看/.test(text()), text().slice(0, 300))
  assert('进度窄条出现（访问站点）', !!doc.querySelector('.chat-progress') && /访问站点/.test(text()), '')

  // ---------- ④ waiting：贴凭据 ----------
  await sleep(1900)
  assert('waiting 提示', /AI 在等你贴凭据/.test(chatInput().placeholder), chatInput().placeholder)
  assert('输入框可用', !chatInput().disabled)
  const credBtn = [...doc.querySelectorAll('.chat-mode')].find(b => b.textContent.trim() === '凭据')
  credBtn.click()
  await sleep(200)
  await typeAndSend('cookie=valid-cred-123')
  assert('已贴凭据气泡', /已贴凭据/.test(text()), text().slice(0, 300))

  // ---------- ⑤ 进度推进 → 草稿卡片 ----------
  await sleep(3600)
  assert('探测接口进度', /探测接口/.test(text()), '')
  await sleep(3600)
  assert('草稿卡片出现', !!doc.querySelector('.chat-draft') && /接入草稿/.test(text()), text().slice(0, 300))
  assert('YAML 折叠态（前 4 行）', /site: example/.test(text()))
  const foldBtn = find(/展开规则/)
  assert('折叠可展开', !!foldBtn)
  foldBtn.click()
  await sleep(200)
  const badNo = doc.querySelector('.ai-yaml-line.bad .ai-yaml-no')
  assert('lint 错误行标红在第 7 行', !!badNo && badNo.textContent.trim() === '7', badNo && badNo.textContent)
  assert('lint 明细', /第 7 行/.test(text()) && /timeout/.test(text()))
  assert('试跑卡 success 绿', !!doc.querySelector('.ai-trial.ok') && /签到成功 · 获得 5 积分/.test(text()))
  assert('草稿双按钮', !!find(/^加入我的任务$/) && !!find(/^生成投稿$/))

  // ---------- ⑥ accept 成功 → 确认消息 + 跳转链接 ----------
  find(/^加入我的任务$/).click()
  await sleep(1000)
  assert('确认气泡', !!doc.querySelector('.chat-confirm') && /已加入「我的任务」/.test(text()), text().slice(0, 400))
  assert('确认气泡带去我的任务链接', !!doc.querySelector('.cc-link'))
  assert('加入后「加入我的任务」消失', !find(/^加入我的任务$/))
  assert('加入后仍可生成投稿', !!find(/^生成投稿$/))

  // ---------- ⑦ contribute：投稿内容可复制 ----------
  find(/^生成投稿$/).click()
  await sleep(900)
  assert('投稿弹窗', !!doc.querySelector('.chat-contrib-box'), '')
  const contrib = doc.querySelector('.chat-contrib-text')
  assert('投稿内容', !!contrib && /任务通投稿/.test(contrib.value), contrib && String(contrib.value).slice(0, 80))
  assert('复制按钮', !!find(/复制全文/))
  find(/^关闭$/).click()
  await sleep(300)

  // ---------- ⑧ 确认链接跳我的任务 + 会话恢复 ----------
  doc.querySelector('.cc-link').click()
  await sleep(600)
  assert('确认链接跳我的任务', window.location.hash === '#/tasks', window.location.hash)
  await nav('#/ai') // 无参数：按 localStorage 最近会话恢复
  await sleep(900)
  assert('刷新后回到最近会话 hash', /^#\/ai\/chat/.test(window.location.hash), window.location.hash)
  assert('历史消息完整渲染', /好嘞，我先去看看|接入草稿/.test(text()), text().slice(0, 200))
  assert('已加入状态不再显示加入按钮', !find(/^加入我的任务$/))

  // ---------- ⑨ 409：已有会话进行中 ----------
  window.localStorage.removeItem('aiChatLast')
  setScenario('chat-409')
  await nav('#/ai')
  await sleep(400)
  await typeAndSend('帮我接入 https://conflict.example 的签到')
  assert('409 冲突横幅', /已有会话进行中/.test(text()), text().slice(0, 200))
  const resumeBtn = find(/继续那个会话/)
  assert('继续那个会话按钮', !!resumeBtn)
  resumeBtn.click()
  await sleep(1000)
  assert('跳到进行中的会话', /^#\/ai\/chat/.test(window.location.hash) && window.location.hash !== '#/ai', window.location.hash)
  assert('进行中会话的消息渲染', /好嘞，我先去看看|访问站点/.test(text()), text().slice(0, 200))

  // ---------- ⑩ failed + 重试 ----------
  window.localStorage.removeItem('aiChatLast')
  setScenario('chat-failed')
  await nav('#/ai')
  await sleep(400)
  const chip = [...doc.querySelectorAll('.chat-chip')][0]
  chip.click()
  await sleep(1000)
  assert('chip 点击即发送', /^#\/ai\/chat/.test(window.location.hash), window.location.hash)
  await sleep(1600)
  assert('waiting 等凭据', /AI 在等你贴凭据/.test(chatInput().placeholder), chatInput().placeholder)
  ;[...doc.querySelectorAll('.chat-mode')].find(b => b.textContent.trim() === '凭据').click()
  await sleep(200)
  await typeAndSend('cookie=will-fail')
  await sleep(7000)
  assert('失败卡平静呈现', /这次没能自动接入/.test(text()) && /Cloudflare/.test(text()), text().slice(0, 300))
  const retryBtn = find(/^重试$/)
  assert('重试按钮', !!retryBtn)
  retryBtn.click()
  await sleep(7000)
  assert('重试后产出草稿', !!doc.querySelector('.chat-draft') && !!find(/^加入我的任务$/), text().slice(0, 200))

  // ---------- ⑪ 未配置引导态 ----------
  window.localStorage.removeItem('aiChatLast')
  setScenario('unconfigured')
  await nav('#/ai')
  await sleep(400)
  assert('未配置横幅', /先配置 AI 再开始/.test(text()), text().slice(0, 200))
  assert('横幅去设置按钮', !!find(/去设置 AI 配置/))
  assert('未配置输入框禁用', chatInput().disabled === true)
  assert('未配置 chips 禁用', doc.querySelector('.chat-chip').disabled === true)
  find(/去设置 AI 配置/).click()
  await sleep(600)
  assert('引导跳设置页', window.location.hash === '#/settings', window.location.hash)

  // ---------- ⑫ 任务大厅「自建」标签 ----------
  setScenario('sites-userai')
  await nav('#/sites')
  const selfChip = find(/^自建/)
  assert('自建 chip 存在（分类最后）', !!selfChip, text().slice(0, 200))
  assert('自建 chip 计数', selfChip && selfChip.textContent.includes('2'), selfChip && selfChip.textContent)
  selfChip.click()
  await sleep(500)
  assert('自建筛选只显示 user_ai 站点', /AI 接入的示例站/.test(text()) && !/内置示例论坛/.test(text()) && !/规则库同步站/.test(text()), text().slice(0, 300))
  assert('共 2 个站点', /共 2 个站点/.test(text()))

  // ---------- ⑬ 我的任务：自建任务徽标 ----------
  await nav('#/tasks')
  await sleep(700)
  const vb = doc.querySelector('.vbadge')
  assert('自建任务徽标（待验证·橙）', !!vb && vb.classList.contains('warn') && /待验证/.test(vb.textContent), vb && vb.textContent)
  assert('非自建无徽标（只有一枚）', doc.querySelectorAll('.vbadge').length === 1, doc.querySelectorAll('.vbadge').length)

  // ---------- 全局：无未捕获异常 ----------
  const real = windowErrors.filter(e => !/Not implemented|Could not parse CSS|not implemented|before initialization/i.test(e))
  assert('无未捕获运行时错误', real.length === 0, real.join(' | ').slice(0, 500))

  console.log(`\nUI: ${pass} passed, ${failCount} failed`)
  process.exit(failCount ? 1 : 0)
}

main().catch(e => { console.error('UI test crashed:', e); process.exit(1) })
