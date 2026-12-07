#!/usr/bin/env python3
"""构建 + 在 NAS 上打 fpk 包，产物下载到 out/ 目录。

用法：
    NAS_PASS='xxx' python3 scripts/build_fpk.py 2.0.21

为什么要绕到 NAS 上打包：fnpack 只装在 NAS 上（/usr/local/bin/fnpack），
本机没有。上传源码目录 → fnpack build -d → 把 fpk 拉回来。

注意产物文件名由 manifest 的 appname 决定：appname = renwutong → renwutong.fpk。
"""
import hashlib
import io
import os
import shutil
import subprocess
import sys
import tarfile

import paramiko

HOST = os.environ.get("NAS_HOST", "192.168.10.250")
PORT = int(os.environ.get("NAS_PORT", "22222"))
USER = os.environ.get("NAS_USER", "quanmingxin")
PASS = os.environ.get("NAS_PASS", "")
APP_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
FPK_DIR = os.path.join(APP_ROOT, "build", "fpk")
VER = sys.argv[1] if len(sys.argv) > 1 else ""

if not VER:
    sys.exit("用法: NAS_PASS=xxx python3 scripts/build_fpk.py <version>")
if not PASS:
    sys.exit("缺少 NAS_PASS")


def run(cmd, cwd=None, env=None):
    print(f"$ {cmd}")
    e = {**os.environ, **(env or {})}
    r = subprocess.run(cmd, shell=True, cwd=cwd, capture_output=True, text=True, env=e)
    if r.returncode != 0:
        print((r.stdout or "")[-1200:])
        print((r.stderr or "")[-1200:])
        sys.exit(f"命令失败: {cmd}")
    return r.stdout


def main():
    man = open(os.path.join(FPK_DIR, "manifest"), encoding="utf-8").read()
    if f"version               = {VER}" not in man:
        sys.exit(f"manifest 的 version 不是 {VER}，先改 build/fpk/manifest")
    appname = ""
    for line in man.splitlines():
        if line.startswith("appname"):
            appname = line.split("=", 1)[1].strip()
    print(f"== 目标：{appname} {VER}")

    print("== 1/4 前端构建")
    run("npm run build", cwd=os.path.join(APP_ROOT, "web"))

    print("== 2/4 交叉编译 linux 二进制")
    run('go build -ldflags "-s -w" -o build/fpk/app/renwutong ./cmd',
        cwd=APP_ROOT, env={"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0"})

    print("== 3/4 同步资源")
    for src, dst in [("web/dist", "build/fpk/app/web"),
                     ("rules", "build/fpk/app/rules"),
                     ("rules-extra", "build/fpk/app/rules-extra")]:
        s, d = os.path.join(APP_ROOT, src), os.path.join(APP_ROOT, dst)
        if os.path.isdir(d):
            shutil.rmtree(d)
        shutil.copytree(s, d)
    seed = os.path.join(FPK_DIR, "app", "seed")
    os.makedirs(seed, exist_ok=True)
    for f in ("site-meta.json", "site-alive.json"):
        p = os.path.join(APP_ROOT, "data", f)
        if os.path.exists(p):
            shutil.copy(p, seed)
    icons = os.path.join(APP_ROOT, "data", "icons")
    if os.path.isdir(icons):
        shutil.copytree(icons, os.path.join(seed, "icons"), dirs_exist_ok=True)

    print("== 4/4 上传并在 NAS 上打包")
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as tf:
        for name in os.listdir(FPK_DIR):
            tf.add(os.path.join(FPK_DIR, name), arcname=name)
    data = buf.getvalue()
    print(f"   源码包 {len(data)/1024/1024:.1f} MB")

    cli = paramiko.SSHClient()
    cli.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    cli.connect(HOST, port=PORT, username=USER, password=PASS, timeout=25)
    q = PASS.replace("'", "'\\''")

    def sh(cmd, timeout=300):
        full = "echo '%s' | sudo -S bash -c \"%s\"" % (q, cmd.replace('"', '\\"'))
        _, o, e = cli.exec_command(full, timeout=timeout)
        return (o.read().decode("utf-8", "replace") + e.read().decode("utf-8", "replace")).replace(
            "[sudo] password for %s: " % USER, "").strip()

    sftp = cli.open_sftp()
    with sftp.open("/tmp/fpkbuild.tar.gz", "wb") as f:
        f.write(data)
    print(sh("rm -rf /tmp/fpkbuild && mkdir -p /tmp/fpkbuild && "
             "tar -xzf /tmp/fpkbuild.tar.gz -C /tmp/fpkbuild && ls /tmp/fpkbuild"))
    # --nosign：没有配置开发者证书，签了名的包 fnOS 反而装不上；本机调试包不签名。
    print(sh("cd /tmp/fpkbuild && /usr/local/bin/fnpack build -d /tmp/fpkbuild --nosign 2>&1 | tail -8"))
    # fnpack 把产物放在工作目录（-d 指定的目录），不是 /tmp
    dist = f"/tmp/fpkbuild/{appname}.fpk"
    print(sh(f"ls -la {dist}"))

    out_dir = os.path.join(APP_ROOT, "out")
    os.makedirs(out_dir, exist_ok=True)
    local = os.path.join(out_dir, f"{appname}-{VER}.fpk")
    sftp.get(dist, local)
    sftp.close()
    cli.close()

    raw = open(local, "rb").read()
    print(f"\n== 完成\n   {local}\n   {len(raw)} B\n   sha256 {hashlib.sha256(raw).hexdigest()}")


if __name__ == "__main__":
    main()
