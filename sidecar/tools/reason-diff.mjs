#!/usr/bin/env node
// 跨语言 reason 一致性检查（sidecar/Node ↔ Go）。
//
// 为什么需要它：**Node 侧新增一个 reason，Go 侧不会编译报错，只会静默降级成
// "重试三次 + 三天后自动停用任务"**。`browser_disabled` 就是这么被漏过一次的
// （生产点在 cmd/main.go，扫 internal/ 扫不到）。
//
// 三路真相 + 一路扫描：
//   A. sidecar 的**枚举表**（代码里的真相，不靠正则猜）：
//      SCRIPT_FAIL_REASONS（脚本能报的三个）＋ FAILURE_KINDS（引擎能判的几类）各自的 reason
//   B. Go 侧两张策略表：model.reasonPolicies ＋ model.plannedReasons
//   C. sidecar 源码扫描 —— 只用来抓"漏在枚举表外"的字面量，以及"抽成变量后核不出来"的写法
//
// 判据（任一致命项非空 → exit 1）：
//   · A − B：sidecar 会产出、Go 不认识 → 静默降级，**最致命**
//   · UNPARSED：reason 的值既不是字面量、也不是"透传/派生"的已知形态
//     → "我核不出来"必须当失败，否则脚本会在最需要它的时候给出假绿
//   · 任一集合解析出 0 个元素 → 同样按失败处理（"解析失败" ≠ "确实没有"）
//   · B − A：Go 有、sidecar 不产 → 提示（可能是预留，如 sidecar_*）
//   · 字面量不在 A∪B：提示（走 Go 默认策略的真失败码，如 browser_crashed / internal_error）

import { readFileSync, readdirSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { SCRIPT_FAIL_KINDS, SCRIPT_FAIL_REASONS } from '../run-task.mjs';
import { FAILURE_KINDS } from '../src/page.mjs';

const SIDECAR_ROOT = path.dirname(path.dirname(fileURLToPath(import.meta.url)));
const APP_ROOT = path.join(SIDECAR_ROOT, '..', 'app');

const fatal = [];
const info = [];

/** 取 Go 源码里 `var <name> = map[string]X{ ... }` 的字符串键。解析不出返回 null。 */
export function extractMapKeys(source, varName) {
  const start = source.indexOf(`var ${varName} = map[string]`);
  if (start < 0) {
    return null;
  }
  const open = source.indexOf('{', start);
  const close = source.indexOf('\n}', open);
  if (open < 0 || close < 0) {
    return null;
  }
  const keys = new Set();
  for (const m of source.slice(open, close).matchAll(/^\s*"([a-z0-9_]+)"\s*:/gm)) {
    keys.add(m[1]);
  }
  return keys;
}

/** 取 Go 函数体里 `case "a", "b":` 的字符串集合。解析不出返回 null。 */
export function extractCaseStrings(source, funcName) {
  const start = source.indexOf(`func ${funcName}(`);
  if (start < 0) {
    return null;
  }
  const close = source.indexOf('\n}', start);
  if (close < 0) {
    return null;
  }
  const out = new Set();
  for (const m of source.slice(start, close).matchAll(/^\s*case ([^:]+):/gm)) {
    for (const lit of m[1].matchAll(/"([a-z0-9_]+)"/g)) {
      out.add(lit[1]);
    }
  }
  return out;
}

/**
 * 扫 sidecar 源码里的 reason 写法，三分类：
 *
 *   · **字面量**：`reason: 'x'`、`ctx.fail('x'` → 收进 literals，参与 A∪B 比对；
 *   · **透传/派生**：`x.reason`、`FAILURE_KINDS[k].reason`、JSDoc 的 `reason: string`、
 *     只由字符串字面量组成的三元 → 收进 derived，仅提示。它们的**来源**在别处，
 *     而来源已由枚举表（A）与 Go 表（B）覆盖；
 *   · **其余**：`reason: someVar` / `reason: build()` —— 真的核不出来 → unparsed，按失败处理。
 */
export function scanReasonLiterals(files) {
  const literals = new Set();
  const unparsed = [];
  const derived = [];
  const literalRe = /^['"`]([a-z0-9_]+)['"`]$/;
  // 判断某个位置是否落在字符串/模板串里 —— 否则注释与提示文案里的
  // `ctx.fail(reason, kind)` 例子会被当成真实代码（我第一版就踩了这个）。
  const insideString = (line, index) => {
    let quote = '';
    for (let i = 0; i < index; i += 1) {
      const ch = line[i];
      if (quote) {
        if (ch === '\\') {
          i += 1;
        } else if (ch === quote) {
          quote = '';
        }
        continue;
      }
      if (ch === '"' || ch === "'" || ch === '`') {
        quote = ch;
      }
    }
    return quote !== '';
  };
  const passthroughRe = /^[A-Za-z_$][\w$]*\??\.reason$/;
  const callRe = /[A-Za-z_$][\w$]*\s*\(/;

  for (const { file, text } of files) {
    text.split('\n').forEach((line, idx) => {
      const at = (raw) => `${file}:${idx + 1}  ${raw}`;
      for (const re of [/reason:\s*([^,\n]+)/g, /\.fail\(\s*([^,)\n]+)/g]) {
        for (const m of line.matchAll(re)) {
          if (insideString(line, m.index)) {
            continue;
          }
          const raw = m[1].trim();
          if (raw === '' || raw === 'undefined' || raw === 'null') {
            continue;
          }
          // 空字面量（'' / ""）表示"没有 reason"，不是核不出来的值
          if (raw === "''" || raw === '""' || raw === '``') {
            continue;
          }
          const quoted = literalRe.exec(raw);
          if (quoted) {
            literals.add(quoted[1]);
            continue;
          }
          if (
            raw === 'string' ||
            passthroughRe.test(raw) ||
            /[.\w][Rr]eason\b/.test(raw) || // x.reason / err.sidecarReason / reason 变量本身
            raw.includes('FAILURE_KINDS') ||
            raw.includes('SCRIPT_FAIL_')
          ) {
            derived.push(at(raw));
            continue;
          }
          // 只由字面量组成的三元/或运算：把里面的字面量都收进来（不是函数调用）
          const inQuotes = [...raw.matchAll(/['"`]([a-z0-9_]+)['"`]/g)].map((x) => x[1]);
          if (inQuotes.length > 0 && !callRe.test(raw)) {
            for (const v of inQuotes) {
              literals.add(v);
            }
            derived.push(at(raw));
            continue;
          }
          unparsed.push(at(raw));
        }
      }
    });
  }
  return { literals, unparsed, derived };
}

/**
 * 纯比较：返回"sidecar 会产出但 Go 不认识"的码（致命）。
 * 抽出来是为了让"故意造一个未知码，验证闸会红"成为一条单测 —— 不验证的闸等于没有闸。
 */
export function missingInGo(aReasons, bReasons) {
  const out = [];
  for (const r of aReasons) {
    if (!bReasons.has(r)) {
      out.push(r);
    }
  }
  return out.sort();
}

function main() {
  // ---------- A：sidecar 枚举表（真相，不靠扫描） ----------
  const aReasons = new Set(SCRIPT_FAIL_REASONS);
  for (const entry of Object.values(FAILURE_KINDS)) {
    aReasons.add(entry.reason);
  }
  if (aReasons.size === 0) {
    fatal.push('sidecar 枚举表解析出 0 个 reason —— 解析失败按失败处理');
  }

  // ---------- B：Go 两张策略表 ----------
  const policySrc = readFileSync(path.join(APP_ROOT, 'internal/model/policy.go'), 'utf8');
  const browserSrc = readFileSync(path.join(APP_ROOT, 'internal/sites/browser.go'), 'utf8');
  const active = extractMapKeys(policySrc, 'reasonPolicies');
  const planned = extractMapKeys(policySrc, 'plannedReasons');
  const envBlocked = extractCaseStrings(browserSrc, 'EnvBlockedReason');
  if (!active || active.size === 0) {
    fatal.push('解析 internal/model/policy.go 的 reasonPolicies 失败（0 个键）');
  }
  if (!planned || planned.size === 0) {
    fatal.push('解析 internal/model/policy.go 的 plannedReasons 失败（0 个键）');
  }
  if (!envBlocked || envBlocked.size === 0) {
    fatal.push('解析 internal/sites/browser.go 的 EnvBlockedReason 失败（0 个 case）');
  }
  const bReasons = new Set([...(active || []), ...(planned || [])]);

  // ---------- A − B：最致命 ----------
  for (const r of missingInGo(aReasons, bReasons)) {
    fatal.push(`A−B  sidecar 会产出但 Go 不认识：${r}（S2 会把它当任务失败：重试 + 三天停用）`);
  }

  // ---------- C：源码扫描 ----------
  const files = [{ file: 'run-task.mjs', text: readFileSync(path.join(SIDECAR_ROOT, 'run-task.mjs'), 'utf8') }];
  for (const name of readdirSync(path.join(SIDECAR_ROOT, 'src'))) {
    if (name.endsWith('.mjs')) {
      files.push({ file: `src/${name}`, text: readFileSync(path.join(SIDECAR_ROOT, 'src', name), 'utf8') });
    }
  }
  const { literals, unparsed, derived } = scanReasonLiterals(files);
  for (const where of unparsed) {
    fatal.push(`UNPARSED  reason 的值核不出来（既不是字面量也不是已知透传形态）：${where}`);
  }
  for (const where of derived) {
    info.push(`DERIVED  透传/派生值，来源由枚举表与 Go 表覆盖：${where}`);
  }
  for (const lit of literals) {
    if (!aReasons.has(lit) && !bReasons.has(lit)) {
      info.push(`字面量 ${lit} 不在两侧枚举里 → 走 Go 默认策略（真失败码通常如此；若是新码请去登记）`);
    }
  }

  // ---------- kind 一致性 ----------
  const engineKinds = new Set(Object.keys(FAILURE_KINDS));
  for (const k of SCRIPT_FAIL_KINDS) {
    if (!engineKinds.has(k)) {
      fatal.push(`kind ${k} 在 SCRIPT_FAIL_KINDS 里，但 FAILURE_KINDS 没有对应映射`);
    }
  }
  for (const k of engineKinds) {
    if (!SCRIPT_FAIL_KINDS.has(k)) {
      info.push(`kind ${k} 只由引擎产出（脚本不可自报），符合预期`);
    }
  }

  // ---------- B − A ----------
  for (const r of bReasons) {
    if (!aReasons.has(r)) {
      info.push(`B−A  Go 有、sidecar 不产出：${r}（预留或已废弃）`);
    }
  }

  // ---------- env 清单与策略表的关系 ----------
  for (const r of envBlocked || []) {
    if (!bReasons.has(r)) {
      info.push(`EnvBlockedReason 含 ${r} 但策略表未登记 → 靠 envBlocked 兜底仍三免（合法）`);
    }
  }

  // ---------- 输出 ----------
  console.log(`sidecar reasons (${aReasons.size}): ${[...aReasons].sort().join(', ')}`);
  console.log(`go reasons (${bReasons.size}): ${[...bReasons].sort().join(', ')}`);
  if (info.length > 0) {
    console.log('\n提示（不失败）：');
    for (const line of info) {
      console.log(`  · ${line}`);
    }
  }
  if (fatal.length > 0) {
    console.error('\n致命：');
    for (const line of fatal) {
      console.error(`  ✗ ${line}`);
    }
    console.error('\nreason-diff 失败：上面任一条都会在 S2 里变成"静默降级"。');
    return 1;
  }
  console.log('\nreason-diff OK：两侧一致，无 UNPARSED。');
  return 0;
}

// 只有被直接执行时才跑 CLI：被单测 import 时只导出纯函数。
// （不加这个守卫，import 就会执行 main() 并 process.exit —— 单测会"静默通过"，
//  这是假绿最典型的形状：测试文件看起来跑了，一条断言都没执行。）
const invokedDirectly = process.argv[1]
  && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (invokedDirectly) {
  process.exit(main());
}
