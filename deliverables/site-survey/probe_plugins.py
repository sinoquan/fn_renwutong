"""对 Discuz 站点探测常见签到插件是否可用（只发 GET，不登录不注册）。"""
import json
import ssl
import sys
import urllib.request
from concurrent.futures import ThreadPoolExecutor

ctx = ssl.create_default_context()
ctx.check_hostname = False
ctx.verify_mode = ssl.CERT_NONE
UA = ("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
      "(KHTML, like Gecko) Chrome/119.0.6045.160 Safari/537.36")

PLUGINS = [
    ("可乐签到", "plugin.php?id=k_misign:sign"),
    ("每日签到(dsu)", "plugin.php?id=dsu_paulsign:sign"),
    ("打卡(zqlj)", "plugin.php?id=zqlj_sign"),
]


def probe_one(args):
    site, label, path = args
    base = site["url"].rstrip("/")
    if not base.startswith("http"):
        return site["id"], label, ""
    try:
        req = urllib.request.Request(base + "/" + path, headers={"User-Agent": UA})
        with urllib.request.urlopen(req, timeout=10, context=ctx) as r:
            body = r.read(4096).decode("utf-8", "replace")
            if r.status == 200 and "未定义操作" not in body:
                return site["id"], label, "有"
            return site["id"], label, ""
    except Exception:
        return site["id"], label, ""


def main():
    rows = json.load(open("sites-survey.json", encoding="utf-8"))
    dz = [r for r in rows if r.get("platform") == "Discuz"]
    print("Discuz 站点", len(dz), file=sys.stderr)
    tasks = [(s, label, path) for s in dz for label, path in PLUGINS]
    found = {}
    with ThreadPoolExecutor(max_workers=10) as ex:
        for sid, label, res in ex.map(probe_one, tasks):
            if res == "有":
                found.setdefault(sid, []).append(label)
    for r in rows:
        if r["id"] in found:
            r["plugins"] = found[r["id"]]
        else:
            r.setdefault("plugins", [])
    json.dump(rows, open("sites-survey.json", "w", encoding="utf-8"), ensure_ascii=False, indent=1)
    print("检出签到插件的站", len(found), file=sys.stderr)
    for sid, ps in found.items():
        name = next((x["name"] for x in rows if x["id"] == sid), sid)
        print("  ", name, ps, file=sys.stderr)


if __name__ == "__main__":
    main()
