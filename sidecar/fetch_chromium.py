#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""下载 Playwright headless shell 并放进 sidecar/chromium/，用于「打包自带浏览器」。

用法：python fetch_chromium.py [build]
  build 默认 1255（playwright-core 1.65.1 对应的 chromium-headless-shell）。

产物：sidecar/chromium/chrome-headless-shell（+ 解压出的必要资源），
     resolveChromium() 会自动优先用它（包内 > 系统 /usr/bin/chromium）。

下载源：cdn.playwright.dev（直连 + 可选代理）。playwright 1.65 刚发布时
build 1255 可能尚未同步（返回 400 GatewayExceptionResponse），脚本会如实报错。
"""
import os
import shutil
import sys
import urllib.request
import zipfile

BUILD = sys.argv[1] if len(sys.argv) > 1 else "1255"
PROXY = os.environ.get("HTTPS_PROXY") or os.environ.get("https_proxy") or ""

# playwright-core 里 chromium-headless-shell 的 linux-x64 目录名是 chrome-headless-shell-linux64
URL = f"https://cdn.playwright.dev/dbazure/download/playwright/builds/chromium/{BUILD}/chrome-headless-shell-linux64.zip"

ROOT = os.path.dirname(os.path.abspath(__file__))
DEST_DIR = os.path.join(ROOT, "chromium")
ZIP_PATH = os.path.join(ROOT, f"chrome-headless-shell-{BUILD}.zip")


def fetch():
    opener = urllib.request.build_opener()
    if PROXY:
        opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({"https": PROXY, "http": PROXY})
        )
    print(f"下载 {URL}")
    with opener.open(URL, timeout=120) as r, open(ZIP_PATH, "wb") as f:
        shutil.copyfileobj(r, f)
    print(f"完成：{ZIP_PATH} ({os.path.getsize(ZIP_PATH) / 1024 / 1024:.1f} MB)")


def extract():
    print(f"解压到 {DEST_DIR}/")
    if os.path.isdir(DEST_DIR):
        shutil.rmtree(DEST_DIR)
    with zipfile.ZipFile(ZIP_PATH) as z:
        # chrome-headless-shell-linux64/ 下的内容全部解出
        prefix = "chrome-headless-shell-linux64/"
        for name in z.namelist():
            if not name.startswith(prefix):
                continue
            rel = name[len(prefix):]
            if not rel:
                continue
            target = os.path.join(DEST_DIR, rel)
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with z.open(name) as src, open(target, "wb") as dst:
                shutil.copyfileobj(src, dst)
    bin_path = os.path.join(DEST_DIR, "chrome-headless-shell")
    os.chmod(bin_path, 0o755)
    print(f"可执行文件：{bin_path}")


def verify():
    bin_path = os.path.join(DEST_DIR, "chrome-headless-shell")
    if not os.path.exists(bin_path):
        print("失败：解压后没有 chrome-headless-shell", file=sys.stderr)
        return 1
    print("校验通过")
    return 0


if __name__ == "__main__":
    fetch()
    extract()
    sys.exit(verify())
