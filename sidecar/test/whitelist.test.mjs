// 主机白名单（规格 §4）与脚本白名单（规格 §1-§6）的单测。
// 全部是纯逻辑 + 临时目录，不需要浏览器。
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import { isSubsetOfHosts, matchHost, parseAllowedHost } from '../src/hosts.mjs';
import { loadManifest, validateEntryPath, verifyAll, verifyScript } from '../src/whitelist.mjs';

test('parseAllowedHost：精确 / 通配合法，裸 * 与 *.cn 与中间 * 一律拒绝', () => {
  assert.deepEqual(parseAllowedHost('www.52pojie.cn'), { ok: true, kind: 'exact', host: 'www.52pojie.cn' });
  assert.deepEqual(parseAllowedHost('*.52pojie.cn'), { ok: true, kind: 'wildcard', host: '52pojie.cn' });

  for (const bad of ['*', '*.cn', 'www.*.cn', '**.52pojie.cn', 'a b.com', '']) {
    assert.equal(parseAllowedHost(bad).ok, false, `${bad} 应被拒绝`);
  }
});

test('matchHost：精确匹配不放行子域与父域（与 Go 侧语义不同，规格要求显式）', () => {
  assert.equal(matchHost('https://www.52pojie.cn/index.php', ['www.52pojie.cn']).allowed, true);
  // 父域不算
  assert.equal(matchHost('https://52pojie.cn/', ['www.52pojie.cn']).allowed, false);
  // 子域也不算
  assert.equal(matchHost('https://bbs.52pojie.cn/', ['www.52pojie.cn']).allowed, false);
});

test('matchHost：通配符只放行真子域，且不含裸域本身', () => {
  assert.equal(matchHost('https://bbs.52pojie.cn/', ['*.52pojie.cn']).allowed, true);
  assert.equal(matchHost('https://a.b.52pojie.cn/', ['*.52pojie.cn']).allowed, true);
  assert.equal(matchHost('https://52pojie.cn/', ['*.52pojie.cn']).allowed, false);
});

test('matchHost：后缀伪装、非 http(s) scheme、非法 URL 都拦', () => {
  assert.equal(matchHost('https://badexample.com/', ['example.com']).allowed, false);
  assert.equal(matchHost('https://evilexample.com/', ['*.example.com']).allowed, false);
  assert.equal(matchHost('file:///etc/passwd', ['example.com']).rule, 'scheme_not_allowed');
  assert.equal(matchHost('not-a-url', ['example.com']).rule, 'url_invalid');
});

test('matchHost：端口不参与比较，但 url 原样保留', () => {
  assert.equal(matchHost('https://www.52pojie.cn:8443/x', ['www.52pojie.cn']).allowed, true);
});

test('isSubsetOfHosts：请求只能收窄，不能放大', () => {
  assert.equal(isSubsetOfHosts(['www.52pojie.cn'], ['www.52pojie.cn']).ok, true);
  // 清单是精确主机：请求加了别的域 → 拒绝
  assert.equal(isSubsetOfHosts(['www.52pojie.cn', 'evil.test'], ['www.52pojie.cn']).ok, false);
  // 清单是通配：请求用其子域 ok，用裸域也 ok（都是清单覆盖范围内）
  assert.equal(isSubsetOfHosts(['bbs.52pojie.cn'], ['*.52pojie.cn']).ok, true);
  // 清单是精确：请求写通配属于放大 → 拒绝
  assert.equal(isSubsetOfHosts(['*.52pojie.cn'], ['www.52pojie.cn']).ok, false);
});

test('validateEntryPath：目录穿越与绝对路径被拒', () => {
  assert.equal(validateEntryPath('52pojie/login@1.0.0.mjs').ok, true);
  assert.equal(validateEntryPath('common/util.mjs').ok, true);
  for (const bad of ['../../etc/passwd', '/etc/passwd', '..\\..\\win.ini', '52pojie/x.js', '']) {
    assert.equal(validateEntryPath(bad).ok, false, `${bad} 应被拒绝`);
  }
});

/** 造一个临时 sidecar 根，写入脚本与清单。 */
async function fixture({ scriptBody = 'export default async () => ({});\n', tamper = false, badPath = null } = {}) {
  const root = await mkdtemp(path.join(os.tmpdir(), 'rw-sidecar-test-'));
  await mkdir(path.join(root, 'scripts', '52pojie'), { recursive: true });
  const entryRel = badPath || '52pojie/login@1.0.0.mjs';
  const entryAbs = path.join(root, 'scripts', entryRel);
  await mkdir(path.dirname(entryAbs), { recursive: true });
  await writeFile(entryAbs, scriptBody, 'utf8');
  const sha = createHash('sha256').update(Buffer.from(scriptBody, 'utf8')).digest('hex');
  const manifest = {
    schema: 1,
    scripts: [
      {
        id: '52pojie/login',
        version: '1.0.0',
        entry: entryRel,
        sha256: tamper ? 'a'.repeat(64) : sha,
        allowedHosts: ['www.52pojie.cn'],
      },
    ],
    shared: [],
  };
  await writeFile(path.join(root, 'scripts', 'manifest.json'), JSON.stringify(manifest), 'utf8');
  return { root, sha };
}

test('verifyScript：hash 一致才放行；篡改一个字节即 script_hash_mismatch', async () => {
  const { root } = await fixture();
  const loaded = await loadManifest(root);
  assert.equal(loaded.ok, true);
  const good = await verifyScript(root, loaded.manifest, '52pojie/login', '1.0.0');
  assert.equal(good.ok, true);
  assert.equal(good.record.entry, '52pojie/login@1.0.0.mjs');

  const tampered = await fixture({ tamper: true });
  const loaded2 = await loadManifest(tampered.root);
  const bad = await verifyScript(tampered.root, loaded2.manifest, '52pojie/login', '1.0.0');
  assert.equal(bad.ok, false);
  assert.equal(bad.reason, 'script_hash_mismatch');
  // 只报前 12 位，便于对比又不制造噪声
  assert.match(bad.message, /expect=[0-9a-f]{12} actual=[0-9a-f]{12}/);

  await rm(root, { recursive: true, force: true });
  await rm(tampered.root, { recursive: true, force: true });
});

test('verifyScript：清单里没有的 id/版本 → script_not_whitelisted', async () => {
  const { root } = await fixture();
  const loaded = await loadManifest(root);
  const miss = await verifyScript(root, loaded.manifest, '52pojie/login', '9.9.9');
  assert.equal(miss.reason, 'script_not_whitelisted');
  const missId = await verifyScript(root, loaded.manifest, 'other/site', '1.0.0');
  assert.equal(missId.reason, 'script_not_whitelisted');
  await rm(root, { recursive: true, force: true });
});

test('loadManifest：坏 schema / 非法 entry / 非法 sha 都拒绝，且给 script_not_whitelisted', async () => {
  const { root } = await fixture();
  const manifestPath = path.join(root, 'scripts', 'manifest.json');
  const base = JSON.parse(await (await import('node:fs/promises')).readFile(manifestPath, 'utf8'));

  const cases = [
    { ...base, schema: 2 },
    { ...base, scripts: [{ ...base.scripts[0], entry: '../escape.mjs' }] },
    { ...base, scripts: [{ ...base.scripts[0], sha256: 'XYZ' }] },
    { ...base, scripts: [{ ...base.scripts[0], allowedHosts: [] }] },
  ];
  for (const m of cases) {
    await writeFile(manifestPath, JSON.stringify(m), 'utf8');
    const res = await loadManifest(root);
    assert.equal(res.ok, false);
    assert.equal(res.reason, 'script_not_whitelisted');
  }
  await rm(root, { recursive: true, force: true });
});

test('verifyAll：全绿 exit 0 语义；篡改后 failures>0 且行内含 reason', async () => {
  const { root } = await fixture();
  const ok = await verifyAll(root);
  assert.equal(ok.ok, true);
  assert.deepEqual(ok.lines, ['OK    52pojie/login@1.0.0']);

  const tampered = await fixture({ tamper: true });
  const bad = await verifyAll(tampered.root);
  assert.equal(bad.ok, false);
  assert.equal(bad.failures > 0, true);
  assert.match(bad.lines[0], /FAIL.*script_hash_mismatch/);

  await rm(root, { recursive: true, force: true });
  await rm(tampered.root, { recursive: true, force: true });
});

test('静态检查：动态 import / eval / new Function 会被拦（规格 §5.3 的静态防线）', async () => {
  const { checkSource } = await import('../src/staticcheck.mjs');

  const bad = checkSource(
    [
      "const cp = await import('node:child_process');",
      'const f = new Function("return 1");',
      'eval("1+1");',
    ].join('\n'),
    'bad.mjs',
  );
  assert.equal(bad.ok, false);
  const rules = bad.violations.map((v) => v.rule);
  assert.deepEqual(rules.sort(), ['no-eval', 'no-import-expression', 'no-new-func']);

  // 注释里提到这些词不算违规（否则文档就没法写）
  const commented = checkSource("// 不要用 eval( 或 import(\nconst x = 1;\n", 'ok.mjs');
  assert.equal(commented.ok, true);

  // 正常脚本必须通过
  const good = checkSource(
    "export default async function run(ctx) {\n  ctx.step('打开首页');\n  await ctx.page.goto('https://www.52pojie.cn/index.php');\n}\n",
    'good.mjs',
  );
  assert.equal(good.ok, true);
});

test('verifyAll：脚本里出现 import() → script_invalid（且行内指出规则与位置）', async () => {
  const body = "export default async () => { await import('node:child_process'); };\n";
  const { root } = await fixture({ scriptBody: body });
  const res = await verifyAll(root);
  assert.equal(res.ok, false);
  assert.match(res.lines[0], /script_invalid.*no-import-expression/);
  await rm(root, { recursive: true, force: true });
});
