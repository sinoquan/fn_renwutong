#!/usr/bin/env node
// S1 正式入口：按 s1-cli-contract.md + s1-script-whitelist.md + s1-script-api.md 执行一条任务。
//
// 硬约定（改之前先读契约）：
//   - 入参**只接受文件或 stdin**（`--task ./task.json` / `--task -`）：argv 会被
//     `ps` 与 `/proc/<pid>/cmdline` 暴露给同机任何用户，凭据绝不能走那里。
//   - **stdout 只有 NDJSON**（start/step/log/result/error，一行一个对象）；日志与
//     Chromium 的 stderr 全部走 stderr。违反这条，S2 的逐行 JSON.parse 会断。
//   - **校验不过绝不启动浏览器**：白名单 / hash / vars / hosts 任一步失败都在 launch 之前返回。
//   - 退出码只分粗类：0 成功 / 1 任务失败 / 2 用法或配置错 / 3 环境不可用 / 4 内部错。
//   - **首行必须是 `start`**（环境不可用也一样），有且只有一行终态。
//   - **脚本永远不判成功**：判定权在 Go 主程序的 `judgeAll`（脚本 API 规格 §0）。

import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { existsSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { DEFAULT_CHROMIUM, Launcher } from './src/launcher.mjs';
import { FAILURE_KINDS, buildHtmlPayload, classifyError, isMainDocumentRequest, shouldCollectFrames } from './src/page.mjs';
import { isSubsetOfHosts, matchHost, parseAllowedHost } from './src/hosts.mjs';
import { Ndjson } from './src/ndjson.mjs';
import { loadManifest, verifyAll, verifyScript } from './src/whitelist.mjs';

const SIDECAR_ROOT = path.dirname(fileURLToPath(import.meta.url));
const EXIT = { ok: 0, taskFailed: 1, usage: 2, env: 3, internal: 4 };
const DEFAULT_TIMEOUT_MS = 45_000;

/**
 * 解析本次要用的 Chromium 可执行文件，按优先级返回**第一个存在**的路径：
 *   1. CLI 显式 `--chromium`（调试用，最高优先）；
 *   2. `SIDECAR_CHROMIUM` 环境变量；
 *   3. **包内自带的 headless shell**（`<sidecar root>/chromium/chrome-headless-shell`，
 *      由发版流程下载并随应用分发 —— "换机器也有浏览器"的关键，不再依赖系统装没装）；
 *   4. 系统 `/usr/bin/chromium`（兜底，兼容旧的"复用系统浏览器"部署）。
 *
 * 为什么不在这里报"找不到"：返回空串，让 Launcher 的 available() 走既有的
 * browser_missing 分支统一报错（文案带所有候选路径，排障一步到位）。
 */
export function resolveChromium(env = process.env, cliArg = '') {
  const bundled = path.join(SIDECAR_ROOT, 'chromium', 'chrome-headless-shell');
  const candidates = [];
  if (cliArg) candidates.push(cliArg);
  if (env.SIDECAR_CHROMIUM) candidates.push(env.SIDECAR_CHROMIUM);
  candidates.push(bundled);
  candidates.push(DEFAULT_CHROMIUM);
  for (const p of candidates) {
    if (p && existsSync(p)) return p;
  }
  // 一个都没找到：返回 bundled（最可能被装进包的那个），让报错文案指向它，
  // 而不是"第一个非空的候选值"（那可能是 CLI/环境变量里指向的一个不存在的 ghost）。
  return bundled;
}

/** 脚本可以用的 reason（契约 §4 的封闭集合）。不在其中的一律降级成 script_step_failed。 */
// ⚠️ **这不是安全边界，是协作规范。**
// 声明通道（ctx.fail）只开放三个 reason，但**分类通道可以伪造**：
// 脚本理论上能抛一个文案相近的 Error 让引擎的 classifyError 把它归成 nav_timeout，
// 从而获得"重试 1 次"。我们不为这个加防护 —— 信任边界是"规则库只有我们能写 + 脚本经审查"，
// 与 s1-script-whitelist.md §5.3 的结论一致（沙箱边界在独立用户 + 未来的 bwrap，不在 Node 层）。
// 写在这里是为了让下一个人**不会以为"三个 reason"是一道不可绕过的闸**，
// 从而在将来开放第三方脚本时忘了重做这一层隔离。
//
// 脚本可用的 reason **只有三个**（契约 §4「谁能产出」列）：
//   - script_step_failed：默认；
//   - host_not_allowed：被白名单拦；
//   - captcha_required：遇到人机验证。
// 刻意不给：task_invalid（那是"没跑"，脚本在 launch 之后没资格这么报）、
// sidecar_timeout（超时由引擎的整轮 deadline 判，脚本自己"等待超时"属于脚本步骤失败）、
// internal_error（内部错误是引擎的语义，脚本不该替引擎背锅）。
export const SCRIPT_FAIL_REASONS = new Set(['script_step_failed', 'host_not_allowed', 'captcha_required']);

/** 脚本可以用的 kind（契约 §2.1.1 的封闭枚举）。自造字符串一律降级成 unclassified。 */
export const SCRIPT_FAIL_KINDS = new Set([
  'nav_timeout',
  'selector_timeout',
  'cert_error',
  'connection_refused',
  'dns_error',
  'nav_failed',
  'host_blocked',
  'unclassified',
]);

/**
 * 判断某个 pid 还活着。`process.kill(pid, 0)` 不发信号，只做存在性检查：
 * 抛 ESRCH = 进程没了；抛 EPERM = 还在但没权限（也算活着）。
 */
export function isProcessAlive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) {
    return false;
  }
  try {
    process.kill(pid, 0);
    return true;
  } catch (err) {
    return err.code !== 'ESRCH';
  }
}

/**
 * 父进程看门狗：**主程序被 kill -9 时，Go 侧任何清理代码都不会执行**，
 * 所以必须由子进程自己发现"爹没了"并回收。
 *
 * 为什么不用 Pdeathsig（P0 的做法）：① 它通常配 SIGKILL，而 node 收到 SIGKILL
 * 不会跑自己的 exit 钩子，Chromium 照样留一堆；② Go 的 Pdeathsig 绑定的是
 * 「创建子进程的那个 OS 线程」，runtime 回收空闲线程时会误杀正在跑的任务。
 *
 * 注意三件事（都是踩过才知道的）：
 *   · 定时器要 unref()，否则正常结束时它会让进程不退出；
 *   · 正常结束前 clearInterval，避免清理阶段把自己误判成孤儿；
 *   · 父 pid 只在启动时取一次 —— 父死后 ppid 会变成 1，那正是判据。
 */
export function startParentWatch(parentPid, onOrphaned, intervalMs = 1000) {
  const timer = setInterval(() => {
    if (!isProcessAlive(parentPid)) {
      onOrphaned();
    }
  }, intervalMs);
  timer.unref(); // 别让看门狗把进程吊住
  return () => clearInterval(timer);
}

function logStderr(msg) {
  process.stderr.write(`[sidecar] ${msg}\n`);
}

/** 参数解析：只有少量开关，未知参数一律报错（静默吞参数是排查噩梦）。 */
export function parseArgv(argv) {
  const out = {};
  for (let i = 0; i < argv.length; i += 1) {
    const token = argv[i];
    if (!token.startsWith('--')) {
      throw new Error(`无法识别的参数：${token}（入参只接受 --task <文件|->）`);
    }
    const key = token.slice(2);
    if (key === 'verify') {
      out.verify = true;
      continue;
    }
    if (!['task', 'id', 'version', 'chromium', 'home', 'idle'].includes(key)) {
      throw new Error(`未知参数：--${key}`);
    }
    const value = argv[i + 1];
    if (value === undefined) {
      throw new Error(`参数 --${key} 缺少取值`);
    }
    i += 1;
    out[key] = value;
  }
  return out;
}

async function readStdin() {
  const chunks = [];
  for await (const chunk of process.stdin) {
    chunks.push(chunk);
  }
  return Buffer.concat(chunks).toString('utf8');
}

/** 契约 §1.1 的 schema 校验。任一项不过 → task_invalid（exit 2），且不启动浏览器。 */
export function validateTask(raw) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, message: 'task.json 必须是对象' };
  }
  if (typeof raw.runId !== 'string' || raw.runId.trim() === '') {
    return { ok: false, message: '缺少 runId' };
  }
  const script = raw.script || {};
  if (typeof script.id !== 'string' || typeof script.version !== 'string') {
    return { ok: false, message: '缺少 script.id / script.version' };
  }
  if (raw.vars !== undefined && (raw.vars === null || typeof raw.vars !== 'object' || Array.isArray(raw.vars))) {
    return { ok: false, message: 'vars 必须是对象' };
  }
  if (raw.headless !== undefined && raw.headless !== true) {
    return { ok: false, message: 'S1 只允许 headless=true（有头模式留给 S3）' };
  }
  if (raw.screenshot !== undefined && raw.screenshot !== 'off') {
    return { ok: false, message: "S1 只支持 screenshot='off'" };
  }
  if (raw.timeoutMs !== undefined) {
    const t = Number(raw.timeoutMs);
    if (!Number.isFinite(t) || t <= 0) {
      return { ok: false, message: `timeoutMs 不合法：${raw.timeoutMs}` };
    }
  }
  if (raw.allowedHosts !== undefined) {
    if (!Array.isArray(raw.allowedHosts)) {
      return { ok: false, message: 'allowedHosts 必须是数组' };
    }
    for (const h of raw.allowedHosts) {
      const parsed = parseAllowedHost(h);
      if (!parsed.ok) {
        return { ok: false, message: parsed.message };
      }
    }
  }
  return { ok: true };
}

/**
 * 按清单 `params` 收窄 vars（脚本 API 规格 §3）：
 *   1. 只传声明过的键，多余键丢弃 + warn（**不拒绝**：前端多传一个字段不该变成任务失败）；
 *   2. `required` 缺失 → 失败（调用方返回 task_invalid，且此时还没 launch）；
 *   3. 值一律字符串化，避免两侧类型解释不一致。
 */
export function narrowVars(rawVars, params = [], onWarn = () => {}) {
  const declared = new Map((params || []).map((p) => [p.key, p]));
  const out = {};
  for (const [key, value] of Object.entries(rawVars || {})) {
    if (!declared.has(key)) {
      onWarn(key);
      continue;
    }
    out[key] = String(value ?? '');
  }
  for (const [key, spec] of declared) {
    if (spec.required && !(key in out)) {
      return { ok: false, message: `缺少必填参数：${key}` };
    }
  }
  return { ok: true, vars: out };
}

/** 跟踪类参数：**只去掉这些**，其余一律保留。用白名单式列举，不用"全丢"。 */
const TRACKING_PARAMS = new Set([
  '_t',
  'spm',
  'from',
  'ref',
  'fbclid',
  'gclid',
  'share_source',
]);

/**
 * URL 归一化，只用来**比较**，不用于展示。
 *
 * 归一化要消掉的是"**同一个页面的不同写法**"，不是"**页面的身份**"：
 *   - 消掉：scheme 大小写之外的 host 大小写、尾斜杠、hash、**query 参数顺序**、跟踪参数（`utm_*` / `_t` / `spm` …）；
 *   - **保留**：pathname 与**其余 query**。
 *
 * 为什么 query 不能整个丢掉：52pojie 就是反例 ——
 *   `home.php?mod=task&do=apply&id=2`（申请）与 `home.php?mod=task&do=draw&id=2`（领取）
 * pathname 相同、是**两个不同动作**。丢 query 会把"领取失败"误判成"申请那条被白名单拦了"，
 * 于是又回到 `host_not_allowed` 误报 —— 我们花三轮消除的那类误报换个入口重演。
 *
 * @param {string} rawUrl
 * @returns {string} `protocol//host(lowercase)+pathname(去尾斜杠)+?排序后的非跟踪参数`
 */
export function urlKey(rawUrl) {
  let u;
  try {
    u = new URL(String(rawUrl || ''));
  } catch {
    return String(rawUrl || '');
  }
  const host = u.host.toLowerCase();
  let pathname = u.pathname || '/';
  if (pathname.length > 1) {
    pathname = pathname.replace(/\/+$/, '');
  }
  // 参数按 key（再按 value）排序：顺序差异不该影响"是不是同一页"
  const pairs = [];
  for (const [key, value] of u.searchParams.entries()) {
    const lower = key.toLowerCase();
    if (TRACKING_PARAMS.has(lower) || lower.startsWith('utm_')) {
      continue;
    }
    pairs.push(`${key}=${value}`);
  }
  pairs.sort();
  const query = pairs.length > 0 ? `?${pairs.join('&')}` : '';
  return `${u.protocol}//${host}${pathname}${query}`;
}

/**
 * 白名单拦截与失败原因的关系 —— **三档，按优先级**（契约 §4.1 / 白名单 §4）：
 *
 *  1. **主 frame 的文档请求被拦** → 失败原因就是 `host_not_allowed`（最明确）；
 *  2. **失败动作的 URL 命中某条被拦记录**（归一化后比 origin+pathname）→ 同上；
 *  3. **只有子资源 / iframe 被拦** → **不改写病因**，只把被拦主机作为线索报出来。
 *
 * 第 1 档必须用 `isMainDocument`（`isNavigationRequest() && frame() === mainFrame()`），
 * **不能用 `isNavigationRequest()`**：iframe 的文档请求同样返回 true，
 * 广告 iframe 被拦会让我们把"选择器失效"错报成"域不许访问"——正是要防的误报。
 *
 * 为什么第 3 档不能覆盖：`reason` 是策略键，必须回答"为什么没成"。
 * "有请求被拦过"是**环境事实**，不是失败原因。
 */
export function resolveBlockedVerdict(blocked, errorUrl) {
  const list = Array.isArray(blocked) ? blocked : [];
  if (list.length === 0) {
    return { override: false, hosts: [] };
  }
  const mainBlocked = list.find((b) => b.isMainDocument);
  if (mainBlocked) {
    return { override: true, url: mainBlocked.url, host: mainBlocked.host, count: list.length };
  }
  if (errorUrl) {
    const want = urlKey(errorUrl);
    const hit = list.find((b) => urlKey(b.url) === want);
    if (hit) {
      return { override: true, url: hit.url, host: hit.host, count: list.length };
    }
  }
  return { override: false, hosts: [...new Set(list.map((b) => b.host))] };
}

/** 脚本通过 ctx.fail 抛出来的分类失败（引擎读它写 error 行）。 */
export class ClassifiedFailure extends Error {
  constructor(reason, kind, message, stepName) {
    super(message || reason);
    this.sidecarReason = reason;
    this.sidecarKind = kind;
    this.stepName = stepName;
  }
}

async function main() {
  let args;
  try {
    args = parseArgv(process.argv.slice(2));
  } catch (err) {
    const out = new Ndjson(`sidecar-${Date.now()}`);
    out.emit({ type: 'error', ok: false, reason: 'task_invalid', message: err.message, elapsedMs: 0 });
    return EXIT.usage;
  }

  // ---------- --verify：只校验清单与 hash，不起浏览器 ----------
  if (args.verify) {
    const res = await verifyAll(SIDECAR_ROOT, { id: args.id, version: args.version });
    for (const line of res.lines) {
      process.stdout.write(`${line}\n`);
    }
    // 架构师要求：标明本次只做了静态扫描，完整 AST 级检查在发版流程（ESLint）里跑
    logStderr('本次 --verify 只做了零依赖静态扫描；完整检查（ESLint AST 级）在发版流程里跑');
    // 把"我认识哪些 reason / kind"打出来：让 tools/reason-diff.mjs 将来可以退化成
    // "读两份清单做差集"，而不是靠正则扫源码。
    logStderr(`reasons: ${[...SCRIPT_FAIL_REASONS].sort().join(' ')}`);
    logStderr(`kinds: ${[...SCRIPT_FAIL_KINDS].sort().join(' ')}`);
    return res.ok ? EXIT.ok : EXIT.usage;
  }

  if (!args.task) {
    const out = new Ndjson(`sidecar-${Date.now()}`);
    out.emit({
      type: 'error',
      ok: false,
      reason: 'task_invalid',
      message: '缺少 --task（用 --task ./task.json 或 --task - 从 stdin 读）',
      elapsedMs: 0,
    });
    return EXIT.usage;
  }

  const startedAt = Date.now();
  let task;
  try {
    const text = args.task === '-' ? await readStdin() : await readFile(args.task, 'utf8');
    task = JSON.parse(text);
  } catch (err) {
    const out = new Ndjson(`sidecar-${Date.now()}`);
    out.emit({
      type: 'error',
      ok: false,
      reason: 'task_invalid',
      message: `读取/解析 task 失败：${err.message}`,
      elapsedMs: 0,
    });
    return EXIT.usage;
  }

  const runId = typeof task.runId === 'string' && task.runId ? task.runId : `sidecar-${startedAt}`;
  const out = new Ndjson(runId);

  const schema = validateTask(task);
  if (!schema.ok) {
    out.emit({ type: 'error', ok: false, reason: 'task_invalid', message: schema.message, elapsedMs: 0 });
    return EXIT.usage;
  }

  const scriptId = task.script.id;
  const scriptVersion = task.script.version;

  // ---------- 白名单 + hash：全部在 launch 之前 ----------
  const loaded = await loadManifest(SIDECAR_ROOT);
  if (!loaded.ok) {
    out.emit({ type: 'error', ok: false, reason: loaded.reason, message: loaded.message, elapsedMs: Date.now() - startedAt });
    return EXIT.usage;
  }
  const verified = await verifyScript(SIDECAR_ROOT, loaded.manifest, scriptId, scriptVersion);
  if (!verified.ok) {
    out.emit({ type: 'error', ok: false, reason: verified.reason, message: verified.message, elapsedMs: Date.now() - startedAt });
    return EXIT.usage;
  }

  // 超时预算：请求 > 清单 > 45000（脚本 API 的 ctx.deadline 依赖它）
  const timeoutMs = Number(task.timeoutMs ?? verified.record.timeoutMs ?? DEFAULT_TIMEOUT_MS);

  // ---------- allowedHosts：只能收窄 ----------
  const requested = Array.isArray(task.allowedHosts) && task.allowedHosts.length
    ? task.allowedHosts
    : verified.record.allowedHosts;
  const subset = isSubsetOfHosts(requested, verified.record.allowedHosts);
  if (!subset.ok) {
    out.emit({ type: 'error', ok: false, reason: 'task_invalid', message: subset.message, elapsedMs: Date.now() - startedAt });
    return EXIT.usage;
  }
  const allowedHosts = requested;

  // ---------- vars：按清单 params 收窄（缺必填也在这里挡住，仍然不 launch）----------
  const narrowed = narrowVars(task.vars, verified.record.params || [], (extraKey) => {
    out.emit({ type: 'log', level: 'warn', msg: `忽略了未声明的参数：${extraKey}` });
  });
  if (!narrowed.ok) {
    out.emit({ type: 'error', ok: false, reason: 'task_invalid', message: narrowed.message, elapsedMs: Date.now() - startedAt });
    return EXIT.usage;
  }
  const scriptVars = narrowed.vars;

  // ---------- 环境自检 ----------
  const launcher = new Launcher({
    executablePath: resolveChromium(process.env, args.chromium),
    idleMs: args.idle === undefined ? 60_000 : Number(args.idle),
    // 显式 --home 才覆盖；否则 launcher 自己 mkdtemp 一个可写的（绝不继承 sudo 传下来的 HOME）
    homeDir: args.home || '',
    headless: true,
  });

  // 父进程看门狗：Go 主程序被 SIGKILL 时它自己不会执行任何清理，
  // 只能由我们发现"爹没了"→ 回收进程组 → 退出。复用 exit 钩子那条清理路径。
  const stopParentWatch = startParentWatch(process.ppid, () => {
    logStderr('父进程已退出（可能是被 kill -9），回收子进程组后退出');
    try {
      launcher.killNow();
    } catch {
      /* 已经没了 */
    }
    process.exit(3);
  });
  process.on('exit', stopParentWatch);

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

  const avail = await launcher.available();

  // 契约 §2.1：**首行必须是 start**，环境不可用也一样（先 start 再 error）。
  // 环境不可用时 playwright/chromium 允许为空串，node 必须有值 —— 这样 NAS 上
  // "没装依赖"（playwright 空）与"装了但起不来"（chromium 空）能区分开。
  out.emit({
    type: 'start',
    script: { id: scriptId, version: scriptVersion },
    node: process.versions.node,
    playwright: avail.ok ? await playwrightVersionSafe() : '',
    chromium: avail.ok ? avail.version : '',
    timeoutMs,
    elapsedMs: Date.now() - startedAt,
  });

  if (!avail.ok) {
    out.emit({ type: 'error', ok: false, reason: avail.reason, message: avail.message, elapsedMs: Date.now() - startedAt });
    await launcher.close({ graceMs: 800 });
    return EXIT.env;
  }

  const deadline = startedAt + timeoutMs;
  let context = null;
  let tmpDir = '';
  let stepIndex = 0;
  let currentStep = '';
  const blocked = [];
  let lastStatus = null;
  let lastUrl = '';

  try {
    tmpDir = await mkdtemp(path.join(os.tmpdir(), 'rw-sidecar-run-'));
    const browser = await launcher.browser();
    context = await browser.newContext();

    const page = await context.newPage();

    // 网络白名单：拦**一切**请求（主文档 + 子资源 + XHR + iframe + 重定向目标）
    await context.route('**', async (route) => {
      const req = route.request();
      const url = req.url();
      const verdict = matchHost(url, allowedHosts);
      if (verdict.allowed) {
        await route.continue();
        return;
      }
      blocked.push({
        url,
        rule: verdict.rule,
        host: verdict.host,
        // **主 frame 的文档请求**才叫"主文档被拦"（见 page.mjs 里那个语义差的说明）
        isMainDocument: isMainDocumentRequest(req, page.mainFrame()),
      });
      await route.abort('blockedbyclient');
    });
    // 记录最后一次主文档响应：脚本没返回 status 时用它兜底（脚本 API §2）
    page.on('response', (resp) => {
      // 同样只认主 frame：iframe 的文档响应也算"导航响应"，
      // 一个广告 iframe 的 404 会把主文档的 200 覆盖掉，而 status 要给主程序做判定参考。
      if (isMainDocumentRequest(resp.request(), page.mainFrame())) {
        lastStatus = resp.status();
        lastUrl = resp.url();
      }
    });

    const ctx = {
      page,
      vars: scriptVars,
      allowedHosts,
      timeoutMs,
      deadline,
      tmpDir,
      step(name) {
        currentStep = String(name ?? '');
        out.emit({
          type: 'step',
          name: currentStep,
          index: stepIndex,
          url: page.url(),
          elapsedMs: Date.now() - startedAt,
        });
        stepIndex += 1;
      },
      log(level, msg) {
        const safeLevel = level === 'warn' || level === 'error' ? level : 'info';
        out.emit({ type: 'log', level: safeLevel, msg: String(msg ?? '') });
      },
      fail(reason, kind, message) {
        let safeReason = String(reason || 'script_step_failed');
        if (!SCRIPT_FAIL_REASONS.has(safeReason)) {
          out.emit({ type: 'log', level: 'warn', msg: `未知 reason=${safeReason}，按 script_step_failed 处理` });
          safeReason = 'script_step_failed';
        }
        let safeKind = kind ? String(kind) : 'unclassified';
        if (!SCRIPT_FAIL_KINDS.has(safeKind)) {
          out.emit({ type: 'log', level: 'warn', msg: `未知 kind=${safeKind}，按 unclassified 处理` });
          safeKind = 'unclassified';
        }
        throw new ClassifiedFailure(safeReason, safeKind, message || safeReason, currentStep);
      },
    };

    const mod = await import(pathToFileUrl(verified.entryAbs));
    if (typeof mod.default !== 'function') {
      out.emit({
        type: 'error',
        ok: false,
        reason: 'script_invalid',
        message: `脚本必须 export default async function run(ctx)：${verified.record.entry}`,
        elapsedMs: Date.now() - startedAt,
      });
      return EXIT.taskFailed;
    }

    const budget = Math.max(1_000, deadline - Date.now());
    const scriptResult = await withTimeout(mod.default(ctx), budget);
    const produced = normalizeScriptResult(scriptResult, out);

    const verdict = resolveBlockedVerdict(blocked, page.url() || lastUrl);
    if (verdict.override) {
      out.emit({
        type: 'error',
        ok: false,
        reason: 'host_not_allowed',
        kind: 'host_blocked',
        message: `被网络白名单拦截 ${verdict.count} 个请求，首个：${verdict.host}`,
        url: verdict.url,
        elapsedMs: Date.now() - startedAt,
      });
      return EXIT.taskFailed;
    }
    if (blocked.length > 0) {
      // 子资源被拦但主流程成功：**不改写结论**，只留线索
      out.emit({
        type: 'log',
        level: 'warn',
        msg: `本次有 ${blocked.length} 个请求被白名单拦截（不影响本次结果）：${verdict.hosts.join(', ')}`,
      });
    }

    const html = await collectHtml(page);
    const cookies = (await context.cookies()).map((c) => ({ name: c.name, value: c.value }));
    out.emit({
      type: 'result',
      ok: true,
      status: produced.status !== null ? produced.status : lastStatus,
      url: page.url() || lastUrl,
      html,
      cookies,
      data: produced.data,
      elapsedMs: Date.now() - startedAt,
    });
    return EXIT.ok;
  } catch (err) {
    const classified = classifyScriptError(err, currentStep, out);
    const verdict = resolveBlockedVerdict(blocked, classified.url || lastUrl);
    if (verdict.override) {
      // 主文档被拦 / 失败就发生在被拦的那个 URL 上 → 病因就是白名单，而不是 nav_failed
      classified.reason = 'host_not_allowed';
      classified.kind = 'host_blocked';
      classified.url = verdict.url;
      classified.message = `被网络白名单拦截 ${verdict.count} 个请求，首个：${verdict.host}`;
    } else if (blocked.length > 0) {
      // 只有子资源被拦：**保持原病因**，把被拦主机作为线索留一行日志
      out.emit({
        type: 'log',
        level: 'warn',
        msg: `本次有 ${blocked.length} 个请求被白名单拦截，但不是本次失败原因：${verdict.hosts.join(', ')}`,
      });
      if (!classified.url) {
        classified.url = lastUrl || undefined;
      }
    } else if (!classified.url) {
      classified.url = lastUrl || undefined;
    }
    out.emit({
      type: 'error',
      ok: false,
      reason: classified.reason,
      kind: classified.kind,
      message: classified.message,
      step: classified.step || undefined,
      url: classified.url,
      elapsedMs: Date.now() - startedAt,
    });
    if (classified.reason === 'internal_error') {
      return EXIT.internal;
    }
    if (classified.reason === 'task_invalid') {
      return EXIT.usage;
    }
    return EXIT.taskFailed;
  } finally {
    if (context) {
      await context.close().catch(() => {});
    }
    // CLI 是短命的：给 800ms 宽限就够，剩下的交给 exit 钩子的 killNow 兜底
    await launcher.close({ graceMs: 800 });
    if (tmpDir) {
      await rm(tmpDir, { recursive: true, force: true }).catch(() => {});
    }
  }
}

/**
 * 只认 `{ data?, status? }`（脚本 API §2）。
 * 出现 `ok`/`success`/`code` 这类判定字段：**引擎不认**，但要 warn ——
 * 否则作者会以为"返回 ok:true 就会成功"，直到某天发现判定根本没生效。
 */
export function normalizeScriptResult(value, out) {
  if (value === undefined || value === null) {
    return { data: {}, status: null };
  }
  if (typeof value !== 'object' || Array.isArray(value)) {
    out.emit({ type: 'log', level: 'warn', msg: `脚本返回值不是对象，已忽略：${typeof value}` });
    return { data: {}, status: null };
  }
  for (const banned of ['ok', 'success', 'code', 'passed', 'failed']) {
    if (banned in value) {
      out.emit({
        type: 'log',
        level: 'warn',
        msg: `脚本返回值里的 ${banned} 不被引擎认可（判定权在主程序的 check），已忽略`,
      });
    }
  }
  const data = {};
  if (value.data && typeof value.data === 'object' && !Array.isArray(value.data)) {
    for (const [k, v] of Object.entries(value.data)) {
      data[String(k)] = String(v ?? '');
    }
  }
  const status = Number.isFinite(value.status) ? Number(value.status) : null;
  return { data, status };
}

/** 把任意异常翻译成 { reason, kind, message, step }（脚本 API §4）。 */
export function classifyScriptError(err, currentStep, out) {
  if (err instanceof ClassifiedFailure) {
    return {
      reason: err.sidecarReason,
      kind: err.sidecarKind || 'unclassified',
      message: err.message,
      step: err.stepName || currentStep,
    };
  }
  if (err && err.sidecarReason) {
    // 引擎自己抛的（目前只有整轮超时）
    const kind = err.sidecarKind
      || (err.sidecarReason === 'sidecar_timeout' ? 'nav_timeout' : 'unclassified');
    return {
      reason: err.sidecarReason,
      kind,
      message: err.message || String(err),
      step: currentStep,
    };
  }
  // 自由 throw：**先让引擎认一遍**（注意：这条通道按设计是可伪造的，见 SCRIPT_FAIL_REASONS 上方的说明）（Playwright 的 TimeoutError / 证书 / 连接被拒都能认出来，
  // 这样"导航超时"仍能拿到 sidecar_timeout 的"重试 1 次"处置），认不出来才兜底成
  // script_step_failed/unclassified。注意：这里用的是**引擎**的分类，不是脚本自选的 reason ——
  // 脚本显式上报的通道仍然只有 script_step_failed / host_not_allowed / captcha_required。
  const raw = `${(err && err.name) || ''} ${(err && err.message) || ''}`;
  // 只有"选元素/点按类"的超时才算脚本步骤问题；其余超时是导航超时（偶发，可重试一次）
  const phase = /locator|waitFor|click|fill|selector|expect\(/i.test(raw) ? 'selector' : 'goto';
  const guessed = classifyError(err, phase);
  const actionable = new Set([
    'nav_timeout',
    'selector_timeout',
    'cert_error',
    'connection_refused',
    'dns_error',
    'nav_failed',
  ]);
  if (actionable.has(guessed.kind)) {
    // 导航超时借用 sidecar_timeout 的处置（重试 1 次）；其余按 page.mjs 表里的 reason
    const reason = guessed.kind === 'nav_timeout' ? 'sidecar_timeout' : guessed.reason;
    return {
      reason,
      kind: guessed.kind,
      message: err && err.message ? err.message : String(err),
      step: currentStep,
    };
  }
  out.emit({
    type: 'log',
    level: 'warn',
    msg: '脚本用自由 throw 失败，已兜底为 script_step_failed/unclassified；建议改用 ctx.fail(reason, kind)',
  });
  return {
    reason: 'script_step_failed',
    kind: 'unclassified',
    message: err && err.message ? err.message : String(err),
    step: currentStep,
  };
}

/** 与 page.mjs 同一套"主 frame 优先、必要时拼 frames"的规则（复用它，不另写一份）。 */
async function collectHtml(page) {
  const main = await page.evaluate(() => (document.documentElement ? document.documentElement.outerHTML : ''));
  const bodyText = await page.evaluate(() => (document.body && document.body.innerText ? document.body.innerText : ''));
  const frames = [];
  if (shouldCollectFrames(main, bodyText)) {
    const mainFrame = page.mainFrame();
    for (const frame of page.frames()) {
      if (frame === mainFrame) {
        continue;
      }
      let text = '';
      try {
        text = await frame.evaluate(() => (document.body && document.body.innerText ? document.body.innerText : ''));
      } catch {
        // 跨域 frame 取不到文本是常态：跳过
      }
      if (text.trim() !== '') {
        frames.push({ url: frame.url(), text });
      }
    }
  }
  return buildHtmlPayload(main, frames);
}

function pathToFileUrl(absPath) {
  const normalized = absPath.split(path.sep).join('/');
  return new URL(`file://${normalized.startsWith('/') ? '' : '/'}${normalized}`).href;
}

/** 整轮超时：到点写 sidecar_timeout（策略=重试 1 次）。 */
function withTimeout(promise, budgetMs) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      const err = new Error(`整轮执行超时（${budgetMs}ms）`);
      err.sidecarReason = 'sidecar_timeout';
      err.sidecarKind = 'nav_timeout';
      reject(err);
    }, budgetMs);
    timer.unref();
    Promise.resolve(promise).then(
      (value) => {
        clearTimeout(timer);
        resolve(value);
      },
      (err) => {
        clearTimeout(timer);
        reject(err);
      },
    );
  });
}

async function playwrightVersionSafe() {
  try {
    const { createRequire } = await import('node:module');
    const require = createRequire(import.meta.url);
    return require('playwright-core/package.json').version;
  } catch {
    return 'unknown';
  }
}

// 只有被直接执行时才跑 CLI；被单测 import 时只导出纯函数（否则 import 就会执行一次任务）
const invokedDirectly = process.argv[1]
  && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (invokedDirectly) {
  const code = await main().catch((err) => {
    logStderr(`未捕获异常：${err && err.stack ? err.stack : err}`);
    return EXIT.internal;
  });
  process.exitCode = code;
}
