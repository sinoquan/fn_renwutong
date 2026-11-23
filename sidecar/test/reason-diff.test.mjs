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

// 父进程看门狗：主程序被 kill -9 时 Go 侧清理不会跑，只能由子进程自己发现。
// 这两条测的是"判据"本身，不必真起浏览器。
import { isProcessAlive, startParentWatch } from '../run-task.mjs';

test('isProcessAlive：活着的 pid true、明显不存在的 pid false、非法值 false', () => {
  assert.equal(isProcessAlive(process.pid), true);
  // 用一个几乎不可能存在的 pid（Linux pid 上限默认 ~4M，这里取一个远超上限的值）
  assert.equal(isProcessAlive(4_000_000), false);
  assert.equal(isProcessAlive(0), false);
  assert.equal(isProcessAlive(-1), false);
  assert.equal(isProcessAlive(undefined), false);
});

test('startParentWatch：父进程消失时回调被调用；stop 之后不再调用', async () => {
  let calls = 0;
  // 传一个不存在的 pid → 第一次 tick 就应判定为孤儿
  const stop = startParentWatch(4_000_000, () => {
    calls += 1;
  }, 20);
  await new Promise((r) => setTimeout(r, 80));
  stop();
  const afterStop = calls;
  await new Promise((r) => setTimeout(r, 80));
  assert.equal(calls, afterStop, 'stop 之后不该再回调（正常结束时不能把自己判成孤儿）');
  assert.ok(afterStop >= 1, '孤儿必须被发现，否则主程序被 kill -9 后 Chromium 会一直留着');

  // 父进程还活着时不该误报（用自己当"父"）
  let falseAlarm = 0;
  const stop2 = startParentWatch(process.pid, () => {
    falseAlarm += 1;
  }, 20);
  await new Promise((r) => setTimeout(r, 80));
  stop2();
  assert.equal(falseAlarm, 0, '父进程活着时不能误杀 —— 那等于随机丢一次签到');
});
