// 假的 sidecar CLI：按契约吐 start / step / result 三类行，用于 Go 侧解析测试。
// 它不启浏览器，所以能在 Windows 开发机上跑。
import { readFileSync } from 'node:fs';

let raw = '';
try {
  raw = readFileSync(0, 'utf8'); // 读完 stdin（契约：task 从 stdin 进）
} catch {
  raw = '{}';
}
const task = JSON.parse(raw || '{}');
const emit = (o) => process.stdout.write(JSON.stringify(o) + '\n');

emit({ type: 'start', seq: 1, runId: task.runId, node: process.versions.node, playwright: '1.65.1', chromium: '155', timeoutMs: 45000 });
emit({ type: 'step', seq: 2, runId: task.runId, name: '打开首页', index: 0 });
emit({
  type: 'result',
  seq: 3,
  runId: task.runId,
  ok: true,
  status: 200,
  url: 'https://www.52pojie.cn/index.php',
  html: { main: '<html>签到成功</html>', frames: [], combined: '<html>签到成功</html>', bytes: 22, truncated: false },
  cookies: [{ name: 'c_secure', value: 'v1' }],
  data: { uid: '12345' },
});
process.stderr.write('fake cookie=SECRET_SHOULD_BE_MASKED\n');
