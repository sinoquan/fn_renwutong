// aiMock.js 的功能自测：直接驱动 mock 状态机，断言字段名与流转符合契约。
// 用 node 直跑（不依赖浏览器）：node scripts/ai-mock-test.mjs
import fs from 'node:fs'
import path from 'node:path'
import vm from 'node:vm'

const root = path.resolve(import.meta.dirname, '..')
const raw = fs.readFileSync(path.join(root, 'src/aiMock.js'), 'utf8')
// vm.Script 只吃脚本不吃 ESM：把 export 前缀去掉再入沙箱
const src = raw.replace(/export\s+(function|const|let|var|class)/g, '$1')

// 浏览器全局的最小桩：localStorage + location.search
const store = new Map()
const sandbox = {
  localStorage: {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: (k) => store.delete(k)
  },
  location: { search: '' },
  URLSearchParams,
  Date,
  setTimeout,
  clearTimeout,
  Promise,
  console
}
vm.createContext(sandbox)
vm.runInContext(src + '\n;globalThis.__m = { mockReq };', sandbox, { filename: 'aiMock.js' })
const { mockReq } = sandbox.__m

let pass = 0, failCount = 0
function assert(name, cond, extra) {
  if (cond) { pass++; console.log('  ok -', name) }
  else { failCount++; console.log('  FAIL -', name, extra !== undefined ? JSON.stringify(extra) : '') }
}
const sleep = (ms) => new Promise(r => setTimeout(r, ms))

async function main() {
  // ---- 场景：running ----
  store.set('aiMock', 'running')
  let r = await mockReq('GET', '/api/settings/ai')
  assert('settings GET 字段', 'baseUrl' in r && 'model' in r && r.hasKey === true, r)

  r = await mockReq('PUT', '/api/settings/ai', { baseUrl: 'https://x/v1', apiKey: '', model: 'm1' })
  const after = await mockReq('GET', '/api/settings/ai')
  assert('PUT apiKey 空串不覆盖', after.baseUrl === 'https://x/v1' && after.hasKey === true, after)

  r = await mockReq('POST', '/api/settings/ai/test', { baseUrl: 'https://x/v1', apiKey: 'k', model: 'm1' })
  assert('test ok 字段', r.ok === true && typeof r.message === 'string' && typeof r.latencyMs === 'number', r)

  r = await mockReq('POST', '/api/agent/explore', { url: 'https://a.com', credentials: { cookie: 'c1' }, note: '' })
  const id = r.id
  assert('explore start 返回 id', typeof id === 'string' && !!id, r)

  // running 场景里已有任务在跑：再发一条必须 409，且 data 带回进行中任务的 id
  try { await mockReq('POST', '/api/agent/explore', { url: 'https://b.com', credentials: {} }); assert('409 应 reject', false) }
  catch (e) { assert('409 带 status/data.id', e.status === 409 && !!e.data.id, e.status) }

  r = await mockReq('GET', `/api/agent/explore/${id}`)
  assert('进度 running + steps', r.status === 'running' && Array.isArray(r.steps) && r.steps.length === 3, r)
  assert('steps 字段名', r.steps.every(s => 'name' in s && 'status' in s && 'detail' in s && 'at' in s), r.steps)
  await sleep(1200)
  const r2 = await mockReq('GET', `/api/agent/explore/${id}`)
  assert('running 场景持续轮询不推进', r2.status === 'running' && r2.steps.length === 3, r2.steps && r2.steps.length)

  // ---- 场景：done-success ----
  store.set('aiMock', 'done-success')
  r = await mockReq('POST', '/api/agent/explore', { url: 'https://c.com', credentials: { cookie: 'c' } })
  const id2 = r.id
  await sleep(400)
  let mid = await mockReq('GET', `/api/agent/explore/${id2}`)
  assert('中途 running（部分步骤）', mid.status === 'running' && mid.steps.length < 6, mid.steps && mid.steps.length)
  await sleep(16000)
  mid = await mockReq('GET', `/api/agent/explore/${id2}`)
  assert('最终 done + 六步', mid.status === 'done' && mid.steps.length === 6, mid.status)
  assert('draft 字段', mid.draft && typeof mid.draft.yaml === 'string' && Array.isArray(mid.draft.lint), mid.draft && Object.keys(mid.draft))
  assert('trial.status=success', mid.draft.trial && mid.draft.trial.status === 'success', mid.draft.trial)
  assert('lint 行号存在', mid.draft.lint.every(l => typeof l.line === 'number' && typeof l.message === 'string'), mid.draft.lint)
  r = await mockReq('POST', `/api/agent/explore/${id2}/accept`)
  assert('accept 成功', r && r.ok === true, r)

  // ---- 场景：done-manual ----
  store.set('aiMock', 'done-manual')
  r = await mockReq('POST', '/api/agent/explore', { url: 'https://d.com', credentials: {} })
  const id3 = r.id
  await sleep(17000) // el 按秒 floor，真实流逝需 ≥15~16s，余量留 1s+ 防偶发
  r = await mockReq('GET', `/api/agent/explore/${id3}`)
  assert('manual 场景 done + trial manual', r.status === 'done' && r.draft.trial.status === 'manual', r.draft && r.draft.trial)

  // ---- 场景：failed ----
  store.set('aiMock', 'failed')
  r = await mockReq('POST', '/api/agent/explore', { url: 'https://e.com', credentials: {} })
  const id4 = r.id
  await sleep(400)
  r = await mockReq('GET', `/api/agent/explore/${id4}`)
  assert('failed 场景先 running', r.status === 'running', r.status)
  await sleep(7000)
  r = await mockReq('GET', `/api/agent/explore/${id4}`)
  assert('failed 终态 + error 明文', r.status === 'failed' && typeof r.error === 'string' && r.error.length > 10, r)
  assert('failed 步骤带 failed 状态', r.steps.some(s => s.status === 'failed'), r.steps)

  // ---- 场景：accept-unsupported ----
  store.set('aiMock', 'accept-unsupported')
  r = await mockReq('POST', '/api/agent/explore', { url: 'https://f.com', credentials: {} })
  const id5 = r.id
  await sleep(17000) // 同上，防 el 按 floor 的偶发不足
  r = await mockReq('GET', `/api/agent/explore/${id5}`)
  assert('accept-unsupported 也是 done+success 草稿', r.status === 'done' && r.draft.trial.status === 'success', r.status)
  try { await mockReq('POST', `/api/agent/explore/${id5}/accept`); assert('accept 501 应 reject', false) }
  catch (e) { assert('accept 501', e.status === 501, e.status) }

  // ---- 场景：unconfigured ----
  store.set('aiMock', 'unconfigured')
  r = await mockReq('GET', '/api/settings/ai')
  assert('未配置 hasKey=false', r.hasKey === false && r.baseUrl === '' && r.model === '', r)
  r = await mockReq('POST', '/api/settings/ai/test', { baseUrl: '', apiKey: '', model: '' })
  assert('未配置 test 返回 ok:false', r.ok === false && typeof r.message === 'string', r)

  // ---- mock 关闭 ----
  store.delete('aiMock')
  r = mockReq('GET', '/api/settings/ai')
  assert('关闭 mock 返回 null（走真实接口）', r === null, r)

  console.log(`\n${pass} passed, ${failCount} failed`)
  process.exit(failCount ? 1 : 0)
}
main().catch(e => { console.error('test crashed:', e); process.exit(1) })
