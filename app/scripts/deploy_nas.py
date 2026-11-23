#!/usr/bin/env python3
"""一键构建 + 部署到测试 NAS + 自检。

用法：
    NAS_PASS='xxx' python3 scripts/deploy_nas.py

做的事：
  1. 前端构建、Go 交叉编译（linux/amd64）
  2. 拷贝 web / rules / rules-extra / seed 到 fpk 目录，打源码包
  3. 上传到 NAS，覆盖安装目录并重启
  4. 模拟安装回调（铺 site-meta.json 与 icons）
  5. 自检：监听、站点数、分类、图标数、最近日志

注意：fnOS 禁止 CLI 卸载（必须在 Web UI 操作），所以这里走的是
"覆盖安装目录"的部署方式，用于开发阶段验证运行效果；
安装包本身的卸载重装流程仍需在应用中心点一次。
"""
import os, sys, subprocess, tarfile, io, time

NAS_HOST = os.environ.get("NAS_HOST", "192.168.10.250")
NAS_PORT = int(os.environ.get("NAS_PORT", "22222"))
NAS_USER = os.environ.get("NAS_USER", "quanmingxin")
NAS_PASS = os.environ.get("NAS_PASS", "")
APP_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
BUILD = os.path.join(APP_ROOT, "build")
FPK = os.path.join(BUILD, "fpk")


def run(cmd, cwd=None, env=None):
    print(f"$ {cmd}")
    e = {**os.environ, **(env or {})}
    r = subprocess.run(cmd, shell=True, cwd=cwd, capture_output=True, text=True, env=e)
    if r.returncode != 0:
        print((r.stdout or "")[-1500:])
        print((r.stderr or "")[-1500:])
        sys.exit(f"命令失败: {cmd}")
    return r.stdout


def main():
    if not NAS_PASS:
        sys.exit("请设置 NAS_PASS 环境变量")

    print("== 1/5 构建前端")
    run("npm run build", cwd=os.path.join(APP_ROOT, "web"))

    print("== 2/5 交叉编译 linux 二进制")
    run('go build -ldflags "-s -w" -o build/fpk/app/renwutong ./cmd',
        cwd=APP_ROOT, env={"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0"})

    print("== 3/5 同步资源")
    import shutil
    for src, dst in [
        ("web/dist", "build/fpk/app/web"),
        ("rules", "build/fpk/app/rules"),
        ("rules-extra", "build/fpk/app/rules-extra"),
        ("data/icons", "build/fpk/app/seed/icons"),
    ]:
        s, d = os.path.join(APP_ROOT, src), os.path.join(APP_ROOT, dst)
        if os.path.isdir(d):
            shutil.rmtree(d)
        shutil.copytree(s, d)
    seed_dir = os.path.join(APP_ROOT, "build/fpk/app/seed")
    os.makedirs(seed_dir, exist_ok=True)
    shutil.copy(os.path.join(APP_ROOT, "data/site-meta.json"), seed_dir)
    alive = os.path.join(APP_ROOT, "data/site-alive.json")
    if os.path.exists(alive):
        shutil.copy(alive, seed_dir)
    donate_src = os.path.join(APP_ROOT, "data/donate")
    if os.path.isdir(donate_src):
        donate_dst = os.path.join(seed_dir, "donate")
        if os.path.isdir(donate_dst):
            shutil.rmtree(donate_dst)
        shutil.copytree(donate_src, donate_dst)

    print("== 4/5 打包并上传")
    tarpath = os.path.join(BUILD, "fpk-src.tar.gz")
    with tarfile.open(tarpath, "w:gz") as tf:
        for name in os.listdir(FPK):
            tf.add(os.path.join(FPK, name), arcname=name)
    size = os.path.getsize(tarpath) / 1024 / 1024
    print(f"  包大小 {size:.1f} MB")

    import paramiko
    cli = paramiko.SSHClient()
    cli.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    cli.connect(NAS_HOST, port=NAS_PORT, username=NAS_USER, password=NAS_PASS, timeout=20)
    sftp = cli.open_sftp()
    sftp.put(tarpath, "/tmp/fpk-src.tar.gz")
    sftp.close()

    print("== 5/5 部署并自检")
    sftp = cli.open_sftp()
    sftp.put(os.path.join(APP_ROOT, "scripts", "deploy_all.sh"), "/tmp/deploy_all.sh")
    sftp.close()
    cmd = f"echo '{NAS_PASS}' | sudo -S bash /tmp/deploy_all.sh 2>&1"
    i, o, e = cli.exec_command(cmd, timeout=420)
    out = o.read().decode("utf-8", "ignore")
    for line in out.splitlines():
        if any(k in line for k in ("listen:", "status:", "icons:", "meta:", "Error", "error")):
            print(" ", line.strip())
    cli.close()

    # 从外部验证接口
    import urllib.request, json
    try:
        d = json.load(urllib.request.urlopen(f"http://{NAS_HOST}:35432/api/sites", timeout=15))
        cats = [c["label"] for c in d["categories"]]
        withdesc = len([s for s in d["sites"] if s.get("summary") and "每日签到" not in s["summary"]])
        print(f"  sites={len(d['sites'])} categories={cats} with_desc={withdesc}")
    except Exception as ex:
        sys.exit(f"外部访问失败: {ex}")


if __name__ == "__main__":
    main()
