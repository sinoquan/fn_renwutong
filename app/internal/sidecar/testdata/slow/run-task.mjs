import { readFileSync } from 'node:fs';
try { readFileSync(0, 'utf8'); } catch {}
setTimeout(() => {
  process.stdout.write(JSON.stringify({
    type: 'result', seq: 2, runId: 'r', ok: true, status: 200,
    html: { combined: '<html>ok</html>' },
  }) + '\n');
}, 400);
