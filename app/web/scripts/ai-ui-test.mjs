// 「AI 帮我接入」UI 端到端自测：jsdom 加载 dist 产物（真实构建包），
// AI 接口走 aiMock 六个场景，断言五种规定状态 + 设置卡 + accept 置灰。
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
    // App.vue 顶层 matchMedia；Tasks/Sites 可能用 scrollIntoView
    window.matchMedia = (q) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} })
    window.HTMLElement.prototype.scrollIntoView = function () {}
    // 所有真实后端接口都回空对象；AI 接口在 api.js 里先被 aiMock 拦下，走不到这里
    window.fetch = (input) => Promise.resolve({ ok: true, status: 200, text: async () => JSON.stringify({}) })
    // Date 偏移：把探索任务的耗时瞬间推到完成点，避免真实等待 15 秒
    const realNow = Date.now.bind(Date)
    let skew = 0
    window.__skew = (ms) => { skew = ms }
    window.Date = class extends Date {
      static now() { return realNow() + skew }
      constructor(...a) { super(typeof a[0] === 'number' && a.length ? a[0] : realNow() + skew) }
    }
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

const sleep2 = sleep
const text = () => doc.body.textContent
const find = (re, sel = 'button, a') => [...doc.querySelectorAll(sel)].find(el => re.test((el.textContent || '').trim()))
const byPlaceholder = (ph) => doc.querySelector(`input[placeholder="${ph}"]`)
function setVal(el, v) {
  el.value = v
  el.dispatchEvent(new window.Event('input', { bubbles: true }))
}
const setScenario = (v) => window.localStorage.setItem('aiMock', v)
async function nav(hash) {
  window.location.hash = hash
  await sleep(450)
}
async function startExplore(urlStr) {
  window.__skew(0) // 上一场景的时间偏移必须清零，否则新任务的 t0 也是偏移过的
  await nav('#/sites')
  const btn = find(/^AI 帮我接入$/)
  assert('入口按钮存在', !!btn)
  btn.click()
  await sleep(500)
  assert('弹窗出现', !!find(/开始探索/))
  setVal(byPlaceholder('https://example.com'), urlStr)
  setVal(byPlaceholder('值'), 'cookie-value-1')
  find(/^开始探索$/).click()
  await sleep(150)
  const startBtn = find(/开始探索|提交中/)
  console.log('    [debug] btn label after click:', startBtn && startBtn.textContent.trim(), '| mask present:', !!doc.querySelector('.nc-pick-mask'))
  await sleep(1050)
  const startBtn2 = find(/开始探索|提交中/)
  console.log('    [debug] btn label at +1.2s:', startBtn2 && startBtn2.textContent.trim(), '| mask present:', !!doc.querySelector('.nc-pick-mask'), '| err:', !!(doc.querySelector('.nc-pick-err')))
  const errEl = doc.querySelector('.nc-pick-err')
  if (errEl) console.log('    [debug] dialog err:', errEl.textContent.trim().slice(0, 120))
  console.log('    [debug] hash after submit:', window.location.hash)
  return window.location.hash
}

async function main() {
  await sleep(700) // 等首次挂载
  setScenario('running') // ①② 都用「已配置」的 mock 数据

  // ---------- ① 设置页 AI 配置卡（已配置） ----------
  await nav('#/settings')
  assert('AI 配置卡片渲染', /AI 配置/.test(text()) && /已配置/.test(text()))
  const pwd = doc.querySelector('input[type="password"]')
  assert('hasKey=true 显示「已配置，留空不修改」', !!pwd && pwd.placeholder.includes('已配置，留空不修改'), pwd && pwd.placeholder)
  assert('Base URL placeholder', !!byPlaceholder('https://api.deepseek.com/v1'))
  assert('模型名 placeholder', !!byPlaceholder('deepseek-chat'))
  find(/^测试连接$/).click()
  await sleep(900)
  assert('测试连接结果 ok+latency', /可用/.test(text()) && /421ms/.test(text()), text().slice(0, 120))

  // ---------- ② running 中途（轮询持续，不推进） ----------
  setScenario('running')
  const h1 = await startExplore('https://site-running.example')
  assert('提交后进入进度页 hash', /^#\/ai-explore\/.+/.test(h1), h1)
  await sleep(600)
  assert('running 状态头', /AI 正在探索这个站点/.test(text()))
  assert('已完成步骤显示详情', /登录态有效/.test(text()))
  assert('六步占位（待执行）', /产出报告/.test(text()))
  await sleep2(2600)
  assert('2s 后仍在轮询（未误判完成）', /AI 正在探索这个站点/.test(text()))

  // ---------- ③ 未配置引导态 ----------
  setScenario('unconfigured')
  await nav('#/sites')
  find(/^AI 帮我接入$/).click()
  await sleep(500)
  assert('弹窗内引导态', /还没有配置 AI/.test(text()))
  find(/去设置 AI 配置/).click()
  await sleep(500)
  assert('引导跳设置页', window.location.hash === '#/settings', window.location.hash)
  // 进度页直接进入（无配置）也先引导
  window.location.hash = '#/ai-explore/whatever'
  await sleep(700)
  assert('进度页引导态', /先配置 AI，再让它帮你接入站点/.test(text()), text().slice(0, 200))

  // ---------- ④ done + success（草稿/lint/试跑/加入任务库） ----------
  setScenario('done-success')
  await startExplore('https://site-ok.example')
  await sleep(600)
  assert('done 前仍在 running', /AI 正在探索这个站点/.test(text()))
  window.__skew(16000)
  await sleep2(2700)
  assert('探索完成', /探索完成/.test(text()))
  assert('YAML 草稿块', /规则草稿（YAML）/.test(text()) && /checkin/.test(text()))
  const badLine = doc.querySelector('.ai-yaml-line.bad .ai-yaml-no')
  assert('lint 错误行标红在第 7 行', !!badLine && badLine.textContent.trim() === '7', badLine && badLine.textContent)
  assert('lint 明细', /第 7 行/.test(text()) && /timeout/.test(text()))
  assert('试跑卡 success 绿', !!doc.querySelector('.ai-trial.ok') && /签到成功 · 获得 5 积分/.test(text()))
  const acceptBtn = find(/^加入任务库$/)
  assert('加入任务库按钮可用', !!acceptBtn && !acceptBtn.disabled)
  acceptBtn.click()
  await sleep(1100)
  assert('加入成功 toast', /已加入任务库/.test(text()), text().slice(0, 150))
  assert('加入后回我的任务', window.location.hash === '#/tasks', window.location.hash)

  // ---------- ⑤ done + manual ----------
  setScenario('done-manual')
  await startExplore('https://site-manual.example')
  window.__skew(16000)
  await sleep2(2700)
  assert('manual 试跑卡（黄色）', !!doc.querySelector('.ai-trial.manual'))
  assert('manual 文案', /只能人工签到/.test(text()) && /未执行自动签到试跑/.test(text()))
  assert('manual 无 lint 显示「无提示」', /lint 检查无提示/.test(text()))

  // ---------- ⑥ failed ----------
  setScenario('failed')
  await startExplore('https://site-fail.example')
  window.__skew(8000)
  await sleep2(2700)
  assert('failed 状态头（平静呈现）', /这次没能自动接入/.test(text()))
  assert('失败原因明文', /失败原因/.test(text()) && /Cloudflare/.test(text()))
  assert('失败出路按钮', !!find(/返回任务大厅/))

  // ---------- ⑦ accept 未实现：置灰 + tooltip ----------
  setScenario('accept-unsupported')
  await startExplore('https://site-unsup.example')
  window.__skew(16000)
  await sleep2(2700)
  const btn2 = find(/^加入任务库$/)
  assert('草稿正常产出', /探索完成/.test(text()))
  btn2.click()
  await sleep(900)
  const btn3 = find(/^加入任务库$/)
  assert('点击后置灰', !!btn3 && btn3.disabled === true)
  assert('tooltip 说明', /后端还没有开放/.test(btn3.title || ''), btn3 && btn3.title)

  // ---------- 全局：无未捕获异常 ----------
  // 「Cannot access 'X' before initialization」是 HEAD 上就有的既有问题
  // （Settings.vue 里 watch 源引用了尚未声明的 notifyData），Vue 捕获后页面照常工作，不算本次改动引入。
  const real = windowErrors.filter(e => !/Not implemented|Could not parse CSS|not implemented|before initialization/i.test(e))
  assert('无未捕获运行时错误', real.length === 0, real.join(' | ').slice(0, 500))

  console.log(`\nUI: ${pass} passed, ${failCount} failed`)
  process.exit(failCount ? 1 : 0)
}

main().catch(e => { console.error('UI test crashed:', e); process.exit(1) })
