#!/usr/bin/env python3
# -*- coding: utf-8 -*-
r"""把「站点级 steps」的 PT / 社区规则升级成 tasks[] 三任务（签到 / 模拟登录 / 保活）。

文本级改写而不是 PyYAML dump：这 13 个文件里有手写注释和裸键顺序，
dump 一遍会把注释全丢掉、还把所有中文转义成 \uXXXX，等于把规则库变成不可维护的黑盒。

安全措施（每条都验证，任何一条不满足就整体回滚该文件）：
  1. 改完必须能被 YAML 解析
  2. tasks[checkin].steps 与原 steps 深度相等
  3. tasks[checkin].check 与原 check 深度相等
  4. 除 steps / check 外，其它顶层键与原文件完全一致
"""
import copy
import glob
import os
import re
import sys

import yaml

ROOT = os.environ.get("RWT_RULES_ROOT") or os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
TARGET_CATS = {"pt", "community", "forum"}
# 规则里写的是 other、但站点资料里归类为 PT 的那几条（界面显示成 PT，
# 用户就会认为它该有签到/模拟登录/保活三种任务）。按 id 兜底，保持界面与能力一致。
EXTRA_IDS = {
    "qd-3g", "qd-carpt", "qd-gamegamept", "qd-nicept", "qd-tpl-63093",
}

TOP_KEY = re.compile(r"^([A-Za-z_][A-Za-z0-9_]*):")


def split_blocks(lines):
    """返回 {顶层键: (起始行, 结束行)} 的行号区间（含键行，不含结束行）。"""
    starts = []
    for i, ln in enumerate(lines):
        m = TOP_KEY.match(ln)
        if m:
            starts.append((m.group(1), i))
    out = {}
    for idx, (k, i) in enumerate(starts):
        end = starts[idx + 1][1] if idx + 1 < len(starts) else len(lines)
        out[k] = (i, end)
    return out


def indent_block(block_lines, extra):
    pad = " " * extra
    return [pad + ln if ln.strip() else ln for ln in block_lines]


def first_step_url(steps):
    for st in steps or []:
        u = str(st.get("url") or "").strip()
        if u:
            return u
    return ""


def host_of(rule):
    hosts = rule.get("allowedHosts") or []
    if hosts:
        return str(hosts[0]).strip().strip("/")
    m = re.match(r"https?://([^/]+)", first_step_url(rule.get("steps")) or "")
    return m.group(1) if m else ""


def build_tasks_text(steps_block, check_block, host, ua_present):
    """steps_block / check_block 是原始行（含键行），会整体右移。"""
    ua = '    user-agent: "{{UA}}"\n' if ua_present else ""
    head = ["tasks:", "  - key: checkin", "    name: 每日签到", "    type: checkin",
            "    description: 打开任务页完成每日签到"]
    body = indent_block(steps_block, 4)
    chk = indent_block(check_block, 4)
    login = [
        "  - key: login", "    name: 模拟登录", "    type: login",
        "    description: 先访问首页、停顿后再确认 Cookie 仍有效；失效会立刻提示你重填",
        "    steps:",
        "      - name: 检查登录态",
        "        method: GET",
        f'        url: "https://{host}/index.php"',
        "        headers:",
        '          cookie: "{{cookie}}"',
    ]
    if ua:
        login.append(ua.rstrip("\n"))
    login += [
        "    check:",
        # 判未登录一定要用「登录页独有的东西」：takelogin.php 是 NexusPHP 登录表单的 action，
        # 个人页不会有；而泛泛的「登录」「请登录」在正常页面里也到处是，会反过来吞掉成功态。
        "      notLogin: [takelogin.php, 登录 / 注册, 你需要启用cookies, 请登录, 登录后方可]",
        "      success: [logout.php, 退出登录, 个人中心, 我的账户, 我的资料]",
    ]
    keep = [
        "  - key: keepalive", "    name: 保活", "    type: keepalive",
        "    description: 只定时访问首页留活跃记录，不判定登录态；适合不想动账号的场景",
        "    steps:",
        "      - name: 访问首页",
        "        method: GET",
        f'        url: "https://{host}/index.php"',
        "        headers:",
        '          cookie: "{{cookie}}"',
    ]
    if ua:
        keep.append(ua.rstrip("\n"))
    keep += ["    check: {}"]
    return head + body + chk + login + keep, body, chk


def convert(path):
    raw = open(path, "rb").read()
    crlf = b"\r\n" in raw
    text = raw.decode("utf-8").replace("\r\n", "\n")
    lines = text.split("\n")
    rule = yaml.safe_load(text)
    if not isinstance(rule, dict):
        return "skip: 不是映射"
    if rule.get("tasks"):
        return "skip: 已有 tasks"
    if not rule.get("steps"):
        return "skip: 没有站点级 steps"
    if str(rule.get("category") or "") not in TARGET_CATS and str(rule.get("id") or "") not in EXTRA_IDS:
        return "skip: 分类不匹配"

    blocks = split_blocks(lines)
    if "steps" not in blocks or "check" not in blocks:
        return "skip: 结构不认识"

    s0, s1 = blocks["steps"]
    c0, c1 = blocks["check"]
    if c0 < s1:
        return "skip: steps 与 check 位置异常"

    host = host_of(rule)
    if not host:
        return "skip: 推不出域名"
    ua_present = any(f.get("key") == "UA" for f in (rule.get("fields") or []))

    steps_block = lines[s0:s1]
    check_block = lines[c0:c1]
    tasks_text, body, chk = build_tasks_text(steps_block, check_block, host, ua_present)

    # 原文件的：steps 之前 + 新 tasks + check 之后
    new_lines = lines[:s0] + tasks_text + lines[c1:]
    # defaultTask 插在 tasks 之前（跟 version 之类放一起）
    new_text = "\n".join(new_lines)
    new_text = new_text.replace("\ntasks:\n", "\ndefaultTask: checkin\ntasks:\n", 1)

    # ---- 校验 1：能解析
    try:
        new_rule = yaml.safe_load(new_text)
    except Exception as e:
        return f"FAIL: 改完不能解析 {e}"

    # ---- 校验 2/3：checkin 的 steps/check 与原值深度相等
    tasks = new_rule.get("tasks") or []
    by_key = {t.get("key"): t for t in tasks}
    if set(by_key) != {"checkin", "login", "keepalive"}:
        return f"FAIL: 任务集合不对 {sorted(by_key)}"
    if by_key["checkin"].get("steps") != rule.get("steps"):
        return "FAIL: checkin.steps 与原 steps 不相等"
    if (by_key["checkin"].get("check") or {}) != (rule.get("check") or {}):
        return "FAIL: checkin.check 与原 check 不相等"

    # ---- 校验 4：其它顶层键不变
    skip = {"steps", "check", "tasks", "defaultTask"}
    old_top = {k: v for k, v in rule.items() if k not in skip}
    new_top = {k: v for k, v in new_rule.items() if k not in skip}
    if old_top != new_top:
        diff = [k for k in set(old_top) | set(new_top) if old_top.get(k) != new_top.get(k)]
        return f"FAIL: 其它顶层键被改动了 {diff}"

    if crlf:
        new_text = new_text.replace("\n", "\r\n")
    open(path, "wb").write(new_text.encode("utf-8"))
    return f"ok: {host} 字段数={len(rule.get('fields') or [])}"


def main():
    files = sorted(glob.glob(os.path.join(ROOT, "rules", "*.yaml")) +
                   glob.glob(os.path.join(ROOT, "rules-extra", "*.yaml")))
    done, skipped, failed = [], [], []
    for p in files:
        r = convert(p)
        name = os.path.basename(p)
        if r.startswith("ok"):
            done.append((name, r))
        elif r.startswith("skip"):
            skipped.append((name, r))
        else:
            failed.append((name, r))
    print(f"转换成功 {len(done)}")
    for n, r in done:
        print("  ✓", n, r)
    print(f"跳过 {len(skipped)}（分类不是 pt/community/forum 或已有 tasks）")
    if failed:
        print(f"失败 {len(failed)}")
        for n, r in failed:
            print("  ✗", n, r)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
