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
vm.runInContext(src + '\n;globalThis.__m = { mockReq, __internals };', sandbox, { filename: 'aiMock.js' })
const { mockReq, __internals } = sandbox.__m

let pass = 0, failCount = 0
function assert(name, cond, extra) {
  if (cond) { pass++; console.log('  ok -', name) }
  else { failCount++; console.log('  FAIL -', name, extra !== undefined ? JSON.stringify(extra).slice(0, 300) : '') }
}
const sleep = (ms) => new Promise(r => setTimeout(r, ms))
const msgShapeOk = (m) => !!m && ['ai', 'user'].includes(m.role) && ['text', 'progress', 'draft', 'card'].includes(m.kind) && typeof m.text === 'string' && typeof m.at === 'number'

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

  // ---- 模型列表：空 body 用已存配置；不支持的服务给 ok=false + 人话；拉取不落盘 ----
  r = await mockReq('POST', '/api/settings/ai/models', {})
  assert('models 空 body 用已存 Base URL：ok + models 数组', r.ok === true && Array.isArray(r.models) && r.models.includes('deepseek-chat'), r)
  r = await mockReq('POST', '/api/settings/ai/models', { baseUrl: 'https://bad.example/v1' })
  assert('models 不支持列模型的服务：ok=false + 人话提示', r.ok === false && /不支持列出模型/.test(r.message), r)
  const cfgAfterModels = await mockReq('GET', '/api/settings/ai')
  assert('拉模型列表不落盘（baseUrl 未被 body 覆盖）', cfgAfterModels.baseUrl === 'https://x/v1', cfgAfterModels)

  // ---- 聊天全流程：发起 → running → waiting → 贴 Cookie → 进度 → 草稿 → accept ----
  r = await mockReq('POST', '/api/agent/chat', { text: '帮我打开 https://a.com/，做一个每日签到任务' })
  assert('chat start 返回 id', typeof r.id === 'string' && r.id.length > 0, r)
  const cid = r.id

  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  assert('会话字段 id/url/status/stage/messages', r.id === cid && r.url === 'https://a.com/' && r.status === 'running' && typeof r.stage === 'string' && Array.isArray(r.messages), r)
  assert('消息元素形状 role/kind/text/at', r.messages.length >= 2 && r.messages.every(msgShapeOk), r.messages)
  assert('首条是用户文本消息', r.messages[0].role === 'user' && r.messages[0].kind === 'text' && /a\.com/.test(r.messages[0].text), r.messages[0])
  assert('running 时下发 thinking（当前这一步的思考片段）', typeof r.thinking === 'string' && r.thinking.length > 0, r.thinking)

  await sleep(2100) // el 按秒 floor，真实 >2s 才到 waiting
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  assert('等凭据 waiting', r.status === 'waiting' && r.stage === 'credentials', r.status)
  assert('waiting 不下发 thinking（跑完就清）', r.thinking === undefined, r.thinking)
  const prog = r.messages.filter(m => m.kind === 'progress')
  assert('过程步骤消息 kind/step/text', prog.length === 2 && prog.every(m => typeof m.step === 'string' && typeof m.text === 'string'), prog)
  assert('连续 progress 可折叠成一组（中间不夹其它消息）', (() => {
    const i = r.messages.indexOf(prog[0]); const j = r.messages.indexOf(prog[1])
    return j - i === 1
  })(), r.messages.map(m => m.kind || m.role))
  assert('AI 引导贴凭据（人话）', r.messages.some(m => m.role === 'ai' && m.kind === 'text' && /凭据|Cookie/.test(m.text || '')))

  // 整串 Cookie 走 credentials.value，后端自动识别 → 用户消息只记类型，不记原文
  const cookie = 'a_uid=12345; b_sid=abcdef; c_t=zzz'
  assert('整串 Cookie 识别为 Cookie', __internals.credKindOf(cookie) === 'Cookie' && __internals.credKindOf('user=me; pass=pw') === 'Cookie', __internals.credKindOf(cookie))
  r = await mockReq('POST', `/api/agent/chat/${cid}/reply`, { text: '', credentials: { value: cookie } })
  assert('reply 返回 ok', r && r.ok === true, r)
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  const credMsg = r.messages.filter(m => m.role === 'user').pop()
  assert('凭据用户消息记为「已发送凭据：Cookie」且不含原文', !!credMsg && /已发送凭据：Cookie/.test(credMsg.text) && !credMsg.text.includes('abcdef'), credMsg)
  assert('贴凭据后 running（探测接口）', r.status === 'running' && r.messages.some(m => m.kind === 'progress' && m.step === '探测接口'), r.status)

  await sleep(2600)
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  assert('进度推进到生成规则草稿', r.status === 'running' && r.messages.some(m => m.kind === 'progress' && m.step === '生成规则草稿'), r.messages && r.messages.map(m => m.step))

  await sleep(1800)
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  const dm = r.messages.find(m => m.kind === 'draft')
  assert('草稿卡消息 ready', r.status === 'ready' && !!dm, r.status)
  assert('draft 字段 yaml/lint/trial', !!dm && typeof dm.draft.yaml === 'string' && Array.isArray(dm.draft.lint) && !!dm.draft.trial, dm && Object.keys(dm.draft || {}))
  assert('lint 行号 + 试跑 success + checkResult', dm && dm.draft.lint[0].line === 7 && dm.draft.trial.status === 'success' && typeof dm.draft.trial.checkResult === 'string', dm && dm.draft.lint)
  assert('ready 会话无顶层 error', r.error === undefined, r.error)

  r = await mockReq('POST', `/api/agent/chat/${cid}/accept`, {})
  assert('accept 返回 ok+taskId+ruleId', r.ok === true && !!r.taskId && !!r.ruleId, r)
  r = await mockReq('GET', `/api/agent/chat/${cid}`)
  const accCard = r.messages.find(m => m.kind === 'card' && m.card && m.card.type === 'accepted')
  assert('accept 后会话 accepted + 顶层 taskId/ruleId', r.status === 'accepted' && r.taskId === accCard.card.taskId && r.ruleId, { status: r.status, taskId: r.taskId })
  assert('后端追加 card type=accepted（带 taskId/ruleId + 给人看的 text）', !!accCard && !!accCard.card.taskId && !!accCard.card.ruleId && /已加入「我的任务」/.test(accCard.text) && !/ruleId/.test(accCard.text), accCard)
  assert('草稿卡仍保留（按钮变「已加入」用）', r.messages.some(m => m.kind === 'draft'))

  r = await mockReq('POST', `/api/agent/chat/${cid}/contribute`, {})
  assert('contribute 返回 ok+content', r.ok === true && typeof r.content === 'string' && r.content.length > 20, r)

  // 删除：accepted 会话可删
  r = await mockReq('DELETE', `/api/agent/chat/${cid}`)
  assert('DELETE 会话返回 ok', r && r.ok === true, r)
  r = await mockReq('GET', '/api/agent/chat/list')
  assert('删除后不在列表里', !(r.sessions || []).some(s => s.id === cid), (r.sessions || []).map(s => s.id))
  let errDel = null
  try { await mockReq('GET', `/api/agent/chat/${cid}`) } catch (e) { errDel = e }
  assert('删除后 GET 404', !!errDel && errDel.status === 404, errDel && errDel.status)

  // ---- running 中的会话不能删 ----
  r = await mockReq('POST', '/api/agent/chat', { text: '帮我打开 https://running-del.example 的签到' })
  const rid = r.id
  errDel = null
  try { await mockReq('DELETE', `/api/agent/chat/${rid}`) } catch (e) { errDel = e }
  assert('running 中 DELETE 返回 409', !!errDel && errDel.status === 409, errDel && errDel.status)
  r = await mockReq('GET', `/api/agent/chat/${rid}`)
  assert('running 中删除被拒后会话仍在', Array.isArray(r.messages), r)

  // ---- chat-failed：AI text 是人话 + error card（technical 折叠）+ 重试恢复 ----
  store.set('aiMock', 'chat-failed')
  r = await mockReq('POST', '/api/agent/chat', { text: '帮我接入 https://b.com 的签到' })
  const fid = r.id
  await sleep(2100)
  await mockReq('POST', `/api/agent/chat/${fid}/reply`, { credentials: { value: 'cookie=x' } })
  await sleep(4600)
  r = await mockReq('GET', `/api/agent/chat/${fid}`)
  const errCard = r.messages.find(m => m.kind === 'card' && m.card && m.card.type === 'error')
  const lastAiText = r.messages.filter(m => m.role === 'ai' && m.kind === 'text').pop()
  assert('failed 终态 + 顶层 error 是技术细节', r.status === 'failed' && typeof r.error === 'string' && /403|Cloudflare/.test(r.error), r.status)
  assert('失败时追加 card type=error（title/detail/technical）', !!errCard && !!errCard.card.title && !!errCard.card.detail && !!errCard.card.technical, errCard)
  // 与后端契约一致：text 与 error 卡的 detail 是同一段人话（text 进 LLM 历史，页面只渲染卡片）
  assert('error 卡紧随那条 text（中间不夹其它消息）', r.messages.indexOf(errCard) === r.messages.indexOf(lastAiText) + 1, r.messages.indexOf(errCard))
  assert('失败时 AI 的 text 消息是人话且与 error 卡 detail 一致（不含技术报错原文）', !!lastAiText && lastAiText.text === errCard.card.detail && !/invalid character|exit status|<!DOCTYPE/.test(lastAiText.text), lastAiText && lastAiText.text)
  assert('technical 才带报错原文', /invalid character/.test(errCard.card.technical), errCard.card.technical)
  await mockReq('POST', `/api/agent/chat/${fid}/reply`, { text: '重试' })
  await sleep(4600)
  r = await mockReq('GET', `/api/agent/chat/${fid}`)
  assert('重试后出草稿（ready）', r.status === 'ready' && r.messages.some(m => m.kind === 'draft'), r.status)

  // ---- chat-409：已有会话 running ----
  store.set('aiMock', 'chat-409')
  let err409 = null
  try { await mockReq('POST', '/api/agent/chat', { text: '帮我接入 https://c.com 的签到' }) }
  catch (e) { err409 = e }
  assert('409 带 status/data.{error,id,runningId}', !!err409 && err409.status === 409 && typeof err409.data.id === 'string' && err409.data.runningId === err409.data.id && !!err409.data.error, err409 && err409.status)
  r = await mockReq('GET', `/api/agent/chat/${err409.data.id}`)
  assert('继续那个会话可打开（running）', r.status === 'running' && Array.isArray(r.messages), r.status)

  // ---- chat-resume：预置一条一直 running 的会话（回到 AI 页要自动接上） ----
  store.set('aiMock', 'chat-resume')
  r = await mockReq('GET', '/api/agent/chat/list')
  assert('chat-resume 列表只有一条 running 会话（带标题）', r.sessions.length === 1 && r.sessions[0].status === 'running' && /resume\.example\.com/.test(r.sessions[0].title), r.sessions)
  const rc = await mockReq('GET', `/api/agent/chat/${r.sessions[0].id}`)
  assert('预置会话 running + 带 thinking', rc.status === 'running' && typeof rc.thinking === 'string' && rc.thinking.length > 0, rc.thinking)
  errDel = null
  try { await mockReq('DELETE', `/api/agent/chat/${rc.id}`) } catch (e) { errDel = e }
  assert('预置会话处理中不能删（409）', !!errDel && errDel.status === 409, errDel && errDel.status)
  r = await mockReq('GET', '/api/agent/chat/list')
  assert('预置会话列表稳定（不会重复创建）', r.sessions.length === 1 && r.sessions[0].id === rc.id, r.sessions.map(s => s.id))

  // ---- idle 纯对话：无 URL 首句 → AI 问网址 → 用户补 URL → 探索 ----
  store.set('aiMock', 'chat-happy')
  r = await mockReq('POST', '/api/agent/chat', { text: '这个网站怎么自动签到？' })
  const qid = r.id
  r = await mockReq('GET', `/api/agent/chat/${qid}`)
  assert('无 URL 首句 → idle 会话（AI 问网址）', r.status === 'idle' && r.url === '' && r.messages.some(m => m.role === 'ai' && m.kind === 'text' && /网站地址/.test(m.text || '')), r.status)
  assert('idle 会话无 error', r.error === undefined, r.error)
  await mockReq('POST', `/api/agent/chat/${qid}/reply`, { text: '还是不知道怎么弄' })
  r = await mockReq('GET', `/api/agent/chat/${qid}`)
  assert('追问后仍 idle，多一轮问答', r.status === 'idle' && r.messages.filter(m => m.role === 'user').length === 2 && r.messages.some(m => /还差一个网站地址/.test(m.text || '')), r.messages.map(m => m.role))
  await mockReq('POST', `/api/agent/chat/${qid}/reply`, { text: '帮我打开 https://d.com 每天领积分' })
  r = await mockReq('GET', `/api/agent/chat/${qid}`)
  assert('补 URL 后进入探索流程（running，url 记录）', r.status === 'running' && r.url === 'https://d.com' && Array.isArray(r.messages), { status: r.status, url: r.url })

  // ---- chat-list：多会话列表 + 切换 + 删除 ----
  store.set('aiMock', 'chat-list')
  r = await mockReq('GET', '/api/agent/chat/list')
  assert('chatList 返回 sessions 数组', Array.isArray(r.sessions) && r.sessions.length >= 4, r)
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
  const pIdle = ss.find(s => s.status === 'idle')
  assert('预置会话 ready/failed/accepted/idle',
    !!pReady && pReady.status === 'ready' && !!pFail && pFail.status === 'failed' && !!pAcc && pAcc.status === 'accepted' && !!pIdle && pIdle.url === '',
    ss.map(s => s.status + ':' + s.url))
  assert('预置会话有标题', [pReady, pFail, pAcc, pIdle].every(p => p && p.title.length > 0), [pReady, pFail, pAcc, pIdle].map(p => p && p.title))
  // 切换：每条预置会话都能按 id 打开，状态对得上、messages 形状对
  for (const p of [pReady, pFail, pAcc, pIdle]) {
    const g = await mockReq('GET', `/api/agent/chat/${p.id}`)
    assert(`切换打开 ${p.status} 会话`, g.id === p.id && g.status === p.status && Array.isArray(g.messages) && g.messages.length > 0 && g.messages.every(msgShapeOk), g.status)
  }
  // 删除预置的 failed 会话：列表移除 + GET 404
  r = await mockReq('DELETE', `/api/agent/chat/${pFail.id}`)
  assert('删除预置 failed 会话 ok', r.ok === true, r)
  r = await mockReq('GET', '/api/agent/chat/list')
  assert('删除后列表少一条', r.sessions.length === ss.length - 1 && !r.sessions.some(s => s.id === pFail.id), r.sessions.map(s => s.id))
  errDel = null
  try { await mockReq('DELETE', '/api/agent/chat/no-such-id') } catch (e) { errDel = e }
  assert('删除不存在的会话 404', !!errDel && errDel.status === 404, errDel && errDel.status)

  // ---- chat-idle：只有一条 idle 会话，首条就是 AI 引导语 ----
  store.set('aiMock', 'chat-idle')
  r = await mockReq('GET', '/api/agent/chat/list')
  assert('chat-idle 只有一条 idle 会话', r.sessions.length === 1 && r.sessions[0].status === 'idle', r.sessions.map(s => s.status))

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
  r = await mockReq('POST', '/api/settings/ai/models', {})
  assert('未配置时拉模型：ok=false + 提示先填 Base URL', r.ok === false && /未配置 Base URL/.test(r.message), r)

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
