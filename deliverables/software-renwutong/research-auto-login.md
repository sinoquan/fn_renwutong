# 技术预研：PT 站点「账号密码自动登录 → 自动刷 Cookie」可行性

- 项目：任务通（renwutong）
- 版本基线：`F:/renwutong/app`（Go 内核 + 声明式规则包）
- 研究日期：2026-11-21
- 研究方法：静态代码阅读 + 上游源码取证（NexusPHP / Discuz 登录页）+ 13 个真实站点登录页匿名 GET + 本地真实运行日志（`app/data/renwutong.db`，只读）统计分析（**未提交任何凭据**，未登录任何站点）
- 结论：**不建议做「PT 站账号密码自动登录」（一年省不下一次人工操作，却新增密码托管与 IP 封禁风险）；建议改做「响应变量提取」这个通用能力。** 详见 §4.0 的量化依据与 §8 最终结论。

---

## 0. 一句话结论

> NexusPHP 的登录链路技术上完全可以程序化（无验证码的站只需 2 条请求、约 60 行内核改动），**但它不值得做**，理由是三个实测数据：① **NexusPHP 的 Cookie 默认有效到 2038 年**，用户 41 个账号在 318 次执行里 0 次自然过期 —— 自动登录一年省不下一次人工操作；② 站点普遍已上 Cloudflare 或图片验证码（实测 13 站只有 2 站干净，覆盖 ≈15% ≈ 6 个账号）；③ 登录失败按 IP **永久累加**，试错几次就封掉用户全家的出口 IP，而去换的只是一份"本来就不会过期"的 Cookie。
>
> 真正需要自动刷新的其实是 **Discuz 论坛**（Cookie 只有 30 天，70 个账号 ≈ 42 小时/年人工），但那里登录要 `formhash` + URL 里的随机 `loginhash`，**现有引擎连取变量都做不到** —— 这才是 90wd 修不好的根因。

因此建议：**不做"PT 站账号密码自动登录"；改做「响应变量提取」这个通用能力**（价值独立、零风险、顺手修掉一个让 72 条线上规则的请求参数变空的 bug，还能让 63 条 Discuz 规则和 3 个 PT 站的签到真正跑通）。

---

## 1. NexusPHP 登录流程究竟长什么样（举证）

### 1.1 上游源码取证

本次取证的基线是社区里最接近国产 PT 站底座的两个经典 NexusPHP 1.x 分支（`zjutjh/NexusPHP`、`lwenxu/jmbits`），二者 `takelogin.php` 结构一致。

**① 登录表单 → `takelogin.php`（POST）**

`login.php` 表单（源文件原文，第 48~82 行）：

```html
<form method="post" action="takelogin.php">
  <input type="text" name="username" .../>
  <input type="password" name="password" .../>
  <!-- show_image_code() 在站点开启图片验证时插入下面两行 -->
  <input type="text" name="imagestring" .../>
  <input type="hidden" name="imagehash" value="$imagehash" />
  <input type="checkbox" name="logout"      value="yes" />   <!-- 自动登出（15 分钟） -->
  <input type="checkbox" name="securelogin" value="yes" />   <!-- 限制 IP -->
  <input type="checkbox" name="ssl"         value="yes" />   <!-- 浏览器走 HTTPS -->
  <input type="checkbox" name="trackerssl"  value="yes" />   <!-- Tracker 走 HTTPS -->
  <input type="hidden"   name="returnto"    value="..." />
</form>
```

`takelogin.php` 读取的 POST 字段（原文）：

```php
if (!mkglobal("username:password")) die();
if ($iv == "yes")                                        // 站点级开关 $iv
    check_code ($_POST['imagehash'], $_POST['imagestring'],'login.php',true);
...
if ($_POST["securelogin"] == "yes") { $passh = md5($row["passhash"].$_SERVER["REMOTE_ADDR"]); }
else                                { $passh = md5($row["passhash"]); }
if ($securelogin=='yes' || $_POST["ssl"] == "yes") { $pprefix = "https://"; }
if ($_POST["logout"] == "yes") { logincookie($row["id"], $passh,1,900, ...); }   // 15 分钟
else                            { logincookie($row["id"], $passh,1,0x7fffffff, ...); }
header("Location: " . $pprefix . "$BASEURL/index.php");
```

**② formhash：这套基线的登录**不**需要**

- `grep formhash takelogin.php login.php include/functions.php` → **零命中**。
- 因此「先 GET 取 formhash → 再 POST 登录」这一步在经典 NexusPHP 登录上**是多出来的**，不属于必需环节。
- 但要注意：部分二次开发站会给业务 POST（如签到 `attendance.php`）加 formhash。现有体检报告里 `tjupt` / `zhuque` / `rousipro` 的"签到页既没有 formhash"就是这个原因 —— **formhash 是"看站点"的，不能写死在内核里**。

**③ 登录成功后 Cookie 落在哪**

`include/functions.php:2585 logincookie()`（原文）：

```php
function logincookie($id, $passhash, $updatedb = 1, $expires = 0x7fffffff, $securelogin=false, $ssl=false, $trackerssl=false)
{
    if ($expires != 0x7fffffff) $expires = time()+$expires;
    setcookie("c_secure_uid",         base64($id),  $expires, "/");
    setcookie("c_secure_pass",        $passhash,    $expires, "/");
    setcookie("c_secure_ssl",         base64($ssl ? "yeah":"nope"), $expires, "/");
    setcookie("c_secure_tracker_ssl", base64($trackerssl ? "yeah":"nope"), $expires, "/");
    setcookie("c_secure_login",       base64($securelogin ? "yeah":"nope"), $expires, "/");
```

与项目里已有的说明完全对得上（`internal/sites/nexus.go:63`：`"NexusPHP 站点通常是 c_secure_uid + c_secure_pass"`）。

**④ 登录后是否需要再访问 `index.php`**

不需要额外一步 —— `takelogin.php` 直接 `Location: .../index.php`，`302` 之后浏览器（或 Go 客户端）会自动 GET `index.php`。**Cookie 在响应当下就生效**。所以判定登录是否成功，看的就是这个被跟随的 `index.php` 响应。

**⑤ 「限制 IP」到底做了什么（关键）**

`include/functions.php:1788`：

```php
if ($_COOKIE["c_secure_login"] == base64("yeah")) {
    if ($_COOKIE["c_secure_pass"] != md5($row["passhash"].$_SERVER["REMOTE_ADDR"])) return;  // 校验失败=未登录
} else {
    if ($_COOKIE["c_secure_pass"] !== md5($row["passhash"])) return;
}
```

即：勾了「限制 IP」的 Cookie，**把出口 IP 烧进了 Cookie 值**。这是"同一份 Cookie，浏览器里好用、NAS 上用就失效"的第一号原因，**且换 IP 后自动登录也救不了（重新登录会把新 IP 再烧进去，反而把浏览器会话割裂）**。

### 1.2 真实站点实测（13 站，全部只做匿名 GET 登录页）

> 方法：匿名 GET `https://<host>/login.php`，解析 `<form>` 与 `<input name>`。**没有提交任何用户名/密码**。
> 判据：页面里出现 `imagestring`/`imagehash` ⇔ 站点开了图片验证码（`show_image_code()` 受站点级 `$iv` 控制，渲染即代表强制）；出现 `two_step_code`/`scode`/`response`+`secret` ⇔ 该站启用了两步验证（登录页是匿名的，所以这是**站点级**渲染，不是按账号）。

| 站点 | 域名 | 登录页 | 验证码 | 两步验证 | CF 盾 | 判定 |
|---|---|---|---|---|---|---|
| PTTime | `www.pttime.org` | 200，`takelogin.php` | ❌ 无 | ❌ 无 | 无 | ✅ **可全自动** |
| 海胆 | `www.haidan.cc` | 200（本次 TLS 握手超时，与体检报告一致，属本机网络问题） | ❌ 无 | ❌ 无 | 无 | ✅ **可全自动（待复测）** |
| HDHome | `hdhome.org` | 200 | ❌ 无 | ✅ `scode` | 无 | ⚠️ 视账号是否开 2FA |
| HDTime | `hdtime.org` | 200 | ❌ 无 | ✅ `two_step_code`+`secret` | 无 | ⚠️ 同上 |
| 自由农场 | `pt.0ff.cc` | 200 | ❌ 无 | ✅ `two_step_code`+`secret`+`response` | 无 | ⚠️ 同上 |
| 憨憨 | `hhanclub.net`（`hhanclub.top` 握手失败，域名待确认） | 200（标题 `HHCLUB - Powered by NexusPHP`） | ✅ `imagestring`+`imagehash` | ✅ `two_step_code` | 无 | ❌ 过不去 |
| NicePT | `nicept.net` | 200 | ✅ `imagestring`+`imagehash` | ✅ `two_step_code` | 无 | ❌ 过不去 |
| 聆音 | `pt.soulvoice.club` | 200 | ✅ `imagestring`+`imagehash` | ✅ `two_step_code` | 无 | ❌ 过不去 |
| Audiences | `audiences.me` | **403 `Just a moment...`** | — | — | ✅ | ❌ 过不去 |
| OurBits | `ourbits.club` | **403 `Just a moment...`** | — | — | ✅ | ❌ 过不去 |
| PTHome | `pthome.net` | **403 `Just a moment...`** | — | — | ✅ | ❌ 过不去 |
| HDArea | `hdarea.club` | **403 `Just a moment...`** | — | — | ✅ | ❌ 过不去 |
| ToTheGlory | `totheglory.im` | 521（CF 回源失败） | — | — | ✅ | ❌ 站点自身异常 |

**实测覆盖率**：13 站中「无验证码 + 无 2FA + 无 CF」的只有 **2 站（≈15%）**。
（`hddolby` / `kamept` 本轮 TLS 握手失败，未取到，需在用户网络环境复测。）

交叉验证：`app/build/fpk/app/seed/site-alive.json` 里 385 个站点中有 **31 个**处于 403/503/52x —— 与"PT 站大面积上 CDN 防护"的判断一致；只有 13 个站匿名访问会跳到 `login.php`（其余连登录页都进不去）。

---

### 1.3 Discuz 系（论坛 / 社区，如 90wd）：**登录必须两步，比 NexusPHP 难**

这类站是"Cookie 真的会过期"的重灾区，但登录恰恰最难自动化。

**实测（`http://www.90wd.net/member.php?mod=logging&action=login`，匿名 GET）：**

```html
<form method="post" name="login" id="loginform_LJxmd"
      action="member.php?mod=logging&amp;action=login&amp;loginsubmit=yes&amp;loginhash=LJxmd">
  <input type="hidden" name="formhash"  value="0cbdcdf4" />
  <input type="hidden" name="referer"   value="http://www.90wd.net/./" />
  <input type="hidden" name="cookietime" value="2592000" />
  <input type="text"     name="username" />
  <input type="password" name="password" />
</form>
```

三个关键点（都是现有引擎过不去的）：

1. **`loginhash=LJxmd` 在 form 的 action URL 里，且每次渲染都变** —— 必须先 GET 页面、把这个**随机串**抠出来、再拼进 POST 的 URL。这是"响应提取 → 变量 → 拼进下一步 URL"的**双重依赖**（取值 + 拼 URL），比 NexusPHP 难一档。
2. **`formhash` 是 Discuz 的全局 CSRF token**（CSRF 防护确凿存在，每次渲染变化）。90wd 现在的规则（`rules-extra/qd-90wd.yaml`）POST 签到接口时**根本没带 formhash**，这就是它修不好的直接原因 —— 全仓已有 **63 个规则文件**把 formhash 做成"让用户手工粘贴"的字段来绕。
3. **Cookie 有效期只有 30 天**：实测下发 `kkov_2132_saltkey` / `kkov_2132_lastvisit` / `kkov_2132_sid` / `kkov_2132_lastact`，`Max-Age=2592000`（30 天，由 `cookietime` 控制）；登录成功后会多一个 `kkov_2132_auth`（前缀 `kkov_2132_` 因站而异）。
   → **Discuz 站每年每账号约 12 次 Cookie 到期**，这才是真正需要"自动刷新"的场景。

补充：Discuz 登录可选开**图形验证码**（`seccodeverify` + `seccodehash`）和**安全问题**（`questionid` + `answer`）。90wd 本站当前没开（实测无 `seccode*` 字段），但开了就纯请求过不去。

### 1.4 自研站点：没有统一形态，只能一站一议

- 反例（已支持）：M-Team 走 **API Token**（`internal/sites/nexus.go:190 APISite`），根本不需要登录。
- 反例（过不去）：前后端分离站（PeerGo/React 壳），首页 HTML 没有登录态信息，`judgeNexus()` 已专门识别成 `manual`（`nexus.go:162-167`）。
- 结论：**自研站不存在"通用自动登录"这回事**，只能按 API 令牌或浏览器方案处理，不列入本方案范围。

### 1.5 三类站点横向对比（一张表回答"分站点类型可行不可行"）

| 站点类型 | 用户账号数（实测） | 登录形态 | CSRF / formhash | 验证码 | 2FA | 拿到的 Cookie 能直接喂现有执行器吗 | 结论 |
|---|---|---|---|---|---|---|---|
| **NexusPHP**（PT 站：pttime/hdhome/btschool/pthome…） | 41 | `POST takelogin.php`（username/password/ssl±imagestring±two_step_code） | **不需要**（经典版 login/takelogin 零命中 formhash） | 部分站有（imagestring+imagehash） | 部分站有 | **能**，`c_secure_uid`+`c_secure_pass` 就是现有规则里填的那串 | **技术上可行，但没有经济价值**（Cookie 到 2038 年） |
| **Discuz**（论坛：90wd 等） | 约 70 | `POST member.php?mod=logging&action=login&loginsubmit=yes&loginhash=<随机>` | **强制**：formhash + URL 里的 loginhash | 常见（seccodeverify） | 少（需插件） | 能（`{prefix}auth` + `{prefix}saltkey`） | **最需要，但引擎现在做不到，且验证码比例高** |
| **自研** | 少量 | 无统一形态；有 API Token / 前后端分离 / 图形挑战 | 各异 | 各异 | 各异 | 看站点 | **不列入范围**，有 Token 用 Token |

> 注意一个容易搞混的点：**90wd 属 Discuz，不是 NexusPHP**。两者都基于 PHP 论坛生态，但登录接口、CSRF 机制、Cookie 命名完全不同 —— 不能用一个"通用登录器"同时覆盖。

---

## 2. 现有代码能不能表达这套流程？

结论：**能表达 70%，卡在两个具体点上；而最重要的发现是「Cookie 传递这一环已经天然具备」。**

### 2.1 `StepSpec` 只有 5 个字段（`internal/sites/rule.go:63`）

```go
type StepSpec struct {
	Name    string            `yaml:"name"`
	Method  string            `yaml:"method"`
	URL     string            `yaml:"url"`
	Headers map[string]string `yaml:"headers"`
	Body    string            `yaml:"body"`
}
```

### 2.2 模板替换只支持 `{{字段}}` 与 `{{字段|default("x")}}`（`rule.go:192`）

```go
var placeholderRe = regexp.MustCompile(`\{\{\s*([^{}]+?)\s*\}\}`)

func expand(s string, p map[string]string) string {
	expr := placeholderRe.FindStringSubmatch(m)[1]
	if i := strings.Index(expr, "|default("); i >= 0 { ... }   // 只认这一个函数
	return p[strings.TrimSpace(expr)]                          // 其它一律当变量名直取
}
```

**我实测验证了这条（Go 测试，不可辩驳）：**

```
https://www.pttime.org/attendance.php?id={{uid|urlencode}}   => "https://www.pttime.org/attendance.php?id="
{{username}}&password={{password}}                           => "bob&password="
{{domain|default("2dfan.org")}}                              => "2dfan.org"
cookie: {{cookie}}                                           => "cookie: c_secure_uid=abc"
```

> ⚠️ **顺带发现一个已存在的 bug**：`|urlencode` 根本没实现，`{{uid|urlencode}}` 展开成**空串**。
> **精确统计（`{{ x|urlencode }}` 这种变换形态，已排除 `content-type: application/x-www-form-urlencoded` 的干扰）**：线上 266 条规则里 **72 条**用了它（打包版 281 条里 81 条），其中 PT 类 2 条：`rules/pttime.yaml`（`attendance.php?id={{uid|urlencode}}`）、`rules/totheglory.yaml`（`userdetails.php?id={{id|urlencode}}`）。**这 72 条的 URL 查询参数现在全是空的。**登录流程必然要用到 urlencode（密码里的 `&`、`+`、`=`、中文），所以**这个 bug 在动自动登录时一定会撞上，必须顺手修**（改动 ≈ 10 行，收益是这 72 条规则）。

### 2.2b 同类问题更大的一条：80 条规则引用了「未声明的变量」

这是做 `capture` 之前必须知道的量级 —— 我逐文件解析了每条规则 `fields:` 里声明的 key 和 `{{...}}` 里引用的变量，做差集：

```
线上规则 266 条
模板引用了「fields 里没声明」的变量的规则：80 条
其中引用 formhash / loginhash 的：41 条
```

典型样例：

| 规则 | 声明了 | 引用了但没声明（→ 展开成空串） |
|---|---|---|
| `qd-acgfun.yaml` | cookie, d, password, uid, username | `formhash` |
| `qd-anime.yaml` | cookie | `loginhash` |
| `qd-bbs9090118.yaml` | b, ttkk, cookie | `formhash`, `formhash1` |
| `qd-33.yaml` | Signature, email, password, token, cookie… | `sjc`, `sjc2`, `versioin` |
| `qd-360.yaml` | cookie | `time` |
| `qd-3dmgame.yaml` | cookie | `fid0..fid5`, `tid0..tid5` |
| `qd-91tvg.yaml` | cookie, sum | `random(2340000,2760000,0)` |

**成因**：这 266 条里绝大多数是从青龙（QD）脚本模板批量导入的，原脚本在运行时才算出这些值（时间戳、随机数、`formhash`、`loginhash`、签到接口的分区 id）。搬进声明式规则后，**没有任何机制能把它们算出来**，于是全部展开成空串 —— 请求照发，参数全空，站点返回"未匹配到预期结果"。

**这直接解释了为什么"有些站怎么改规则都没用"**：不是规则写错，是引擎没有「运行时取值」这个能力。`formhash` 那 41 条尤其典型 —— 它们和 Discuz 登录要的是同一批变量（§1.3）。

> 建议加一条**规则包 lint（测试，不阻塞构建）**：断言「`{{x}}` 里的 x 必须在 `fields:` 里声明，或属于内建变量（`__base`）」。这一条测试能同时照出：① 上面这 80 条；② totheglory 当时 `{{cookie}}` 与声明 `cookies` 不一致的问题；③ 未来任何手写规则的低级错误。约 30 行。

**顺带一条运维事实**：`cookies` 这个字段名不在 `credentialKeys` 里（`account.go:18` 只有 `cookie`/`token`/`access_token`/`passkey`/`api_key`/`session`），所以声明 `cookies` 的任务**账号指纹恒为空** → 查重拦不住、按"一个账号一行"分组会各自成组。线上有 4 条规则声明 `cookies`（`totheglory`、`qd-tpl-11828`、`qd-tpl-53901`、`qd-tpl-95739`）。
**注意修法**：**不要把规则字段名改成 `cookie`** —— 已存任务的密文 key 是 `cookies`，改名会让用户已填的凭据"消失"（要重填）。正确做法是后端 `credentialKeys` 补 `cookies`/`cookie_str` 别名（`meta.go:51` 已有这两个名字作为标签先例），并**把一次性回填的幂等键换掉**（`cmd/main.go:72` 用的是 `account_fp_backfilled`，不换的话老库不会重算，G5 会"看起来通过、实际没覆盖"）。

**换幂等键时会撞上一个必现的 bug（设计层面）**：`backfillAccountFP`（`cmd/main.go:71-109`）把「更新 fp」和「建唯一索引 `uq_task_site_acct_key`」塞在**同一个开关**里 —— 循环里 `SetTaskIdentity` 更新 fp，循环后建索引。第一次回填时索引不存在，畅通；但**重算时索引已经在**，循环内会撞唯一索引 → 该行只 `continue`（`main.go:94-97`）→ **那一行的 fp 停在旧算法值上，而版本号照旧被置成新值**，下次启动不再重算。症状是"一半任务新算法、一半旧算法"，比空指纹更隐蔽（fp 非空，断言查不出来）。

> **正确切分**：「回填」和「建索引」是两个**独立**的幂等操作，不该共用一个开关。
> ① 重算分支里，循环**之前**先 `DROP INDEX IF EXISTS uq_task_site_acct_key`；
> ② 建索引挪到分支**外面**，每次启动都 `CREATE UNIQUE INDEX IF NOT EXISTS`（几十行表，成本可忽略）→ 用户清理重复行后**下次重启自愈**；
> ③ 建索引失败时把冲突组（`site_id`/`task_key`/`count`）打进日志，现在只有一句 Warn，出事后无法定位。
>
> 补充事实：本机 `app/data/renwutong.db` 是 41 条任务、**0 个站点有多条任务**、索引不存在 → 本次升级后 `(site_id, fp, 'default')` 必然唯一，**不会撞**。这条防御是给"历史上给同一站点建过两条同凭据任务"的库留的。
>
> **撞上之后应该怎么表现（这条容易写反）**：DROP 之后重算，两条重复任务会拿到**同一个新 fp** → **合并进同一组**。这是正确表现，不是 bug：它们本来就是"同一账号的同一任务绑了两遍"，合成一组用户才看得见、才会去手工删。反过来若让它们各自成组（空 fp fallback），用户看到的是"两个不同账号"，重复就永远清不掉。
>
> **两条硬禁止**（都是为了绕过约束而静默篡改用户数据，比报错更糟）：
> ① **禁止自动删除**重复任务行；② **禁止自动改 `task_key`** 来规避冲突（改了之后规则里没这个 key，任务立刻变 `rule_missing`，用户只会看到"我的任务消失了"）。约束建不上就让它建不上，日志说清楚，人来决定。

### 2.3 最重要的发现：同一次执行内的 Cookie 已经会自动传递

`runSteps()`（`rule.go:352`、`rule.go:385`）：

```go
jar, _ := cookiejar.New(nil)
...
resp, err := r.client.DoJar(req, hosts, "", jar)      // 每一步都用同一个 jar
```

Go 的 `http.Client` 在设置了 `Jar` 时，会**自动把 jar 里的 Cookie 追加到每个请求上**（我的 `httptest` 实测：第 1 步服务端收到 `Cookie: ""`，第 2 步收到 `Cookie: "c_secure_uid=abc"`）。

也就是说：

> **「GET login.php → POST takelogin.php → 自动 302 到 index.php」这三步放进同一个任务的 `steps[]` 里，登录得到的 `c_secure_uid` / `c_secure_pass` 会被 jar 自动带到后续请求上。**
> **不需要"把 Set-Cookie 解析出来存成新的凭据"，也不需要改数据库结构。**

这一条把工作量砍掉了一大半 —— 原本设想的"提取 Cookie → 加密落库 → 下次复用"链路，**根本不必存在**：每次执行时现场登录一次即可（每天 1 次登录，对站点来说跟人每天来一次没区别）。

### 2.4 因而，缺口只有 4 个（都很小）

| 缺口 | 现状 | 需要的改动 |
|---|---|---|
| `|urlencode` 不存在 | 展开成空串（实测），72 条线上规则受影响 | `expand()` 加 10 行（顺带修这 72 条） |
| 空值 header 会被发出去 | `req.Header.Set(k, expand(v,p))`，空串也设；与 jar 里的 Cookie 并存，行为不确定 | 跳过空值头，3 行 |
| 没法"从第 N 步响应里取值给第 N+1 步用" | `result[]` 只能**事后**展示，且仅在 success/already 时抽取（`rule.go:327`） | 新增 `capture`：复用 `extract.go` 里已有的 4 路抽取器，加载期编译正则，执行期写回 `params` |
| 无 UA 固定 | `netx.PickUA()` **每步随机**（`rule.go:380`）→ 一次登录链路里 UA 会跳变 | `runSteps` 开头取一次 UA 全程复用，2 行 |

> 第 4 条不修，"模拟真人"就是个假象：登录请求 UA 和任务请求 UA 不是同一个，风控侧很显眼。

### 2.5 不需要改的部分（这点要说清楚，免得工程师多改）

| 模块 | 为什么不用改 |
|---|---|
| `internal/store` | 凭据表就是 `key/value`，任意字段名都能存，没有列枚举 |
| `internal/crypto/keyring.go` | `Encrypt(taskID, field, plain)` 对字段名完全泛化，`username`/`password` 直接可用，AAD 天然隔离 |
| `internal/server/server.go` 加密写入（:519） | `for fk, fv := range req.Fields` —— 任意字段名都能加密落库 |
| 前端表单（`web/src/components/SiteDrawer.vue:240`） | `v-for="f in site.fields"` 动态渲染，规则里加字段自动出现 |
| 字段中文标签（`internal/sites/meta.go:55`） | `username`→"账号"、`password`→"密码" 的标签与帮助文案**已经有了** |
| `netx.Client` | `DoJar` 已支持 jar、已做 4 跳重定向限制、已做跨站拒绝（`client.go:187`） |

---

### 2.6 兼容性：动了引擎，281 条规则会不会坏？

先说结论：**加能力不会坏，修 bug 会改行为，必须回归。**

- **新增 `capture` 字段 = 完全向后兼容**。`rule.go:565` 用的是 `yaml.Unmarshal` 且没有开 `KnownFields`，YAML 里多出来的键会被忽略；281 条规则里没有任何一条写了 `capture`，解析结果一字不变。`LoadRuleDir` 的"坏包跳过"逻辑也不受影响。
- **真正会改行为的是 3 个 bug 修复**，逐条列出影响面：

| 改动 | 影响的规则数 | 行为变化 | 风险 |
|---|---|---|---|
| `expand()` 支持 `\|urlencode` | **72 条线上规则**（打包版 81 条） | `{{uid\|urlencode}}` 从"空串"变成"正确编码值"，URL 从 `?id=` 变成 `?id=12345` | 理论上只会变好；但要防"某条规则当年是在参数为空的情况下被验证通过的"，需冒烟一遍 |
| `runSteps()` 跳过空值 header | 所有用 `cookie: "{{cookie}}"` 且凭据为空的规则 | 请求不再发送 `Cookie: ` 空头 | 只会变好；配合 jar 后行为更确定 |
| 一次 run 内固定 UA | 未显式写 `user-agent` 的步骤 | UA 从"每步随机"变成"整次一致" | 只会变好（更接近真人） |

- **回归成本很低**：`sites` 包已有 `extract_test.go` + `rulepack_v2_test.go`，直接加表驱动用例即可；再跑一遍 `LoadRuleDir("rules")` + `LoadRuleDir("rules-extra")`，**断言"解析成功条数不变、warning 条数不变"**，就能覆盖 281 条的兼容性（规则是数据，兼容性问题只会暴露在解析期或模板展开期）。
- 一个要小心的细节：部分规则写成 `{{ hash |urlencode}}`（花括号内有空格，`rules-extra/qd-gebi1.yaml:27`、`qd-new-gebi1.yaml:34`），实现 `|urlencode` 时要先 `TrimSpace`，否则这批仍然展开成空。

---

## 3. 难点逐项评估

| # | 难点 | 结论 | 理由 / 证据 |
|---|---|---|---|
| 1 | **formhash 提取** | **能** | 正则从第 N 步 body 里抓一个 8~32 位串即可，`extract.go` 的 `bodyExtractor` 现成可用。经典 NexusPHP 登录**不需要**它；部分站的业务 POST 需要。这是纯技术问题，没有风险 |
| 2 | **验证码（imagestring/imagehash）** | **不能（不建议做）** | 技术上有一线可能：`check_code()` 是查 `regimages` 表（`imagehash`+`imagestring`），**不依赖 session**，所以 GET 登录页拿 `imagehash` → GET `image.php?action=regimage&imagehash=X` → OCR → POST 是通的。但：① Go 生态没有成熟的国内验证码 OCR（ddddocr 是 Python/ONNX）；② 成功率撑不住每天无人值守；③ **绕过验证码基本等于违反站点规则**，账号风险由用户承担。滑块 / Turnstile 更是无解 |
| 3 | **两步验证（TOTP）** | **技术上能，产品上不建议** | 页面字段名三种写法都实测到了：`scode`（hdhome）、`two_step_code`（hdtime/hhanclub/nicept/soulvoice/0ff.cc）、`response`+`secret`（0ff.cc/nicept）。若用户交出 2FA secret，用 `pquerna/otp` 可算码（TOTP 码在时间窗内可重复使用，不冲突）。但**让用户把二次验证因子交给程序，等于把 2FA 降级成单因子**，安全收益归零，且要多一个依赖。→ 列为"可选、默认关闭、明确风险提示" |
| 4 | **Cloudflare 五秒盾** | **不能** | 实测 pthome / audiences / ourbits / hdarea 全部 `403 + Just a moment...`，连 `login.php` 都读不到。要过只能起真实浏览器（chromedp/rod + headless Chrome），在飞牛 NAS 上意味着几百 MB 内存 + 一个 Chromium 运行时，且 `cf_clearance` 与 IP+UA 绑定、约 30 分钟过期 —— 每天刷新一次也未必赶得上。**建议维持现状：识别出来、明说"纯请求过不去"**（`rule.go:404` 已经做得很好） |
| 5 | **登录失败锁定 / 异地风控** | **不能，且这是最危险的一项** | `include/functions.php:1396 failedloginscheck()`：按 IP `SUM(attempts)`，达到 `maxloginattempts`（实测站点分别提示 10 次 / 20 次）就把 `loginattempts.banned='yes'`，**且这个计数没有时间窗、不会自动衰减**（全文件搜不到清理逻辑，只能管理员清表）。NAS 通常和家里电脑共用一条出口 IP → **一次存错密码 + 每天自动重试，几天内封掉的是全家上网的 IP，而且是"人工才能解封"**。异地登录方面：经典版会记录 `last_login`/登录 IP，部分站有登录地变更提醒；自动登录会在"浏览器 IP"和"NAS IP"之间来回切 |
| 6 | **密码怎么存** | **能，且现有实现够用** | `crypto/keyring.go:65` AES-256-GCM，AAD = `v1|taskID|field`，防密文搬运；目录 0700 / 文件 0600。`username`/`password` 直接复用，**零改动**。但要如实说明两点：① 主密钥文件与密文同机同目录，防的是"只偷走一个 db 文件"，防不了整机失窃；② **密码的敏感度比 Cookie 高一个量级**（Cookie 泄露可改密码吊销；密码泄露=账号彻底失守，而 PT 站密码往往与用户其他站点复用）。这是唯一一条"新增风险"，必须在 UI 上明示 |

---

## 4. 收益与风险

### 4.0 先用真实日志算一遍人工成本（本节是全篇最硬的证据）

**数据来源**：`app/data/renwutong.db`（只读打开，未写入）—— `tasks` 表 41 条任务、`runs` 表 318 条执行记录。

```
时间跨度: 2026-11-20 01:21 → 2026-11-20 08:44（7.4 小时，一次全量体检）
状态分布: success 226 / failed 39 / manual 27 / already 18 / not_login 8
出现过 not_login 的站点: 1 个（totheglory），共 8 次
同任务两次 not_login 的间隔: 中位 0.1 小时，最短 0 小时
```

**怎么读这组数**：

1. **41 个账号里，只有 1 个站出现过"凭据失效"，且 8 次全部挤在 50 分钟内** —— 这不是"周期性过期"，而是**同一个持续性故障被反复重跑**（ToTheGlory 当时站点 521/CF 异常，体检报告也记着"凭据已失效"）。
2. **剔除这一个站，其余 40 个账号在 318 次执行里 0 次凭据失效。** 与 §4.1 的源码结论（Cookie 有效到 2038 年）互相印证。
3. 必须诚实说明样本局限：**窗口只有 7.4 小时**，且这批是"一次体检"而非日常调度，不能外推成"年度失效频率"。但它足以否证一个假设 —— **"Cookie 三天两头过期"在数据里看不出依据。**

**人工成本对照表**（时间估算部分为经验值，日志无法测量，已标注）：

| 项目 | 数量 |
|---|---|
| 用户现有 PT 账号 | 41 个（`tasks` 表实测） |
| NexusPHP Cookie 理论有效期 | 至 2038-01-19（`0x7fffffff`）→ 实测 7.4 小时内 0 次自然过期 |
| Discuz Cookie 有效期 | **30 天**（实测 `Max-Age=2592000`）→ 每账号 **12 次/年** |
| 手动换一次 Cookie 耗时（估算） | 2~4 分钟（打开浏览器→登录→F12→Network→复制 Cookie→回应用粘贴→保存） |
| **自动登录能省掉的 PT 站人工时间** | **≈ 0 小时/年**（一年省不下一次操作） |
| 若按"最坏假设每账号每月失效 1 次" | 41×12×3min ≈ **25 小时/年**（但数据不支持这个假设） |
| 自动登录能覆盖的 PT 账号 | 41 × 15% ≈ **6 个**（§1.2 实测覆盖率） |
| 自动登录对 Discuz 的潜在收益 | 70×12×3min ≈ **42 小时/年**（**但 Discuz 要求的 formhash/loginhash 提取目前引擎做不到，且验证码比例更高**） |

**结论（量化后）**：**为 PT 站做自动登录，一年省不到一次人工操作；真正省时间的地方是 Discuz 论坛，而那里恰恰是引擎最难、验证码最多的地方。**

### 4.1 收益：比预期低得多

**核心事实：NexusPHP 的 Cookie 默认有效到 2038 年。**

`logincookie()` 的 `$expires` 默认值是 `0x7fffffff`，而函数体里 `if ($expires != 0x7fffffff) $expires = time()+$expires;` —— 也就是说**默认情况下直接把 2147483647（2038-01-19）当过期时间写进 Cookie**。只有勾了「自动登出」(`logout=yes`) 才是 15 分钟。

Cookie 真正会失效的场景（按实测频率排序）：

| 失效原因 | 自动登录能治吗 |
|---|---|
| Cloudflare `cf_clearance` 过期 / 换 IP（表现为 403 → 被误读数成"凭据失效"） | ❌ 完全不能 |
| 勾了「限制 IP」，`c_secure_pass = md5(passhash+IP)`，换网络就废 | ❌ 不能，反而更糟（见下） |
| 站点改了 `passhash`（改密码 / 管理员重置 / 部分站定期轮换） | ✅ 能 |
| 用户复制 Cookie 时漏了 `c_secure_pass`（只复制了一半） | ✅ 能 |
| 判据误伤（`notLogin` 关键词太宽，比如正文里出现"登录"） | ❌ 这是代码问题，不是凭据问题 |

对照 `deliverables/站点体检报告.md` 的真实数据：**40 个 PT 站点里"保活"成功 37 个**（仅 haidan / opencd / piggo 失败），"模拟登录"只有 haidan 失败、另有 4 站需人工 —— 说明现有 Cookie 绝大多数是长期有效的，"Cookie 老是过期"更多是 CF 与判据问题。

> **所以"自动刷新 Cookie"解决的是一个小概率问题，而它引入的是一个高概率风险。**

### 4.2 风险清单

| 风险 | 严重度 | 说明 |
|---|---|---|
| **出口 IP 被封** | 🔴 高 | 失败计数按 IP 永久累加，10~20 次即封；NAS 与家用电脑通常同 IP；只能站长人工解封。**而且现有调度器在 `failed` 时会 10 分钟后自动重试一次**（`scheduler.go:163`）—— 若登录失败被判成 `failed`，一天就是 2 次，5 天封 IP |
| **「限制 IP」被自动登录打乱** | 🟠 中 | 自动登录若不勾「限制 IP」，生成的 Cookie 是 `md5(passhash)` 形态，而用户浏览器里的是 `md5(passhash+IP)`。两者按各自 Cookie 标记独立校验，理论上并存——但站点若另有"单账号单 IP / 在线数"策略，可能把用户浏览器踢下线（看站点） |
| **异地登录告警 / 账号被盯上** | 🟠 中 | 同一账号在"浏览器 IP"与"NAS IP"交替登录，日志里很明显 |
| **密码托管** | 🟠 中 | 用户把 PT 站密码交给程序，敏感度高于 Cookie；密码复用是普遍现象 |
| **自动登录成功后误判** | 🟡 低 | 若被判成 `not_login` 会触发"凭据已失效"通知，用户困惑 |

### 4.3 反代场景与「长期密码 → 可反复换取会话」的风险（这一条是新增风险，不是既有风险）

现状是安全的：用户存的是 **Cookie**，泄露了可以自己在站点改密码一键吊销，且 Cookie 绑 IP 时连换机器都用不了。

自动登录改变的是**风险的性质**：

| | 存 Cookie（现状） | 存密码（自动登录） |
|---|---|---|
| 泄露后的后果 | 攻击者能模拟这个账号一段时间 | 攻击者**永久拥有账号**（可改密码、可看邮箱、可申述） |
| 能否吊销 | 改密码即失效 | 改密码后**程序里的密码也失效**，但攻击者已经改了 |
| 密码复用风险 | 无 | PT 站密码常与其他站相同 → **横向扩散** |
| 加密能防什么 | 防"只偷走一个 db 文件" | 同样只防这一个场景 |

**反代（内网穿透）会把这件事放大**：`rules-dead/` 里有 `qd-locyanfrp` / `qd-lunovafrp` / `qd-mossfrp` 等免费 FRP 站的规则，说明"把 NAS 上的服务映射到公网"是这批用户的常规操作。一旦应用被映射到公网且鉴权不够强：

- 现在最坏情况是"签到任务被乱点"；
- 存了密码后，最坏情况是"**一份可反复兑换的账号密码库被拖走**"，而且因为 keyring 主密钥与密文同机同目录（`crypto/keyring.go:26-55`，`data/keyring` 与 `data/renwutong.db` 并排），**攻破进程 = 同时拿到钥匙和锁**。

**另一个容易被忽略的点**：自动登录 **并不能**替用户省掉"回浏览器登录"。用户的浏览器会话该过期还是过期，想在浏览器里看站还得自己登一次。自动登录唯一的作用是**让后台任务能继续跑**。这两件事在需求描述里经常被混为一谈 —— 排期前必须跟用户对齐，否则做完会被评价为"没解决我的问题"。

**若坚持要做，最低限度要求**：
1. 默认关闭，开启时弹一段**不可跳过的风险说明**（不是灰色小字）；
2. UI 上把"自动登录"和"Cookie"作为互斥选项，而不是并存；
3. 应用若检测到监听在非内网地址，**禁止启用**该能力（可查监听地址）；
4. 快照/日志/导出里**不得出现密码字段**（现有 `FieldsMask` 机制已把字段值替换成"已保存"，沿用即可）。

### 4.4 能覆盖多少比例

- **全自动（无验证码 + 无 2FA + 无 CF）**：本次实测 13 站里 **2 站 ≈ 15%**。
- **加上"用户愿意交 TOTP secret"**：+4 站 → **≈ 46%**，但安全等级下降。
- **要过 Cloudflare**：剩下的 4 站需要真实浏览器，不在"账号密码登录"范畴，成本另算。
- 结论：**靠自动登录能覆盖的站点比例不超过 1/6，而这 1/6 恰恰是本来最不容易出问题的站点。**

---

## 5. 建议方案（分三档 · 前提：§8 的结论是"不建议做"，本节描述的是"如果决定要做"的边界）

### 5.1 第一档 · 最小可行（仅在用户坚持要做时采用，必须带熔断）

**范围**：只对「无验证码、无 2FA、无 CF」的站做自动登录，其余保持手工 Cookie。

**机制**：
- 规则包里给站点加 `username` / `password` 两个字段 + 一组 `login` 任务（`type: login`），里面写 `GET login.php` → `POST takelogin.php` 两步；
- 依赖已有的 `cookiejar` 自动传 Cookie，**不做 Cookie 持久化**（每次执行现场登录一次）；
- 判定：`check.success: [logout.php, 退出登录]`，`check.notLogin: [登录失败, 用户名或密码错误, 你输入的用户名或密码错误]`；
- **熔断（必须）**：连续 2 次登录失败 → 自动把该任务停用并在 UI 上明说"为避免封 IP 已自动停用，请检查密码后手动重试"；同时**禁用**调度器的"失败 10 分钟重试"对登录任务生效。

**内核改动**（约 60 行）：`|urlencode` + 空值头跳过 + UA 固定 + 熔断。

**试点站**：`pttime`（实测最干净：无验证码、无 2FA、无 CF、`takelogin.php` 表单只有 `username/password/ssl`），第二试点 `haidan`（同样干净，但需先在用户网络环境确认可达性）。

### 5.2 第二档 · 中等（更推荐先做这个）

**范围**：加通用变量提取能力 —— 让规则包**自己描述**登录流程，内核只负责取值。

**机制**：`StepSpec` 增加 `capture`（或 `RuleTask.capture`）：

```yaml
steps:
  - name: 打开登录页
    method: GET
    url: "https://xxx/login.php"
    capture:
      formhash: { from: body, pattern: 'name="formhash" value="([^"]+)"' }
      imagehash: { from: body, pattern: 'name="imagehash" value="([^"]+)"' }
  - name: 提交登录
    method: POST
    url: "https://xxx/takelogin.php"
    headers: { content-type: "application/x-www-form-urlencoded" }
    body: "username={{username|urlencode}}&password={{password|urlencode}}&formhash={{formhash}}&ssl=yes"
```

**为什么这一档优先级更高**：`capture` 是独立价值 ——
- 现有 **63 个规则文件**把 `formhash` 做成了**要用户手工粘贴**的字段（Discuz 系签到）；
- 体检报告里 `tjupt` / `zhuque` / `rousipro` 三个站"签到失败"的原因就是拿不到 formhash；
- 有了 `capture`，这些站的手填步骤可以自动化，**且完全不涉及账号密码、零封号风险**；
- 它同时是自动登录的前置能力（自动登录只是它的一个用法）。

工作量：内核 ~150 行（capture 结构 + 加载期编译 + 执行期回填 params + urlencode + UA 固定 + 空头跳过），规则改动按站计。

### 5.3 不建议做的部分（明确划掉）

| 不建议 | 理由 |
|---|---|
| ❌ 验证码 OCR（imagestring） | 依赖重、成功率低、违反站点规则，收益覆盖不到 1/4 站点 |
| ❌ 滑块 / Turnstile 破解 | 技术不可行，合规风险高 |
| ❌ 内置 headless 浏览器过 CF | NAS 上内存/体积代价大，`cf_clearance` 30 分钟过期，每天一次也赶不上；且会把"轻量签到工具"变成"浏览器农场" |
| ❌ 强制 2FA 站点默认托管 secret | 等于把双因子降级成单因子，安全叙事崩塌 |
| ❌ 把 Cookie 提取出来加密落库 | jar 已经够了，多一条链路就多一份泄漏面 |
| ❌ 无限重试 / 静默重试 | 直接等效于"帮用户封 IP" |

### 5.4 一条更省事、可能更对路的替代建议

用户真正的痛点是"**要回浏览器重新复制 Cookie**"，而不是"Cookie 会过期"。这个痛点项目里**已经有一个更好的解法**：`internal/cookiecloud`（CookieCloud 同步）—— 用户在浏览器装一次插件，Cookie 变化自动加密同步，`scheduler.go:108-112` 已经会在字段为空时自动取用（`cookieFromCloud`），`scheduler.go:205-260` 还支持定时同步回写。它的优势是：**不需要密码、不触发登录风控、Cookie 与浏览器同 IP 同 UA（天然过 CF 与"限制 IP"）**。

建议把产品叙事改成：**「优先推荐 CookieCloud 自动同步；自动登录只作为少数干净站的兜底，且默认关闭。」**

---

## 6. 如果要做：工作量与改动点

### 6.1 需要改的文件（按第一档 + 第二档合并计）

| 文件 | 改动 | 量级 |
|---|---|---|
| `app/internal/sites/rule.go` | ① `StepSpec` 增加 `Capture map[string]CaptureSpec`；② `expand()` 支持 `|urlencode`（顺带修 72 条线上规则）；③ `runSteps()` 跳过空值 header、开头固定一次 UA、每步后执行 capture 回填 `params` | ~110 行 |
| `app/internal/sites/rulepack_v2.go` | `RuleTask` 增加 `capture`；`resolveTasks` 加载期编译正则与校验（坏项只 warn 不影响执行，沿用现有风格） | ~60 行 |
| `app/internal/sites/extract.go` | 新增 `captureExtractor`（body/header/json/url 四路**直接复用**已有实现，只把返回值改成"字符串"） | ~40 行 |
| `app/internal/scheduler/scheduler.go` | 登录任务熔断：连续失败 N 次自动停用任务 + 登录类任务禁用 10 分钟自动重试 | ~30 行 |
| `app/internal/sites/meta.go` | 已有 `username`/`password` 标签；补一条"密码用于自动登录，明文不落盘"的 help 文案 | ~2 行 |
| `app/rules/pttime.yaml` | 试点：加 `username`/`password` 字段 + `login` 任务组（2 步） | ~30 行 |
| `app/web/src/components/SiteDrawer.vue` | **无需改**（字段动态渲染）；仅在自动登录相关文案/开关处加提示（如需） | 0~5 行 |

**不需要改**：`store`（字段表通用）、`crypto`（AAD 泛化）、`netx`（jar / 重定向 / 白名单都已就绪）、`server` 的加密写入路径。

### 6.2 需要新增的字段/结构

```go
// rule.go
type CaptureSpec struct {
    From    string `yaml:"from"`    // body | header | json | url
    Step    int    `yaml:"step"`    // 缺省 = 当前步
    Name    string `yaml:"name"`    // from=header 时用
    Path    string `yaml:"path"`    // from=json 时用
    Pattern string `yaml:"pattern"` // 必须且只能 1 个捕获组（沿用 compileSingleGroupPattern）
}

type StepSpec struct {
    Name    string                 `yaml:"name"`
    Method  string                 `yaml:"method"`
    URL     string                 `yaml:"url"`
    Headers map[string]string      `yaml:"headers"`
    Body    string                 `yaml:"body"`
    Capture map[string]CaptureSpec `yaml:"capture"`   // 新增
}
```

规则侧新增字段（全部复用现有 `fields:` 机制，无需内核改动）：

```yaml
fields:
  - key: username
    type: text
    required: true
  - key: password
    type: password
    required: true
```

### 6.3 需要用户配合什么

1. **提供账号密码**（仅试点站），并明确告知：密码用 AES-256-GCM 加密存在 NAS 本地，但主密钥与密文同机 —— 整机失窃等于失守。
2. **确认该站没有开「限制 IP」**（或允许程序用同一出口 IP）；开了就不要用自动登录。
3. **确认该账号没有开两步验证**（第一档不支持）。
4. **接受"首次启用后 24 小时内观察一次结果"**，并承诺密码变更后立即在应用里改。
5. 试点期间**不要同时用浏览器反复登录同一个站**，避免异地登录告警。

### 6.4 风险控制红线（写进代码，不是写进文档）

1. 登录失败**一次**即标记该任务 `not_login`，**禁止**任何自动重试；
2. 连续 2 次失败 → 自动停用任务 + UI 红色提示"为避免 IP 被封已自动停用"；
3. 登录类任务的执行日志里 **Detail 不得包含请求体**（密码不能进 `runs.detail`）；
4. `capture` 抓到的值只进内存 `params`，**不落库、不下发前端**；
5. 只允许 `type: login` 的任务携带 `password` 字段（避免误配到签到任务上被反复重试）。

---

## 7. 建议的登录链路（实现参考）

```mermaid
sequenceDiagram
    participant S as Scheduler
    participant R as RuleSite.runSteps
    participant J as cookiejar
    participant N as 站点(NexusPHP)

    S->>R: RunTask(taskKey="login", params{username,password,cookie?})
    R->>R: 固定 UA（同一 run 内不再随机）
    R->>N: GET /login.php
    N-->>R: 200 HTML（含 imagehash? / two_step_code? / CF?）
    R->>R: capture: 从 body 取 formhash/imagehash（若规则声明）
    alt 页面出现 Just a moment / imagestring / two_step_code
        R-->>S: status=manual（"该站需要 CF/验证码/2FA，纯请求过不去"）
    else 干净页面
        R->>N: POST /takelogin.php (username,password,ssl=yes,[formhash])
        N-->>J: 302 + Set-Cookie: c_secure_uid / c_secure_pass / c_secure_ssl
        J-->>R: 自动存 Cookie
        R->>N: GET /index.php（302 自动跟随，带 jar Cookie）
        N-->>R: 200（页面含 logout.php / 退出登录）
        R->>R: check.success 命中 → status=success
    end
    R-->>S: RunResult
    Note over S: 登录失败 → not_login，不重试；连续 2 次 → 自动停用任务
```

---

## 8. 最终结论

**建议：不做「PT 站账号密码自动登录」；要做先做「响应变量提取」。**

**一句话结论：不值得加。** 依据是 §4.0 的实测：41 个 PT 账号、318 次执行、7.4 小时窗口里 **0 次"Cookie 自然过期"**（唯一出现的 8 次 `not_login` 全来自 totheglory 一个站、挤在 50 分钟内，是站点 521/CF 故障被反复重跑）；而 NexusPHP 的 Cookie 过期时间是 **2038-01-19**。**自动登录一年省不下一次人工操作，却要承担"密码托管 + 按 IP 永久累计的封禁"两项新增风险。**

如果一定要加，**最小可行范围就是下面 3 条，一条都不能少**：

1. **只对「无验证码 + 无 2FA + 无 CF」的站**，实测只有 `pttime`（备选 `haidan`），覆盖 41 个账号里的 ≈ 6 个；
2. **必须带熔断**：登录失败一次即 `not_login` 且禁止自动重试；连续 2 次失败自动停用任务并明说原因（因为 `loginattempts` 按 IP 永不衰减，10~20 次就封 IP）；
3. **默认关闭 + 不可跳过的风险说明**（存密码 ≠ 存 Cookie：Cookie 泄露可吊销，密码泄露 = 账号失守；应用若被 FRP 映射到公网，等于把"可反复兑换的密码库"暴露出去）。

**不做（明确划掉）**：验证码 OCR、滑块/Turnstile、内置 headless 浏览器过 CF、强制 2FA 托管 secret、把 Cookie 提取并落库。

**排期建议（按价值排序）**：

1. **先做 `capture`（响应变量提取）+ 修 `|urlencode`** —— 零风险、独立价值最大：修好 72 条线上规则的参数失效、让 63 条 Discuz 规则不再要用户手填 formhash、让 tjupt/zhuque/rousipro 三个站的签到跑通。**这一步与账号密码无关。**
2. **若之后仍要做自动登录**：先拿 `pttime` 试点，按上面 3 条最小范围执行。
3. **想真正缓解"要回浏览器复制 Cookie"**：走已有的 CookieCloud 通道（`internal/cookiecloud`，`scheduler.go:108` 已接入），不需要密码、不与登录风控冲突。
4. **若用户其实是嫌 Discuz 论坛 Cookie 30 天就到期**：那才是刚需，但必须先有 `capture`（formhash + loginhash），且要接受"开了验证码的论坛仍然得人工"。

**给主理人的一句话**：技术上不难（cookiejar 现成、内核约 60 行），难的是**它会用用户的长期密码去撞一个"失败按 IP 永久累计、只能站长人工解封"的封禁机制，换来的却是一份本来有效到 2038 年的 Cookie** —— 投入产出不划算，建议明确回复用户"不做"，并把资源放到变量提取上。

---

## 附录 A：本次取证清单（可复核）

| 编号 | 证据 | 位置 |
|---|---|---|
| A1 | 登录表单字段（username/password/imagestring/imagehash/logout/securelogin/ssl/trackerssl/returnto） | `zjutjh/NexusPHP@master login.php:48-82` |
| A2 | `takelogin.php` POST 字段与分支逻辑 | `zjutjh/NexusPHP@master takelogin.php:1-113` |
| A3 | `logincookie()` 写入 5 个 `c_secure_*` Cookie，默认过期 0x7fffffff | `include/functions.php:2585-2610` |
| A4 | 「限制 IP」把 REMOTE_ADDR 烧进 `c_secure_pass` | `include/functions.php:1788-1798` |
| A5 | 登录失败按 IP 累加、达上限 `banned='yes'` | `include/functions.php:1396-1429` |
| A6 | 失败计数无时间窗（`SUM(attempts)` 全表） | `include/functions.php:1453-1466` |
| A7 | 经典基线**不含** formhash | `grep formhash takelogin.php login.php include/functions.php` → 0 命中 |
| A8 | `StepSpec` 仅 5 字段 | `app/internal/sites/rule.go:63-69` |
| A9 | `expand()` 只支持 `|default()` | `app/internal/sites/rule.go:192-207` |
| A10 | `{{uid|urlencode}}` → 空串（Go 实测） | 本报告 §2.2 |
| A11 | 同 run 内共享 cookiejar | `app/internal/sites/rule.go:352,385`；`httptest` 实测 |
| A12 | 每步随机 UA | `app/internal/sites/rule.go:379-381`、`internal/netx/client.go:27` |
| A13 | 现有的 Cloudflare 识别与提示 | `app/internal/sites/rule.go:404-412` |
| A14 | `failed` 状态会 10 分钟后自动重试 | `app/internal/scheduler/scheduler.go:161-169` |
| A15 | 13 个真实站点登录页匿名 GET 结果 | 本报告 §1.2 表 |
| A16 | 40 个 PT 账号的保活/模拟登录通过率 | `deliverables/站点体检报告.md` §一 |
| A17 | Discuz 登录 form 的 `action` 里带随机 `loginhash` | `http://www.90wd.net/member.php?mod=logging&action=login` 匿名 GET，实测 `loginhash=LJxmd` |
| A18 | Discuz 隐藏字段 `formhash=0cbdcdf4` / `referer` / `cookietime=2592000` | 同上，页面原文 |
| A19 | Discuz Cookie 名与前缀、30 天有效期 | 同上，响应头 `Set-Cookie: kkov_2132_saltkey=...; Max-Age=2592000` |
| A20 | 90wd 现有签到规则**不带 formhash** | `app/rules-extra/qd-90wd.yaml:19-36` |
| A21 | 63 个规则文件把 formhash 做成"用户手填字段" | `grep -rl formhash app/rules*` → 63 个文件 |
| A21b | 真正用 `{{ x\|urlencode }}` 变换的线上规则 = **72 条**（打包版 81 条），其中 PT 2 条 | 逐文件解析 `{{...}}` 片段统计；另 93 处 `urlencode` 只是 `content-type` 头，无行为影响 |
| A22 | 41 个账号 / 318 次执行 / 仅 1 个站 8 次 not_login（7.4 小时窗口） | `app/data/renwutong.db` 只读查询 `runs` 表 |
| A23 | 计划中的 `capture` 字段与 281 条规则的兼容性 | 本报告 §2.6（`yaml.Unmarshal` 未开 `KnownFields`，未知键被忽略） |

## 附录 B：待确认项（本次无法验证，需试点时确认）

1. `two_step_code` / `scode` / `response` 三种字段名，是"站点开启即所有人必填"还是"仅对已开启 2FA 的账号必填" —— 登录页是匿名渲染的，只能证到"站点级渲染"，账号级校验必须用真实账号试一次。
2. `haidan` / `kamept` / `hddolby` 在用户网络环境下的可达性与表单结构（本机 TLS 握手失败，未能取证）。
3. 各站是否真的没有开「限制 IP」强制策略（这一项直接决定自动登录是否安全）。
4. 试点站连续多次 `not_login` 后，站端 `loginattempts` 是否只累加不衰减（源码如此，但各站可能自行改过）。
