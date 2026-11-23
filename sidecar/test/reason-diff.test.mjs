// 闸自身的单测：一个"不验证的闸"等于没有闸。
// 重点不是覆盖率，而是这几条真的会让它红/绿。
import assert from 'node:assert/strict';
import test from 'node:test';

import {
  extractCaseStrings,
  extractMapKeys,
  missingInGo,
  scanReasonLiterals,
} from '../tools/reason-diff.mjs';

test('missingInGo：故意造一个 Go 侧没有的码 → 必须出现在致命项里', () => {
  const a = new Set(['script_step_failed', 'brand_new_code']);
  const b = new Set(['script_step_failed']);
  assert.deepEqual(missingInGo(a, b), ['brand_new_code']);
  // 两侧一致时为空
  assert.deepEqual(missingInGo(new Set(['x']), new Set(['x'])), []);
});

test('scanReasonLiterals：字面量收进 literals，透传进 derived，"核不出来"进 unparsed', () => {
  const files = [
    {
      file: 'fake.mjs',
      text: [
        "out.emit({ reason: 'host_not_allowed' });",
        'out.emit({ reason: avail.reason });',
        'out.emit({ reason: err.sidecarReason });',
        "out.emit({ reason: '' });",
        'out.emit({ reason: someVar });',
        "out.emit({ reason: picked || '' });",
        "console.error('建议改用 ctx.fail(reason, kind)');",
      ].join('\n'),
    },
  ];
  const { literals, unparsed, derived } = scanReasonLiterals(files);

  assert.equal(literals.has('host_not_allowed'), true);
  // 透传：来源在别处，不该算"核不出来"
  assert.equal(derived.some((d) => d.includes('avail.reason')), true);
  assert.equal(derived.some((d) => d.includes('err.sidecarReason')), true);
  // 裸空串 = "没有 reason"，跳过（launcher 成功时就是 reason: ''）
  assert.equal([...literals].some((x) => x === ''), false);
  // 真正核不出来的两种：变量、`|| ''` 的占位式
  assert.equal(unparsed.some((u) => u.includes('someVar')), true);
  assert.equal(unparsed.some((u) => u.includes("picked || ''")), true);
  // 字符串里的 ctx.fail(...) 是提示文案，不是代码
  assert.equal(unparsed.some((u) => u.includes('ctx.fail')), false);
});

test('extractMapKeys / extractCaseStrings：解析不出时返回 null（调用方据此 fail）', () => {
  const goSrc = [
    'var reasonPolicies = map[string]RunPolicy{',
    '\t"alpha": {Notify: true},',
    '\t"beta": {},',
    '}',
    '',
    'func EnvBlockedReason(reason string) bool {',
    '\tswitch reason {',
    '\tcase "alpha", "gamma":',
    '\t\treturn true',
    '\t}',
    '\treturn false',
    '}',
  ].join('\n');

  assert.deepEqual([...extractMapKeys(goSrc, 'reasonPolicies')], ['alpha', 'beta']);
  assert.deepEqual([...extractCaseStrings(goSrc, 'EnvBlockedReason')], ['alpha', 'gamma']);
  // 找不到变量/函数 → null（"解析失败"必须能被区分于"确实没有"）
  assert.equal(extractMapKeys(goSrc, 'noSuchTable'), null);
  assert.equal(extractCaseStrings(goSrc, 'NoSuchFunc'), null);
});
