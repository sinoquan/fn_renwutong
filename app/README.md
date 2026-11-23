# 任务通

把散落在各个网站的日常任务收进一处，按计划自动执行。

PT 保号、论坛打卡、云盘签到、游戏领奖、AI 平台额度，本质都是「带账号去访问一次、点一个按钮、领一份东西」。
任务通把这些统一成**任务**，一次配置，每天自动跑。

- **本地运行**：跑在你自己 NAS 上，账号凭据加密保存，不经过任何服务器
- **规则在线更新**：站点怎么改版由作者维护，你只管更新规则，不用等程序发版
- **失败能看懂**：不报一串英文异常，而是告诉你「Cookie 过期了，去重新复制一次」

## 版本约定

只递增第三位，**第三位只增不减、永不跨 2.1**：`2.0.1 → 2.0.2 → … → 2.0.100 → 2.0.101 → …`。
第二位与第一位在本产品生命周期内固定为 `2.0`。版本号只表示「发布次序」，不承诺语义化版本。

## 发布记录

| 版本 | 日期 | 变更 |
|---|---|---|
| 2.0.21 | 2026-11-21 | 包标识 `aiqiandao` → `renwutong`，安装时自动迁移旧数据；首页按飞牛原生风格重做（灰壳 + 白区，分区卡片）；待处理可直接点开异常列表 |
| 2.0.2 | 2025-06-15 | 一个站点多条任务（7 类）、任务行内展开三页签、结果字段抽取与展示、规则格式 v2；老任务自动改绑到新默认任务；首装下载失败项内联重试一次 |
| 2.0.1 | 2025-06-01 | 版本号收口、菜单分组、规则每日一次确认式更新、去掉风险与失效提示 |
| 2.0.0 | 2025-05-20 | 更名为任务通，产品从「签到」扩展为「任务」；规则在线更新上线 |

## 快速开始

```bash
cd app
go run ./cmd --port 35432 --dist ./web/dist
```

打开 `http://127.0.0.1:35432`。

- 端口默认 **35432**
- 服务监听 `0.0.0.0`，所以 fnOS 桌面窗口和局域网都能访问
- 前端开发：`cd app/web && npm run dev`（已代理到 35432）

打包成 fnOS 应用：

```bash
python3 scripts/deploy_nas.py     # 构建 + 部署到测试 NAS + 自检
```

## 核心概念

| 概念 | 含义 |
|---|---|
| **任务中心** | 所有可执行的站点任务列表，标了每个站能不能真正执行 |
| **我的任务** | 你已添加的账号任务，一个站点可以加多个账号 |
| **规则** | 描述「这个站要发什么请求才能完成」的 YAML，由作者维护 |
| **能力** | `任务接口`（真的调用站点任务）/ `仅保活`（只访问首页维持活跃） |
| **验证状态** | `已验证`（用真实账号跑通过）/ `待验证` / `需处理` |

## 任务规则在线更新

规则不跟程序绑定。作者在自己的仓库里维护 `manifest.json` + 规则文件，
用户端按版本比对，只下载有变化的文件，校验 sha256 后写入数据目录，**立即生效**。

**发布端**（你自己维护）：

```bash
python3 scripts/publish_rules.py --push   # 生成 build/rules-repo/ 并推送到 GitHub
```

输出目录里会一并生成 `.gitattributes`（`* text=auto eol=lf`、`rules/*.yaml text eol=lf`），
保证远端规则文件永远是 LF——CRLF 会让 Go 端的 yaml 解析失败，用户那边会看到「全部规则都是新增」。

**用户端**：

1. 不需要填任何仓库地址：地址已内嵌（`https://github.com/sinoquan/fn_renwutong`），设置页只做只读展示
2. 后端启动后比对一次，此后每 20 分钟检查一次日界守卫、每自然日实际拉取一次；打开页面也会兜底问一次，但当天只拉一次
3. 查到差异**只记「待应用」，不自动落库**；用户点「立即更新」才写入，点「暂不更新」当天不再问、差异保留到下次
4. 任务中心右上角「任务/规则更新」可随时手动检查（不受一天一次限制）

规则库结构：

```
manifest.json          # 版本 + 每条规则的 id / version / file / sha256
rules/pthome.yaml
rules/hdhome.yaml
...
```

下载的规则写在 `data/rules/`，**升级程序包不会覆盖**，加载优先级也高于包内自带的 `rules/`。

## 导入账号（从 PT-Depiler 备份）

```bash
./renwutong import --backup "C:/path/to/PTD_backup_xxx.zip"
```

1. 解析站点清单、Cookie、账号 ID
2. 站点定义写入 `data/sites.json` —— **只含 id / 名称 / 地址 / 认证类型，不含任何凭据，也不含账号标识**
3. 凭据用本机主密钥加密后写入数据库
4. 每个站点建一个任务，默认每天 08:00–22:00 之间随机执行一次

> 主密钥在 `data/keyring`（0600）。**删除它 = 所有已保存凭据不可解**，需要重新导入。

## 站点实现类型

| kind | 说明 | 适用 |
|---|---|---|
| `nexus` | 带 Cookie 访问首页，判定登录态并抓魔力值 | NexusPHP 系站点（绝大多数 PT 站） |
| `api` | 用 API 令牌请求接口 | M-Team 等只给 token 的站 |
| `rule` | YAML 规则包，支持在线更新 | 论坛、云盘、游戏、社区等 |
| `go` | Go 代码实现 | 签名 / 验证码 / 多步登录等规则表达不了的 |

## 规则包格式

```yaml
id: my-site
name: 我的站点
category: forum          # pt | forum | media | cloud | game | ai | tool | other
icon: community
summary: 论坛每日打卡
description: |
  任务地址：https://example.com/sign.php
  作用：调用站点自己的任务接口完成每日打卡。
risk: high
version: 1.0.0
updatedAt: 2026-11-20
allowedHosts: [example.com]
fields:
  - key: cookie
    label: Cookie
    type: password
    required: true
    help: 登录后按 F12 → Network → 复制 Request Headers 里的 Cookie 整串
steps:
  - name: 执行
    method: GET
    url: "https://example.com/sign.php"
    headers:
      Referer: "https://example.com/"
check:
  notLogin: [请登录, 登录后方可]
  already: [已签到, 今日已签到]
  success: [签到成功, 获得积分]
```

`check` 里的词是**匹配站点响应正文**的关键词，不要翻译成别的说法，否则判定不会命中。

### 规则格式 v2：一个站点多条任务

站点级 `steps`/`check` 保留原样（老规则一条都不用改）。想挂多条任务时，改写成 `tasks[]`：
**有 `tasks[]` 时站点级 `steps`/`check` 会被忽略**，凭据仍然站点级共用。

```yaml
defaultTask: checkin          # 老任务、站点卡片、验证页落在哪一条；不填则优先 type=checkin，没有才取 tasks[0]
tasks:
  - key: checkin              # 只允许小写字母/数字/下划线，1~32 位
    name: 每日签到
    type: checkin             # checkin | login | reward | game | coupon | keepalive | custom
    description: 打开 attendance.php 完成每日签到
    steps: [ ... ]            # 与站点级 steps 同结构
    check: { ... }            # 与站点级 check 同结构
    result:                   # 抽哪些字段，抽不到就不写这个键
      - key: streak
        label: 连续签到
        type: number          # number | money | percent | date | duration | text
        unit: 天
        from: body            # body | header | json | url
        step: 0               # 取第几步的响应，默认 0
        pattern: '连续签到\s*[:：]?\s*(\d+)\s*天'
        primary: true         # 主数值，详情页大号置顶；多条只保留第一条
        showTrend: true
```

抽取四路：

| `from` | 必填 | 说明 |
|---|---|---|
| `body` | `pattern` | 先匹配原始正文，不中再匹配去标签后的纯文本（数字被标签/`&nbsp;`夹断也能抽到） |
| `header` | `name`（`pattern` 可选） | 响应头；没有 `pattern` 就取整值 |
| `json` | `path` | 点路径，如 `data.list.0.amount`，纯数字段当数组下标 |
| `url` | `pattern` | 跟随重定向之后的最终 URL |

`pattern` **必须且只能有 1 个捕获组**，否则这条 result 会被跳过（任务照常执行，加载日志有 warning）。

降级规则（坏的那条只跳过自己，不影响整个站点）：

| 情况 | 处理 |
|---|---|
| `key` 不合法或重复 | 跳过该条 |
| `type` 不在 7 类枚举内 | 降级 `custom`，不跳过 |
| `steps` 为空 / `check` 三个列表全空 | 跳过该条 task |
| `step` 越界 | 回退到最后一步 + warning |
| 规则里删掉了某个已被使用的 task key | 该任务显示「规则已下架」，不计失败，可删除或等规则更新 |

### type 与结果字段的对齐建议

字段区不写死版式，一律按 `result[]` 声明顺序 + `primary` 置顶渲染。下表只是**写规则时的参考组合**，
新增字段不需要改程序：

| type | 建议字段 |
|---|---|
| `checkin` | `streak`(number,天,primary,showTrend) / `today_bonus`(number) / `total_days`(number) / `rank`(number) / `points`(number) |
| `login` | `nickname`(text) / `uid`(text) / `session_expire`(date) |
| `reward` | `claimed`(number,primary) / `total`(number,showTrend) / `level`(text) |
| `game` | `result`(text,primary) / `gain`(number,showTrend) / `left_times`(number) |
| `coupon` | `coupon_count`(number,张,primary) / `max_amount`(money,元) / `expire`(date) |
| `keepalive` | （留空） |
| `custom` | 由作者自由声明 |

> `coupon` 只承诺「Web 端能在 DevTools 里完整复现的领券接口」。依赖 App 内签名、
> 设备指纹或滑块验证的领券场景，纯 HTTP + Cookie 拿不到有效券，不在支持范围内。

### 三个示例规则

`app/rules-sample/` 下有 `hdhome.yaml`（PT 双任务）、`two-phase-demo.yaml`（多步 + 四路抽取）、
`coupon-demo.yaml`（JSON 抽取）。**它们不会被正常启动加载**，站点库仍是 341 个；
要用它们试多任务，带开发开关启动即可：

```bash
go run ./cmd --rules-sample-dir ./rules-sample --data ./data-tmp --port 35498
```

要验证「首装弱网掉规则」「规则更新」这类涉及远端仓库的路径，用 `--rules-base` 把规则库
地址临时指向本地目录或本地 HTTP 服务（**仅开发测试用，生产不传**；不传时行为与以前逐字一致）：

```bash
# 目录形式：manifest.json + rules/*.yaml
go run ./cmd --rules-base /path/to/mock-repo --data ./data-tmp
# 或 HTTP 形式
go run ./cmd --rules-base http://127.0.0.1:35555 --data ./data-tmp
```

带这个开关启动会打一条 `WARN 规则库地址已被命令行覆盖`，方便确认没在生产里误开。

## 数据目录

| 文件 | 作用 | 能不能删 |
|---|---|---|
| `renwutong.db` | 任务、凭据密文、执行记录 | 不能 |
| `keyring` | 本机主密钥 | **绝对不能**，删了凭据全废 |
| `sites.json` | 导入的站点定义（无凭据） | 不能 |
| `rules/` | 在线更新的规则 | 可删，下次更新会重新拉 |
| `site-meta.json` | 站点画像（分类/简介/图标名） | 可删 |
| `site-verify.json` | 每个站点的验证状态 | 可删，会重新生成 |
| `donate/` | 关于页的收款码 | 可删 |

升级时旧数据库 `ai-qiandao.db` 会自动改名为 `renwutong.db`，账号和历史不丢。

### 包名（2.0.21 起）

fnOS 包标识从 `aiqiandao` 改为 `renwutong`，所以安装目录与数据目录都跟着变：

| | 旧（≤2.0.20） | 新（≥2.0.21） |
|---|---|---|
| 应用目录 | `/var/apps/aiqiandao` | `/var/apps/renwutong` |
| 数据目录 | `/vol1/@appdata/aiqiandao` | `/vol1/@appdata/renwutong` |
| 运行用户 | `aiqiandao` | `renwutong` |

**这不是普通升级**：`appname` 是应用的注册键，自更新包（只换二进制 + 前端）做不到改名，
必须在应用中心**重新安装一次新包**。安装回调 `cmd/install_callback` 会检测旧数据目录，
在目标目录还没有 `keyring` 时把老数据整份复制过来，**源目录保留不删**，出问题可原样回滚。
装完确认一切正常后，再在应用中心卸掉旧的「任务通」（旧包名）。

## 常用脚本

| 脚本 | 用途 |
|---|---|
| `scripts/deploy_nas.py` | 构建前端 + 交叉编译 + 部署到测试 NAS + 自检 |
| `scripts/publish_rules.py` | 生成可推送到 GitHub 的规则库 |
| `scripts/deploy_all.sh` | NAS 上的部署脚本（由 deploy_nas.py 调用） |

## 已知限制

- **人机验证过不去**：滑块、点选、Cloudflare 五秒盾这类需要 JS 环境，纯请求无法通过。这类站点会被标成「需处理」并说明原因，不会让你反复改 Cookie。
- **前后端分离站点**需要单独适配数据接口，目前 Rousi Pro、朱雀仍未接入。
- **通知**（Webhook / 系统通知）已留接口，暂未启用。

## 排查提示：`updatedAt` 每次启动都会变

`/api/sites` 里的 `updatedAt` 有**两个来源**：

- 规则站点（`rules/`、`rules-extra/`、数据目录 `rules/`，310 个）：取 YAML 里的 `updatedAt`，稳定。
- 导入的保号站点（`data/sites.json`，31 个）：`internal/sites/sitefile.go` 里直接写
  `UpdatedAt: time.Now()`，**每次启动都不一样**。

所以启动后看到 31 个站点的 `updatedAt` 变了，这是正常行为，不是回归。做版本间 A/B 对比时
把它排除，或者只比对「哪些站点的 `updatedAt` 是动态的」这个站点集合本身（两次启动应完全一致）。
除它以外，其余字段应当零差异。

