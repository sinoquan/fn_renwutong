// NDJSON 写出器与脱敏的单测（不需要浏览器）。
import assert from 'node:assert/strict';
import test from 'node:test';

import { Ndjson, SENSITIVE_KEY, maskSecrets, maskUrl } from '../src/ndjson.mjs';

/** 捕获本次调用期间写到 stdout 的内容。 */
function captureStdout(fn) {
  const chunks = [];
  const original = process.stdout.write.bind(process.stdout);
  process.stdout.write = (chunk) => {
    chunks.push(String(chunk));
    return true;
  };
  try {
    fn();
  } finally {
    process.stdout.write = original;
  }
  return chunks.join('');
}

test('Ndjson：一行一个对象、\n 结尾、无缩进，seq 从 1 开始不跳号', () => {
  const out = new Ndjson('run-1');
  const text = captureStdout(() => {
    out.emit({ type: 'start', node: 'v22.0.0' });
    out.emit({ type: 'step', name: '打开首页' });
    out.emit({ type: 'result', ok: true, status: 200 });
  });

  const lines = text.split('\n').filter((l) => l !== '');
  assert.equal(lines.length, 3);
  const parsed = lines.map((l) => JSON.parse(l));
  assert.deepEqual(
    parsed.map((p) => p.type),
    ['start', 'step', 'result'],
  );
  assert.deepEqual(
    parsed.map((p) => p.seq),
    [1, 2, 3],
  );
  for (const p of parsed) {
    assert.equal(p.runId, 'run-1');
    assert.equal(typeof p.ts, 'number');
  }
  // 每行不能有缩进/换行（JSON.stringify 默认单行，这里防有人改成 pretty）
  for (const l of lines) {
    assert.equal(l.includes('\n'), false);
    assert.equal(/^\s/.test(l), false);
  }
});

test('Ndjson：payload 里的 type/seq/runId 不允许覆盖契约字段', () => {
  const out = new Ndjson('run-2');
  const text = captureStdout(() => {
    out.emit({ type: 'step', seq: 999, runId: 'evil', name: 'x' });
  });
  const line = JSON.parse(text.trim());
  assert.equal(line.seq, 1);
  assert.equal(line.runId, 'run-2');
  assert.equal(line.type, 'step');
});

test('maskUrl：只脱敏"参数名命中敏感词"的值，参数名保留', () => {
  const masked = maskUrl('https://example.com/a?token=abc123&page=2&cookie=xyz');
  assert.match(masked, /token=\*\*\*/);
  assert.match(masked, /cookie=\*\*\*/);
  assert.match(masked, /page=2/); // 非敏感参数不动
  assert.equal(masked.includes('abc123'), false);
});

test('maskSecrets：键名命中敏感词的值替换为 ***，嵌套也要脱', () => {
  const input = {
    message: 'ok',
    nested: { password: 'p@ss', note: 'fine' },
    headers: { Authorization: 'Bearer abc', Accept: 'text/html' },
  };
  const masked = maskSecrets(input);
  assert.equal(masked.nested.password, '***');
  assert.equal(masked.nested.note, 'fine');
  assert.equal(masked.headers.Authorization, '***');
  assert.equal(masked.headers.Accept, 'text/html');
});

test('maskSecrets：非敏感键里的 URL 仍按 maskUrl 处理 query', () => {
  const masked = maskSecrets({ url: 'https://a.test/x?session=deadbeef&id=7' });
  assert.equal(masked.url.includes('deadbeef'), false);
  assert.match(masked.url, /id=7/);
});

test('maskSecrets：result 顶层的 cookies 原样保留（契约要求交给调用方回灌）', () => {
  const masked = maskSecrets(
    { ok: true, cookies: [{ name: 'c_secure', value: 'v1' }], data: { token: 'should-mask' } },
    { topLevel: true },
  );
  assert.deepEqual(masked.cookies, [{ name: 'c_secure', value: 'v1' }]);
  assert.equal(masked.data.token, '***');
});

test('SENSITIVE_KEY：口令/令牌/会话类键名全覆盖', () => {
  for (const key of ['cookie', 'cookies', 'token', 'accessToken', 'password', 'secret', 'session', 'Authorization']) {
    assert.equal(SENSITIVE_KEY.test(key), true, `${key} 应命中敏感词`);
  }
  for (const key of ['url', 'html', 'message', 'status', 'step']) {
    assert.equal(SENSITIVE_KEY.test(key), false, `${key} 不该命中敏感词`);
  }
});

test('脱敏反向断言：除 result.cookies 外，任何一行都不得出现 cookie/令牌明文', () => {
  const secret = 'PLAINTEXT_SECRET_VALUE';
  const out = new Ndjson('run-3');
  const text = captureStdout(() => {
    // log 行里带敏感键 → 必须脱敏
    out.emit({ type: 'log', level: 'info', msg: 'debug', cookie: secret });
    // step 行里带 URL 的敏感 query → 只脱敏该参数
    out.emit({ type: 'step', name: '打开首页', url: `https://a.test/x?token=${secret}&id=7` });
    // error 行里带敏感键 → 必须脱敏
    out.emit({ type: 'error', ok: false, reason: 'script_step_failed', message: 'fail', session: secret });
    // result 行的 cookies 是交付物 → 原样保留
    out.emit({ type: 'result', ok: true, cookies: [{ name: 'c', value: secret }] });
  });

  const lines = text.split('\n').filter(Boolean).map((l) => JSON.parse(l));
  const resultLine = lines.find((l) => l.type === 'result');
  assert.deepEqual(resultLine.cookies, [{ name: 'c', value: secret }]);

  // 除 result 行外，任何一行的序列化文本里都不许出现明文
  for (const l of lines.filter((x) => x.type !== 'result')) {
    assert.equal(JSON.stringify(l).includes(secret), false, `${l.type} 行泄露了明文：${JSON.stringify(l)}`);
  }
});
