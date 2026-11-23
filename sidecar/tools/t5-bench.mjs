#!/usr/bin/env node
// T5 验收台：在 NAS 上连跑 N 次 52pojie login，产出可粘贴进 README 的表格。
//
// 用法（NAS）：
//   node tools/t5-bench.mjs --task /tmp/t5-task.json            # 默认跑 3 次
//   node tools/t5-bench.mjs --task /tmp/t5-task.json --runs 3 --selector-check
//
// 它做四件事（对应 team-lead 给的 T5 判据）：
//   1. 连跑 N 次，逐次记录：耗时 / PSS 峰值 / exit code / NDJSON 行数 / 判定字段；
//   2. 每次跑完**立即**按 comm 数 chromium（绝不用 `pgrep -f`，它会自匹配）；
//   3. `--selector-check`：在**临时副本**里造一个"选择器写错"的脚本（不改仓库），
//      断言 reason=script_step_failed 且 kind=selector_timeout；
//   4. 打印 markdown 表格 + 断言汇总，退出码 0/1。
//
// 为什么造脚本要复制到临时目录：白名单是 hash 校验的，往仓库里塞一个"故意写错"的脚本
// 会污染 manifest；复制一份、重算 hash、跑完删掉，既真实验证了整条链路，又不留痕迹。

import { spawn } from 'node:child_process';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { cpSync, existsSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { Launcher } from '../src/launcher.mjs';

const ROOT = path.dirname(path.dirname(fileURLToPath(import.meta.url)));
const NODE = process.execPath;

function parseArgv(argv) {
  const out = { runs: 3, selectorCheck: false };
  for (let i = 0; i < argv.length; i += 1) {
    const t = argv[i];
    if (t === '--selector-check') {
      out.selectorCheck = true;
      continue;
    }
    if (t === '--host-blocked') {
      out.hostBlocked = true;
      continue;
    }
    if (t === '--task' || t === '--runs') {
      const v = argv[i + 1];
      if (v === undefined) throw new Error(`${t} 缺少取值`);
      i += 1;
      if (t === '--task') out.task = v;
      else out.runs = Number(v);
      continue;
    }
    throw new Error(`未知参数：${t}`);
  }
  return out;
}

/** 按**进程名**数 chromium（/proc/<pid>/comm），不会自匹配。 */
function chromiumPids() {
  const pids = [];
  if (process.platform !== 'linux') return pids;
  for (const name of readdirSync('/proc')) {
    if (!/^\d+$/.test(name)) continue;
    try {
      const comm = readFileSync(`/proc/${name}/comm`, 'utf8').trim();
      if (/^chrom(e|ium)/i.test(comm)) pids.push(Number(name));
    } catch {
      /* 进程已退出 */
    }
  }
  return pids;
}

/** 汇总所有 chromium 进程的 PSS（KB）。PSS 才是真实占用，RSS 会把共享页重复计算。 */
function totalPssKb() {
  let sum = 0;
  for (const pid of chromiumPids()) {
    try {
      const text = readFileSync(`/proc/${pid}/smaps_rollup`, 'utf8');
      const m = /^Pss:\s+(\d+) kB/m.exec(text);
      if (m) sum += Number(m[1]);
    } catch {
      /* 进程刚好退出 */
    }
  }
  return sum;
}

/** 跑一次 CLI，流式收集 stdout 的 NDJSON 行，返回 { code, lines, ms, pssPeakKb }。 */
function runOnce(args) {
  return new Promise((resolve) => {
    const started = Date.now();
    const child = spawn(NODE, args, { cwd: ROOT, stdio: ['ignore', 'pipe', 'pipe'] });
    const chunks = [];
    const errChunks = [];
    let pssPeak = 0;
    const timer = setInterval(() => {
      const kb = totalPssKb();
      if (kb > pssPeak) pssPeak = kb;
    }, 200);
    child.stdout.on('data', (c) => chunks.push(String(c)));
    child.stderr.on('data', (c) => errChunks.push(String(c)));
    child.on('close', (code) => {
      clearInterval(timer);
      const text = chunks.join('');
      const lines = text.split('\n').filter((l) => l !== '').map((l) => {
        try {
          return JSON.parse(l);
        } catch {
          return { parseError: l.slice(0, 120) };
        }
      });
      resolve({
        code,
        lines,
        ms: Date.now() - started,
        pssPeakKb: pssPeak,
        stderrTail: errChunks.join('').slice(-800),
      });
    });
  });
}

/** 在临时副本里造一个"选择器写错"的脚本，验证失败分类。 */
function prepareSelectorBrokenCopy() {
  const dir = mkdtempSync(path.join(os.tmpdir(), 'rw-s1-selftest-'));
  for (const entry of ['run-task.mjs', 'package.json', 'src', 'scripts']) {
    cpSync(path.join(ROOT, entry), path.join(dir, entry), { recursive: true });
  }
  // 依赖不是仓库的一部分（NAS 上在 /opt），临时副本必须软链过去，
  // 否则 `import('playwright-core')` 立刻失败 —— 那样测的是"依赖没装"，不是"选择器写错"。
  const depCandidates = [
    path.join(ROOT, 'node_modules'),
    path.join(path.dirname(ROOT), 'node_modules'),
    '/opt/renwutong-sidecar/node_modules',
  ];
  const dep = depCandidates.find((p) => existsSync(path.join(p, 'playwright-core')));
  if (!dep) {
    throw new Error(`找不到 playwright-core（试过：${depCandidates.join(', ')}），临时副本无法执行`);
  }
  symlinkSync(dep, path.join(dir, 'node_modules'), 'dir');
  const script = `export default async function run(ctx) {
  ctx.step('故意等一个不存在的元素');
  await ctx.page.goto('https://www.52pojie.cn/index.php', { waitUntil: 'load', timeout: Math.max(1000, ctx.deadline - Date.now()) });
  await ctx.page.waitForSelector('#this-selector-does-not-exist', { timeout: 2000 });
}
`;
  const scriptPath = path.join(dir, 'scripts', '52pojie', 'selector_miss@1.0.0.mjs');
  writeFileSync(scriptPath, script, 'utf8');
  const manifestPath = path.join(dir, 'scripts', 'manifest.json');
  const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'));
  manifest.scripts.push({
    id: '52pojie/selector_miss',
    version: '1.0.0',
    entry: '52pojie/selector_miss@1.0.0.mjs',
    sha256: createHash('sha256').update(Buffer.from(script, 'utf8')).digest('hex'),
    allowedHosts: ['www.52pojie.cn'],
    timeoutMs: 45000,
    params: [],
  });
  writeFileSync(manifestPath, JSON.stringify(manifest, null, 2), 'utf8');
  return dir;
}

function resultOf(line) {
  return line && line.type === 'result' ? line : null;
}
function errorOf(line) {
  return line && line.type === 'error' ? line : null;
}

const args = parseArgv(process.argv.slice(2));
if (!args.task) {
  console.error('用法：node tools/t5-bench.mjs --task /tmp/t5-task.json [--runs 3] [--selector-check]');
  process.exit(2);
}
if (process.platform !== 'linux') {
  console.error('T5 必须在 NAS(Linux) 上跑：本机没有 chromium');
  process.exit(2);
}

/**
 * 验收台自检：确认**台子自己**能 import playwright-core、能真起一次浏览器。
 *
 * 为什么要有这一步：上次 `--selector-check` 失败，根因是验收台自己的临时副本没有依赖，
 * 但输出长得像"被测对象失败" —— **一个跑不起来的验收台，会把"台子没搭好"读成"功能坏了"**。
 * 软链 node_modules 修的是那一次，这个自检防的是下一次。
 */
async function preflight() {
  const probe = new Launcher({ idleMs: 0 });
  try {
    // available() 内部就是 import('playwright-core') + 真起一次 + browser.version()
    const res = await probe.available();
    if (!res.ok) {
      console.error(`✗ 验收台自检失败：${res.reason} — ${res.message}`);
      console.error('  这不是被测对象的问题：先把验收台自己的依赖与 Chromium 准备好再跑。');
      return false;
    }
    console.log(`验收台自检 OK：Node ${process.versions.node} / Chromium ${res.version} / ${res.chromium}`);
    return true;
  } finally {
    await probe.close({ graceMs: 500 });
  }
}

if (!(await preflight())) {
  process.exit(2);
}

const rows = [];
let failures = 0;
for (let i = 1; i <= args.runs; i += 1) {
  const leftBefore = chromiumPids().length;
  const run = await runOnce(['run-task.mjs', '--task', args.task]);
  const leftAfter = chromiumPids().length;

  const result = run.lines.map(resultOf).find(Boolean);
  const error = run.lines.map(errorOf).find(Boolean);
  const start = run.lines.find((l) => l.type === 'start');
  const htmlBytes = result && result.html ? result.html.bytes : null;
  const combinedLen = result && result.html && result.html.combined ? result.html.combined.length : 0;

  const okExit = run.code === 0 || run.code === 1; // 1 = 判定为失败但流程正常
  const okFields = Boolean(start) && (result || error) && run.lines.filter((l) => l.type === 'result' || l.type === 'error').length === 1;
  const okClean = leftAfter === 0;

  if (!okExit || !okFields || !okClean) failures += 1;
  rows.push({
    trial: i,
    ms: run.ms,
    pssMb: Math.round(run.pssPeakKb / 1024),
    code: run.code,
    lines: run.lines.length,
    status: result ? result.status : null,
    bytes: htmlBytes,
    combinedLen,
    verdict: result ? 'result' : error ? `error(${error.reason})` : 'none',
    leftProcs: leftAfter,
    url: (result || error || {}).url || '',
  });
  console.log(`#${i}: exit=${run.code} ${run.ms}ms PSS≈${Math.round(run.pssPeakKb / 1024)}MB lines=${run.lines.length} ` +
    `verdict=${result ? `result status=${result.status}` : `error ${error ? error.reason : '?'}`} ` +
    `bytes=${htmlBytes} chromiumAfter=${leftAfter}${leftBefore > 0 ? `（跑前已有 ${leftBefore} 个，说明上一次没清干净）` : ''}`);
}

// 先打印主表：即便后面的失败用例崩了，三连跑的数据也不会丢
console.log('\n| 第几次 | 耗时 | PSS 峰值 | exit | NDJSON 行数 | 判定 | html.bytes | combined 长度 | 跑后 chromium |');
console.log('|---|---|---|---|---|---|---|---|---|');
for (const r of rows) {
  console.log(`| ${r.trial} | ${r.ms} ms | ${r.pssMb} MB | ${r.code} | ${r.lines} | ${r.verdict} | ${r.bytes} | ${r.combinedLen} | ${r.leftProcs} |`);
}

let selectorOk = null;
let hostBlockedOk = null;
let selectorRawLine = '';
let hostBlockedRawLine = '';

if (args.selectorCheck) {
  const dir = prepareSelectorBrokenCopy();
  try {
    const fixture = path.join(dir, 'task-selector.json');
    writeFileSync(
      fixture,
      JSON.stringify(
        { runId: `sel-${Date.now()}`, script: { id: '52pojie/selector_miss', version: '1.0.0' }, vars: {}, timeoutMs: 30000 },
        null,
        2,
      ),
      'utf8',
    );
    const run = await runOnce([path.join(dir, 'run-task.mjs'), '--task', fixture]);
    const error = run.lines.map(errorOf).find(Boolean);
    selectorOk = Boolean(error) && error.reason === 'script_step_failed' && error.kind === 'selector_timeout';
    selectorRawLine = error ? JSON.stringify(error) : `(没有 error 行，exit=${run.code}，stderr 尾部：${run.stderrTail.slice(0, 200)})`;
    console.log(`\n#selector: exit=${run.code} reason=${error ? error.reason : '?'} kind=${error ? error.kind : '?'} ` +
      `${selectorOk ? 'OK' : '✗ 期望 script_step_failed/selector_timeout'}`);
    if (!selectorOk) failures += 1;
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

if (args.hostBlocked) {
  const fixture = path.join(os.tmpdir(), `t5-hostblocked-${Date.now()}.json`);
  const task = JSON.parse(readFileSync(args.task, 'utf8'));
  // 只放行一个"本次不会访问"的同站子域：清单里必须有它（否则是 task_invalid 而不是 host_not_allowed）
  task.allowedHosts = ['bbs.52pojie.cn'];
  task.runId = `hostblocked-${Date.now()}`;
  writeFileSync(fixture, JSON.stringify(task, null, 2), 'utf8');
  try {
    const run = await runOnce(['run-task.mjs', '--task', fixture]);
    const error = run.lines.map(errorOf).find(Boolean);
    hostBlockedOk = Boolean(error) && error.reason === 'host_not_allowed' && error.kind === 'host_blocked';
    hostBlockedRawLine = error ? JSON.stringify(error) : `(没有 error 行，exit=${run.code}，stderr 尾部：${run.stderrTail.slice(0, 200)})`;
    console.log(`#host-blocked: exit=${run.code} reason=${error ? error.reason : '?'} kind=${error ? error.kind : '?'} ` +
      `${hostBlockedOk ? 'OK' : '✗ 期望 host_not_allowed/host_blocked'}`);
    if (!hostBlockedOk) failures += 1;
  } finally {
    rmSync(fixture, { force: true });
  }
}

if (selectorRawLine) {
  console.log(`\n失败样例（选择器写错）原始 error 行：\n${selectorRawLine}`);
}
if (hostBlockedRawLine) {
  console.log(`\n失败样例（白名单收窄）原始 error 行：\n${hostBlockedRawLine}`);
}
console.log(`\n断言汇总：${failures === 0 ? 'ALL PASS' : `${failures} 项失败`}`);
process.exit(failures === 0 ? 0 : 1);
