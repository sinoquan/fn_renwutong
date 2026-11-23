// 52pojie 登录态检查（S1 的验证脚本）。
//
// 脚本职责只有"把页面打开、把该等的等到"，**不做成功判定** ——
// 判定权在主程序的 judgeAll（契约 §3.1：sidecar 返回任何字段都不构成"成功"）。
//
// 为什么不需要任何反检测技巧：NAS 实测同一 IP 下真浏览器拿到 200 + 完整页面，
// 而 HTTP 引擎是 403 + 验证码。WAF 拦的是"不像浏览器的请求"，正常 goto + waitUntil=load 就够。
// 加 UA 伪装/指纹补丁只会变成噪声。

/** 站点入口（清单里没有 url 字段，站点地址属于脚本自己的知识）。 */
const INDEX_URL = 'https://www.52pojie.cn/index.php';

/**
 * 把 `a=1; b=2` 形式的 cookie 串塞进浏览器上下文。
 * 解析失败不抛错：拿不到 cookie 时页面会呈现未登录态，交给主程序判定。
 */
async function applyCookie(ctx) {
  const raw = String(ctx.vars.cookie || '').trim();
  if (!raw) {
    return;
  }
  const { hostname } = new URL(INDEX_URL);
  const cookies = raw
    .split(';')
    .map((part) => part.trim())
    .filter(Boolean)
    .map((part) => {
      const idx = part.indexOf('=');
      if (idx <= 0) {
        return null;
      }
      return { name: part.slice(0, idx), value: part.slice(idx + 1), domain: hostname, path: '/' };
    })
    .filter(Boolean);
  if (cookies.length) {
    await ctx.page.context().addCookies(cookies);
  }
}

/** 入口：契约要求的 default export。 */
export default async function run(ctx) {
  // 剩余预算以 ctx.deadline 为准（引擎已经花掉的时间脚本不知道）
  const remain = () => Math.max(1_000, ctx.deadline - Date.now());

  ctx.step('打开首页');
  await applyCookie(ctx);
  // 不自己 try/catch：让 Playwright 的错误原样抛出，由**引擎**分类
  // （超时 → sidecar_timeout/nav_timeout 可重试一次；证书/连接被拒 → script_step_failed/<kind>）。
  // 脚本自选的 reason 只有三类，报不出这些细节；引擎能。
  const response = await ctx.page.goto(INDEX_URL, { waitUntil: 'load', timeout: remain() });
  if (!response) {
    ctx.fail('script_step_failed', 'nav_failed', 'goto 没有返回响应对象');
  }
  ctx.step('确认页面已加载');
  // 只产出事实，不判定成功：是否已签到交给主程序的 check 关键词
  return { status: response.status() };
}
