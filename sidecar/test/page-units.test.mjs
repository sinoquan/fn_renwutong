// 纯函数单测：不需要浏览器、不需要 playwright（本机 Windows 没有 chromium）。
// 主机白名单的用例在 hosts 相关测试里（语义已按规格 §4 改为"默认精确匹配"）。
// 跑：cd sidecar && node --test test/
import assert from 'node:assert/strict';
import test from 'node:test';

import {
  EMPTY_TEXT_THRESHOLD,
  MAX_HTML_BYTES,
  buildHtmlPayload,
  classifyError,
  shouldCollectFrames,
  truncateToBytes,
} from '../src/page.mjs';

test('truncateToBytes：未超限时原样返回，并给出真实字节数', () => {
  const r = truncateToBytes('<html>hi</html>');
  assert.equal(r.truncated, false);
  assert.equal(r.text, '<html>hi</html>');
  assert.equal(r.bytes, Buffer.byteLength('<html>hi</html>'));
});

test('truncateToBytes：按字节截断（不是按字符），bytes 报截断前的原始值', () => {
  // 每个汉字 3 字节：10 个字 = 30 字节
  const text = '签'.repeat(10);
  const r = truncateToBytes(text, 12);
  assert.equal(r.truncated, true);
  assert.equal(r.bytes, 30);
  assert.equal(Buffer.byteLength(r.text, 'utf8') <= 12, true);
  assert.equal(r.text, '签签签签'); // 4 × 3 = 12 字节
});

test('truncateToBytes：恰好等于上限时不截断', () => {
  const text = 'a'.repeat(100);
  const r = truncateToBytes(text, 100);
  assert.equal(r.truncated, false);
  assert.equal(r.text.length, 100);
});

test('truncateToBytes：不切断代理对（emoji 不能被切成半个）', () => {
  // 🎉 是 U+1F389，在 UTF-8 里 4 字节、JS 里 2 个 code unit
  const text = '🎉🎉🎉';
  const r = truncateToBytes(text, 6); // 只装得下 1 个完整 emoji + 2 字节残片
  assert.equal(r.truncated, true);
  // 结果必须是合法 UTF-8，且不能出现孤立代理
  assert.equal(/[\uD800-\uDBFF]$/.test(r.text), false);
  assert.equal(Buffer.from(r.text, 'utf8').toString('utf8'), r.text);
});

test('truncateToBytes：默认上限与 P0 的 maxBodyBytes 一致（512 KB）', () => {
  assert.equal(MAX_HTML_BYTES, 512 * 1024);
});

test('shouldCollectFrames：frameset 页必须补 frames（52pojie 任务页就是这种）', () => {
  assert.equal(shouldCollectFrames('<html><frameset cols="20%,80%"></frameset></html>', '有文本'), true);
});

test('shouldCollectFrames：body 文本为空也必须补 frames', () => {
  assert.equal(shouldCollectFrames('<html><body></body></html>', ''), true);
  assert.equal(shouldCollectFrames('<html><body></body></html>', '   \n  '), true);
  assert.equal(EMPTY_TEXT_THRESHOLD, 0);
});

test('shouldCollectFrames：普通页面不补（避免 NDJSON 里塞整站所有 iframe）', () => {
  assert.equal(shouldCollectFrames('<html><body><p>签到成功</p></body></html>', '签到成功'), false);
});

test('buildHtmlPayload：combined = main + 各 frame 文本，空 frame 被丢掉', () => {
  const payload = buildHtmlPayload('<html><frameset/></html>', [
    { url: 'https://a.test/left', text: '左边菜单' },
    { url: 'https://a.test/empty', text: '   ' },
    { url: 'https://a.test/main', text: '主内容 签到成功' },
  ]);
  assert.equal(payload.main, '<html><frameset/></html>');
  assert.equal(payload.frames.length, 2);
  assert.equal(
    payload.combined,
    '<html><frameset/></html>\n左边菜单\n主内容 签到成功',
  );
  assert.equal(payload.truncated, false);
  assert.equal(payload.bytes, Buffer.byteLength('<html><frameset/></html>'));
});

test('buildHtmlPayload：没有 frames 时 combined 就等于 main', () => {
  const payload = buildHtmlPayload('<html>ok</html>', []);
  assert.equal(payload.combined, '<html>ok</html>');
  assert.deepEqual(payload.frames, []);
});

test('buildHtmlPayload：combined 超限时 truncated=true（不许静默截断）', () => {
  const big = 'x'.repeat(MAX_HTML_BYTES - 10);
  const payload = buildHtmlPayload(big, [{ url: 'u', text: 'y'.repeat(100) }]);
  assert.equal(payload.truncated, true);
  assert.equal(Buffer.byteLength(payload.combined, 'utf8') <= MAX_HTML_BYTES, true);
});

test('classifyError：四类失败各自可辨（契约 reason + 细分 kind）', () => {
  const navTimeout = Object.assign(new Error('page.goto: Timeout 45000ms exceeded.'), { name: 'TimeoutError' });
  assert.deepEqual(classifyError(navTimeout, 'goto'), { reason: 'sidecar_timeout', kind: 'nav_timeout' });

  const selectorTimeout = Object.assign(new Error('locator.waitFor: Timeout 5000ms exceeded.'), {
    name: 'TimeoutError',
  });
  assert.deepEqual(classifyError(selectorTimeout, 'selector'), {
    reason: 'script_step_failed',
    kind: 'selector_timeout',
  });

  assert.equal(classifyError(new Error('net::ERR_CERT_AUTHORITY_INVALID'), 'goto').kind, 'cert_error');
  assert.equal(classifyError(new Error('net::ERR_CONNECTION_REFUSED'), 'goto').kind, 'connection_refused');
  assert.equal(classifyError(new Error('net::ERR_NAME_NOT_RESOLVED'), 'goto').kind, 'dns_error');

  const other = classifyError(new Error('something weird'), 'goto');
  assert.equal(other.reason, 'internal_error');
  assert.equal(other.kind, 'unknown');
});

test('classifyError：导航超时映射到 sidecar_timeout（策略=重试 1 次），不是 script_step_failed', () => {
  const err = Object.assign(new Error('Timeout 45000ms exceeded.'), { name: 'TimeoutError' });
  assert.equal(classifyError(err, 'goto').reason, 'sidecar_timeout');
  // 同一份报错，若发生在等元素阶段则算脚本问题（不重试）
  assert.equal(classifyError(err, 'selector').reason, 'script_step_failed');
});

test('FAILURE_KINDS：六类细分各自映射到合法 reason（kind 不参与策略，reason 才是策略键）', async () => {
  const { FAILURE_KINDS, classifyError } = await import('../src/page.mjs');
  const allowedReasons = new Set(['sidecar_timeout', 'script_step_failed', 'internal_error', 'host_not_allowed']);
  for (const [kind, entry] of Object.entries(FAILURE_KINDS)) {
    assert.equal(typeof entry.reason, 'string');
    assert.equal(allowedReasons.has(entry.reason), true, `${kind} 的 reason 不在契约集合内：${entry.reason}`);
  }
  // 表里每一类都要能被 classifyError 产出，且 kind 一定落在表内（防止有人加了分支忘了加行）
  const samples = [
    [Object.assign(new Error('Timeout 1000ms exceeded'), { name: 'TimeoutError' }), 'goto', 'nav_timeout'],
    [Object.assign(new Error('Timeout 1000ms exceeded'), { name: 'TimeoutError' }), 'selector', 'selector_timeout'],
    [new Error('net::ERR_CERT_AUTHORITY_INVALID'), 'goto', 'cert_error'],
    [new Error('net::ERR_CONNECTION_REFUSED'), 'goto', 'connection_refused'],
    [new Error('net::ERR_NAME_NOT_RESOLVED'), 'goto', 'dns_error'],
    [new Error('net::ERR_ABORTED'), 'goto', 'nav_failed'],
    [new Error('别的东西'), 'goto', 'unknown'],
  ];
  for (const [err, phase, wantKind] of samples) {
    const got = classifyError(err, phase);
    assert.equal(got.kind, wantKind);
    assert.equal(FAILURE_KINDS[wantKind] !== undefined, true);
  }
});

test('isMainDocumentRequest：只认主 frame 的导航请求（iframe 的文档请求不算）', async () => {
  const { isMainDocumentRequest } = await import('../src/page.mjs');

  const mainFrame = { name: 'main', parentFrame: () => null };
  const iframe = { name: 'ad', parentFrame: () => mainFrame };
  const mkReq = (frame, nav) => ({ isNavigationRequest: () => nav, frame: () => frame });

  assert.equal(isMainDocumentRequest(mkReq(mainFrame, true), mainFrame), true);
  // iframe 的文档请求：isNavigationRequest 也是 true，但不该算主文档
  assert.equal(isMainDocumentRequest(mkReq(iframe, true), mainFrame), false);
  // 子资源请求
  assert.equal(isMainDocumentRequest(mkReq(mainFrame, false), mainFrame), false);
  // 没有 mainFrame 传入时退化为"没有父 frame"
  assert.equal(isMainDocumentRequest(mkReq(mainFrame, true)), true);
  assert.equal(isMainDocumentRequest(mkReq(iframe, true)), false);
  // 异常输入不 panic
  assert.equal(isMainDocumentRequest(null, mainFrame), false);
  assert.equal(isMainDocumentRequest({}, mainFrame), false);
});
