# renwutong 项目长期约定

## 发布流程（修哥 2026-11-20 18:00 定）

> **以后构建完，直接到飞牛（NAS）更新应用、自己测试，然后再回复。**

- 不要再把 fpk 丢到桌面等用户手装；构建完成后由我直接部署 + 自测，最后只回复结果。
- 部署方式：`D:/.workbuddy/_tmp/deploy_nas_203.py`（就地覆盖 `/var/apps/aiqiandao/target`，
  数据目录 `/vol1/@appdata/aiqiandao` 不动）。fnOS 的 appcenter-cli 不允许命令行卸载，
  所以"升级"= 铺文件 + `appcenter-cli stop/start`，并同步 `/var/apps/aiqiandao/manifest`，
  否则应用中心里显示的还是旧版本号。
- 打包方式：必须在 NAS 上用 `fnpack build -d`；产物固定叫 `/tmp/aiqiandao.fpk`
  （由 appname 决定），不要去"取最新的 fpk"，`/tmp` 里还躺着 `fng-3.8.3-x86_64.fpk`。
- 本机 `chmod` 无效，解包后必须在 NAS 上 `chmod 755 app/renwutong`。

## NAS 连接

- `192.168.10.250`，SSH 端口 `22222`，账号 `quanmingxin`，密码见会话（不落盘）
- 应用端口 `35432`；数据目录 `/vol1/@appdata/aiqiandao`；应用目录 `/var/apps/aiqiandao`
- 日志 `$DATA/app.log`

## 规则发布顺序（勿颠倒）

**先推规则库，再发包**。`Check` 的判据是 `local != remote` 不看版本大小，
若用户本地已是高版本而远端还是旧的，点"更新"会**降级**。
- 改了规则的**内容**就必须提 `version`（哪怕只改判定词），否则 `data/rules` 里的旧副本会盖住包内新规则。
- 发布：`python scripts/publish_rules.py <outdir>` 体检 → 克隆仓库覆盖 → commit/push。
- `raw.githubusercontent.com` 有 CDN 缓存，核对要以 `git clone` 为准。

## 版本号

`V2.0.1` – `V2.0.100` 逐位递增，跨度不要大（用户 2026-11-20 定）。

## 补充事实与踩坑（2026-12-01 核实）

- **应用名已改为 renwutong**：程序本体 `/vol1/@appcenter/renwutong`、包元数据
  `/var/apps/renwutong/manifest`、数据目录 `/vol1/@appdata/renwutong`；旧 aiqiandao
  的 manifest 与数据目录均已不存在。上面「发布流程」「NAS 连接」里的 aiqiandao 路径
  是历史记录，别照抄。当前部署用 `app/scripts/deploy_nas.py`；
  `D:/.workbuddy/_tmp/deploy_nas_203.py` 是旧侧载布局脚本，未使用。
- fpk：NAS 上 `fnpack build -d --nosign`（未配置开发者证书，仅本地调试包），
  产物 `/tmp/fpkbuild/renwutong.fpk` → 本地 `app/out/renwutong-<版本>.fpk`。
- **新增分类必须同步站点画像**：`server.go:508-513` 用
  `sites.LookupMeta(app/data/site-meta.json).Category` **覆盖规则 category**。
  只改枚举/前端/规则，新分类不会出现在 `/api/sites` 下拉。site-meta.json 是内置
  seed（无凭据，只有 base/category/desc/host/icon/title），已入库。
- **规则 YAML 验收不能只看 go test**：裸标量含「冒号+空格」会让 yaml.v3 解析失败，
  而 `ruleslint/lint.go:60-63` 对解析失败静默 continue。必须单独用 yaml.v3
  Unmarshal 全部规则 + 核对总数（当前 551）。
- **`check.manual` vs `manualOnly`**：后者在 runSteps 之前短路、一条请求都不发；
  要做「只读状态检查 + 人工提醒」只能用 `check.manual`（judgeAll 拿到响应后判定，
  优先级 notLogin > manual > already > success）。
- **多步规则的 already 陷阱**：judgeAll 合并扫描所有 step bodies 且 already 优先于
  success。若加「签后复核」步骤且该响应含已签标志，首次签到也会被误判 already。
