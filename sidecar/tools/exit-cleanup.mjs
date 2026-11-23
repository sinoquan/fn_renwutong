#!/usr/bin/env node
// NAS 自查：起一次 Chromium 再关掉，确认"退出即干净"。
//
// 为什么不进 `npm test`：它要真的起浏览器（NAS 才有），本机跑会直接 skip。
// 用法（在 NAS 上）：
//   /opt/renwutong-sidecar/node/bin/node test/exit-cleanup.mjs
// 退出码：0 = 干净；1 = 还有残留进程（把 pid 与 cmdline 打出来）。
//
// 这是 team-lead 要求的"一条命令自查"：以后每次改 launcher 都能自己验，
// 不用等上 NAS 让人工 pgrep。

import { execFileSync } from 'node:child_process';
import { readdirSync, readFileSync } from 'node:fs';
import os from 'node:os';

import { Launcher } from '../src/launcher.mjs';

/**
 * 数 chromium 进程。
 *
 * ⚠️ **绝不能用 `pgrep -f /usr/lib/chromium/chromium`**：执行 pgrep 的那个进程，
 * 命令行里就含这个字符串，会自己匹配自己 —— 断言永远不可能为 0。
 * 正确做法是按**进程名**数（/proc/<pid>/comm），或 `ps -eo comm=`。
 */
function countChromium() {
  const hits = [];
  if (process.platform === 'linux') {
    for (const name of readdirSync('/proc')) {
      if (!/^\d+$/.test(name)) {
        continue;
      }
      let comm = '';
      try {
        comm = readFileSync(`/proc/${name}/comm`, 'utf8').trim();
      } catch {
        continue;
      }
      if (/^chrom(e|ium)/i.test(comm)) {
        let cmdline = '';
        try {
          cmdline = readFileSync(`/proc/${name}/cmdline`, 'utf8').replace(/\0/g, ' ').trim();
        } catch {
          /* ignore */
        }
        hits.push({ pid: Number(name), comm, cmdline });
      }
    }
    return hits;
  }
  try {
    const out = execFileSync('ps', ['-eo', 'pid=,comm='], { encoding: 'utf8' });
    for (const line of out.split('\n').filter(Boolean)) {
      const [pid, ...rest] = line.trim().split(/\s+/);
      const comm = rest.join(' ');
      if (/^chrom(e|ium)/i.test(comm)) {
        hits.push({ pid: Number(pid), comm, cmdline: '' });
      }
    }
  } catch {
    /* 没有 ps 就返回空 */
  }
  return hits;
}

/** 列出 tmp 下本次相关的临时目录（HOME / profile）。 */
function tmpArtifacts() {
  return readdirSync(os.tmpdir()).filter(
    (name) => name.startsWith('rw-sidecar-home-') || name.startsWith('rw-sidecar-profile-'),
  );
}

const beforeArtifacts = new Set(tmpArtifacts());
const launcher = new Launcher({ idleMs: 0 }); // idleMs=0：只测"主动关闭"这条路径

// 把每次 run 的 profile 目录当指纹（它随 run 唯一）
process.on('exit', () => launcher.killNow());

const started = Date.now();
const avail = await launcher.available();
if (!avail.ok) {
  console.error(`环境不可用：${avail.reason} ${avail.message}`);
  process.exit(2);
}
console.log(`Chromium ${avail.version} 就绪（${Date.now() - started}ms）`);

const profiler = launcher.profileDir;
console.log(`profile = ${profiler || '(已清理)'}`);

const before = countChromium();
console.log(`关闭前：${before.length} 个 chromium 进程（按 comm 数，不会自匹配）`);

await launcher.close({ graceMs: 800 });
const elapsed = Date.now() - started;

// close() 返回后必须立刻干净，不给任何宽限
const after = countChromium();
if (after.length > 0) {
  console.error(`❌ 关闭后仍有 ${after.length} 个残留进程（总耗时 ${elapsed}ms）：`);
  for (const p of after.slice(0, 12)) {
    console.error(`   pid=${p.pid} comm=${p.comm} ${p.cmdline.slice(0, 140)}`);
  }
  process.exit(1);
}
// HOME 与 profile 也是"应该为 0"的断言：目录残留会让下次排查以为有进程漏了
// 只断言"本次跑出来的"目录；跑之前就存在的（别人的并发 run / 历史残留）只提示不判失败
const leftovers = tmpArtifacts().filter((name) => !beforeArtifacts.has(name));
if (leftovers.length > 0) {
  console.error(`❌ 临时目录残留 ${leftovers.length} 个：${leftovers.slice(0, 8).join(', ')}`);
  process.exit(1);
}
console.log(`✅ 关闭后 0 个残留（进程/临时目录都干净，总耗时 ${elapsed}ms）`);
process.exit(0);
