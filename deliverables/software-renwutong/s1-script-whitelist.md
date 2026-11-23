# S1 脚本白名单与 hash 校验（规格，不含实现）

> 目的：把"不允许任意代码执行"从**约定**变成**机制**。方案 `sidecar-plan.md` §2.4 只写了形状（白名单 + 版本 + sha256），这里给出可实现细节。
> 与本文件配套：`s1-cli-contract.md`（CLI 的入参/出参/退出码）。

---

## 0. 一句话

**脚本 = 仓库里的白名单文件 + 版本 + sha256；接口里没有 `code` 字段；运行在独立用户下（非 root），沙箱加固留到 S2 用 bwrap。**
> ⚠️ Node 的权限模型（`--permission`）**与 Playwright 不兼容**，实测不可用 —— 见 §5。因此"防任意代码"到目前为止靠的是**白名单 + hash + 静态检查 + 代码审查**，不是运行时沙箱。这是一个**已知缺口**，不掩饰。

---

## 1. 目录结构与清单

```
sidecar/
  run-task.mjs                 # CLI 入口（见 s1-cli-contract.md）
  scripts/
    manifest.json              # 唯一清单，只读
    52pojie/login@1.0.0.mjs
    common/util.mjs            # 共享模块（也必须登记 hash）
```

### 1.1 `manifest.json`

```json
{
  "schema": 1,
  "generatedAt": "2026-11-23T10:00:00Z",
  "generator": "renwutong-rulesync/1",
  "scripts": [
    {
      "id": "52pojie/login",
      "version": "1.0.0",
      "entry": "52pojie/login@1.0.0.mjs",
      "sha256": "3f2a…（64 hex）",
      "allowedHosts": ["www.52pojie.cn"],
      "timeoutMs": 45000,
      "params": [
        { "key": "cookie", "required": true, "secret": true }
      ]
    }
  ],
  "shared": [
    { "entry": "common/util.mjs", "sha256": "9c11…（64 hex）" }
  ]
}
```

| 字段 | 约束 |
|---|---|
| `id` | `^[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*$`（`<site>/<action>`），**不含版本** |
| `version` | 语义化版本；一个 `id` 可有多版本共存（老任务跑老版本，不被迫升级） |
| `entry` | 相对 `scripts/` 的路径，**禁止 `..`、禁止绝对路径**（防目录穿越） |
| `sha256` | 对 `entry` 文件**原始字节**求值；小写 hex |
| `allowedHosts` | 见 §4；请求体只能收窄 |
| `params[].secret` | 为 `true` 的键在日志/异常里必须脱敏（与 CLI 契约 §6 同一正则） |

> **清单本身也要能校验**：主程序（S2）记录 `manifest.json` 的 sha256，`/health` 上报它，两边比对。清单是唯一可写入口，它被篡改等于白名单被绕过。

---

## 2. 校验时机：**每次 run 前只校验这一个**

采纳 "每次 `/run` 前校验单个"（而不是进程启动时全量）：

- S1 阶段脚本会频繁改，全量校验会让每次改脚本都要重启进程/重算整棵树；
- 全量校验推迟到 `--verify` 子命令与发版流程（见 §6）。

**校验范围**：该脚本的 `entry` + `shared[]` 里登记的全部文件（共享模块的 hash 也要对，否则改一个 util 就能替换所有脚本的行为）。

**校验顺序（固定，任一步失败即停）**：

1. `script.id` + `script.version` 在清单里命中 → 否则 `script_not_whitelisted`（exit 2）；
2. `entry` 路径合法性（§1 的路径规则）→ 否则 `script_not_whitelisted`；
3. 文件存在且可读 → 否则 `script_not_whitelisted`；
4. `entry` 与所有 `shared` 的 sha256 与清单一致 → 否则 `script_hash_mismatch`（exit 2）；
5. 请求体 `allowedHosts ⊆ 清单 allowedHosts`（只能收窄）→ 否则 `task_invalid`（exit 2）；
6. **以上全部通过后才 `launch()` 浏览器**。

> 第 6 步是关键：**校验失败绝不能"先开浏览器再说"** —— 那会让"改坏 hash"产生一次真实的浏览器会话，验收时无法区分"是被拦了"还是"跑了但失败"。

---

## 3. hash 不匹配：拒绝执行，零妥协

- `exit=2`、`reason="script_hash_mismatch"`；
- `message` 里给出**期望 vs 实际**两个 hash 的前 12 位（不要打全串，便于对比又不制造噪声）；
- **明确不做"警告后继续执行"**：那等于把白名单降级成提示，一次误改就能让任意代码通过。

---

## 4. `allowedHosts` 判定规则

实现方式：`page.route('**', …)` 拦**一切**请求（主文档 + 子资源 + XHR + 重定向目标），非白名单直接 `route.abort()`。

| # | 规则 | 说明 |
|---|---|---|
| 1 | **精确匹配** | 清单写 `www.52pojie.cn` 时只放行它；`52pojie.cn` 与 `bbs.52pojie.cn` 都不放行 |
| 2 | **子域需显式** | 要放行任意子域必须写 `*.52pojie.cn`；`*` **只能出现在最左**，且必须至少两级（禁止 `*`、`*.cn`、`www.*.cn`） |
| 3 | **重定向算违规** | Playwright 对重定向目标会再次触发 `route`，因此天然覆盖；一旦命中立即 `abort`，产出 `error{reason:"host_not_allowed", url:"<被拦 URL>"}`，**不做任何绕过重试** |
| 4 | **scheme 只允许 http/https** | `file:` / `data:` 由"独立运行用户 + S2 的 bwrap"兜底（见 §5） |
| 5 | **主文档与子资源同一规则** | 避免"页面能开、XHR 偷偷外发" |
| 6 | **端口不参与比较** | 只比主机名；但 `url` 原样带端口记录，便于排查 |

**被拦时的行为**：`abort()` 后脚本会收到请求失败。**不要让脚本自己判断"是不是被拦了"** —— 脚本没有拦截记录，判断必然靠猜。由**引擎**按三档覆盖（详见 `s1-cli-contract.md` §4.1）：① 主文档被拦 → `host_not_allowed`；② 失败动作的 URL 命中被拦记录 → 同上；③ 其它失败但确有被拦 → **保持原 reason**，只追加被拦主机信息。

**为什么不像原来那样要求脚本 `try/catch` 转译**：脚本无法区分"被白名单拦"与"网络真连不上"，两者在 Playwright 抛出的错误里长得一样；让脚本猜会把"站点挂了"误报成"规则配错了域"。

---

## 5. 沙箱边界：**Node 的权限模型不可用**，改用独立用户 + bwrap

### 5.1 实测结论：`--permission` 与 Playwright 不兼容，撤掉

在 NAS 真机上按四步逼近，四步都过不去：

```
① node --permission                          → ERR_ACCESS_DENIED: /proc/sys/fs/binfmt_misc/WSLInterop
② + --allow-child-process                    → 同上
③ + --allow-fs-read=/proc/sys/fs/binfmt_misc/* → ERR_ACCESS_DENIED: /run/WSL
④ + --allow-fs-read=/run/WSL                 → 过了，然后：
   Node 警告：The flag --allow-child-process must be used with extreme caution.
              It could invalidate the permission model.
   Playwright 报：browserType.launch: Access to this API has been restricted.
```

**为什么这是死路，不是"没配对"**：

1. Playwright **必须 spawn 子进程**（chromium 就是子进程），所以 `--allow-child-process` 是硬需求；
2. 而 Node 自己的警告写着：**这个 flag 会让 permission model 失效**；
3. 也就是说，一旦为 Playwright 让路，`--permission` 只剩下 fs 白名单，而 fs 白名单还要继续为 `/proc`、`/run/WSL`、`/dev/shm` 开洞 —— **每开一个洞，沙箱就少一层，开到最后一个都不挡**。

### 5.2 所以沙箱边界放在哪

| 层 | 今天（S1） | 说明 |
|---|---|---|
| **白名单 + sha256** | ✅ 有 | 决定"能跑哪些文件"，是**主防线** |
| **独立运行用户**（`renwutong`，非 root） | ✅ 有（既有事实） | 决定了脚本能做到的破坏上限：改不了系统文件、起不了特权操作 |
| **静态检查（ESLint）** | ✅ 有，且**现在是唯一**能防动态加载的手段 | 见 §5.3，**重要性上升** |
| **bwrap**（`/usr/bin/bwrap` 已装） | ⬜ 可选，S2 再做 | `bwrap --ro-bind / / --dev /dev --tmpfs /tmp --die-with-parent`：脚本目录只读挂入、tmp 隔离。它拦的是"读写系统文件"，**而不是"要不要能起浏览器"** —— 这才是有意义的边界 |

> 所以：**S1 不做运行时沙箱**。别在 S1 里再试 `--permission`，也不要为了"看起来安全"引入会失效的开关。

### 5.3 已知缺口（诚实写法，请勿在下游文档里说成"有沙箱"）

**hash 只能覆盖清单登记的文件，覆盖不了运行时的动态 `import()`。**

- 今天的防线：ESLint 规则 `no-eval`、`no-new-func`、`no-restricted-syntax`（禁 `ImportExpression`）**必须全绿才能进清单** + 人工代码审查 + 独立用户；
- **没有运行时拦截**。也就是说：一个通过审查、但故意在运行时拼 `import()` 的脚本，技术上能加载清单外的文件；
- 这条缺口在 S2 用 bwrap 之后会被**收窄**（即使加载到文件，也读不到主机敏感路径），但不会消失（仍可加载 tmp 内的东西）。

**换句话说：这个功能的信任模型是"规则库只有我们能写"。如果哪天规则库开放给第三方，必须重新设计（签名 + bwrap + 独立用户 + 网络白名单四件一起），而不是在这上面打补丁。**

## 6. `--verify`：让"改脚本忘更 hash"1 秒暴露

```bash
node run-task.mjs --verify            # 全量：清单 schema + 每个 entry/shared 的 hash
node run-task.mjs --verify --id 52pojie/login --version 1.0.0   # 单条
```

输出（纯文本、exit code 表达结果）：

```
OK    52pojie/login@1.0.0
FAIL  example/x@0.0.1  hash mismatch  expect=3f2a1b… actual=9c11de…
```
exit 0 全部通过 / exit 2 有失败。

**发版流程必须跑它**：`verify → 打包 → 下发`，避免把"hash 没更新"的包推到用户机器上。

---

## 7. 清单由谁生成

- **只由规则库打包流程生成**（`publish_rules.py` 一类脚本），sidecar **只读不写**；
- 生成时必须做：路径合法性校验、`allowedHosts` 语法校验、`params` 与脚本声明的参数一致、ESLint 全绿；
- 主程序（S2）在规则同步时记录 `manifest.json` 的 sha256 并与 sidecar `/health` 上报值比对，不一致 → 判 `script_hash_mismatch` 并把 sidecar 标记为不可用（**不自动覆盖**，交给人处理）。

---

## 8. S1 的五条硬验收

1. **篡改一个字节** → `--verify` 与 `/run` 都报 `script_hash_mismatch`，exit 2，**且没有启动浏览器**（用 `pgrep chromium` 前后对比）；
2. **清单里删掉某脚本** → `/run` 报 `script_not_whitelisted`，exit 2；
3. **`entry` 写 `../../etc/passwd`** → 被路径规则拒绝，报 `script_not_whitelisted`；
4. **`allowedHosts` 少写一个必要域** → `host_not_allowed`，`url` 精确指出被拦的那条；改回后立刻恢复；
5. **脚本里写 `import('node:child_process')`** → **ESLint 必须报错、进不了清单**（`--verify` 之前就被拦）。注意：这是**静态拦截**，运行时不会再拦一次 —— 见 §5.3 的已知缺口，验收时不要期待运行时抛错。

---

## 9. 明确不做（S1 期间）

- 不做**签名**（GPG/Ed25519）：S1 的信任边界是"规则库目录只有我们能写"，签名是 S3 之后若要做"第三方规则市场"才需要；
- 不做脚本热重载（改脚本=换版本+更新清单，**强制显式**，避免"文件变了但清单没变"的中间态）；
- 不做脚本权限的分级（谁能跑哪个脚本）—— 单用户产品，设置页开关就是那唯一一道闸。
