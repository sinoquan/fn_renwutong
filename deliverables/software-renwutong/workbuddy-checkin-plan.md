# WorkBuddy 保号接入任务通 —— 实现方案（第一期：签到 + token 保活）

## 一、背景与目标

用户 NAS 上已部署 wb2api（workbuddy2api-panel），10 个 WorkBuddy 账号在自动签到保号。
目标：把 WorkBuddy 账号的「签到 + token 保活」能力**并入任务通**，在任务大厅统一管理。

第一期范围（已确认）：**签到 + token 保活**。连登管家（兑换档位 + 抽奖）、活跃上报、
猫猫旅行留到第二期。

## 二、关键技术事实（已从 wb2api 源码 + NAS 实测确认）

### 2.1 上游 API（CN realm，域名 www.codebuddy.cn / www.workbuddy.cn）

| 动作 | 方法 | 路径 | 域名 |
|---|---|---|---|
| 签到 | POST | `/v2/billing/meter/daily-checkin` | billingBase = `https://www.codebuddy.cn` |
| token 刷新 | POST | `/v2/plugin/auth/token/refresh` | chatBase = `https://copilot.tencent.com` |

### 2.2 认证头（BillingHeaders / RefreshHeaders）

签到请求头：
- `Authorization: Bearer <AccessToken>`
- `Accept: application/json`、`Content-Type: application/json`
- `X-User-Id: <uid>`
- `X-Device-Token: <device_token>`（可选，风控头）
- `X-Domain: www.workbuddy.cn`
- `Accept-Language: zh-CN`（cn realm）

refresh 请求头（额外）：
- `X-Refresh-Token: <refreshToken>`
- `X-Auth-Refresh-Source: plugin`

### 2.3 凭证文件结构（/vol1/@appdata/wb2api/auths/workbuddy-<uid>.json）

```json
{
  "account": { "enterpriseId": "", "nickname": "依修", "uid": "e14b871e-..." },
  "auth": {
    "accessToken": "...", "refreshToken": "...",
    "domain": "www.workbuddy.cn", "realm": "cn", "expiresAt": 1796235975
  }
}
```

### 2.4 签到判定

- HTTP 200 + code==0 → 签到成功
- code!=0 且含「已签到 / already / checkin」→ 幂等成功（already）
- 其余 code!=0 → 失败

## 三、接入架构（已确认：内置专用站点）

复用任务通已有的「Go 内核站点」模式（`demoCommunity` 先例），实现 `Site` 接口：
`Info()` / `Fields()` / `Run()`，并可选实现 `TaskRunner` / `TaskProvider` 支持多任务。

### 3.1 站点标识

- Site ID：`workbuddy`，Name：「WorkBuddy 保号」
- Category：community（或新增专属分类）

### 3.2 账号来源：复用 wb2api auths 目录

- 后端读 `/vol1/@appdata/wb2api/auths/workbuddy-*.json`
- 每个文件 = 一个账号（uid + nickname + accessToken + refreshToken）
- 路径可配置（默认 `/vol1/@appdata/wb2api/auths`）

### 3.3 任务定义（第一期：只做「签到」，不做「保活」）

**第一期任务通只做「签到」，token 保活完全留给 wb2api。** 理由（架构师复核结论）：

- 「保活」本质是**写**（refresh 后写回 auths 文件）。任务通与 wb2api 两个进程同时写，
  会触发 refreshToken 竞态：refreshToken 一次性轮换，两个进程拿同一个旧 RT 去刷，
  第二个会 401，还会把第一个刚刷出的新 RT 覆盖掉。**原子写（temp+rename）救不了竞态**，
  它只保证文件不写坏，不保证两个进程不打架。
- wb2api 已有 `adoptNewerTokensFromDisk` 防护，且自己管理保活调度。任务通再写回 = 多一个写者，
  把单写者安全场景变成双写者竞态，收益只是「把保活挪进任务通」的管理便利。
- 一句话边界：**一个账号的 token 保活只能有一个主人（第一期是 wb2api）。任务通若将来接管，
  必须 wb2api 停止自己的 refresh（单写者才能根治竞态）。**

**任务定义（只有一个）**：

1. **签到**（taskKey=checkin）：读 auths 拿 accessToken → 若已过期，**临时** refresh 一下拿新
   accessToken 发签到请求（**不落盘**，用完即弃）→ 调 daily-checkin → 判定 already/success

## 四、实现步骤

### 步骤 1：后端 Go 内核站点 `internal/sites/workbuddy.go`

- `workbuddySite` 结构：实现 Site + TaskRunner + TaskProvider
- `parseAuths(dir)` 读目录解析账号（**现读现用，不落盘、不写回**）
- `checkin(auth)`：若 accessToken 过期则临时 refresh（拿新 AT 不落盘）→ POST daily-checkin → 判定
- `Run` / `RunTask` 分派

### 步骤 2：注册进站点注册表

- 在站点注册处（cmd/main.go 或 sites 注册表）加 workbuddy 站点
- 注入 auths 目录路径（命令行 flag 或配置）

### 步骤 3：前端任务大厅

- 任务大厅显示「WorkBuddy 保号」站点 + 10 个账号
- 每账号可手动执行「签到」

### 步骤 4：调度（第一期不做）

- **第一期不自动调度**。理由不是「避免重复签」（签到幂等），是「避免与 wb2api 的 refresh
  在时间上相撞」。只提供手动触发。
- 将来若要任务通自动签到，必须 wb2api 关闭自己的签到、只留保活（或反过来）——一个账号的
  签到/保活只能有一个主人。

## 五、边界与风险

1. **任务通对 wb2api 只读，绝不写回 auths**。refresh 竞争由 wb2api 单写者保证。
   任务通对 wb2api 的耦合从「双向读写」降到「单向只读」：wb2api 字段一改，任务通最多
   「读不到」（签到报 not_login），绝不会「写坏」。
2. **token 安全**：现读现用、不落 keyring、不落库、不写 runs.detail。脱敏按**字段名黑名单**
   （accessToken / refreshToken / device_token），日志/详情/异常栈一律 `***`。
   复用 sidecar 的 `secret: true` 脱敏规则（s1-script-whitelist.md §6）。
3. **企业账号**：enterpriseId 非空的账号无签到体系（上游 400 code 10001），签到任务跳过。

## 六、验收口径

1. NAS 上任务通能读到 10 个 WorkBuddy 账号（uid + nickname）
2. 手动触发「签到」→ 返回 already/success（幂等，重复触发不重复签）
3. 签到成功/失败时，auths 文件**不变**（任务通只读不写）
4. 详情/日志不泄露 accessToken/refreshToken 明文（脱敏验证）
5. 企业账号签到时跳过且不报错
