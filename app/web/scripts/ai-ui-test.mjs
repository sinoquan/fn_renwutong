// 「AI 助手」聊天页 UI 端到端自测：jsdom 加载 dist 产物（真实构建包），
// AI 接口走 aiMock 场景，断言：首屏引导四卡 / 点卡即发 / 本地回显 / 过程步骤折叠展开 /
// Cookie 检测标签 / 排队 / 草稿卡 / accepted 卡 / error 卡技术详情折叠 / 历史删除 / 新对话 /
// 409 冲突 / 失败重试 / 未配置提示 / 回到 AI 页自动接上进行中的对话 + 思考过程实时显示 /
// 设置页获取模型列表，以及任务大厅、我的任务、设置页的其它前端回归。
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
async function typeAndSend(msg, wait = 700) {
  setVal(chatInput(), msg)
  await sleep(80) // 等 Vue 把「发送」按钮从禁用态刷出来，否则同步 click 会被吞
  doc.querySelector('.chat-send').click()
  await sleep(wait)
}
const tbBtn = (label) => find(new RegExp('^' + label + '$'), '.tb-right .btn')
const pageSub = () => ((doc.querySelector('.page-sub') || {}).textContent || '').trim()
const openHistory = async () => { tbBtn('历史').click(); await sleep(200) }
const histItems = () => [...doc.querySelectorAll('.chat-hist-item')]
const confirmOk = async (re) => {
  const b = [...doc.querySelectorAll('.confirm-box button')].find(x => re.test(x.textContent))
  if (b) b.click()
  await sleep(500)
  return !!b
}

async function main() {
  await sleep(700) // 等首次挂载
  window.localStorage.removeItem('aiChatLast')

  // ---------- ① 导航：AI 助手在「首页」之后第二位 ----------
  const navItems = [...doc.querySelectorAll('.nav-item')]
  assert('侧栏第二项是 AI 助手', navItems.length >= 2 && navItems[1].textContent.trim().includes('AI 助手'), navItems.slice(0, 3).map(n => n.textContent.trim()))
  setScenario('chat-happy')

  // ---------- ② 首屏引导：助手身份 + 一句话 + 4 张示例卡 ----------
  await nav('#/ai')
  assert('首屏：助手头像 + 身份', !!doc.querySelector('.chat-hero .chat-hero-avatar svg') && /你好，我是任务通助手/.test(text()), text().slice(0, 200))
  assert('首屏：一句话说明', /把网站发给我，告诉我你想自动做什么/.test(text()))
  const cards = [...doc.querySelectorAll('.chat-card')]
  assert('首屏：4 张示例卡', cards.length === 4 && cards.every(c => !c.disabled), cards.map(c => c.textContent.trim().slice(0, 20)))
  assert('示例卡文案', cards[0].textContent.includes('https://www.52pojie.cn/') && cards[1].textContent.includes('https://example.com') && cards[2].textContent.includes('这个网站怎么自动签到') && cards[3].textContent.includes('你能帮我做什么'), '')
  assert('首屏：没有会话条 / 状态徽标 / 消息凭据切换', !doc.querySelector('.chat-sessbar') && !doc.querySelector('.sess-badge') && !doc.querySelector('.chat-mode'), '')
  assert('顶栏副标题 = 新对话', pageSub() === '新对话', pageSub())
  assert('顶栏右侧「历史」「新对话」两个按钮', !!tbBtn('历史') && !!tbBtn('新对话') && tbBtn('历史').querySelector('svg'), '')
  assert('页面内不再有「新对话」标题/按钮', ![...doc.querySelectorAll('.chat-page button')].some(b => b.textContent.trim() === '新对话'), '')

  // ---------- ③ 点卡即发 + 本地立即回显 ----------
  cards[1].click()
  await sleep(60) // mock 260ms 才回 id：此刻只有本地回显
  const pend = doc.querySelector('.chat-row.user.pending .chat-bubble.user')
  assert('发送后立刻本地回显用户气泡（pending 半透明）', !!pend && pend.textContent.includes('https://example.com'), text().slice(0, 200))
  assert('回显期间输入框可用', !chatInput().disabled)
  await sleep(700)
  assert('发起后进入会话 hash', /^#\/ai\/.+/.test(window.location.hash), window.location.hash)
  assert('服务端落盘后本地回显退场（只剩一条用户气泡）', !doc.querySelector('.chat-row.user.pending') && doc.querySelectorAll('.chat-bubble.user').length === 1, doc.querySelectorAll('.chat-bubble.user').length)
  assert('AI 开场引导', /好嘞，我先去看看/.test(text()), text().slice(0, 300))
  const liveSteps = doc.querySelector('.chat-steps.live')
  assert('处理中：步骤行转圈 + 「正在处理」', !!liveSteps && !!liveSteps.querySelector('.chat-spin') && /正在处理：/.test(liveSteps.textContent) && /第 1 步/.test(liveSteps.textContent), liveSteps && liveSteps.textContent)
  assert('处理中：步骤明细自动展开', !!liveSteps.querySelector('.chat-steps-list'), liveSteps && liveSteps.textContent)
  assert('处理中：当前这一步转圈（没有已完成的勾）', !!liveSteps.querySelector('.chat-step.cur .chat-spin') && !liveSteps.querySelector('.chat-step.done'), liveSteps && liveSteps.textContent)
  assert('处理中：显示这一步已用时长', /已用 \d+ 秒/.test(liveSteps.textContent), liveSteps && liveSteps.textContent)
  assert('处理中：思考框实时显示服务端下发的 thinking', !!liveSteps.querySelector('.chat-think-body') && /先看看首页/.test(liveSteps.querySelector('.chat-think-body').textContent), liveSteps && liveSteps.textContent)
  assert('running 时输入框不禁用', !chatInput().disabled)
  assert('顶栏副标题 = 当前会话标题', /example\.com/.test(pageSub()), pageSub())

  // ---------- ④ waiting：步骤折叠成一行 + Markdown 基础渲染 ----------
  await sleep(1900)
  assert('waiting 提示', /AI 在等你贴凭据/.test(chatInput().placeholder), chatInput().placeholder)
  assert('输入框可用', !chatInput().disabled)
  const steps = doc.querySelector('.chat-steps')
  assert('步骤完成后自动收起（✓ 摘要 + 展开）', !!steps && !steps.classList.contains('live') && !!steps.querySelector('.chat-steps-check') && /访问站点 · 分析页面/.test(steps.textContent) && /展开$/.test(steps.querySelector('.chat-steps-toggle').textContent.trim()), steps && steps.textContent)
  assert('默认折叠：步骤明细不显示', !doc.querySelector('.chat-steps-list'), '')
  assert('跑完折叠后思考框不再显示', !doc.querySelector('.chat-think'), '')
  steps.querySelector('.chat-steps-head').click()
  await sleep(150)
  const stepRows = [...doc.querySelectorAll('.chat-step')]
  assert('展开显示每步名称与时间', stepRows.length === 2 && stepRows.every(r => r.querySelector('.chat-step-name').textContent && /\d{2}:\d{2}/.test(r.querySelector('.chat-step-time').textContent)), stepRows.map(r => r.textContent))
  steps.querySelector('.chat-steps-head').click()
  await sleep(150)
  assert('再点收起', !doc.querySelector('.chat-steps-list'), '')
  assert('AI 文本基础 Markdown（粗体）', !!doc.querySelector('.chat-bubble.ai b') && doc.querySelector('.chat-bubble.ai b').textContent === 'Cookie', '')
  assert('AI 消息带头像', doc.querySelectorAll('.chat-row.ai .chat-avatar svg').length >= 1, '')

  // ---------- ⑤ Cookie 检测标签 → 取消 → 再发走 credentials ----------
  // 形态判定：长说明、带分号/等号的网址都不算凭据；无空白的超长 token 才算
  const longDesc = '我想每天自动登录这个网站完成签到，'.repeat(16) // 320 字
  setVal(chatInput(), longDesc)
  await sleep(120)
  assert('超过 200 字的普通长说明不出凭据标签', !doc.querySelector('.chat-credtag'), 'len=' + longDesc.length)
  setVal(chatInput(), '帮我接入 https://www.52pojie.cn/home.php?mod=space;uid=1&do=profile 这个站点')
  await sleep(120)
  assert('带分号和等号的网址说明不出凭据标签', !doc.querySelector('.chat-credtag'), '')
  const rawToken = 'eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOjF9.abcdefghijklmnopqrstuvwxyz012345'
  setVal(chatInput(), rawToken)
  await sleep(120)
  assert('无空白的超长 token 仍出凭据标签', !!doc.querySelector('.chat-credtag'), '')
  const cookie = 'a_uid=12345; b_sid=abcdef; c_t=zzz'
  setVal(chatInput(), cookie)
  await sleep(120)
  const tag = doc.querySelector('.chat-credtag')
  assert('检测到 Cookie 标签', !!tag && /检测到 Cookie，将作为凭据发送/.test(tag.textContent), tag && tag.textContent)
  tag.querySelector('.chat-credtag-x').click()
  await sleep(120)
  assert('点 × 取消后标签消失（按普通文本发）', !doc.querySelector('.chat-credtag') && chatInput().value === cookie, '')
  setVal(chatInput(), cookie + ';') // 内容变了重新检测
  await sleep(120)
  assert('再次粘贴重新出现标签', !!doc.querySelector('.chat-credtag'), '')
  doc.querySelector('.chat-send').click()
  await sleep(800)
  assert('凭据作为 credentials 发送（服务端识别为 Cookie，原文不进消息）', /已发送凭据：Cookie/.test(text()) && !text().includes('abcdef'), text().slice(0, 400))

  // ---------- ⑥ running 时继续输入 → 排队，结束后自动发出 ----------
  await typeAndSend('第二条消息', 150)
  assert('排队：本地立即回显', [...doc.querySelectorAll('.chat-row.user.pending .chat-bubble.user')].some(b => b.textContent.includes('第二条消息')), text().slice(0, 300))
  assert('排队提示', /已排队 1 条/.test(text()), text().slice(0, 300))
  await sleep(6500) // 4s 出草稿 ready → 轮询停 → 队列自动发出 → 第二轮开始
  assert('排队消息已自动发出（回显退场、提示消失）', !/已排队/.test(text()) && [...doc.querySelectorAll('.chat-row.user:not(.pending) .chat-bubble.user')].some(b => b.textContent.includes('第二条消息')), text().slice(0, 300))
  assert('排队发出后会话重新进入处理中', !doc.querySelector('.chat-row.user.pending'), '')
  await sleep(4500) // 第二轮 4s 后再次 ready

  // ---------- ⑦ 草稿卡片 ----------
  const draft = doc.querySelector('.chat-draft')
  assert('草稿卡：规则名 + 站点', !!draft && /Example 每日签到/.test(draft.querySelector('.chat-draft-name').textContent) && /example\.com/.test(draft.querySelector('.chat-draft-site').textContent), draft && draft.textContent.slice(0, 120))
  assert('试跑结论徽标（success 绿）+ 一句结论', !!draft.querySelector('.chat-trial-badge.ok') && /试跑通过/.test(draft.textContent) && /签到成功 · 获得 5 积分/.test(draft.querySelector('.chat-draft-conclusion').textContent), draft.textContent.slice(0, 200))
  assert('YAML 默认收进「查看规则」', !doc.querySelector('.chat-yaml') && !!find(/^查看规则$/), '')
  find(/^查看规则$/).click()
  await sleep(150)
  const badNo = doc.querySelector('.chat-yaml-line.bad .chat-yaml-no')
  assert('展开规则：YAML + lint 错误行标红第 7 行', !!badNo && badNo.textContent.trim() === '7' && /第 7 行/.test(text()) && /timeout/.test(text()), badNo && badNo.textContent)
  assert('规则带复制按钮', !!doc.querySelector('.chat-yaml-copy'), '')
  assert('草稿主次按钮：加入我的任务 / 生成投稿', !!find(/^加入我的任务$/) && !!find(/^生成投稿$/), '')
  assert('无独立失败卡', !doc.querySelector('.ai-fail-card'), '')

  // ---------- ⑧ accept → 按钮变「已加入」+ 绿色成功卡（不重复确认气泡） ----------
  find(/^加入我的任务$/).click()
  await sleep(1200)
  const okCard = doc.querySelector('.chat-ok-card')
  assert('accepted 成功卡：后端 text（已加入「我的任务」+ 任务编号）+ 去我的任务调整', !!okCard && /已加入「我的任务」，并创建了每日任务 #\d+/.test(okCard.textContent) && !/ruleId/.test(okCard.textContent) && /去我的任务调整/.test(okCard.textContent), okCard && okCard.textContent)
  assert('主按钮变「已加入」+ 去我的任务', !!doc.querySelector('.chat-accepted-btn') && /已加入/.test(doc.querySelector('.chat-accepted-btn').textContent) && /去我的任务/.test(doc.querySelector('.chat-accepted-btn').textContent), '')
  assert('不重复弹确认气泡 / 旧确认气泡（成功提示只出现一次）', !doc.querySelector('.chat-confirm') && [...doc.querySelectorAll('.chat-page *')].filter(e => e.children.length === 0 && /已加入「我的任务」/.test(e.textContent)).length === 1, '')
  assert('加入后「加入我的任务」按钮消失、仍可生成投稿', !find(/^加入我的任务$/) && !!find(/^生成投稿$/), '')

  // ---------- ⑨ contribute：投稿内容可复制 ----------
  find(/^生成投稿$/).click()
  await sleep(900)
  assert('投稿弹窗', !!doc.querySelector('.chat-contrib-box'), '')
  const contrib = doc.querySelector('.chat-contrib-text')
  assert('投稿内容', !!contrib && /任务通投稿/.test(contrib.value), contrib && String(contrib.value).slice(0, 80))
  assert('复制按钮', !!find(/复制全文/))
  find(/^关闭$/).click()
  await sleep(300)

  // ---------- ⑩ 成功卡链接跳我的任务 + 不带 id 的 #/ai 回到首屏引导 ----------
  const lastChatHash = window.location.hash // 当前会话地址，后面用它模拟"刷新回到同一会话"
  doc.querySelector('.chat-ok-card .chat-link').click()
  await sleep(600)
  assert('成功卡链接跳我的任务', window.location.hash === '#/tasks', window.location.hash)
  await nav('#/ai') // 无参数：即使有历史会话，也停在首屏引导，不自动跳进上一次对话
  await sleep(900)
  assert('打开 AI 助手停在首屏引导（不自动跳进最近会话）', window.location.hash === '#/ai', window.location.hash)
  assert('首屏有引导语和示例卡', /你好，我是任务通助手/.test(text()) && doc.querySelectorAll('.chat-card').length >= 4, text().slice(0, 200))
  await nav(lastChatHash) // 等同于刷新：地址栏带会话 id
  await sleep(900)
  assert('带会话 id 的地址回到同一会话', lastChatHash === window.location.hash, window.location.hash)
  assert('历史消息完整渲染（步骤折叠摘要仍在）', /好嘞，我先去看看|Example 每日签到/.test(text()) && /访问站点 · 分析页面/.test(text()), text().slice(0, 200))
  assert('已加入状态不再显示加入按钮', !find(/^加入我的任务$/))
  assert('顶栏标题来自会话列表', /example\.com/.test(pageSub()), pageSub())

  // ---------- ⑪ 历史下拉：列表 / 切换 idle 会话 / error 卡技术详情折叠 ----------
  window.localStorage.removeItem('aiChatLast')
  setScenario('chat-list')
  await nav('#/ai')
  await sleep(400)
  await openHistory()
  assert('历史下拉展开', !!doc.querySelector('.chat-hist-panel'), '')
  let items = histItems()
  assert('历史列表含 4 条预置会话 + 相对时间', items.length >= 4 && items.every(i => /前|刚刚|天/.test(i.querySelector('.chat-hist-time').textContent)), items.map(i => i.textContent.slice(0, 30)))
  assert('历史项状态小圆点：绿 ready/accepted、红 failed、灰 idle', !!items.find(i => i.textContent.includes('52pojie')).querySelector('.chat-dot.ok') && !!items.find(i => i.textContent.includes('领积分')).querySelector('.chat-dot.bad') && !!items.find(i => i.textContent.includes('怎么自动签到')).querySelector('.chat-dot.idle'), items.map(i => i.querySelector('.chat-dot').className))
  assert('每项 hover 出现删除 ×', items.every(i => !!i.querySelector('.chat-hist-del')), '')
  const idleItem = items.find(i => i.textContent.includes('怎么自动签到'))
  idleItem.click()
  await sleep(900)
  assert('切换到 idle 会话：hash + 顶栏标题', /^#\/ai\/.+/.test(window.location.hash) && /怎么自动签到/.test(pageSub()), pageSub())
  assert('idle 会话：AI 引导语渲染、不在转圈、输入框可用', /把网站地址发我/.test(text()) && !doc.querySelector('.chat-typing') && !chatInput().disabled, text().slice(0, 200))
  await openHistory()
  assert('当前会话高亮', histItems().some(i => i.classList.contains('cur') && i.textContent.includes('怎么自动签到')), '')
  const failItem = histItems().find(i => i.textContent.includes('领积分'))
  failItem.click()
  await sleep(900)
  const errCard = doc.querySelector('.chat-err-card')
  assert('error 卡：标题 + 人话 detail', !!errCard && /站点有防护验证/.test(errCard.querySelector('.chat-err-title').textContent) && /拦在了验证页/.test(errCard.querySelector('.chat-err-detail').textContent), errCard && errCard.textContent.slice(0, 200))
  assert('技术详情默认折叠，页面看不到报错原文', !doc.querySelector('.chat-err-tech') && !/invalid character|exit status/.test(text()), '')
  assert('不再单独渲染失败卡', !doc.querySelector('.ai-fail-card') && !/这次没能自动接入/.test(text()), '')
  assert('卡片右侧有「重试」', !!errCard.querySelector('.chat-err-card > .btn') && /重试/.test(errCard.textContent), '')
  errCard.querySelector('.chat-err-toggle').click()
  await sleep(150)
  assert('展开技术详情', /invalid character/.test((doc.querySelector('.chat-err-tech') || {}).textContent || ''), '')
  assert('顶栏标题 = 失败会话标题', /领积分/.test(pageSub()), pageSub())

  // ---------- ⑫ 历史删除：确认后从列表移除；删当前会话回欢迎态 ----------
  await openHistory()
  const before = histItems().length
  histItems().find(i => i.textContent.includes('领积分')).querySelector('.chat-hist-del').click()
  await sleep(250)
  assert('删除前弹确认框', !!doc.querySelector('.confirm-box') && /删除/.test(doc.querySelector('.confirm-box').textContent), '')
  const removed = await confirmOk(/^删除$/)
  await sleep(400)
  assert('删除成功后从列表移除（下拉仍开着，可继续删）', removed && histItems().length === before - 1 && !histItems().some(i => i.textContent.includes('领积分')), histItems().map(i => i.textContent.slice(0, 20)))
  assert('删的是当前会话 → 回到首屏引导', /^#\/ai$/.test(window.location.hash) && !!doc.querySelector('.chat-hero'), window.location.hash)
  assert('空提示不出现（还有其它会话）', !/还没有对话/.test(text()), '')
  // 把剩下的全删光（删当前会话时下拉会关掉，每轮重新打开）→ 「还没有对话」
  for (let k = 0; k < 12; k++) {
    if (!doc.querySelector('.chat-hist-panel')) await openHistory()
    const list = histItems()
    if (!list.length) break
    list[0].querySelector('.chat-hist-del').click()
    await sleep(250)
    await confirmOk(/^删除$/)
    await sleep(400)
  }
  assert('删光后显示「还没有对话」', /还没有对话/.test(text()) && histItems().length === 0, histItems().map(i => i.textContent))
  doc.querySelector('.chat-hist-mask').click()
  await sleep(150)

  // ---------- ⑬ 新对话：running 时二次确认 ----------
  window.localStorage.removeItem('aiChatLast')
  setScenario('chat-happy')
  await nav('#/ai')
  await sleep(400)
  await typeAndSend('帮我打开 https://quick-run.example，做一个签到任务', 500)
  assert('快速发起进入会话', /^#\/ai\/.+/.test(window.location.hash), window.location.hash)
  // running 中的会话删除 → 后端 409：提示「稍后再删」，条目保留
  await openHistory()
  const runItemsBefore = histItems().length
  histItems().find(i => /quick-run\.example/.test(i.textContent)).querySelector('.chat-hist-del').click()
  await sleep(250)
  await confirmOk(/^删除$/)
  await sleep(500)
  assert('running 中删除被拒：提示稍后再删、条目保留', /会话正在处理，稍后再删/.test(text()) && histItems().length === runItemsBefore && histItems().some(i => /quick-run\.example/.test(i.textContent)), text().slice(0, 200))
  tbBtn('历史').click()
  await sleep(150)
  tbBtn('新对话').click()
  await sleep(250)
  assert('running 时二次确认', /当前对话还在处理，新对话不会打断它/.test(text()), text().slice(0, 300))
  const dlgOk = [...doc.querySelectorAll('.confirm-box button')].find(b => /新开对话/.test(b.textContent))
  assert('确认框可确认', !!dlgOk, '')
  dlgOk.click()
  await sleep(500)
  assert('确认后回欢迎态（hash #/ai + 引导）', window.location.hash === '#/ai' && !!doc.querySelector('.chat-hero'), window.location.hash)
  assert('回欢迎态上出现「继续上次对话」条（指向刚离开的会话）', !!doc.querySelector('.chat-resume') && /quick-run\.example/.test(doc.querySelector('.chat-resume').textContent), doc.querySelector('.chat-resume') && doc.querySelector('.chat-resume').textContent)
  await openHistory()
  assert('后台会话在历史里', histItems().some(i => /quick-run\.example/.test(i.textContent)), histItems().map(i => i.textContent.slice(0, 24)))
  tbBtn('历史').click()
  await sleep(150)
  const backBtn = find(/^查看进展$/) || find(/^继续那个对话$/)
  assert('提示条带回上一对话的按钮', !!backBtn, '')
  backBtn.click()
  await sleep(900)
  assert('点提示条按钮回到刚才的会话', /^#\/ai\/.+/.test(window.location.hash) && /quick-run\.example/.test(text()), window.location.hash)

  // ---------- ⑭ 409：已有会话正在处理 ----------
  window.localStorage.removeItem('aiChatLast')
  setScenario('chat-409')
  await nav('#/ai')
  await sleep(400)
  await typeAndSend('帮我打开 https://conflict.example 的签到', 500)
  assert('409 提示条', /已有对话正在处理/.test(text()), text().slice(0, 200))
  assert('409 后本地回显撤掉', !doc.querySelector('.chat-row.user.pending'), '')
  const resumeBtn = find(/继续那个对话/)
  assert('继续那个对话按钮', !!resumeBtn)
  resumeBtn.click()
  await sleep(1000)
  assert('跳到进行中的会话', /^#\/ai\/chat/.test(window.location.hash) && window.location.hash !== '#/ai', window.location.hash)
  assert('进行中会话的消息渲染', /好嘞，我先去看看|正在处理：/.test(text()), text().slice(0, 200))

  // ---------- ⑮ failed：error 卡 + 重试 ----------
  window.localStorage.removeItem('aiChatLast')
  setScenario('chat-failed')
  await nav('#/ai')
  await sleep(400)
  const chip = [...doc.querySelectorAll('.chat-card')][0]
  chip.click()
  await sleep(1000)
  assert('示例卡点击即发送', /^#\/ai\/chat/.test(window.location.hash), window.location.hash)
  await sleep(1600)
  assert('waiting 等凭据', /AI 在等你贴凭据/.test(chatInput().placeholder), chatInput().placeholder)
  await typeAndSend('cookie=will-fail; sid=abc', 800)
  await sleep(7500)
  assert('失败：error 卡 + 人话', !!doc.querySelector('.chat-err-card') && /拦在了验证页/.test(text()), text().slice(0, 300))
  // 后端失败时落「人话 text + error 卡」两条，页面只显示卡片：同一段人话不能出现两次
  const errDetailEl = doc.querySelector('.chat-err-detail')
  const dupBubbles = [...doc.querySelectorAll('.chat-bubble.ai')].filter(b => errDetailEl && b.textContent.includes(errDetailEl.textContent.trim().slice(0, 20)))
  assert('失败提示不重复：同一段人话只出现一次（只在 error 卡里）', !!errDetailEl && dupBubbles.length === 0, dupBubbles.map(b => b.outerHTML.slice(0, 300)))
  const retryBtn = find(/^重试$/)
  assert('重试按钮', !!retryBtn)
  retryBtn.click()
  await sleep(7000)
  assert('重试后产出草稿', !!doc.querySelector('.chat-draft') && !!find(/^加入我的任务$/) && !doc.querySelector('.chat-err-card > .btn'), text().slice(0, 200))

  // ---------- ⑯ 未配置：输入框上方内联提示 ----------
  window.localStorage.removeItem('aiChatLast')
  setScenario('unconfigured')
  await nav('#/ai')
  await sleep(400)
  assert('未配置内联提示', /还没有配置 AI，先去设置里填一下/.test(text()), text().slice(0, 200))
  assert('提示带「去设置」链接', !!find(/^去设置$/, '.chat-page .chat-link'))
  assert('未配置：输入框可打字但发送禁用', chatInput().disabled === false && doc.querySelector('.chat-send').disabled === true, '')
  assert('未配置示例卡禁用', [...doc.querySelectorAll('.chat-card')].every(c => c.disabled === true), '')
  assert('未配置不再是大横幅', !doc.querySelector('.chat-banner'), '')
  find(/^去设置$/, '.chat-page .chat-link').click()
  await sleep(600)
  assert('引导跳设置页', window.location.hash === '#/settings', window.location.hash)

  // ---------- ⑰ 回到 AI 页自动接上进行中的对话 + 后台处理条 ----------
  window.localStorage.removeItem('aiChatLast')
  setScenario('chat-resume')
  await nav('#/ai') // 不带会话 id：列表里有正在处理的会话 → 自动打开它
  await sleep(900)
  assert('回到 AI 页：自动打开进行中的会话', /^#\/ai\/chat/.test(window.location.hash) && /正在处理：/.test(text()), window.location.hash)
  const thinkBox = doc.querySelector('.chat-steps.live .chat-think-body')
  assert('进行中的会话：思考过程实时显示', !!thinkBox && /先看看首页/.test(thinkBox.textContent), thinkBox && thinkBox.textContent)
  assert('进行中的会话：显示这一步已用时长（预置 50 秒前开始）', /已用 5\d 秒/.test(text()), (doc.querySelector('.chat-steps.live') || {}).textContent)
  await nav('#/home')
  assert('切到首页', window.location.hash === '#/home', window.location.hash)
  navItems[1].click() // 点侧栏「AI 助手」回来（不带会话 id）
  await sleep(900)
  assert('从别的页面回到 AI 助手：自动接上仍在进行中的会话', /^#\/ai\/chat/.test(window.location.hash) && /正在处理：/.test(text()), window.location.hash)
  tbBtn('新对话').click()
  await sleep(250)
  const newOk = [...doc.querySelectorAll('.confirm-box button')].find(b => /新开对话/.test(b.textContent))
  assert('进行中点「新对话」先确认', !!newOk, '')
  newOk.click()
  await sleep(900)
  assert('新对话后停在首屏（不自动跳回）', window.location.hash === '#/ai' && !!doc.querySelector('.chat-hero'), window.location.hash)
  assert('首屏出现「后台处理中」条', /还在后台处理/.test(text()) && /resume\.example\.com/.test(text()), text().slice(0, 300))
  find(/^查看进展$/).click()
  await sleep(900)
  assert('点「查看进展」回到后台会话', /^#\/ai\/chat/.test(window.location.hash) && /正在处理：/.test(text()), window.location.hash)

  // ---------- ⑱ 设置页：获取模型列表 + 点选填入 ----------
  setScenario('chat-happy')
  await nav('#/settings')
  await sleep(700)
  const getModelBtn = () => find(/^获取模型$/, '.card button')
  assert('设置页有「获取模型」按钮', !!getModelBtn(), '')
  getModelBtn().click()
  await sleep(700)
  const modelChips = () => [...doc.querySelectorAll('.ai-models .chip')]
  assert('获取后列出模型 chip', modelChips().length === 3 && modelChips().some(c => c.textContent.trim() === 'deepseek-reasoner'), modelChips().map(c => c.textContent))
  const modelInput = doc.querySelector('input[placeholder="deepseek-chat"]')
  modelChips().find(c => c.textContent.trim() === 'deepseek-reasoner').click()
  await sleep(150)
  assert('点 chip 填入模型名并高亮', modelInput.value === 'deepseek-reasoner' && modelChips().find(c => c.textContent.trim() === 'deepseek-reasoner').classList.contains('active'), modelInput.value)
  setVal(doc.querySelector('input[placeholder="https://api.deepseek.com/v1"]'), 'https://bad.example/v1')
  await sleep(200)
  assert('改了 Base URL 旧模型列表清空', modelChips().length === 0, modelChips().length)
  getModelBtn().click()
  await sleep(700)
  assert('不支持列模型的服务给出人话提示（不报错）', /不支持列出模型，请手动填写模型名/.test(text()) && modelChips().length === 0, text().slice(0, 200))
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

  // ---------- ⑭ 设置页：无 TDZ 报错 + 通知全局设置「改动即存」 ----------
  // 背景：notifyData 的 deep watch 曾写在 const notifyData 之前 → "Cannot access 'notifyData' before
  // initialization"，setup 中断、静默时段/每小时上限/每日汇总改了不落库。上面那条全局过滤会把这类
  // 错误吞掉，所以这里单独按「新增的 windowErrors 不含 before initialization」断言。
  const fetchCalls = []
  const realFetch = window.fetch
  window.fetch = (input, init) => {
    fetchCalls.push({ url: String(typeof input === 'string' ? input : (input && input.url) || ''), method: (init && init.method) || 'GET', body: init && init.body })
    return realFetch(input, init)
  }
  const errBefore = windowErrors.length
  await nav('#/settings')
  await sleep(500)
  assert('设置页挂载无 TDZ（before initialization）报错', !windowErrors.slice(errBefore).some(e => /before initialization/i.test(e)), windowErrors.slice(errBefore).join(' | ').slice(0, 300))
  assert('设置页渲染出推送区块', /已启用 \d+ \/ \d+ 个渠道/.test(text()), text().slice(0, 200))
  const quietInput = doc.querySelector('input[placeholder="23:00"]')
  assert('静默时段输入框存在', !!quietInput, '')
  if (quietInput) {
    setVal(quietInput, '22:30')
    await sleep(1000) // 700ms 防抖 + 余量
    const put = fetchCalls.filter(c => c.method === 'PUT' && /\/api\/notify$/.test(c.url))
    const last = put[put.length - 1]
    let sent = null
    try { sent = last && JSON.parse(last.body) } catch (e) { sent = null }
    assert('静默时段改动后自动 PUT /api/notify', put.length > 0, fetchCalls.map(c => c.method + ' ' + c.url).join(', ').slice(0, 300))
    assert('落库的 settings.quietStart 是新值', !!sent && sent.settings && sent.settings.quietStart === '22:30', last && String(last.body).slice(0, 200))
  }
  const backupA = doc.querySelector('a.btn[download]')
  assert('备份导出用相对路径（网关下不 404）', !!backupA && backupA.getAttribute('href') === './api/backup', backupA && backupA.getAttribute('href'))

  // ---------- ⑮ 我的任务 → 编辑抽屉：凭据密码框 + 显示切换 + 危险确认框键盘行为 ----------
  // 任务编辑接口没走 mock，这里把 /api/tasks/:id/edit 换成带一个 textarea 凭据字段的响应
  window.fetch = (input, init) => {
    const url = String(typeof input === 'string' ? input : (input && input.url) || '')
    fetchCalls.push({ url, method: (init && init.method) || 'GET', body: init && init.body })
    // api.js 发的是去掉首斜杠的相对路径（api/tasks/…），带不带首斜杠都认
    if (/^\/?api\/tasks\/[^/]+\/edit$/.test(url)) {
      const d = {
        task: { id: 't-userai-1', name: 'AI 接入的示例站', taskKey: '每日签到', windowStart: '08:00', windowEnd: '22:00', runsPerDay: 1 },
        site: { id: 'mock-userai-1', name: 'AI 接入的示例站', url: 'https://userai.example' },
        fields: [{ key: 'cookie', label: 'Cookie', type: 'textarea', required: true, placeholder: '保持原值' }],
        specs: [],
        account: { tasks: [] }
      }
      return Promise.resolve({ ok: true, status: 200, text: async () => JSON.stringify(d) })
    }
    return realFetch(input, init)
  }
  await nav('#/tasks')
  await sleep(600)
  const editBtn = doc.querySelector('.m-edit')
  assert('任务行有编辑按钮', !!editBtn, '')
  if (editBtn) {
    editBtn.click()
    await sleep(400)
    const drawer = () => doc.querySelector('.drawer-wide')
    assert('编辑抽屉打开', !!drawer(), '')
    const credInput = () => drawer() && drawer().querySelector('input[type="password"]')
    assert('凭据默认按密码显示（type=password）', !!credInput(), drawer() && drawer().querySelector('.drawer-body').innerHTML.slice(0, 200))
    assert('「用账号密码自动更新 Cookie」死入口已删除', !/自动更新 Cookie/.test(drawer() ? drawer().textContent : ''), '')
    const eye = drawer() && drawer().querySelector('.et-eye')
    assert('有「显示」切换按钮', !!eye, '')
    if (eye) {
      eye.click(); await sleep(100)
      assert('点眼睛后明文显示（textarea）', !!drawer().querySelector('textarea.et-cred-plain') && !credInput(), '')
      eye.click(); await sleep(100)
      assert('再点回到密码框', !!credInput() && !drawer().querySelector('textarea.et-cred-plain'), '')
    }
    // 改账号名 → 点「取消」→ 危险确认框（danger：默认焦点在取消）
    const nameInput = drawer().querySelector('.drawer-body .drawer-block input.input')
    setVal(nameInput, '改名后的账号')
    await sleep(100)
    drawer().querySelector('.drawer-foot .btn').click()
    await sleep(300)
    const box = doc.querySelector('.confirm-box')
    assert('放弃修改确认框弹出', !!box, text().slice(0, 200))
    const cancelB = box && box.querySelector('.confirm-foot .btn')
    const okB = box && box.querySelector('.confirm-foot .btn.primary')
    assert('危险确认框默认焦点在「取消」', !!cancelB && doc.activeElement === cancelB, doc.activeElement && doc.activeElement.textContent)
    const key = (k, shift) => (doc.activeElement || doc.body).dispatchEvent(new window.KeyboardEvent('keydown', { key: k, shiftKey: !!shift, bubbles: true, cancelable: true }))
    key('Enter')
    await sleep(200)
    assert('焦点在取消上按 Enter = 取消（抽屉仍在）', !doc.querySelector('.confirm-box') && !!drawer(), '')
    // 再弹一次：Tab 在对话框内循环，不会跑到遮罩后面的按钮上（DOM 是 v-if 重建的，要重新取）
    drawer().querySelector('.drawer-foot .btn').click()
    await sleep(300)
    const box2 = doc.querySelector('.confirm-box')
    const cancelB2 = box2 && box2.querySelector('.confirm-foot .btn')
    const okB2 = box2 && box2.querySelector('.confirm-foot .btn.primary')
    okB2.focus()
    key('Tab')
    await sleep(100)
    assert('焦点陷阱：最后一个按钮上按 Tab 回到第一个', doc.activeElement === cancelB2, doc.activeElement && doc.activeElement.textContent)
    key('Tab', true)
    await sleep(100)
    assert('焦点陷阱：第一个按钮上按 Shift+Tab 到最后一个', doc.activeElement === okB2, doc.activeElement && doc.activeElement.textContent)
    // 焦点在确认按钮上按 Enter 才是确认
    key('Enter')
    await sleep(300)
    assert('焦点在确认上按 Enter 才放弃修改（抽屉关闭）', !doc.querySelector('.confirm-box') && !drawer(), '')
  }
  window.fetch = realFetch
  assert('编辑抽屉 / 设置页流程无新增运行时错误', !windowErrors.slice(errBefore).some(e => !/Not implemented|Could not parse CSS|not implemented/i.test(e)), windowErrors.slice(errBefore).join(' | ').slice(0, 300))

  // ---------- ⑯ 其余页面冒烟 + 同步页开关「切换即存」 ----------
  for (const [hash, label, re] of [
    ['#/sync', '同步账号', /启用本地 CookieCloud 服务/],
    ['#/live', '实时日志', /当前没有任务在执行|个任务正在执行/],
    ['#/about', '关于我们', /赞助/],
    ['#/verify', '站点体检', /站点总数/]
  ]) {
    await nav(hash)
    assert(`页面冒烟：${label}（${hash}）渲染`, re.test(text()), text().slice(0, 160))
  }
  await nav('#/sync')
  await sleep(300)
  window.fetch = (input, init) => {
    const url = String(typeof input === 'string' ? input : (input && input.url) || '')
    fetchCalls.push({ url, method: (init && init.method) || 'GET', body: init && init.body })
    return realFetch(input, init)
  }
  const ccSwitch = doc.querySelector('.switch[role="switch"]')
  assert('同步页开关存在且带 role=switch', !!ccSwitch, '')
  if (ccSwitch) {
    const before = fetchCalls.filter(c => c.method === 'PUT' && /api\/settings$/.test(c.url)).length
    ccSwitch.click()
    await sleep(300)
    const puts = fetchCalls.filter(c => c.method === 'PUT' && /api\/settings$/.test(c.url))
    const lastPut = puts[puts.length - 1]
    let sent = null
    try { sent = lastPut && JSON.parse(lastPut.body) } catch (e) { sent = null }
    assert('开关切换后立刻 PUT /api/settings', puts.length === before + 1, puts.length - before)
    assert('落库的 cookiecloudEnabled 为 false', !!sent && sent.cookiecloudEnabled === false, lastPut && String(lastPut.body).slice(0, 200))
    assert('切换后 toast「已保存」', /已保存/.test(text()), '')
    assert('开关视觉状态已关闭', !ccSwitch.classList.contains('on'), '')
  }
  window.fetch = realFetch

  // ---------- 全局：无未捕获异常 ----------
  const real = windowErrors.filter(e => !/Not implemented|Could not parse CSS|not implemented|before initialization/i.test(e))
  assert('无未捕获运行时错误', real.length === 0, real.join(' | ').slice(0, 500))

  console.log(`\nUI: ${pass} passed, ${failCount} failed`)
  process.exit(failCount ? 1 : 0)
}

main().catch(e => { console.error('UI test crashed:', e); process.exit(1) })
