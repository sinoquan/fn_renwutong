"""玩法识别：不注册、不登录，靠站点公开页面判断它有没有「签到 / 积分 / 打卡」这类可自动化的玩法。

判据（都是页面里公开可见的静态特征，不涉及任何账号）：
  - 签到插件的静态资源路径（source/plugin/k_misign/...）—— 插件装了就会加载，游客页面也有
  - 插件入口 URL（plugin.php?id=k_misign / dsu_paulsign / zqlj_sign 等）
  - 页面里的玩法文案（签到、打卡、积分、金币、奖励）
输出 play.json
"""
import json
import re
import ssl
import sys
import urllib.request
from concurrent.futures import ThreadPoolExecutor

ctx = ssl.create_default_context()
ctx.check_hostname = False
ctx.verify_mode = ssl.CERT_NONE
UA = ("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
      "(KHTML, like Gecko) Chrome/119.0.6045.160 Safari/537.36")

PATHS = ["", "plugin.php?id=k_misign:sign", "plugin.php?id=dsu_paulsign:sign", "plugin.php?id=zqlj_sign"]

SIGN_MARKS = {
    "可乐签到": ["k_misign"],
    "每日签到": ["dsu_paulsign", "dsu_paulsign:sign"],
    "打卡": ["zqlj_sign"],
    "签到中心": ["qiandao", "sign.php", "checkin"],
}
POINT_MARKS = ["积分", "金币", "威望", "魔力", "credits", "积分商城"]


def get(url):
    try:
        req = urllib.request.Request(url, headers={"User-Agent": UA, "Accept-Language": "zh-CN,zh;q=0.9"})
        with urllib.request.urlopen(req, timeout=10, context=ctx) as r:
            raw = r.read(120 * 1024)
            enc = "gb18030"
            m = re.search(rb"charset=[\"']?([\w-]+)", raw[:2048], re.I)
            if m and not m.group(1).lower().startswith(b"gb"):
                enc = m.group(1).decode().lower()
            return r.status, raw.decode(enc, "replace")
    except Exception:
        return 0, ""


def probe(site):
    base = (site.get("url") or "").rstrip("/")
    if not base.startswith("http"):
        return site["id"], {}
    hits = set()
    joined = ""
    for p in PATHS:
        st, html = get(base + "/" + p if p else base)
        if st == 0:
            continue
        joined += html
        low = html.lower()
        for label, keys in SIGN_MARKS.items():
            for k in keys:
                if k in low:
                    hits.add(label)
    low = joined.lower()
    points = [k for k in POINT_MARKS if k in joined or k.lower() in low]
    return site["id"], {"sign": sorted(hits), "points": points[:4], "len": len(joined)}


def main():
    rows = json.load(open("sites-survey.json", encoding="utf-8"))
    print("探玩法", len(rows), file=sys.stderr)
    out = {}
    with ThreadPoolExecutor(max_workers=8) as ex:
        for i, (sid, info) in enumerate(ex.map(probe, rows), 1):
            out[sid] = info
            if i % 25 == 0:
                print("  ", i, file=sys.stderr)
    json.dump(out, open("play.json", "w", encoding="utf-8"), ensure_ascii=False, indent=1)
    has = [k for k, v in out.items() if v.get("sign")]
    print("有签到玩法:", len(has), file=sys.stderr)


if __name__ == "__main__":
    main()
