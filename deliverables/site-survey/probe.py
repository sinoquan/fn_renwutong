"""非 PT 站点普查：抓首页标题 / 描述 / 平台特征，判断站点用途与存活状态。

只做一次 GET，不注册、不登录、不提交任何表单。
输出 sites-survey.json + sites-survey.csv。
"""
import json
import re
import ssl
import sys
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from html import unescape

SRC = "sites.json"
OUT_JSON = "sites-survey.json"
OUT_CSV = "sites-survey.csv"

UA = ("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
      "(KHTML, like Gecko) Chrome/119.0.6045.160 Safari/537.36")

ctx = ssl.create_default_context()
ctx.check_hostname = False
ctx.verify_mode = ssl.CERT_NONE

PLATFORM_HINTS = [
    ("NexusPHP", ["nexusphp", "takelogin.php", "c_secure_uid"]),
    ("Discuz", ["discuz", "plugin.php?id=", "forum.php", "static/image/common"]),
    ("Xiuno", ["xiuno", "bbs_", "xiuno-bbs"]),
    ("Flarum", ["flarum"]),
    ("WordPress", ["wp-content", "wordpress"]),
    ("Typecho", ["typecho"]),
    ("phpBB", ["phpbb"]),
    ("Emby/Jellyfin", ["emby", "jellyfin"]),
    ("Nextcloud", ["nextcloud"]),
]


def fetch(site):
    url = (site.get("url") or "").strip()
    row = {
        "id": site.get("id"), "name": site.get("name"), "category": site.get("category"),
        "url": url, "status": "", "title": "", "desc": "", "platform": "",
        "charset": "", "size": 0, "regOpen": "", "note": "",
    }
    if not url.startswith("http"):
        row["status"] = "无地址"
        return row
    try:
        req = urllib.request.Request(url, headers={
            "User-Agent": UA,
            "Accept": "text/html,application/xhtml+xml,*/*;q=0.8",
            "Accept-Language": "zh-CN,zh;q=0.9",
        })
        with urllib.request.urlopen(req, timeout=12, context=ctx) as r:
            row["status"] = str(r.status)
            row["url"] = r.geturl()
            raw = r.read(200 * 1024)
            row["size"] = len(raw)
            ct = r.headers.get("Content-Type", "")
            m = re.search(r"charset=([\w-]+)", ct, re.I)
            enc = m.group(1).lower() if m else ""
            if not enc:
                m2 = re.search(rb"charset=[\"']?([\w-]+)", raw[:2048], re.I)
                enc = m2.group(1).decode().lower() if m2 else "utf-8"
            row["charset"] = enc
            try:
                html = raw.decode("gb18030" if enc.startswith("gb") else "utf-8", "replace")
            except Exception:
                html = raw.decode("utf-8", "replace")
            t = re.search(r"<title[^>]*>(.*?)</title>", html, re.S | re.I)
            row["title"] = unescape(re.sub(r"\s+", " ", t.group(1)).strip())[:120] if t else ""
            d = re.search(r'<meta[^>]+name=["\']description["\'][^>]+content=["\'](.*?)["\']', html, re.S | re.I)
            if not d:
                d = re.search(r'<meta[^>]+content=["\'](.*?)["\'][^>]+name=["\']description["\']', html, re.S | re.I)
            row["desc"] = unescape(re.sub(r"\s+", " ", d.group(1)).strip())[:160] if d else ""
            low = html[:120000].lower()
            for name, keys in PLATFORM_HINTS:
                if any(k in low for k in keys):
                    row["platform"] = name
                    break
            # 注册开关：页面出现"注册"链接且不是"禁止注册/关闭注册"
            if "注册" in html:
                if re.search(r"(禁止|关闭|暂停)注册", html):
                    row["regOpen"] = "已关闭"
                elif re.search(r"(邀请码|邀请注册)", html):
                    row["regOpen"] = "需邀请"
                else:
                    row["regOpen"] = "疑似开放"
    except Exception as e:
        row["status"] = "失败"
        row["note"] = type(e).__name__ + ":" + str(e)[:60]
    return row


def main():
    sites = json.load(open(SRC, encoding="utf-8"))
    sites = sites.get("sites") or sites
    skip = ("爱快", "飞牛")
    targets = [s for s in sites
               if s.get("category") != "pt" and not any(k in (s.get("name") or "") for k in skip)]
    print("待普查", len(targets), file=sys.stderr)
    rows = []
    with ThreadPoolExecutor(max_workers=10) as ex:
        for i, row in enumerate(ex.map(fetch, targets), 1):
            rows.append(row)
            if i % 25 == 0:
                print("  完成", i, file=sys.stderr)
    json.dump(rows, open(OUT_JSON, "w", encoding="utf-8"), ensure_ascii=False, indent=1)
    with open(OUT_CSV, "w", encoding="utf-8-sig", newline="") as f:
        cols = ["id", "name", "category", "status", "platform", "title", "desc", "regOpen", "url", "note"]
        f.write(",".join(cols) + "\n")
        for r in rows:
            vals = []
            for c in cols:
                v = str(r.get(c, "")).replace('"', "'").replace("\n", " ")
                vals.append('"' + v + '"')
            f.write(",".join(vals) + "\n")
    ok = sum(1 for r in rows if r["status"].startswith("2"))
    print("存活", ok, "/", len(rows), file=sys.stderr)


if __name__ == "__main__":
    main()
