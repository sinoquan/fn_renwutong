import { readFileSync } from 'node:fs';
try { readFileSync(0, 'utf8'); } catch {}
process.stdout.write(JSON.stringify({ type: 'start', seq: 1, runId: 'r' }) + '\n');
process.stdout.write(JSON.stringify({
  type: 'error', seq: 2, runId: 'r', ok: false,
  reason: 'host_not_allowed', kind: 'host_blocked',
  message: '被网络白名单拦截 1 个请求，首个：www.52pojie.cn', elapsedMs: 900,
}) + '\n');
