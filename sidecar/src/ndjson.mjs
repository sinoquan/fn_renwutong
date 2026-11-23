// NDJSON 输出与脱敏。
//
// 两条硬约束（契约 §2、§5、§6）：
//  1. **stdout 上只允许 NDJSON**：一行一个 JSON、\n 结尾、无缩进、无 BOM；
//     任何欢迎语/调试 print/Node 警告都算 bug（S2 会逐行 JSON.parse）。
//  2. 敏感值必须脱敏：把整份 NDJSON 贴到公开 issue 不该泄露可用凭据。
//
// 所有日志走 process.stderr，禁止 console.log —— 这条靠纪律，也靠 review。

/** 命中即脱敏的键名（键本身，不问值长什么样）。 */
export const SENSITIVE_KEY = /(cookie|token|pass|secret|session|authorization)/i;

/** result 行里的 `cookies` 是契约要求交给调用方的（S2 要回灌 cookiejar），放行。 */
const PASSTHROUGH_KEYS = new Set(['cookies']);

/**
 * 把 URL 里"参数名命中敏感词"的值换成 ***，保留参数名（便于排查）。
 * 非 URL 原样返回。
 */
export function maskUrl(value) {
  if (typeof value !== 'string' || !/^https?:\/\//i.test(value)) {
    return value;
  }
  try {
    const url = new URL(value);
    let touched = false;
    for (const key of [...url.searchParams.keys()]) {
      if (SENSITIVE_KEY.test(key)) {
        url.searchParams.set(key, '***');
        touched = true;
      }
    }
    return touched ? url.toString() : value;
  } catch {
    return value;
  }
}

/**
 * 深度脱敏。键名命中 SENSITIVE_KEY 的字符串值替换成 ***；
 * 字符串里的 URL 再按 maskUrl 处理 query 参数。
 *
 * @param {unknown} value
 * @param {{ topLevel?: boolean }} [opts] topLevel=true 时应用 PASSTHROUGH_KEYS
 */
export function maskSecrets(value, opts = {}) {
  const { topLevel = false } = opts;
  if (typeof value === 'string') {
    return maskUrl(value);
  }
  if (Array.isArray(value)) {
    return value.map((item) => maskSecrets(item, { topLevel: false }));
  }
  if (value && typeof value === 'object') {
    const out = {};
    for (const [key, v] of Object.entries(value)) {
      if (topLevel && PASSTHROUGH_KEYS.has(key)) {
        out[key] = v; // 契约要求原样交付
        continue;
      }
      if (SENSITIVE_KEY.test(key)) {
        out[key] = typeof v === 'string' ? '***' : maskSecrets(v);
        continue;
      }
      out[key] = maskSecrets(v, { topLevel: false });
    }
    return out;
  }
  return value;
}

/**
 * NDJSON 写出器：负责 seq / ts / runId 三个公共字段，其余字段由调用方给。
 * seq 从 1 开始、不跳号；一行一个对象；写完立刻 flush（进程随时可能被 kill）。
 */
export class Ndjson {
  #runId;
  #seq = 0;

  constructor(runId) {
    this.#runId = runId;
  }

  get seq() {
    return this.#seq;
  }

  /** @param {Record<string, unknown>} payload 必须含 type */
  emit(payload) {
    this.#seq += 1;
    const masked = maskSecrets(payload, { topLevel: payload.type === 'result' });
    // 公共字段放在展开之后：payload 里即便带了同名字段也不允许覆盖契约顺序与取值
    const line = {
      ...masked,
      type: payload.type,
      seq: this.#seq,
      ts: Date.now(),
      runId: this.#runId,
    };
    process.stdout.write(`${JSON.stringify(line)}\n`);
  }
}
