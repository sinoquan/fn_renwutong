// 脚本白名单与 hash 校验（规格：s1-script-whitelist.md）。
//
// 这一层是"不允许任意代码执行"的**主防线**：接口里没有 `code` 字段，
// 脚本只能是 `scripts/` 下、被 `manifest.json` 登记过、且 hash 对得上的文件。
//
// 校验时机按规格 §2：**每次 run 前只校验这一个脚本**（该 `entry` + 全部 `shared`），
// 全量校验交给 `--verify`（发版流程跑）。校验不过绝不 launch 浏览器 ——
// 否则"改坏 hash"会留下一次真实会话，验收时分不清"被拦"还是"跑了但失败"。

import { createHash } from 'node:crypto';
import { readFile, stat } from 'node:fs/promises';
import path from 'node:path';

import { checkSource } from './staticcheck.mjs';

/** 脚本目录（相对 sidecar 根）。 */
export const SCRIPTS_DIR = 'scripts';
/** 清单文件名（相对 sidecar 根）。 */
export const MANIFEST_PATH = path.posix.join(SCRIPTS_DIR, 'manifest.json');

const ID_RE = /^[a-z0-9][a-z0-9._-]*\/[a-z0-9][a-z0-9._-]*$/;
const SHA_RE = /^[0-9a-f]{64}$/;
const VERSION_RE = /^\d+\.\d+\.\d+$/;

/**
 * 校验 `entry` 路径合法性（规格 §1.1）：相对路径、禁止 `..`、禁止绝对路径、必须是 .mjs。
 * 这一条挡的是目录穿越（`../../etc/passwd`）。
 */
export function validateEntryPath(entry) {
  const raw = String(entry ?? '');
  if (!raw) {
    return { ok: false, message: 'entry 为空' };
  }
  if (path.isAbsolute(raw) || raw.startsWith('/') || raw.startsWith('\\')) {
    return { ok: false, message: `entry 不能是绝对路径：${raw}` };
  }
  const normalized = path.posix.normalize(raw.replace(/\\/g, '/'));
  if (normalized.split('/').includes('..')) {
    return { ok: false, message: `entry 不能包含 ..：${raw}` };
  }
  if (normalized.startsWith('../') || normalized === '..') {
    return { ok: false, message: `entry 越出脚本目录：${raw}` };
  }
  if (!normalized.endsWith('.mjs')) {
    return { ok: false, message: `entry 必须是 .mjs：${raw}` };
  }
  return { ok: true, entry: normalized };
}

/** 对文件**原始字节**求 sha256（小写 hex）。 */
export async function sha256File(absPath) {
  const buf = await readFile(absPath);
  return createHash('sha256').update(buf).digest('hex');
}

function shortHash(hex) {
  return (hex || '').slice(0, 12);
}

/**
 * 读取并做 schema 校验。
 * 返回 { ok, manifest, reason?, message? }；reason 用契约里的码。
 */
export async function loadManifest(sidecarRoot) {
  const abs = path.join(sidecarRoot, MANIFEST_PATH);
  let text;
  try {
    text = await readFile(abs, 'utf8');
  } catch (err) {
    return {
      ok: false,
      reason: 'script_not_whitelisted',
      message: `读不到清单 ${MANIFEST_PATH}：${err.message}`,
    };
  }
  let json;
  try {
    json = JSON.parse(text);
  } catch (err) {
    return {
      ok: false,
      reason: 'script_not_whitelisted',
      message: `清单不是合法 JSON：${err.message}`,
    };
  }
  if (json.schema !== 1) {
    return { ok: false, reason: 'script_not_whitelisted', message: `清单 schema 不支持：${json.schema}` };
  }
  if (!Array.isArray(json.scripts)) {
    return { ok: false, reason: 'script_not_whitelisted', message: '清单缺少 scripts[]' };
  }
  for (const [i, s] of json.scripts.entries()) {
    const where = `scripts[${i}]`;
    if (!s || typeof s !== 'object') {
      return { ok: false, reason: 'script_not_whitelisted', message: `${where} 不是对象` };
    }
    if (!ID_RE.test(String(s.id || ''))) {
      return { ok: false, reason: 'script_not_whitelisted', message: `${where}.id 不合法：${s.id}` };
    }
    if (!VERSION_RE.test(String(s.version || ''))) {
      return {
        ok: false,
        reason: 'script_not_whitelisted',
        message: `${where}.version 不是 x.y.z：${s.version}`,
      };
    }
    const p = validateEntryPath(s.entry);
    if (!p.ok) {
      return { ok: false, reason: 'script_not_whitelisted', message: `${where}.${p.message}` };
    }
    if (!SHA_RE.test(String(s.sha256 || ''))) {
      return { ok: false, reason: 'script_not_whitelisted', message: `${where}.sha256 不是 64 位小写 hex` };
    }
    if (!Array.isArray(s.allowedHosts) || s.allowedHosts.length === 0) {
      return { ok: false, reason: 'script_not_whitelisted', message: `${where}.allowedHosts 不能为空` };
    }
  }
  for (const [i, sh] of (json.shared || []).entries()) {
    const where = `shared[${i}]`;
    const p = validateEntryPath(sh && sh.entry);
    if (!p.ok) {
      return { ok: false, reason: 'script_not_whitelisted', message: `${where}.${p.message}` };
    }
    if (!SHA_RE.test(String(sh.sha256 || ''))) {
      return { ok: false, reason: 'script_not_whitelisted', message: `${where}.sha256 不是 64 位小写 hex` };
    }
  }
  return { ok: true, manifest: json, raw: text };
}

/** 在清单里找一条脚本（id + version 都要对上，同 id 允许多版本共存）。 */
export function findScript(manifest, id, version) {
  return (manifest.scripts || []).find((s) => s.id === id && s.version === version) || null;
}

/**
 * 校验一个脚本能否执行：命中清单 → 路径合法 → 文件可读 → entry 与所有 shared 的 hash 一致。
 * 任一步失败即返回，**调用方在拿到 ok 之前不许启动浏览器**。
 */
export async function verifyScript(sidecarRoot, manifest, id, version) {
  const record = findScript(manifest, id, version);
  if (!record) {
    return {
      ok: false,
      reason: 'script_not_whitelisted',
      message: `清单里没有 ${id}@${version}`,
    };
  }
  const entry = validateEntryPath(record.entry);
  if (!entry.ok) {
    return { ok: false, reason: 'script_not_whitelisted', message: entry.message };
  }
  const entryAbs = path.join(sidecarRoot, SCRIPTS_DIR, entry.entry);
  try {
    await stat(entryAbs);
  } catch {
    return {
      ok: false,
      reason: 'script_not_whitelisted',
      message: `entry 文件不存在：${record.entry}`,
    };
  }

  const actual = await sha256File(entryAbs);
  if (actual !== record.sha256) {
    return {
      ok: false,
      reason: 'script_hash_mismatch',
      message: `entry hash 不一致 ${record.entry} expect=${shortHash(record.sha256)} actual=${shortHash(actual)}`,
    };
  }

  // 共享模块也要对：否则改一个 util 就能替换所有脚本的行为
  for (const sh of manifest.shared || []) {
    const sharedAbs = path.join(sidecarRoot, SCRIPTS_DIR, sh.entry);
    let sharedActual;
    try {
      sharedActual = await sha256File(sharedAbs);
    } catch {
      return {
        ok: false,
        reason: 'script_not_whitelisted',
        message: `shared 文件不存在：${sh.entry}`,
      };
    }
    if (sharedActual !== sh.sha256) {
      return {
        ok: false,
        reason: 'script_hash_mismatch',
        message: `shared hash 不一致 ${sh.entry} expect=${shortHash(sh.sha256)} actual=${shortHash(sharedActual)}`,
      };
    }
  }

  return {
    ok: true,
    record,
    entryAbs,
    sidecarRoot,
  };
}

/**
 * 全量校验（`--verify`）：清单 schema + 每个 entry/shared 的 hash。
 * 返回 { ok, lines[], failures }，lines 是规格 §6 里那种纯文本行。
 */
export async function verifyAll(sidecarRoot, filter = {}) {
  const loaded = await loadManifest(sidecarRoot);
  if (!loaded.ok) {
    return { ok: false, lines: [`FAIL  ${loaded.message}`], failures: 1 };
  }
  const lines = [];
  let failures = 0;

  for (const s of loaded.manifest.scripts) {
    if (filter.id && s.id !== filter.id) {
      continue;
    }
    if (filter.version && s.version !== filter.version) {
      continue;
    }
    const res = await verifyScript(sidecarRoot, loaded.manifest, s.id, s.version);
    if (res.ok) {
      // 静态检查（规格 §5.3）：动态加载/动态执行必须为 0，否则不许进清单。
      // 放在发版闸门里而不是 /run 里 —— /run 每次重读会拖慢执行，且脚本一旦进清单就不该再变。
      const source = await readFile(res.entryAbs, 'utf8');
      const staticRes = checkSource(source, s.entry);
      if (!staticRes.ok) {
        failures += 1;
        const first = staticRes.violations[0];
        lines.push(
          `FAIL  ${s.id}@${s.version}  script_invalid  ${first.rule}（${first.snippet}，共 ${staticRes.violations.length} 处）`,
        );
        continue;
      }
      lines.push(`OK    ${s.id}@${s.version}`);
      continue;
    }
    failures += 1;
    lines.push(`FAIL  ${s.id}@${s.version}  ${res.reason}  ${res.message}`);
  }

  // shared 单独再报一次（脚本全部通过但 util 被改过时，第一条会连带失败，这里给出明确指向）
  for (const sh of loaded.manifest.shared || []) {
    const abs = path.join(sidecarRoot, SCRIPTS_DIR, sh.entry);
    let actual = '';
    try {
      actual = await sha256File(abs);
    } catch {
      failures += 1;
      lines.push(`FAIL  shared ${sh.entry}  script_not_whitelisted  文件不存在`);
      continue;
    }
    if (actual !== sh.sha256) {
      failures += 1;
      lines.push(
        `FAIL  shared ${sh.entry}  script_hash_mismatch  expect=${shortHash(sh.sha256)} actual=${shortHash(actual)}`,
      );
    }
  }

  if (lines.length === 0) {
    lines.push(filter.id ? `FAIL  清单里没有 ${filter.id}${filter.version ? `@${filter.version}` : ''}` : 'FAIL  清单里没有脚本');
    failures += 1;
  }
  return { ok: failures === 0, lines, failures };
}
