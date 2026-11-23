// 页面执行与结果提取。
//
// 一条铁律（契约 §2.2）：**主 frame 优先，取不到才补 frames[]**。
// 52pojie 的 `home.php?mod=task` 就是"HTTP 200 但 body.innerText 为空"的老论坛 frameset 页，
// 只取主 frame 的 innerHTML 会让 judgeAll 永远匹配不到关键词 —— 这是 P0 踩过的同一个坑。
//
// 另一条：`combined` 由这里算好（main + frames[].text）。S2 直接拿它当 `stepResp.Body`，
// 不必知道 frameset 存在 —— "取不到就遍历 frames" 这条规则全仓只实现一次。

import { matchHost } from './hosts.mjs';

/** 与 P0 的 maxBodyBytes 一致：单段 HTML 最多 512 KB。 */
export const MAX_HTML_BYTES = 512 * 1024;

/** 主 frame 文本短于这个长度就认为"没内容"，需要补 frames。 */
export const EMPTY_TEXT_THRESHOLD = 0;

/**
 * 按**字节**截断，且不切断多字节字符/代理对。
 * 返回 { text, bytes, truncated }，bytes 是**截断前**的原始字节数（契约要求如实上报）。
 */
export function truncateToBytes(text, maxBytes = MAX_HTML_BYTES) {
  const src = typeof text === 'string' ? text : '';
  const bytes = Buffer.byteLength(src, 'utf8');
  if (bytes <= maxBytes) {
    return { text: src, bytes, truncated: false };
  }
  let lo = 0;
  let hi = src.length;
  while (lo < hi) {
    const mid = Math.ceil((lo + hi) / 2);
    if (Buffer.byteLength(src.slice(0, mid), 'utf8') <= maxBytes) {
      lo = mid;
    } else {
      hi = mid - 1;
    }
  }
  let cut = src.slice(0, lo);
  // 末尾可能落在代理对中间：去掉孤立的高位代理，避免产出非法 UTF-8
  if (/[\uD800-\uDBFF]$/.test(cut)) {
    cut = cut.slice(0, -1);
  }
  return { text: cut, bytes, truncated: true };
}

/**
 * 判断一个请求是不是**主 frame 的文档请求**（= 真正的"主文档"）。
 *
 * 为什么需要这个函数：`request.isNavigationRequest()` 的名字听起来像"主文档导航"，
 * 实际语义是"**任意 frame** 的导航请求" —— iframe 的文档请求同样返回 true。
 * 这个语义差有三个落点（拦截记录、URL 命中、status 兜底），散着写就会漏掉其中一处
 * （我们已经漏过一次），所以收成一个函数，三处都用它。
 *
 * @param {import('playwright-core').Request} req
 * @param {import('playwright-core').Frame} [mainFrame] 传入 page.mainFrame() 时按引用比较
 */
export function isMainDocumentRequest(req, mainFrame) {
  if (!req || typeof req.isNavigationRequest !== 'function' || !req.isNavigationRequest()) {
    return false;
  }
  const frame = typeof req.frame === 'function' ? req.frame() : null;
  if (!frame) {
    return false;
  }
  if (mainFrame) {
    return frame === mainFrame;
  }
  // 没有 mainFrame 可比时退化为等价判断：主 frame 没有父 frame
  return typeof frame.parentFrame === 'function' && frame.parentFrame() === null;
}

/**
 * 是否需要补 frames：主 frame 含 `<frameset>`，或 body 文本为空。
 * 抽成纯函数是为了能在没有浏览器的环境里测（本机没有 chromium）。
 */
export function shouldCollectFrames(mainHtml, bodyText) {
  if (/<frameset[\s>]/i.test(mainHtml || '')) {
    return true;
  }
  return String(bodyText || '').trim().length <= EMPTY_TEXT_THRESHOLD;
}

/**
 * 组装契约 §2.2 的 html 对象。
 * frames 只在"需要补"时才有内容；combined 的拼法是契约写死的一条规则，不要各处自己拼。
 */
export function buildHtmlPayload(mainHtml, frames = []) {
  const main = truncateToBytes(mainHtml);
  const kept = frames
    .filter((f) => f && (f.text || '').trim() !== '')
    .map((f) => ({ url: f.url || '', text: truncateToBytes(f.text).text }));
  const combinedRaw = kept.length ? `${main.text}\n${kept.map((f) => f.text).join('\n')}` : main.text;
  const combined = truncateToBytes(combinedRaw);
  return {
    main: main.text,
    frames: kept,
    combined: combined.text,
    // 契约里的 bytes 指主 frame 的原始字节数：它是"页面到底多大"的锚点，
    // combined 只是把 frames 文本接上去，长度不是独立信息。
    bytes: main.bytes,
    truncated: main.truncated || combined.truncated,
  };
}

/**
 * 失败分类。
 *
 * **这张表是"细分 → 契约 reason"的唯一映射**（架构师 §2.1.1 要求：kind 是排障细分、
 * 不参与策略；reason 是策略键，决定重试/计失败/推送）。
 * 为什么集中成表而不是在 catch 分支里写字面量：S3 要按 kind 统计失败原因，
 * 散开成六处字面量之后就再也收不回来了；而且新增 kind 时漏改一处不会有编译错误。
 *
 * 治理规则（契约 §2.1.1）：**新增 kind 不需要改 app/**；只有新增 reason 才需要
 * （那要动 model.PolicyOf 与清单测试）。
 */
export const FAILURE_KINDS = {
  nav_timeout: { reason: 'sidecar_timeout', phase: 'goto' },
  selector_timeout: { reason: 'script_step_failed', phase: 'selector' },
  cert_error: { reason: 'script_step_failed', phase: 'goto' },
  connection_refused: { reason: 'script_step_failed', phase: 'goto' },
  dns_error: { reason: 'script_step_failed', phase: 'goto' },
  nav_failed: { reason: 'script_step_failed', phase: 'goto' },
  host_blocked: { reason: 'host_not_allowed', phase: 'any' },
  unclassified: { reason: 'script_step_failed', phase: 'any' },
  unknown: { reason: 'internal_error', phase: 'any' },
};

/** 识别顺序：越靠前越先匹配（超时要在 net::ERR 之前，否则 Playwright 的超时串会被后面吃掉）。 */
const DETECTORS = [
  { kind: 'timeout', test: (text) => /TimeoutError|Timeout \d+ms exceeded|timeout/i.test(text) },
  { kind: 'cert_error', test: (text) => /ERR_CERT|SSL|certificate|self.signed/i.test(text) },
  { kind: 'connection_refused', test: (text) => /ERR_CONNECTION_REFUSED|ECONNREFUSED/i.test(text) },
  { kind: 'dns_error', test: (text) => /ERR_NAME_NOT_RESOLVED|ENOTFOUND/i.test(text) },
  { kind: 'nav_failed', test: (text) => /ERR_ABORTED|net::ERR_/i.test(text) },
];

/**
 * @param {Error} err
 * @param {'goto'|'selector'|'extract'} phase
 * @returns {{reason: string, kind: string}}
 */
export function classifyError(err, phase = 'goto') {
  const text = `${(err && err.name) || ''} ${(err && err.message) || ''}`;
  for (const detector of DETECTORS) {
    if (!detector.test(text)) {
      continue;
    }
    // 超时要靠阶段区分：等元素超时是脚本问题，导航超时是偶发（策略不同）
    const kind = detector.kind === 'timeout'
      ? phase === 'selector' ? 'selector_timeout' : 'nav_timeout'
      : detector.kind;
    return { reason: FAILURE_KINDS[kind].reason, kind };
  }
  return { reason: FAILURE_KINDS.unknown.reason, kind: 'unknown' };
}

/**
 * 打开一个页面并抓取结果。返回契约 §2.1 `result` 行的载荷（不含公共字段）。
 *
 * @param {object} opts
 * @param {import('playwright-core').Browser} opts.browser
 * @param {string} opts.url               目标地址
 * @param {string[]} opts.allowedHosts    主机白名单
 * @param {number} opts.timeoutMs         本次导航超时（调用方已按总预算裁剪）
 * @param {(name: string) => void} [opts.onStep] 步骤上报（契约 §2.1 的 step 行）
 * @param {string} [opts.stepName]        这一步叫什么（规则作者写的名字，引擎不加工）
 * @param {object} [opts.data]            脚本显式产出的结构化值
 * @param {number} [opts.startedAt]       本次 run 的起始时间（算 elapsedMs）
 */
export async function runPageStep({
  browser,
  url,
  allowedHosts,
  timeoutMs,
  onStep,
  stepName = '',
  data = {},
  startedAt = Date.now(),
}) {
  const guard = matchHost(url, allowedHosts);
  if (!guard.allowed) {
    return {
      ok: false,
      reason: guard.rule === 'url_invalid' || guard.rule === 'scheme_not_allowed' ? 'task_invalid' : 'host_not_allowed',
      kind: 'host_not_allowed',
      message: `主机 ${guard.host || url} 不被允许（${guard.rule}）`,
      url,
      elapsedMs: Date.now() - startedAt,
    };
  }

  if (onStep && stepName) {
    onStep(stepName);
  }

  const context = await browser.newContext({
    ignoreHTTPSErrors: false,
    // 认证不用 HTTP 头，凭据靠 cookie（脚本自己 addCookies）；
    // 这里不设置 userAgent：真浏览器默认 UA 已经是"像浏览器"的关键，
    // 加伪装反而是噪声（52pojie 实测：真浏览器直接 200，不需要任何反检测技巧）。
  });
  const page = await context.newPage();
  let phase = 'goto';
  try {
    const response = await page.goto(url, { waitUntil: 'load', timeout: timeoutMs });
    const status = response ? response.status() : null;
    const finalUrl = page.url();

    phase = 'extract';
    const mainHtml = await page.evaluate(() =>
      document.documentElement ? document.documentElement.outerHTML : '',
    );
    const bodyText = await page.evaluate(() =>
      document.body && document.body.innerText ? document.body.innerText : '',
    );

    let frames = [];
    if (shouldCollectFrames(mainHtml, bodyText)) {
      const mainFrame = page.mainFrame();
      for (const frame of page.frames()) {
        if (frame === mainFrame) {
          continue;
        }
        let text = '';
        try {
          text = await frame.evaluate(() =>
            document.body && document.body.innerText ? document.body.innerText : '',
          );
        } catch (frameErr) {
          // 跨域 frame 取不到 innerText 是常态：跳过它（frameset 里的同域子页通常能取到）
          process.stderr.write(`[page] frame 文本取不到（忽略）：${frameErr.message}\n`);
        }
        if (text.trim() !== '') {
          frames.push({ url: frame.url(), text });
        }
      }
    }

    const cookies = await context.cookies();
    return {
      ok: true,
      status,
      url: finalUrl,
      html: buildHtmlPayload(mainHtml, frames),
      cookies: cookies.map((c) => ({ name: c.name, value: c.value })),
      data,
      elapsedMs: Date.now() - startedAt,
    };
  } catch (err) {
    const { reason, kind } = classifyError(err, phase);
    return {
      ok: false,
      reason,
      kind,
      message: `${err && err.message ? err.message : String(err)}`,
      step: stepName || undefined,
      url: page.url(),
      elapsedMs: Date.now() - startedAt,
    };
  } finally {
    // 一个 run 一个 context：关掉它，cookie 与页面一起释放（S1 不做多任务并发）
    await context.close().catch(() => {});
  }
}
