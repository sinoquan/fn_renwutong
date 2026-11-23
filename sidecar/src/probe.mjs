#!/usr/bin/env node
// T1 / T2 的临时入口：证明"能起 Chromium、能拿到真实 HTML、失败能分类"。
//
// T3 会把它换成正式的 `run-task.mjs --task <file|->`（契约 §0：入参只接受文件或 stdin，
// 绝不走 argv —— 凭据放 argv 会被 ps / /proc/<pid>/cmdline 暴露）。
// 在那之前，这个入口只接受"站点地址 + 步骤名"这种不含凭据的参数，用于 NAS 验收。
//
// 用法：
//   node src/probe.mjs --available                    # 只做环境自检，不起页面
//   node src/probe.mjs --health                       # 进程/连接状态
//   node src/probe.mjs --url https://… --step 打开首页 [--allowed-host www.52pojie.cn]
//                          [--timeout 45000] [--idle 60000] [--home /root]
//                          [--chromium /usr/bin/chromium]
//
// stdout = NDJSON（契约 §2 的行结构），stderr = 日志；退出码见契约 §3。

import { createRequire } from 'node:module';

import { DEFAULT_CHROMIUM, Launcher } from './launcher.mjs';
import { Ndjson } from './ndjson.mjs';
import { runPageStep } from './page.mjs';

const require = createRequire(import.meta.url);

/** playwright-core 的版本串（start 行要它当环境指纹）。取不到就如实说 unknown。 */
function playwrightVersion() {
  try {
    return require('playwright-core/package.json').version;
  } catch {
    return 'unknown';
  }
}

/** 认识哪些参数：不在表里的一律报错（静默忽略拼错的参数是排查噩梦）。 */
const KNOWN_FLAGS = new Set(['available', 'health']);
const KNOWN_OPTIONS = new Set([
  'url',
  'step',
  'allowed-host',
  'timeout',
  'idle',
  'home',
  'chromium',
  'run-id',
]);

/** 极简参数解析：只认 `--key value` 与 `--flag`，重复的 `--allowed-host` 收集成数组。 */
export function parseArgs(argv) {
  const out = { allowedHosts: [] };
  for (let i = 0; i < argv.length; i += 1) {
    const token = argv[i];
    if (!token.startsWith('--')) {
      throw new Error(`无法识别的参数：${token}（只接受 --key value 或 --flag）`);
    }
    const key = token.slice(2);
    if (!KNOWN_FLAGS.has(key) && !KNOWN_OPTIONS.has(key)) {
      throw new Error(`未知参数：--${key}`);
    }
    const needsValue = !['available', 'health'].includes(key);
    if (!needsValue) {
      out[key] = true;
      continue;
    }
    const value = argv[i + 1];
    if (value === undefined || value.startsWith('--')) {
      throw new Error(`参数 --${key} 缺少取值`);
    }
    i += 1;
    if (key === 'allowed-host') {
      out.allowedHosts.push(value);
      continue;
    }
    out[key] = value;
  }
  return out;
}

function usage() {
  return [
    '用法：',
    '  node src/probe.mjs --available',
    '  node src/probe.mjs --health',
    '  node src/probe.mjs --url <https://…> [--step 名称] [--allowed-host 主机]…',
    '                       [--timeout 45000] [--idle 60000] [--home <dir>] [--chromium <path>]',
  ].join('\n');
}

async function main() {
  let args;
  try {
    args = parseArgs(process.argv.slice(2));
  } catch (err) {
    process.stderr.write(`${err.message}\n${usage()}\n`);
    // 用法错误：契约要求先写一行 error 再退出，退出码 2
    const out = new Ndjson(`probe-${Date.now()}`);
    out.emit({ type: 'error', ok: false, reason: 'task_invalid', message: err.message, elapsedMs: 0 });
    return 2;
  }

  const runId = args['run-id'] || `probe-${Date.now()}`;
  const out = new Ndjson(runId);
  const launcher = new Launcher({
    executablePath: args.chromium || DEFAULT_CHROMIUM,
    idleMs: args.idle === undefined ? 60_000 : Number(args.idle),
    homeDir: args.home || '', // 显式 --home 才覆盖；否则 launcher 自己 mkdtemp 一个可写的
    headless: true,
  });

  // 短命 CLI 必须在退出路径上**同步**强杀：unref 的 idle 定时器在进程退出后不会触发，
  // 而 `await close()` 在 exit 回调里也不会被执行。
  process.on('exit', () => launcher.killNow());
  for (const sig of ['SIGINT', 'SIGTERM']) {
    process.on(sig, () => {
      process.stderr.write(`[sidecar] 收到 ${sig}，回收 Chromium 后退出\n`);
      launcher.killNow();
      process.exit(sig === 'SIGINT' ? 130 : 143);
    });
  }

  const startedAt = Date.now();
  try {
    if (args.available) {
      const avail = await launcher.available();
      out.emit({
        type: 'available',
        ok: avail.ok,
        reason: avail.reason || undefined,
        message: avail.message || undefined,
        chromium: avail.chromium || launcher.executablePath,
        version: avail.version || '',
        node: process.versions.node,
        playwright: playwrightVersion(),
        elapsedMs: Date.now() - startedAt,
      });
      return avail.ok ? 0 : 3;
    }

    if (args.health) {
      const health = launcher.health();
      out.emit({ type: 'health', ...health, elapsedMs: Date.now() - startedAt });
      return exitForHealth(health);
    }

    if (!args.url) {
      out.emit({
        type: 'error',
        ok: false,
        reason: 'task_invalid',
        message: '缺少 --url（或用 --available / --health）',
        elapsedMs: Date.now() - startedAt,
      });
      process.stderr.write(`${usage()}\n`);
      return 2;
    }

    const timeoutMs = args.timeout === undefined ? 45_000 : Number(args.timeout);
    if (!Number.isFinite(timeoutMs) || timeoutMs <= 0) {
      out.emit({
        type: 'error',
        ok: false,
        reason: 'task_invalid',
        message: `--timeout 不合法：${args.timeout}`,
        elapsedMs: Date.now() - startedAt,
      });
      return 2;
    }

    // 白名单没显式给时，收窄成目标地址自己的主机 —— 绝不放行"全通"
    let hosts = args.allowedHosts;
    if (!hosts.length) {
      try {
        hosts = [new URL(args.url).hostname];
      } catch {
        out.emit({
          type: 'error',
          ok: false,
          reason: 'task_invalid',
          message: `URL 无法解析：${args.url}`,
          elapsedMs: Date.now() - startedAt,
        });
        return 2;
      }
    }

    // 先自检（环境不满足就别起页面，否则会得到"成功但空 HTML"这种最难查的结果）。
    // 契约 §2.1：首行必须是 start —— 环境不可用也一样，先 start 再 error。
    const avail = await launcher.available();
    out.emit({
      type: 'start',
      script: { id: 'probe/inline', version: '0.0.0' },
      node: process.versions.node,
      playwright: avail.ok ? playwrightVersion() : '',
      chromium: avail.ok ? avail.version : '',
      timeoutMs,
      elapsedMs: Date.now() - startedAt,
    });
    if (!avail.ok) {
      out.emit({
        type: 'error',
        ok: false,
        reason: avail.reason,
        message: avail.message,
        elapsedMs: Date.now() - startedAt,
      });
      return 3;
    }

    const browser = await launcher.browser();
    const result = await runPageStep({
      browser,
      url: args.url,
      allowedHosts: hosts,
      timeoutMs,
      stepName: args.step || '打开页面',
      startedAt,
      onStep: (name) => out.emit({ type: 'step', name, index: 0, url: args.url, elapsedMs: Date.now() - startedAt }),
    });

    if (result.ok) {
      out.emit({
        type: 'result',
        ok: true,
        status: result.status,
        url: result.url,
        html: result.html,
        cookies: result.cookies,
        data: result.data,
        elapsedMs: result.elapsedMs,
      });
      return 0;
    }

    out.emit({
      type: 'error',
      ok: false,
      reason: result.reason,
      kind: result.kind,
      message: result.message,
      step: result.step,
      url: result.url,
      elapsedMs: result.elapsedMs,
    });
    return result.reason === 'internal_error' ? 4 : result.reason === 'task_invalid' ? 2 : 1;
  } finally {
    await launcher.close({ graceMs: 800 });
  }
}

function exitForHealth(health) {
  if (health.alive && health.connected) {
    return 0;
  }
  return 3;
}

const code = await main().catch((err) => {
  process.stderr.write(`[probe] 未捕获异常：${err && err.stack ? err.stack : err}\n`);
  const out = new Ndjson(`probe-${Date.now()}`);
  out.emit({
    type: 'error',
    ok: false,
    reason: 'internal_error',
    message: err && err.message ? err.message : String(err),
    elapsedMs: 0,
  });
  return 4;
});

// 显式指定退出码：Node 会等 stdout 排空（NDJSON 不能丢最后一行）
process.exitCode = code;
