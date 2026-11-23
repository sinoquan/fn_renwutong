// 脚本源码的静态检查（零依赖版）。
//
// 为什么有它：规格 §5.3 说"ESLint 的 no-eval / no-new-func / 禁 ImportExpression 是
// 脚本进清单的**前置条件**"。但 sidecar 的运行时依赖按 team-lead 的要求只有
// playwright-core，装 ESLint 需要额外的 devDependency 与 CI 步骤。
//
// 所以这里先落一个零依赖的等价检查，作为 `--verify`（发版闸门）的一部分：
//   - 它拦的是"动态加载/执行字符串"这一类，和 ESLint 那三条规则目标一致；
//   - 它是**静态**的，不做运行时拦截（规格 §5.3 的已知缺口照旧存在）；
//   - 真正的 ESLint 规则仍是权威，本文件是"在 S1 里没有 eslint 时也不裸奔"的兜底。
//
// 一旦 CI 里有 ESLint，本文件应退化成"快速预检"，不要删 —— 它没有依赖，跑得比 ESLint 快。

/** 命中即视为动态执行/动态加载。顺序即报告顺序。 */
const RULES = [
  { id: 'no-eval', re: /\beval\s*\(/, hint: '禁止 eval()' },
  { id: 'no-new-func', re: /\bnew\s+Function\s*\(/, hint: '禁止 new Function()' },
  { id: 'no-import-expression', re: /\bimport\s*\(/, hint: '禁止动态 import()（hash 覆盖不到运行时加载）' },
  { id: 'no-require', re: /\brequire\s*\(/, hint: '脚本是 ESM，禁止 require()' },
  { id: 'no-process-binding', re: /\bprocess\s*\.\s*binding\s*\(/, hint: '禁止 process.binding()' },
  { id: 'no-child-process', re: /from\s+['"]node:child_process['"]|require\(['"]child_process['"]\)/, hint: '脚本不需要子进程能力' },
];

/**
 * 检查一份脚本源码。
 * @returns {{ok: boolean, violations: Array<{rule: string, line: number, hint: string, snippet: string}>}}
 */
export function checkSource(source, fileName = 'script') {
  const text = typeof source === 'string' ? source : '';
  const lines = text.split('\n');
  const violations = [];
  for (const [i, line] of lines.entries()) {
    // 允许在注释里提到这些词（例如本文件的说明），只看代码行
    const code = stripComment(line);
    if (!code.trim()) {
      continue;
    }
    for (const rule of RULES) {
      if (rule.re.test(code)) {
        violations.push({
          rule: rule.id,
          line: i + 1,
          hint: rule.hint,
          snippet: `${fileName}:${i + 1} ${code.trim().slice(0, 80)}`,
        });
      }
    }
  }
  return { ok: violations.length === 0, violations };
}

/** 粗暴但够用的行内注释剥离（字符串里的 `//` 可能被误判，代价是漏报而非误报）。 */
function stripComment(line) {
  const idx = line.indexOf('//');
  return idx >= 0 ? line.slice(0, idx) : line;
}
