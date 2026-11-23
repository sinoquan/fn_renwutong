// Chromium 进程生命周期：起、探、闲关、杀进程组。
//
// 为什么自己 spawn 而不是 `chromium.launchOptions`：我们要能 `kill(-pgid)` 整组回收。
// Playwright 的 launch 不暴露进程组控制，所以这里自己起（`detached: true` → setsid →
// 自成一个进程组），再通过 `--remote-debugging-port=0` 打印的 ws 端点 `connectOverCDP` 接上去。
// 与 P0（Go 侧 `startProc` + `NewRemoteAllocator`）是同一套做法，行为可对照。
//
// 必须给 HOME / XDG_CONFIG_HOME / XDG_CACHE_HOME：缺了 crashpad 起不来，Chromium 会
// 静默退出且退出码是 0 —— 看着"启动成功"，实际什么都没起来。所以 available() 先查
// 这三个目录能不能给出来，给不出来直接报不可用，绝不"看起来起来了"。

import { spawn } from 'node:child_process';
import { constants as FS, readdirSync, readFileSync } from 'node:fs';
import { access, mkdtemp, rm, unlink, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';


/**
 * playwright-core 延迟加载。
 *
 * 为什么不在顶层 import：依赖没装/装坏时，顶层 import 会让进程直接抛栈退出，
 * stdout 上一行 NDJSON 都没有 —— 验收的人只看到一堆 JS 栈，不知道是"环境没准备好"。
 * 延迟到真正要起浏览器时再加载，就能如实报成 `browser_launch_failed`（exit 3）。
 * 顺便也让 `--available`、参数校验这些不需要浏览器的路径能在没装依赖的机器上跑。
 */
let chromiumModule = null;

async function loadChromium() {
  if (!chromiumModule) {
    try {
      const mod = await import('playwright-core');
      chromiumModule = mod.chromium;
    } catch (err) {
      throw new Error(`playwright-core 加载失败（依赖没装或路径不对）：${err.message}`);
    }
  }
  return chromiumModule;
}

/** 系统 Chromium 的兜底路径（NAS 实测 /usr/bin/chromium，155.0.8059.79）。
 * 注意：优先级的完整顺序在 run-task.mjs 的 resolveChromium() 里 ——
 * CLI --chromium > SIDECAR_CHROMIUM > 包内 chromium/chrome-headless-shell > 本路径。 */
export const DEFAULT_CHROMIUM = '/usr/bin/chromium';

/** 自建 HOME 的前缀（见 #ensureHome 的注释：绝不信任继承来的 HOME）。 */
export const OWN_HOME_PREFIX = 'rw-sidecar-home-';

/** 低于这个版本 Node 跑不了 playwright-core 1.65。 */
const MIN_NODE_MAJOR = 20;

/** stderr 里 Chromium 打印的调试端点。 */
export const WS_LINE = /DevTools listening on (ws:\/\/\S+)/;

/** 启动参数：NAS 上跑通的那一组（见 S1 交接事实）。 */
const BASE_ARGS = [
  '--remote-debugging-port=0',
  '--no-sandbox',
  '--disable-dev-shm-usage',
  '--disable-breakpad',
  '--disable-gpu',
  '--no-first-run',
  '--no-default-browser-check',
  '--disable-background-networking',
  '--disable-sync',
  '--disable-extensions',
  '--disable-default-apps',
  '--mute-audio',
  '--hide-scrollbars',
  '--disable-features=Translate,BackForwardCache,AcceptCHFrame',
  'about:blank',
];

function log(msg) {
  // 日志一律 stderr：stdout 只允许 NDJSON（契约 §5）
  process.stderr.write(`[launcher] ${msg}\n`);
}

function nodeMajor() {
  return Number.parseInt(process.versions.node.split('.')[0], 10);
}

/**
 * 探测目录**真的可写**：写一个小文件再删掉。
 * 只看 access(W_OK) 不够 —— 只读挂载、ACL、SELinux 都可能骗过它，
 * 而 crashpad 建 database 失败的表现是 SIGTRAP + 一句"crashpad: --database is required"，
 * 很难联想到 HOME 权限。所以宁可在自检阶段多写一个文件。
 */
export async function isWritableDir(dir) {
  if (!dir) {
    return false;
  }
  const probe = path.join(dir, `.rw-write-probe-${process.pid}`);
  try {
    await writeFile(probe, 'ok');
    await unlink(probe);
    return true;
  } catch {
    return false;
  }
}

/** 三件必须给 Chromium 的环境变量；homeDir 由调用方保证非空。 */
function chromiumEnv(homeDir) {
  return {
    ...process.env,
    HOME: homeDir,
    XDG_CONFIG_HOME: path.join(homeDir, '.config'),
    XDG_CACHE_HOME: path.join(homeDir, '.cache'),
    TMPDIR: os.tmpdir(),
  };
}

/**
 * 等 Chromium 在 stderr 上打印调试端点。
 * 提前挂上监听（spawn 之后立刻）避免"行已经打印过、我们再去找"的竞态。
 */
function waitForWs(proc, timeoutMs, tail) {
  return new Promise((resolve, reject) => {
    let buffered = '';
    const timer = setTimeout(() => {
      cleanup();
      reject(new Error(`等待 Chromium 调试端点超时（${timeoutMs}ms）。stderr 尾部：${tail()}`));
    }, timeoutMs);
    const onData = (chunk) => {
      buffered += chunk;
      const m = WS_LINE.exec(buffered);
      if (m) {
        cleanup();
        resolve(m[1]);
      }
    };
    const onExit = (code, signal) => {
      cleanup();
      reject(
        new Error(
          `Chromium 启动后立即退出（code=${code} signal=${signal}）。` +
            `常见原因：没有 HOME/XDG（crashpad 静默失败）或缺少 --no-sandbox。stderr 尾部：${tail()}`,
        ),
      );
    };
    const cleanup = () => {
      clearTimeout(timer);
      proc.stderr.removeListener('data', onData);
      proc.removeListener('exit', onExit);
    };
    proc.stderr.on('data', onData);
    proc.once('exit', onExit);
  });
}

export class Launcher {
  #execPath;
  #headless;
  #idleMs;
  #homeDir;
  #probeTimeoutMs;
  #homeOverride;
  #homeReady = false;
  #ownHome = false;
  #proc = null;
  #browser = null;
  #starting = null;
  #idleTimer = null;
  #profileDir = null;
  #stderrTail = '';

  constructor({
    executablePath = process.env.SIDECAR_CHROMIUM || DEFAULT_CHROMIUM,
    headless = true,
    idleMs = 60_000,
    // 默认**不继承** HOME/USERPROFILE：sudo -u 不改变 HOME，继承来的可能是别人的家目录
    // （不可写 → crashpad SIGTRAP）。要指定就显式传 --home。
    homeDir = '',
    probeTimeoutMs = 20_000,
  } = {}) {
    this.#execPath = executablePath;
    this.#headless = headless;
    this.#idleMs = idleMs;
    // 只记住"调用方显式指定的覆盖值"，**不在构造时就把继承来的 HOME 当成可用**
    this.#homeOverride = String(homeDir || '').trim();
    this.#probeTimeoutMs = probeTimeoutMs;
  }

  get pid() {
    return this.#proc ? this.#proc.pid : null;
  }

  get executablePath() {
    return this.#execPath;
  }

  /** 本次 run 的临时 profile 目录（退出后会清空）。自查脚本用它当进程指纹。 */
  get profileDir() {
    return this.#profileDir;
  }

  /** 当前实际使用的 HOME（自建或显式覆盖）；未解析前返回空串。 */
  get homeDir() {
    return this.#homeDir;
  }

  /**
   * 解析 HOME（幂等）。只为让 /health 或测试能提前把目录准备好，业务路径不必直接调。
   */
  async prepareHome() {
    return this.#ensureHome();
  }

  /**
   * 解析 HOME：显式覆盖优先（须可写），否则自建一个临时目录并记住要清理。
   * 为什么要自建：见 available() 里的注释 —— 继承来的 HOME 可能属于别的用户。
   */
  async #ensureHome() {
    if (this.#homeReady) {
      return this.#homeDir;
    }
    if (this.#homeOverride) {
      if (!(await isWritableDir(this.#homeOverride))) {
        throw new Error(`HOME 指向的目录不可写：${this.#homeOverride}（crashpad 会因此起不来）`);
      }
      this.#homeDir = this.#homeOverride;
      this.#ownHome = false;
    } else {
      this.#homeDir = await mkdtemp(path.join(os.tmpdir(), OWN_HOME_PREFIX));
      this.#ownHome = true;
    }
    this.#homeReady = true;
    return this.#homeDir;
  }

  /**
   * 同步强杀整个进程组 —— **专供 process.on('exit')**。
   * exit 回调里只能做同步操作，`await close()` 不会被执行；只靠 unref 的 idle 定时器
   * 更是永远不会触发（进程都退了）。这是"短命 CLI 跑完必须 pgrep=0"的唯一可靠手段。
   */
  killNow() {
    this.#signalTree(this.#proc ? this.#proc.pid : null, 'SIGKILL');
  }

  /**
   * 环境自检。**S1 硬要求**：故意不设 HOME 时必须返回 false，
   * 而不是"启动看起来成功、页面却是空的"。
   *
   * 返回 { ok, reason, message, version?, chromium?, node? }，reason 与 CLI 契约 §4 对齐。
   */
  async available() {
    const major = nodeMajor();
    if (!Number.isFinite(major) || major < MIN_NODE_MAJOR) {
      return {
        ok: false,
        reason: 'node_unsupported',
        message: `需要 Node >= ${MIN_NODE_MAJOR}，当前 ${process.versions.node}`,
      };
    }
    // HOME：**绝不信任继承来的那个**（`sudo -u` 不改变 HOME，会拿到别的用户的家目录，
    // 于是 crashpad 建不了 database → SIGTRAP，而报错文案会指向 --no-sandbox，排查绕远路）。
    // 默认自己 mkdtemp 一个；只有显式 --home 才覆盖，且必须真的可写。
    try {
      await this.prepareHome();
    } catch (err) {
      return { ok: false, reason: 'browser_home_unwritable', message: err.message };
    }
    try {
      await loadChromium();
    } catch (err) {
      // 独立码：修复动作是"装 node_modules"，不是"装浏览器" —— 报成 browser_launch_failed
      // 会让运维白查一圈浏览器。属环境类（三免：不重试/不计失败/不推送）。
      return { ok: false, reason: 'playwright_missing', message: err.message };
    }
    try {
      await access(this.#execPath, FS.X_OK);
    } catch {
      return {
        ok: false,
        reason: 'browser_missing',
        message: `找不到可执行的 Chromium：${this.#execPath}`,
      };
    }
    try {
      const browser = await this.browser();
      const version = browser.version();
      return {
        ok: true,
        reason: '',
        message: '',
        version,
        chromium: this.#execPath,
        node: process.versions.node,
      };
    } catch (err) {
      return { ok: false, reason: 'browser_launch_failed', message: err.message };
    }
  }

  /** 拿一个可用的 browser（必要时启动）。调用方不必自己关：空闲会自动回收。 */
  async browser() {
    if (this.#browser && this.#browser.isConnected()) {
      this.#touch();
      return this.#browser;
    }
    if (!this.#starting) {
      this.#starting = this.#start().finally(() => {
        this.#starting = null;
      });
    }
    const browser = await this.#starting;
    this.#touch();
    return browser;
  }

  /** 进程级健康信息（CLI 的 --health、S2 的探活都用它）。 */
  health() {
    const alive = Boolean(
      this.#proc && this.#proc.exitCode === null && this.#proc.signalCode === null,
    );
    return {
      alive,
      pid: this.pid,
      connected: Boolean(this.#browser && this.#browser.isConnected()),
      chromium: this.#execPath,
    };
  }

  /** 主动关闭：先断连接，再按进程组回收，最后清理临时 profile。幂等。 */
  async close({ graceMs = 800 } = {}) {
    this.#clearIdle();
    const browser = this.#browser;
    this.#browser = null;
    const proc = this.#proc;
    this.#proc = null;

    // ① **先同步发 TERM**：`browser.close()` 只断 CDP 连接，且可能很久才返回；
    //    如果先 await 它，kill 会被拖到进程退出之后 —— 这正是第一版没杀掉的原因。
    this.#signalTree(proc ? proc.pid : null, 'SIGTERM');

    // ② 断开 CDP（失败无所谓：进程已经在被回收的路上）
    if (browser) {
      try {
        await browser.close();
      } catch (err) {
        log(`关闭浏览器连接失败（忽略）：${err.message}`);
      }
    }

    // ③ 主进程没在宽限内退出 → 整棵树 SIGKILL
    if (proc && !(await this.#waitExit(proc, graceMs))) {
      this.#signalTree(proc.pid, 'SIGKILL');
      await this.#waitExit(proc, 2_000);
    }

    // ④ 主进程可能早已退出，但 renderer/zygote 还挂在别的进程组里 —— 再扫一遍兜底
    this.#killByProfile('SIGKILL');

    await this.#cleanProfile();
    await this.#cleanHome();
  }

  async #start() {
    await this.prepareHome();
    this.#profileDir = await mkdtemp(path.join(os.tmpdir(), 'rw-sidecar-profile-'));
    const args = [...BASE_ARGS];
    if (this.#headless) {
      args.unshift('--headless=new');
    }
    // --user-data-dir 必须紧跟可执行文件后的第一梯队，插在调试端口后面
    args.splice(1, 0, `--user-data-dir=${this.#profileDir}`);

    log(`启动 Chromium：${this.#execPath}（profile=${this.#profileDir}）`);
    const proc = spawn(this.#execPath, args, {
      detached: true, // setsid → 自成进程组，退出时能 kill(-pid) 整组回收
      stdio: ['ignore', 'ignore', 'pipe'], // stdout 必须丢弃：绝不能污染 NDJSON
      env: chromiumEnv(this.#homeDir),
    });
    this.#proc = proc;
    this.#stderrTail = '';
    proc.stderr.setEncoding('utf8');
    proc.stderr.on('data', (chunk) => {
      this.#stderrTail = (this.#stderrTail + chunk).slice(-4_000);
    });

    const ws = await waitForWs(proc, this.#probeTimeoutMs, () => this.#tailStderr());
    const chromium = await loadChromium();
    let browser;
    try {
      browser = await chromium.connectOverCDP(ws, { timeout: this.#probeTimeoutMs });
    } catch (err) {
      // 连不上就立刻回收进程组并清 profile —— 否则会留下一个"活着但没人管"的 Chromium
      // （NAS 上实测过：connectOverCDP 失败后进程会一直挂着，pgrep 里一堆）。
      log(`CDP 连接失败，回收进程组：${err.message}`);
      this.#proc = null;
      await this.#killGroup(proc.pid, 'SIGKILL');
      await this.#cleanProfile();
      throw err;
    }
    this.#browser = browser;
    browser.on('disconnected', () => {
      // 进程自己挂了：清干净状态，下次 browser() 会重建
      if (this.#browser === browser) {
        this.#browser = null;
      }
    });
    log(`已连接 Chromium：${ws}`);
    return browser;
  }

  #tailStderr() {
    const tail = this.#stderrTail.trim().split('\n').slice(-6).join(' | ');
    return tail || '(空)';
  }

  #touch() {
    this.#clearIdle();
    if (this.#idleMs <= 0) {
      return;
    }
    this.#idleTimer = setTimeout(() => {
      log(`空闲 ${this.#idleMs}ms，回收 Chromium`);
      void this.close();
    }, this.#idleMs);
    // 别让一个空闲计时器把进程吊住（CLI 要能自己退出）
    this.#idleTimer.unref();
  }

  #clearIdle() {
    if (this.#idleTimer) {
      clearTimeout(this.#idleTimer);
      this.#idleTimer = null;
    }
  }

  /**
   * 给"这棵 Chromium 树"发信号：先整组，再按 `--user-data-dir=<本次 profile>` 扫 /proc。
   *
   * 为什么要扫 /proc：**整组信号打不到所有子进程**。Chromium 会把自己的 renderer/zygote
   * 放进新的进程组（Linux 上实测：`kill(-pgid)` 之后仍剩 10 个 `/usr/lib/chromium/chromium`）。
   * 而每次 run 的 `--user-data-dir` 是唯一的，用它当"这棵树"的指纹最可靠。
   * 全程同步（readdirSync/kill 都是同步 API）—— 因为 `process.on('exit')` 里不能 await。
   */
  #signalTree(pid, signal) {
    if (pid) {
      try {
        process.kill(-pid, signal);
      } catch {
        /* 组已经没了 */
      }
      try {
        process.kill(pid, signal);
      } catch {
        /* 主进程已经没了 */
      }
    }
    this.#killByProfile(signal);
  }

  /** 同步扫 /proc，把 cmdline 里带本次 profile 目录的进程全杀掉（Linux 专有，其它平台静默跳过）。 */
  #killByProfile(signal) {
    const marker = this.#profileDir;
    if (!marker) {
      return;
    }
    let pids;
    try {
      pids = readdirSync('/proc');
    } catch {
      return; // 非 Linux（开发机）：交给整组信号
    }
    const self = process.pid;
    for (const name of pids) {
      if (!/^\d+$/.test(name)) {
        continue;
      }
      const pid = Number(name);
      if (pid === self) {
        continue;
      }
      let cmdline = '';
      try {
        cmdline = readFileSync(`/proc/${pid}/cmdline`, 'utf8');
      } catch {
        continue; // 进程已经退出 / 无权限
      }
      if (cmdline.includes(marker)) {
        try {
          process.kill(pid, signal);
        } catch {
          /* 已经没了 */
        }
      }
    }
  }

  /** 按进程组发信号（负 pid = 整组）；单进程 kill 会留下渲染进程孤儿。 */
  async #killGroup(pid, signal) {
    try {
      process.kill(-pid, signal);
      return true;
    } catch (err) {
      if (err.code === 'ESRCH') {
        return false;
      }
      log(`按进程组发 ${signal} 失败（${err.code}），退化为单进程`);
      try {
        process.kill(pid, signal);
        return true;
      } catch (err2) {
        if (err2.code !== 'ESRCH') {
          log(`单进程 ${signal} 也失败：${err2.code}`);
        }
        return false;
      }
    }
  }

  #waitExit(proc, timeoutMs) {
    if (proc.exitCode !== null || proc.signalCode !== null) {
      return Promise.resolve(true);
    }
    return new Promise((resolve) => {
      const timer = setTimeout(() => {
        proc.removeListener('exit', onExit);
        resolve(false);
      }, timeoutMs);
      const onExit = () => {
        clearTimeout(timer);
        resolve(true);
      };
      proc.once('exit', onExit);
    });
  }

  /** 只删自己 mkdtemp 出来的 HOME；调用方指定的目录绝不动。 */
  async #cleanHome() {
    if (!this.#ownHome || !this.#homeDir) {
      return;
    }
    const dir = this.#homeDir;
    this.#homeDir = '';
    this.#homeReady = false;
    this.#ownHome = false;
    try {
      await rm(dir, { recursive: true, force: true });
    } catch (err) {
      log(`清理临时 HOME 失败（忽略）：${err.message}`);
    }
  }

  async #cleanProfile() {
    const dir = this.#profileDir;
    this.#profileDir = null;
    if (!dir) {
      return;
    }
    try {
      await rm(dir, { recursive: true, force: true });
    } catch (err) {
      log(`清理临时 profile 失败（忽略）：${err.message}`);
    }
  }
}
