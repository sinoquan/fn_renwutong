# 自动化执行历史：下载 Playwright headless shell（任务通打包自带浏览器）

## 2026-11-23 22:11 首次执行

- 运行 `python F:/renwutong/sidecar/fetch_chromium.py 1255`。
- 结果：CDN 返回 HTTP 400 `GatewayExceptionResponse`，build 1255 的 headless shell 尚未同步到 cdn.playwright.dev。
- 按用户既定规则：未报错、未强行回退完整版 chromium，本次跳过。
- 未产生任何产物（sidecar/chromium/ 与 zip 均不存在）。
- 下次执行需在 build 1255 同步后再试；可先用 `curl -sI` 探测 URL 是否返回 200 再跑脚本。
