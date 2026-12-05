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
  else { failCount++; console.log('  FAIL -', name, extra !== undefined ? JSON.stringify(extra).slice(0, 300) : '') }
}
const sleep = (ms) => new Promise(r => setTimeout(r, ms))

async function main() {
  // ---- AI 设置（沿用旧契约） ----
  store.set('aiMock', 'chat-happy')
  let r = await mockReq('GET', '/api/settings/ai')
  assert('settings GET 字段', 'baseUrl' in r && 'model' in r && r.hasKey === true, r)

  r = await mockReq('PUT', '/api/settings/ai', { baseUrl: 'https://x/v1', apiKey: '', model: 'm1' })
  const after = await mockReq('GET', '/api/settings/ai')
  assert('PUT apiKey 空串不覆盖', after.hasKey === true && after.baseUrl === 'https://x/v1', after)

  r = await mockReq('POST', '/api/settings/ai/test', { baseUrl: 'https://x/v1', apiKey: 'k', model: 'm1' })
  assert('test ok 字段', r.ok === true && typeof r.message === 'string' && typeof r.latencyMs === 'number', r)

  // ---- 聊天全流程：发起 → running → waiting → 贴凭据 → 进度 → 草稿 ----
  r = await mockReq('POST', '/api/agent/chat', { text: '帮我接入 https://a.com 的签到' })
  assert('chat start 返回 id', typeof r.id === 'string' && r.id.length > 0, r)
  const cid = r.id

  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  assert('会话字段 status/stage/messages', r.status === 'running' && typeof r.stage === 'string' && Array.isArray(r.messages), r)
  assert('消息字段 role/text/at', r.messages.length >= 2 && r.messages[0].role === 'user' && typeof r.messages[0].text === 'string' && typeof r.messages[0].at === 'number', r.messages && r.messages[0])

  await sleep(2100) // el 按秒 floor，真实 >2s 才到 waiting
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  assert('等凭据 waiting', r.status === 'waiting' && r.stage === 'credentials', r.status)
  const prog = r.messages.find(m => m.kind === 'progress')
  assert('进度窄条消息 kind/step/text', !!prog && typeof prog.step === 'string' && typeof prog.text === 'string', prog)
  assert('AI 引导贴凭据', r.messages.some(m => m.role === 'ai' && /凭据|Cookie/.test(m.text || '')))

  r = await mockReq('POST', `/api/agent/chat/${cid}/reply`, { text: '', credentials: { value: 'cookie=abc123' } })
  assert('reply 返回 ok', r && r.ok === true, r)
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  assert('贴凭据后 running（探测接口）', r.status === 'running' && r.messages.some(m => m.kind === 'progress' && m.step === '探测接口'), r.status)

  await sleep(2600)
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  assert('进度推进到生成规则草稿', r.status === 'running' && r.messages.some(m => m.kind === 'progress' && m.step === '生成规则草稿'), r.messages && r.messages.map(m => m.step))

  await sleep(1800)
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  const dm = r.messages.find(m => m.kind === 'draft')
  assert('草稿卡消息 ready', r.status === 'ready' && !!dm, r.status)
  assert('draft 字段 yaml/lint/trial', !!dm && typeof dm.draft.yaml === 'string' && Array.isArray(dm.draft.lint) && !!dm.draft.trial, dm && Object.keys(dm.draft || {}))
  assert('lint 行号 + 试跑 success', dm && dm.draft.lint[0].line === 7 && dm.draft.trial.status === 'success', dm && dm.draft.lint)

  r = await mockReq('POST', `/api/agent/chat/${cid}/accept`, {})
  assert('accept 返回 ok+taskId', r.ok === true && typeof r.taskId === 'string' && r.taskId.length > 0, r)
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  assert('accept 后会话 accepted', r.status === 'accepted', r.status)

  r = await mockReq('POST', `/api/agent/chat/${cid}/contribute`, {})
  assert('contribute 返回 ok+content', r.ok === true && typeof r.content === 'string' && r.content.length > 20, r)

  // ---- chat-failed：失败平静呈现 + 重试恢复 ----
  store.set('aiMock', 'chat-failed')
  r = await mockReq('POST', '/api/agent/chat', { text: '帮我接入 https://b.com 的签到' })
  const fid = r.id
  await sleep(2100)
  await mockReq('POST', `/api/agent/chat/${fid}/reply`, { credentials: { value: 'cookie=x' } })
  await sleep(4600)
  r = await mockReq('GET', `/api/agent/chat/${fid}`)
  assert('failed 终态 + error 明文', r.status === 'failed' && typeof r.error === 'string' && /Cloudflare/.test(r.error), r.status)
  await mockReq('POST', `/api/agent/chat/${fid}/reply`, { text: '重试' })
  await sleep(4600)
  r = await mockReq('GET', `/api/agent/chat/${fid}`)
  assert('重试后出草稿（ready）', r.status === 'ready' && r.messages.some(m => m.kind === 'draft'), r.status)

  // ---- chat-409：已有会话进行中 ----
  store.set('aiMock', 'chat-409')
  let err409 = null
  try { await mockReq('POST', '/api/agent/chat', { text: '帮我接入 https://c.com 的签到' }) }
  catch (e) { err409 = e }
  assert('409 带 status/data.id', !!err409 && err409.status === 409 && typeof err409.data.id === 'string', err409 && err409.status)
  r = await mockReq('GET', `/api/agent/chat/${err409.data.id}`)
  assert('继续那个会话可打开', Array.isArray(r.messages) && ['running', 'waiting'].includes(r.status), r.status)

  // ---- 开场白（无 URL）→ 补 URL 进入流程 ----
  store.set('aiMock', 'chat-happy')
  r = await mockReq('POST', '/api/agent/chat', { text: '这个站要怎么接入？' })
  const qid = r.id
  r = await mockReq('GET', `/api/agent/chat/${qid}`)
  assert('开场白引导补 URL', r.status === 'ready' && r.messages.some(m => m.role === 'ai' && /网站地址/.test(m.text || '')), r.status)
  await mockReq('POST', `/api/agent/chat/${qid}/reply`, { text: '帮我接入 https://d.com 的签到' })
  r = await mockReq('GET', `/api/agent/chat/${qid}`)
  assert('补 URL 后进入探索流程', r.status === 'running' && Array.isArray(r.messages), r.status)

  // ---- chat-list：多会话列表 + 切换 ----
  store.set('aiMock', 'chat-list')
  r = await mockReq('GET', '/api/agent/chat/list')
  assert('chatList 返回 sessions 数组', Array.isArray(r.sessions) && r.sessions.length >= 3, r)
  const ss = r.sessions
  assert('sessions 字段齐全（id/title/status/stage/url/updatedAt/createdAt）',
    ss.every(s => s.id && typeof s.title === 'string' && typeof s.status === 'string'
      && typeof s.stage === 'string' && typeof s.url === 'string'
      && typeof s.updatedAt === 'number' && typeof s.createdAt === 'number'), ss[0])
  assert('按 updatedAt 倒序', ss.every((s, i) => i === 0 || ss[i - 1].updatedAt >= s.updatedAt), ss.map(s => s.updatedAt))
  const preset = (u) => ss.find(s => String(s.url || '').includes(u))
  const pReady = preset('52pojie.cn')
  const pFail = preset('demo.example.org')
  const pAcc = preset('bbs.example.net')
  assert('预置会话 ready/failed/accepted',
    !!pReady && pReady.status === 'ready' && !!pFail && pFail.status === 'failed' && !!pAcc && pAcc.status === 'accepted',
    ss.map(s => s.status + ':' + s.url))
  assert('预置会话有标题', [pReady, pFail, pAcc].every(p => p && p.title.length > 0), [pReady, pFail, pAcc].map(p => p && p.title))
  // 切换：每条预置会话都能按 id 打开，状态对得上
  for (const p of [pReady, pFail, pAcc]) {
    const g = await mockReq('GET', `/api/agent/chat/${p.id}`)
    assert(`切换打开 ${p.status} 会话`, g.status === p.status && Array.isArray(g.messages) && g.messages.length > 0, g.status)
  }

  // ---- chat-happy：列表里能看到刚发起的会话 ----
  store.set('aiMock', 'chat-happy')
  r = await mockReq('POST', '/api/agent/chat', { text: '帮我接入 https://list-check.example 的签到' })
  const nid = r.id
  r = await mockReq('GET', '/api/agent/chat/list')
  const inList = (r.sessions || []).find(s => s.id === nid)
  assert('chat-happy 列表含新会话（running + 标题带 host）',
    !!inList && inList.status === 'running' && /list-check\.example/.test(inList.title), inList)

  // ---- 未配置 ----
  store.set('aiMock', 'unconfigured')
  r = await mockReq('GET', '/api/settings/ai')
  assert('未配置 hasKey=false', r.hasKey === false && r.baseUrl === '' && r.model === '', r)

  // ---- 自建站点/任务（source + verified） ----
  store.set('aiMock', 'sites-userai')
  r = await mockReq('GET', '/api/sites')
  const ua = (r.sites || []).filter(s => s.source === 'user_ai')
  assert('sites 带 source 字段', (r.sites || []).every(s => ['builtin', 'rulesync', 'user_ai'].includes(s.source)), r.sites && r.sites.map(s => s.source))
  assert('自建站点 verified 两态', ua.length === 2 && ua.some(s => s.verified === false) && ua.some(s => s.verified === true), ua.map(s => s.verified))
  r = await mockReq('GET', '/api/tasks')
  const t1 = (r.tasks || [])[0] || {}
  assert('tasks 带 source/verified', t1.source === 'user_ai' && t1.verified === false, t1)

  // ---- 关闭 mock：其它请求返回 null 走真实接口 ----
  store.delete('aiMock')
  r = await mockReq('GET', '/api/agent/chat/whatever')
  assert('关闭 mock 返回 null（走真实接口）', r === null, r)

  console.log(`\n${pass} passed, ${failCount} failed`)
  process.exit(failCount ? 1 : 0)
}

main().catch(e => { console.error('mock test crashed:', e); process.exit(1) })
