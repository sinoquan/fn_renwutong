// launcher 里**不需要浏览器**的那部分：HOME 解析/可写性/自建目录清理/同步强杀。
// 需要 chromium 的路径留给 NAS 验收（本机 Windows 没有 chromium）。
import assert from 'node:assert/strict';
import { chmod, mkdtemp, readdir, rm, stat } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import { Launcher, OWN_HOME_PREFIX, isWritableDir } from '../src/launcher.mjs';

test('isWritableDir：可写目录 true，不存在的目录 false', async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'rw-w-'));
  assert.equal(await isWritableDir(dir), true);
  await rm(dir, { recursive: true, force: true });
  assert.equal(await isWritableDir(dir), false);
  assert.equal(await isWritableDir(''), false);
});

test('isWritableDir：只读目录 false（Windows 上 chmod 不生效，跳过）', { skip: process.platform === 'win32' }, async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'rw-ro-'));
  await chmod(dir, 0o500);
  try {
    assert.equal(await isWritableDir(dir), false);
  } finally {
    await chmod(dir, 0o700);
    await rm(dir, { recursive: true, force: true });
  }
});

test('恰好这台的场景：HOME 指向不可写目录 → available() 报 browser_home_unwritable 而不是崩溃', { skip: process.platform === 'win32' }, async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'rw-badhome-'));
  await chmod(dir, 0o500);
  try {
    const launcher = new Launcher({ homeDir: dir });
    const res = await launcher.available();
    assert.equal(res.ok, false);
    // 关键：不是 browser_launch_failed（那个会让人去查 --no-sandbox）
    assert.equal(res.reason, 'browser_home_unwritable');
    assert.match(res.message, /不可写/);
    await launcher.close();
  } finally {
    await chmod(dir, 0o700);
    await rm(dir, { recursive: true, force: true });
  }
});

test('不传 homeDir 时自建 HOME：目录在 tmp 下、可写，close() 后删掉', async () => {
  const launcher = new Launcher({});
  const home = await launcher.prepareHome();
  assert.equal(path.dirname(home), os.tmpdir());
  assert.match(path.basename(home), new RegExp(`^${OWN_HOME_PREFIX}`));
  assert.equal(await isWritableDir(home), true);

  await launcher.close();
  await assert.rejects(stat(home), /ENOENT/, 'close() 应删掉自建的 HOME');
});

test('显式 --home 覆盖：不会在 close() 时被删（那是别人的目录）', async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'rw-myhome-'));
  const launcher = new Launcher({ homeDir: dir });
  assert.equal(await launcher.prepareHome(), dir);
  await launcher.close();
  const st = await stat(dir); // 还在
  assert.equal(st.isDirectory(), true);
  const left = await readdir(dir);
  assert.deepEqual(left, [], '探测用的临时文件不应残留');
  await rm(dir, { recursive: true, force: true });
});

test('killNow：没有进程时安全 no-op（exit 回调里不能抛）', () => {
  const launcher = new Launcher({});
  assert.doesNotThrow(() => launcher.killNow());
  assert.doesNotThrow(() => launcher.killNow());
});
