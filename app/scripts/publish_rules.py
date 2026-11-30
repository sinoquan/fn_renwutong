#!/usr/bin/env python3
"""把本地规则目录打包成可发布的规则库（manifest.json + rules/）。

用法：
    python3 scripts/publish_rules.py [输出目录] [--push]

产出结构（推到 GitHub 仓库根目录即可）：
    <输出目录>/manifest.json
    <输出目录>/rules/<id>.yaml
    <输出目录>/.gitattributes

带上 --push 时会在输出目录里 git add/commit/push，把规则推到远端仓库；
推送失败只打印提示、不中断（本地产物仍然有效，可以事后手动推）。

用户端不需要填任何仓库地址：地址已内嵌在程序里，每天自动比对一次，
查到差异会先问「要不要更新」，用户点确认才落库。
"""
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request

APP = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

ARGS = [a for a in sys.argv[1:] if not a.startswith("--")]
PUSH = "--push" in sys.argv[1:]
OUT = ARGS[0] if ARGS else os.path.join(APP, "build", "rules-repo")
# rules/ 优先，同名时覆盖 rules-extra/
SOURCES = ["rules-extra", "rules"]

# 体检基线：本地产物优先，没有就退回远端 raw manifest。
REMOTE_MANIFEST = "https://raw.githubusercontent.com/sinoquan/fn_renwutong/main/manifest.json"
BASELINE = ".published.json"

# 换行锁死：规则文件必须是 LF。Windows 上 git 的 autocrlf 会把 yaml 洗成 CRLF，
# Go 的 yaml 解析块标量随即失败 → 本地规则全被判「新增」、用户一打开就弹巨型弹窗。
GITATTRIBUTES = """# 规则库所有文本文件统一 LF：Go 端 yaml 解析块标量不接受 CRLF。
* text=auto eol=lf
rules/*.yaml text eol=lf
"""

# 体检基线是本地发布状态，不该进仓库（否则每次 push 都会把它带上）。
GITIGNORE = BASELINE + "\n"


def _color(code):
    """管道/重定向到文件时不加 ANSI，避免日志里出现乱码。"""
    if sys.stdout.isatty() and os.environ.get("TERM") != "dumb":
        return f"\033[{code}m"
    return ""


YELLOW = _color(33)
RESET = _color(0)


def load_previous(out_dir):
    """读上一次发布的 id → (version, sha256)。

    顺序：本地 .published.json → 远端 raw manifest.json → 放弃（打印提示后跳过体检）。
    远端兜底是为「第一次在干净环境里发布」准备的：那种情况下唯一的基线就是线上那份。
    """
    path = os.path.join(out_dir, BASELINE)
    if os.path.exists(path):
        try:
            with open(path, encoding="utf-8") as f:
                data = json.load(f)
            rules = data.get("rules") or {}
            baseline = {k: (v.get("version", ""), v.get("sha256", "")) for k, v in rules.items()}
            if baseline:
                print(f"  体检基线：上一次发布记录（{len(baseline)} 条）")
                return baseline
        except (OSError, ValueError) as e:
            print(f"  · 读取 {BASELINE} 失败，改试远端：{e}")

    try:
        with urllib.request.urlopen(REMOTE_MANIFEST, timeout=10) as r:
            data = json.load(r)
        baseline = {
            e["id"]: (e.get("version", ""), e.get("sha256", ""))
            for e in data.get("rules", []) if e.get("id")
        }
        if baseline:
            print(f"  体检基线：远端 manifest（{len(baseline)} 条）")
            return baseline
    # 体检基线只是「改了内容没提版本」的提醒，取不到不该阻断发布。
    # raw.githubusercontent.com 偶发 IncompleteRead / 连接被截断，
    # 这类 http.client 异常不在 URLError/OSError 里，以前会让整个发布直接崩掉。
    except Exception as e:
        print(f"  · 取不到远端 manifest（{type(e).__name__}: {e}），跳过本次体检")

    print("  · 跳过「改了内容没提版本」体检：既没有本地发布记录，也取不到远端 manifest")
    return {}


def audit(prev, entries):
    """发布前体检：内容（sha256）变了但 version 没变 → 存量用户永远收不到。

    ourbits 与 hdhome 就是栽在这上面：本地文件改了、版本号忘了提，
    客户端 `Check` 只比 version 字符串，于是修好的规则永远躺在作者机器上。
    这里只警告，不替作者改版本号——版本语义是人的决定。
    """
    if not prev:
        return
    stale = []
    bumped = []
    for e in entries:
        old = prev.get(e["id"])
        if not old:
            continue
        old_ver, old_sha = old
        if old_ver == e["version"]:
            if old_sha and old_sha != e["sha256"]:
                stale.append((e["id"], e["version"]))
        else:
            bumped.append((e["id"], old_ver, e["version"]))

    cur_ids = {e["id"] for e in entries}
    added = [e["id"] for e in entries if e["id"] not in prev]
    removed = [k for k in prev if k not in cur_ids]

    print()
    if stale:
        print(f"{YELLOW}⚠ 体检：{len(stale)} 条规则内容变了、version 却没变 —— 存量用户不会收到这次改动{RESET}")
        for rid, ver in stale[:30]:
            print(f"    {rid}  （version 仍为 {ver}）")
        if len(stale) > 30:
            print(f"    …另有 {len(stale) - 30} 条")
        print("  建议：确认改动是有意的，再把该条 version 提到新值。本脚本不会替你改版本号。")
    if bumped:
        shown = "、".join(f"{r} {a}→{b}" for r, a, b in bumped[:8])
        print(f"  体检：{len(bumped)} 条已提版本，存量用户下次打开会收到（{shown}{'…' if len(bumped) > 8 else ''}）")
    if added:
        shown = "、".join(added[:8]) + ("…" if len(added) > 8 else "")
        print(f"  体检：新增 {len(added)} 条（{shown}）")
    if removed:
        shown = "、".join(removed[:8]) + ("…" if len(removed) > 8 else "")
        print(f"  体检：本次不再包含 {len(removed)} 条（{shown}）——客户端本地副本不会被删，只是不再更新")
    if not stale and not bumped and not added and not removed:
        print("  体检：与上次发布相比没有任何内容或版本变化")


def write_baseline(out_dir, entries, manifest_version):
    """记录本次发布的 id → version / sha256，供下一次运行的体检做基线。"""
    data = {
        "generatedAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "manifestVersion": manifest_version,
        "rules": {e["id"]: {"version": e["version"], "sha256": e["sha256"]} for e in entries},
    }
    with open(os.path.join(out_dir, BASELINE), "w", encoding="utf-8") as f:
        json.dump(data, f, ensure_ascii=False, indent=1)


def read_head(path):
    """只解析头部几个字段，避免把整个 yaml 反序列化。"""
    id_ = name = version = None
    with open(path, encoding="utf-8") as f:
        for line in f:
            if line.startswith("id:"):
                id_ = line.split(":", 1)[1].strip().strip('"')
            elif line.startswith("name:"):
                name = line.split(":", 1)[1].strip().strip('"')
            elif line.startswith("version:"):
                version = line.split(":", 1)[1].strip().strip('"')
            elif line.startswith("steps:"):
                break
    return id_, name, version


def main():
    files = {}
    for d in SOURCES:
        full = os.path.join(APP, d)
        if not os.path.isdir(full):
            continue
        for fn in sorted(os.listdir(full)):
            if not fn.endswith(".yaml"):
                continue
            id_, name, version = read_head(os.path.join(full, fn))
            if not id_ or not name:
                continue
            files[id_] = {
                "id": id_,
                "name": name,
                "version": version or "1.0.0",
                "src": os.path.join(full, fn),
            }

    out_rules = os.path.join(OUT, "rules")
    # 体检基线必须先读：下面的清理会把上次写的 .published.json 一起删掉。
    prev = load_previous(OUT)
    # 内容级清理：只删 OUT 里面的条目，**不删 OUT 目录本身**，.git 原地不动。
    # 为什么不整目录 rmtree：.git 是规则库的提交历史与 origin 所在，一旦离开
    # OUT，push() 里的 git add/commit 就会落到上级源码仓（2026-11-30 三次误提交
    # 的教训——rename 暂存的窗口期在 Windows 上不可靠，别再跟它猜谜）。
    if os.path.isdir(OUT):
        for name in os.listdir(OUT):
            if name == ".git":
                continue
            p = os.path.join(OUT, name)
            if os.path.isdir(p):
                shutil.rmtree(p)
            else:
                os.remove(p)
    else:
        os.makedirs(OUT, exist_ok=True)
    os.makedirs(out_rules, exist_ok=True)

    entries = []
    for id_, meta in sorted(files.items()):
        dst = os.path.join(out_rules, id_ + ".yaml")
        # Windows 上生成的 YAML 常带 CRLF，Go 的 yaml 解析块标量会失败，
        # 这里统一成 LF 再发布。
        with open(meta["src"], "rb") as f:
            raw = f.read().replace(b"\r\n", b"\n")
        with open(dst, "wb") as f:
            f.write(raw)
        with open(dst, "rb") as f:
            digest = hashlib.sha256(f.read()).hexdigest()
        entries.append({
            "id": id_,
            "name": meta["name"],
            "version": meta["version"],
            "file": "rules/" + id_ + ".yaml",
            "sha256": digest,
        })

    manifest = {
        "version": time.strftime("%Y-%m-%d"),
        "updatedAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "rules": entries,
    }
    with open(os.path.join(OUT, "manifest.json"), "w", encoding="utf-8") as f:
        json.dump(manifest, f, ensure_ascii=False, indent=1)

    # 把换行策略一并发布，从源头锁死 CRLF。
    with open(os.path.join(OUT, ".gitattributes"), "w", encoding="utf-8", newline="\n") as f:
        f.write(GITATTRIBUTES)
    with open(os.path.join(OUT, ".gitignore"), "w", encoding="utf-8", newline="\n") as f:
        f.write(GITIGNORE)

    print(f"已生成规则库：{OUT}")
    print(f"  规则 {len(entries)} 条，manifest 版本 {manifest['version']}")

    # 发布前体检：内容变了但版本没提 → 存量用户收不到（ourbits / hdhome 的病根）。
    audit(prev, entries)
    write_baseline(OUT, entries, manifest["version"])

    if PUSH:
        push(OUT, manifest["version"])
        return

    print("")
    print("下一步（首次）：")
    print(f"  cd {OUT}")
    print("  git init && git add . && git commit -m 'init rules'")
    print("  git remote add origin git@github.com:sinoquan/fn_renwutong.git")
    print("  git push -u origin main")
    print("已配置好远端时，直接加 --push 即可：python3 scripts/publish_rules.py --push")


def push(out_dir, version):
    """在输出目录执行 git add/commit/push。失败只提示，不中断。

    推送目标：默认 git push（用 origin 配置）；设置了 RENWUTONG_RULES_PUSH_URL
    环境变量时改推该地址 —— 用于把带凭据的 URL 只放进进程环境、不落盘。
    """
    push_url = os.environ.get("RENWUTONG_RULES_PUSH_URL", "").strip()
    cmds = [
        ["git", "add", "-A"],
        # 规则库是独立仓库，可能没有全局 user 配置，就地兜底
        ["git", "-c", "user.name=renwutong-dev", "-c", "user.email=dev@renwutong.local",
         "commit", "-m", f"rules: {version}"],
        ["git", "push"] + ([push_url] if push_url else []),
    ]
    print("")
    for cmd in cmds:
        try:
            r = subprocess.run(cmd, cwd=out_dir, capture_output=True, text=True)
        except OSError as e:
            print(f"  ! 无法执行 {' '.join(cmd)}：{e}")
            return
        if r.returncode != 0:
            # commit 在没有变更时会返回非 0，这不算错误，继续往下走。
            msg = (r.stderr or r.stdout or "").strip().splitlines()
            tail = msg[-1] if msg else f"退出码 {r.returncode}"
            print(f"  · {' '.join(cmd)} → {tail}")
        else:
            print(f"  ✓ {' '.join(cmd)}")
    print("  规则推送流程结束。若上面有失败，请在输出目录手动确认后重试。")
    print("  提示：远端仓库应为 https://github.com/sinoquan/fn_renwutong（只放规则，不放源码）。")


if __name__ == "__main__":
    main()
