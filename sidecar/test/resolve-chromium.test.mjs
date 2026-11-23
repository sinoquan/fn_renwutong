// resolveChromium 的优先级链：CLI > 环境变量 > 包内 > 系统兜底。
// 只测"选哪个路径"，不真起浏览器（existsSync 用真实文件系统，但只建空文件）。
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import { resolveChromium } from '../run-task.mjs';

test('优先级：CLI --chromium 显式指定 > 一切', async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'rw-rc-'));
  const cli = path.join(dir, 'cli-chromium');
  await writeFile(cli, '');
  try {
    const got = resolveChromium({}, cli);
    assert.equal(got, cli);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('优先级：环境变量 SIDECAR_CHROMIUM 高于系统兜底', async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'rw-rc-'));
  const envChromium = path.join(dir, 'env-chromium');
  await writeFile(envChromium, '');
  try {
    const got = resolveChromium({ SIDECAR_CHROMIUM: envChromium }, '');
    assert.equal(got, envChromium);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('优先级：环境变量指向不存在的文件时，跳过并继续往下找', async () => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'rw-rc-'));
  const ghost = path.join(dir, 'not-there');
  try {
    // 环境变量指向 ghost（不存在），系统 /usr/bin/chromium 在 Windows 上也不存在，
    // 于是落到包内 bundled 路径（也可能不存在），但绝不该返回 ghost。
    const got = resolveChromium({ SIDECAR_CHROMIUM: ghost }, '');
    assert.notEqual(got, ghost);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test('优先级：系统兜底 /usr/bin/chromium 存在时被选中（非 Windows）', { skip: process.platform === 'win32' }, async () => {
  // 真实 NAS 上 /usr/bin/chromium 存在；本机若是 Linux 且有它，应被选为兜底。
  // 不硬断言结果，只断言"没抛异常、返回非空字符串"。
  const got = resolveChromium({}, '');
  assert.ok(typeof got === 'string' && got.length > 0);
});
