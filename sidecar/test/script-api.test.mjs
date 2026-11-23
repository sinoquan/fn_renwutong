// 脚本 API（s1-script-api.md）里能在本机单测的部分：vars 收窄、返回值形状、失败分类。
import assert from 'node:assert/strict';
import test from 'node:test';

import {
  ClassifiedFailure,
  classifyScriptError,
  narrowVars,
  normalizeScriptResult,
} from '../run-task.mjs';

const silentOut = { emit: () => {} };

test('narrowVars：只传清单声明过的键，多余键丢弃并 warn（不拒绝）', () => {
  const warned = [];
  const res = narrowVars(
    { cookie: 'c=1', uid: 42, extra: 'x' },
    [{ key: 'cookie', required: true }, { key: 'uid' }],
    (k) => warned.push(k),
  );
  assert.equal(res.ok, true);
  assert.deepEqual(res.vars, { cookie: 'c=1', uid: '42' }); // 值统一字符串化
  assert.deepEqual(warned, ['extra']);
});

test('narrowVars：required 缺失 → 失败（调用方据此 task_invalid，且不 launch）', () => {
  const res = narrowVars({ uid: 1 }, [{ key: 'cookie', required: true }]);
  assert.equal(res.ok, false);
  assert.match(res.message, /缺少必填参数：cookie/);
});

test('normalizeScriptResult：只认 data/status；ok/success/code 被忽略并 warn', () => {
  const warns = [];
  const out = { emit: (line) => warns.push(line) };
  const res = normalizeScriptResult({ ok: true, success: true, code: 0, status: 200, data: { uid: 7 } }, out);
  assert.equal(res.status, 200);
  assert.deepEqual(res.data, { uid: '7' });
  assert.equal(warns.filter((w) => w.level === 'warn').length, 3);
  assert.match(warns[0].msg, /不被引擎认可/);
});

test('normalizeScriptResult：undefined / 非对象 / 无 status 都安全', () => {
  assert.deepEqual(normalizeScriptResult(undefined, silentOut), { data: {}, status: null });
  assert.deepEqual(normalizeScriptResult('nope', silentOut), { data: {}, status: null });
  assert.deepEqual(normalizeScriptResult({ data: {} }, silentOut), { data: {}, status: null });
});

test('classifyScriptError：ctx.fail 的分类被完整保留（含 kind 与出错步骤）', () => {
  const err = new ClassifiedFailure('script_step_failed', 'selector_timeout', '等待 #sign 超时', '确认登录态');
  const got = classifyScriptError(err, '当前步骤', silentOut);
  assert.deepEqual(got, {
    reason: 'script_step_failed',
    kind: 'selector_timeout',
    message: '等待 #sign 超时',
    step: '确认登录态',
  });
});

test('classifyScriptError：自由 throw 兜底为 script_step_failed/unclassified 并 warn', () => {
  const warns = [];
  const out = { emit: (line) => warns.push(line) };
  const got = classifyScriptError(new Error('boom'), '打开首页', out);
  assert.equal(got.reason, 'script_step_failed');
  assert.equal(got.kind, 'unclassified');
  assert.equal(got.step, '打开首页');
  assert.equal(warns.length, 1);
  assert.match(warns[0].msg, /建议改用 ctx\.fail/);
});

test('classifyScriptError：整轮超时 → sidecar_timeout/nav_timeout（策略=重试 1 次）', () => {
  const err = Object.assign(new Error('整轮执行超时'), { sidecarReason: 'sidecar_timeout', sidecarKind: 'nav_timeout' });
  const got = classifyScriptError(err, '打开首页', silentOut);
  assert.equal(got.reason, 'sidecar_timeout');
  assert.equal(got.kind, 'nav_timeout');
});

test('classifyScriptError：自由 throw 的 Playwright 错误由**引擎**分类（脚本没这个通道）', () => {
  // 导航超时：偶发，借用 sidecar_timeout 的"重试 1 次"
  const navTimeout = Object.assign(new Error('page.goto: Timeout 45000ms exceeded.'), { name: 'TimeoutError' });
  const a = classifyScriptError(navTimeout, '打开首页', silentOut);
  assert.equal(a.reason, 'sidecar_timeout');
  assert.equal(a.kind, 'nav_timeout');

  // 选元素超时：脚本步骤问题，不重试
  const selectorTimeout = Object.assign(new Error('locator.waitFor: Timeout 5000ms exceeded.'), { name: 'TimeoutError' });
  const b = classifyScriptError(selectorTimeout, '确认登录态', silentOut);
  assert.equal(b.reason, 'script_step_failed');
  assert.equal(b.kind, 'selector_timeout');

  // 证书错误
  const cert = classifyScriptError(new Error('net::ERR_CERT_AUTHORITY_INVALID'), '打开首页', silentOut);
  assert.equal(cert.kind, 'cert_error');
});

test('resolveBlockedVerdict：三档判据（主文档 > 命中 URL > 只留线索）', async () => {
  const { resolveBlockedVerdict } = await import('../run-task.mjs');

  // 第一档：主文档被拦 → 覆盖
  const nav = resolveBlockedVerdict(
    [{ url: 'https://a.test/x', host: 'a.test', isMainDocument: true },
     { url: 'https://cdn.test/a.js', host: 'cdn.test', isMainDocument: false }],
    'https://a.test/x',
  );
  assert.equal(nav.override, true);
  assert.equal(nav.host, 'a.test');
  assert.equal(nav.count, 2);

  // 第二档：失败 URL 正好是被拦的那条（脚本显式 goto 被拦域）→ 覆盖
  const hit = resolveBlockedVerdict(
    [{ url: 'https://b.test/p', host: 'b.test', isMainDocument: false }],
    'https://b.test/p',
  );
  assert.equal(hit.override, true);
  assert.equal(hit.host, 'b.test');

  // 第三档：只有子资源被拦、失败发生在别的 URL → **不改病因**，只给线索
  const side = resolveBlockedVerdict(
    [{ url: 'https://ads.test/x', host: 'ads.test', isMainDocument: false }],
    'https://a.test/page',
  );
  assert.equal(side.override, false);
  assert.deepEqual(side.hosts, ['ads.test']);

  // 没有拦截记录
  assert.deepEqual(resolveBlockedVerdict([], 'https://a.test/'), { override: false, hosts: [] });
});

// 架构师要求的"接缝测试"：测 Playwright 真实错误形状 + 拦截记录的组合，
// 而不是"我调了 abort"。这两条挡住的是"以后有人为了修 --host-blocked 又改回一律覆盖"。
test('接缝：goto 抛 net::ERR_FAILED 且主文档被拦 → host_not_allowed/host_blocked', async () => {
  const { classifyScriptError, resolveBlockedVerdict } = await import('../run-task.mjs');

  // Playwright 对 route.abort 主文档的报错长这样（不是 TimeoutError，也不是 ERR_CERT）
  const err = new Error('page.goto: net::ERR_FAILED at https://www.52pojie.cn/index.php');
  const classified = classifyScriptError(err, '打开首页', silentOut);
  // 引擎单看错误对象只会说"导航失败"——这正是要修的误报来源
  assert.equal(classified.reason, 'script_step_failed');
  assert.equal(classified.kind, 'nav_failed');

  // 接缝：把"本次有主文档被拦"这个事实叠上去，结论必须变成 host_not_allowed
  const verdict = resolveBlockedVerdict(
    [{ url: 'https://www.52pojie.cn/index.php', host: 'www.52pojie.cn', isMainDocument: true }],
    classified.url,
  );
  assert.equal(verdict.override, true);
  assert.equal(verdict.host, 'www.52pojie.cn');
});

test('接缝（反向，更重要）：导航超时 + 只有子资源被拦 → 必须是 sidecar_timeout/nav_timeout，不被覆盖', async () => {
  const { classifyScriptError, resolveBlockedVerdict } = await import('../run-task.mjs');

  const timeout = Object.assign(new Error('page.goto: Timeout 45000ms exceeded.'), { name: 'TimeoutError' });
  const classified = classifyScriptError(timeout, '打开首页', silentOut);
  assert.equal(classified.reason, 'sidecar_timeout');
  assert.equal(classified.kind, 'nav_timeout');

  // 广告/统计子资源被拦是"环境事实"，不是本次失败原因 → 不得改写病因
  const verdict = resolveBlockedVerdict(
    [{ url: 'https://ads.test/x.js', host: 'ads.test', isMainDocument: false }],
    'https://www.52pojie.cn/index.php',
  );
  assert.equal(verdict.override, false);
  assert.deepEqual(verdict.hosts, ['ads.test']);
});

test('urlKey：消掉"同一页面的不同写法"（尾斜杠 / 参数顺序 / 大小写 / hash / 跟踪参数）', async () => {
  const { urlKey } = await import('../run-task.mjs');
  const base = urlKey('https://www.52pojie.cn/home.php?a=1&b=2');
  assert.equal(urlKey('https://WWW.52pojie.cn/home.php/?b=2&a=1'), base);          // 顺序 + 尾斜杠 + 大小写
  assert.equal(urlKey('https://www.52pojie.cn/home.php?a=1&b=2#top'), base);        // hash
  assert.equal(urlKey('https://www.52pojie.cn/home.php?a=1&b=2&utm_source=x'), base); // 跟踪参数
  assert.equal(urlKey('https://www.52pojie.cn/home.php?a=1&b=2&_t=123'), base);
  assert.equal(urlKey('http://www.52pojie.cn/home.php?a=1&b=2') === base, false);   // scheme 参与比较
});

test('urlKey：**保留** query 的身份 —— 52pojie 的 apply 与 draw 不是同一页', async () => {
  const { urlKey } = await import('../run-task.mjs');
  const apply = urlKey('https://www.52pojie.cn/home.php?mod=task&do=apply&id=2');
  const draw = urlKey('https://www.52pojie.cn/home.php?mod=task&do=draw&id=2');
  assert.notEqual(apply, draw, 'do=apply 与 do=draw 是两个动作，归一化后不能相等');
  // 同一条 URL 两种写法仍相等
  assert.equal(apply, urlKey('https://WWW.52pojie.cn/home.php?id=2&do=apply&mod=task'));
});

test('第二档：URL 只有"看起来不同"（尾斜杠/query 顺序）时仍必须命中 → 覆盖成 host_not_allowed', async () => {
  const { resolveBlockedVerdict } = await import('../run-task.mjs');
  const verdict = resolveBlockedVerdict(
    [{ url: 'https://www.52pojie.cn/forum.php', host: 'www.52pojie.cn', isMainDocument: false }],
    'https://www.52pojie.cn/forum.php/?utm_source=x',
  );
  assert.equal(verdict.override, true);
  assert.equal(verdict.host, 'www.52pojie.cn');
});

test('第一档：iframe 的导航请求被拦 ≠ 主文档被拦（isNavigationRequest 不足以判定）', async () => {
  const { resolveBlockedVerdict } = await import('../run-task.mjs');
  // 广告 iframe 被拦：isMainDocument=false → 不得覆盖
  const verdict = resolveBlockedVerdict(
    [{ url: 'https://ads.test/frame.html', host: 'ads.test', isMainDocument: false }],
    'https://www.52pojie.cn/index.php',
  );
  assert.equal(verdict.override, false);
  assert.deepEqual(verdict.hosts, ['ads.test']);
});
