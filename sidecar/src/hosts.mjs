// 主机白名单匹配与校验（规格：s1-script-whitelist.md §4）。
//
// 与 P0（Go 侧 netx.EnsureHost）**语义不同**，这里是规格说了算：
//   1. 默认**精确匹配**：清单写 `www.52pojie.cn` 就只放行它，`52pojie.cn` / `bbs.52pojie.cn` 都不行；
//   2. 要放行子域必须显式写 `*.52pojie.cn`；`*` 只能在最左，且必须至少两级
//      （禁止 `*`、`*.cn`、`www.*.cn`）；
//   3. 只比主机名，端口不参与比较（但 url 原样保留，便于排查）；
//   4. scheme 只允许 http/https。
//
// 为什么和 Go 侧不一样也要照这条做：sidecar 的清单是可被规则库更新的"权限声明"，
// 隐式放行子域等于把权限放大了一圈，而清单里写不出来这件事 —— 权限必须是显式的。

/** 通配符形式：`*.example.com` */
const WILDCARD = /^\*\.([a-z0-9-]+\.)+[a-z0-9-]+$/i;

/** 普通主机名（允许 IP 字面量与 localhost）。 */
const PLAIN = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$/i;

/**
 * 校验一条清单/请求里的 host 声明是否合法。
 * @returns {{ok: true, kind: 'exact'|'wildcard', host: string} | {ok: false, message: string}}
 */
export function parseAllowedHost(raw) {
  const text = String(raw ?? '').trim().toLowerCase();
  if (!text) {
    return { ok: false, message: '主机声明为空' };
  }
  if (text.startsWith('*.')) {
    if (!WILDCARD.test(text)) {
      return { ok: false, message: `通配符只能是最左一级且至少两级：${raw}` };
    }
    return { ok: true, kind: 'wildcard', host: text.slice(2) };
  }
  if (text.includes('*')) {
    return { ok: false, message: `* 只能出现在最左侧（形如 *.example.com）：${raw}` };
  }
  if (!PLAIN.test(text)) {
    return { ok: false, message: `主机名不合法：${raw}` };
  }
  return { ok: true, kind: 'exact', host: text };
}

/**
 * 判断某个 URL 的主机是否被 allowedHosts 放行。
 * @returns {{allowed: true, host: string} | {allowed: false, host: string, rule: string}}
 */
export function matchHost(rawUrl, allowedHosts = []) {
  let url;
  try {
    url = new URL(rawUrl);
  } catch {
    return { allowed: false, host: '', rule: 'url_invalid' };
  }
  if (url.protocol !== 'http:' && url.protocol !== 'https:') {
    return { allowed: false, host: url.hostname.toLowerCase(), rule: 'scheme_not_allowed' };
  }
  const host = url.hostname.toLowerCase();
  for (const raw of allowedHosts) {
    const parsed = parseAllowedHost(raw);
    if (!parsed.ok) {
      continue; // 非法声明不产生权限（清单由打包流程校验，这里只是纵深）
    }
    if (parsed.kind === 'exact') {
      if (host === parsed.host) {
        return { allowed: true, host };
      }
      continue;
    }
    // 通配符：只放行"真子域"，不包含裸域本身（与规格 §4 规则 2 一致）
    if (host.endsWith(`.${parsed.host}`) && host !== parsed.host) {
      return { allowed: true, host };
    }
  }
  return { allowed: false, host, rule: 'host_not_allowed' };
}

/**
 * 请求体 allowedHosts 必须是清单 allowedHosts 的**子集**（只能收窄，不能放大）。
 * 判定用"每条请求项都被清单某条覆盖"，而不是字符串集合相等 ——
 * 因为 `*.example.com` 覆盖 `a.example.com`，两者不该被判成不同。
 */
export function isSubsetOfHosts(requested, granted) {
  const grantedList = (granted || []).map(parseAllowedHost).filter((r) => r.ok);
  for (const raw of requested || []) {
    const want = parseAllowedHost(raw);
    if (!want.ok) {
      return { ok: false, message: `请求里的 host 声明不合法：${raw}` };
    }
    const covered = grantedList.some((g) => {
      if (g.kind === 'exact') {
        // 清单是精确主机：请求必须一字不差（通配符请求一律不覆盖）
        return want.kind === 'exact' && want.host === g.host;
      }
      // 清单是 *.example.com：请求的精确主机或其子域都算被覆盖
      return want.host === g.host || want.host.endsWith(`.${g.host}`);
    });
    if (!covered) {
      return { ok: false, message: `请求放大了权限：${raw} 不在清单内` };
    }
  }
  return { ok: true };
}
