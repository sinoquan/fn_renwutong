package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"renwutong/internal/browser"
	"renwutong/internal/cookiecloud"
	"renwutong/internal/crypto"
	"renwutong/internal/importer"
	"renwutong/internal/netx"
	"renwutong/internal/rulesync"
	"renwutong/internal/scheduler"
	"renwutong/internal/server"
	"renwutong/internal/sidecar"
	"renwutong/internal/sites"
	"renwutong/internal/store"
	"renwutong/internal/updater"
)

// version 是运行时版本号的唯一真源：接口、日志、前端侧栏/设置/关于全部读它。
// build/fpk/manifest 是 fnOS 打包元数据，进程读不到，只能人工同步（全仓只有这两处）。
const version = "2.0.187"

// updateMetaURL 是程序自更新的元数据地址（与规则库同一个仓库，各自一份）。
// 二进制本身放 GitHub Release，仓库里只放这个几十字节的 json，避免每次发版把 git 撑大。
const updateMetaURL = "https://raw.githubusercontent.com/sinoquan/fn_renwutong/main/update.json"

// openStore 打开数据库。改名到 renwutong 后要兼容老安装：
// 新库不存在但旧库在时，直接把旧库（连同 WAL）改名过来，用户的账号和历史不掉。
func openStore(dataDir string) (*store.Store, error) {
	newPath := filepath.Join(dataDir, "renwutong.db")
	oldPath := filepath.Join(dataDir, "ai-qiandao.db")
	if _, e := os.Stat(oldPath); e == nil {
		if n, err := store.Migrate(oldPath, newPath); err != nil {
			// 迁移失败就继续用旧库，绝不能让用户开不了程序
			slog.Error("旧库迁移失败，继续使用 ai-qiandao.db", "err", err)
			return store.Open(oldPath)
		} else if n > 0 || fileExists(newPath) {
			// 旧库改名保留，出问题可以原样换回来
			bak := oldPath + ".bak-2.0.0"
			_ = os.Remove(bak)
			_ = os.Rename(oldPath, bak)
			_ = os.Rename(oldPath+"-wal", bak+"-wal")
			_ = os.Rename(oldPath+"-shm", bak+"-shm")
			slog.Info("数据库已迁移到 renwutong.db，旧库备份为 ai-qiandao.db.bak-2.0.0", "tasks", n)
		}
	}
	return store.Open(newPath)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// fpAlgoVersion 是账号指纹算法的版本号。
//
// 什么时候 +1：改 AccountFingerprint 的算法、增删 identityKeys / credentialKeys 里的字段别名、
// 改 normalizeForFP 的清洗规则 —— 任何让"同样一份凭据算出不同指纹"的改动都要 +1，
// 老库升级后才会重算一次。
//
// 为什么不叫 account_fp_backfilled_v2：那个语义是"跑过没跑过"，跑过一次就永远是 1，
// 将来第二次改算法时只能再堆 _v3/_v4；判断"是否与当前算法一致"才是对的语义。
const fpAlgoVersion = "2"

// fpAlgoSetting 记住"库里已算到哪一版算法"。只控制回填，不控制建索引（见 ensureAccountUniqueIndex）。
const fpAlgoSetting = "account_fp_algo"

// backfillAccountFP 给 v2 老任务补 task_key / account_fp，并保证唯一索引存在。
//
// 必须放在 cmd 层：store.migrate() 里没有 master key（keyring 在这之后才加载），
// 解不开 fields 就算不出指纹。
//
// 两件事刻意分开：
//   - 回填只在"库里算的版本 ≠ 当前算法版本"时跑（升级后自动重算一次）；
//   - 建索引每次启动都试。裹在回填开关里的话，失败一次就永不再试，
//     而索引建不上会让 409 只剩服务层兜底、账号分组静默变差。
func backfillAccountFP(st *store.Store, key *crypto.Keyring) {
	if st.GetSetting(fpAlgoSetting, "0") != fpAlgoVersion {
		if recomputeAccountFP(st, key) {
			_ = st.SetSetting(fpAlgoSetting, fpAlgoVersion)
		}
	}
	ensureAccountUniqueIndex(st)
}

// recomputeAccountFP 用当前算法把每条任务的指纹重算一遍。
//
// 逐条容错：解不开凭据的任务指纹留空（密钥换过、文件被替换过都可能发生），
// 绝不阻断启动 —— 用户重新填一次凭据就恢复了。
// 返回 false 表示连任务列表都没读到，调用方据此决定不要把版本号置成新值。
func recomputeAccountFP(st *store.Store, key *crypto.Keyring) bool {
	tasks, err := st.ListTasks()
	if err != nil {
		slog.Warn("读取任务失败，跳过账号指纹回填", "err", err)
		return false
	}
	// 必须先干掉唯一索引再重算。
	// 首次回填时索引不存在，循环畅通；但重算（正是换算法版本要触发的事）时索引已经在了，
	// 循环里某一行 SetTaskIdentity 一旦撞上它只会被 continue 跳过 —— 那一行的指纹就停在
	// 旧算法的值上，而版本号照样被置成新值，下次启动不再重算。
	// 症状是"一半任务新算法、一半旧算法"，比空指纹更隐蔽（fp 非空，验收断言查不出来）。
	if _, err := st.ExecRaw(`DROP INDEX IF EXISTS uq_task_site_acct_key`); err != nil {
		slog.Warn("删除旧的唯一索引失败，继续重算", "err", err)
	}
	n, unreadable := 0, 0
	for _, t := range tasks {
		plain := make(map[string]string, len(t.Fields))
		for k, v := range t.Fields {
			p, err := key.Decrypt(t.ID, k, v)
			if err != nil {
				unreadable++
				continue
			}
			plain[k] = p
		}
		fp := server.AccountFingerprint(plain)
		if err := st.SetTaskIdentity(t.ID, t.TaskKey, t.TaskKind, fp); err != nil {
			slog.Warn("回填账号指纹失败", "taskId", t.ID, "err", err)
			continue
		}
		n++
	}
	slog.Info("已重新计算任务账号指纹", "algo", fpAlgoVersion,
		"count", n, "credUnreadable", unreadable)
	return true
}

// ensureAccountUniqueIndex 保证 (site_id, account_fp, task_key) 唯一索引存在。
//
// 每次启动都试：幂等、表只有几十行、成本可忽略。建不上不阻断启动 ——
// 老数据里"同站点两条任务、指纹都为空"（同一个无凭据站建了两次）会直接撞车，
// 这时只降级为服务层查重，把冲突组打出来让人看。
//
// **绝不自动删重复任务**：删数据必须人工确认。用户手工清完重复行后，
// 下次重启这里会自动把索引建上，不需要再动任何 setting。
func ensureAccountUniqueIndex(st *store.Store) {
	_, err := st.ExecRaw(`CREATE UNIQUE INDEX IF NOT EXISTS uq_task_site_acct_key
		ON tasks(site_id, account_fp, task_key) WHERE task_key <> ''`)
	if err == nil {
		return
	}
	// 只说"建索引失败"没法排查。能查到冲突组就打组，查不到说明失败原因是别的，原样打错误。
	if groups, cErr := st.TaskBindingConflicts(20); cErr == nil && len(groups) > 0 {
		for _, g := range groups {
			slog.Error("存在重复任务，唯一索引无法建立（需人工清理）", "conflict", g)
		}
		slog.Error("唯一索引建立失败，降级为服务层校验", "err", err, "conflictGroups", len(groups))
		return
	}
	slog.Error("唯一索引建立失败，降级为服务层校验", "err", err)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "import" {
		runImport(os.Args[2:])
		return
	}

	dataDir := flag.String("data", "./data", "数据目录")
	port := flag.String("port", "35432", "监听端口")
	dist := flag.String("dist", "./web/dist", "前端构建产物目录")
	demo := flag.Bool("demo", false, "注册示例站点（开发用）")
	// 示例规则只在开发验收时用 --rules-sample-dir 指过来加载；
	// 正常启动不加载，所以站点库仍是 341 个，不会被假域名污染。
	sampleDir := flag.String("rules-sample-dir", "", "示例规则目录（开发用，正常启动不加载）")
	// 规则库地址覆盖：只给开发/验收时指向本地 mock 仓库用，生产不传，
	// 不传时 rulesBase() 走内嵌地址，行为与接入该开关前逐字一致。
	rulesBase := flag.String("rules-base", "", "规则库地址覆盖（仅开发测试用，生产不传）")
	// sidecar 执行器的位置（S2）：默认仓库内 ../sidecar，部署时可用参数覆盖。
	// 两个都留成参数，是因为 NAS 上 node 与 sidecar 目录都不在默认位置。
	sidecarDir := flag.String("sidecar-dir", "", "sidecar 目录（含 run-task.mjs；空则用 ./sidecar）")
	sidecarNode := flag.String("sidecar-node", "node", "node 可执行文件路径")
	// 自更新用它做自检：新下载的二进制必须能打印出版本号才算可用。
	showVer := flag.Bool("version", false, "打印版本号后退出")
	flag.Parse()
	if *showVer {
		fmt.Println(version)
		return
	}

	initLogger()

	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		slog.Error("创建数据目录失败", "err", err)
		os.Exit(1)
	}

	st, err := openStore(*dataDir)
	if err != nil {
		slog.Error("打开数据库失败", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	// 上一版 起规则库地址内嵌：把老库里残留的自填地址幂等收敛到内置地址。
	// 后端任何逻辑都不再读 rulesRepo，这里保留该行只为老用户翻数据库/看日志时能理解
	// 「地址已被内置，不是丢了」。不删行、不新增 store 方法。
	if v := st.GetSetting("rulesRepo", ""); v != "" && v != rulesync.RepoHome {
		_ = st.SetSetting("rulesRepo", rulesync.RepoHome)
		slog.Info("规则库地址已固定为内置地址", "repo", rulesync.RepoHome)
	}

	key, err := crypto.LoadOrCreate(*dataDir)
	if err != nil {
		slog.Error("加载密钥失败", "err", err)
		os.Exit(1)
	}

	// v3 升级路径：store 里已经做完「快照 → 改结构」，这里接着做「回填 → 建索引」。
	backfillAccountFP(st, key)

	// 一次性纠正被重复调度污染过的「连续成功天数」：按执行记录重算成"成功过的天数"。
	if st.GetSetting("successDaysFixed", "") != "1" {
		if n, err := st.RecomputeSuccessDays(); err != nil {
			slog.Warn("重算连续成功天数失败", "err", err)
		} else {
			_ = st.SetSetting("successDaysFixed", "1")
			slog.Info("已重算连续成功天数", "tasks", n)
		}
	}

	// 「保活」并入「模拟登录」：规则里已经不再有 keepalive 任务，
	// 老库里还挂着 keepalive 的行要一起收敛，否则那些任务会变成「规则已下架」。
	// 天然幂等，每次启动跑一遍即可。
	if n, err := st.MergeKeepaliveTasks(); err != nil {
		slog.Warn("合并保活任务失败", "err", err)
	} else if n > 0 {
		slog.Info("已把保活任务并入模拟登录", "count", n)
	}

	sites.LoadSiteMeta(filepath.Join(*dataDir, "site-meta.json"))
	verifyFile := filepath.Join(*dataDir, "site-verify.json")
	sites.LoadVerify(verifyFile)
	// 首次升级到带验证状态的版本：用历史执行记录回填，
	// 否则用户打开验证页会看到“全部待验证”，而他其实早就跑通过一批了。
	if _, statErr := os.Stat(verifyFile); os.IsNotExist(statErr) {
		if last, err := st.SiteLastRuns(); err == nil {
			if n := sites.BackfillVerify(last); n > 0 {
				slog.Info("已用历史执行记录回填站点验证状态", "count", n)
			}
		}
	}
	client := netx.New()
	client.SetProxy(st.GetSetting("proxy", ""))
	base := "http://127.0.0.1:" + *port
	sites.SetBaseURL(base)

	reg := sites.NewRegistry()
	// 示例站点仅在 --demo 时注册，正常使用不出现。
	if *demo {
		reg.Register(sites.NewDemoCommunity(base, client))
	}
	// WorkBuddy 保号站点：内置 Go 内核站点，账号来自 OAuth 扫码登录（存 keyring）。
	reg.Register(sites.NewWorkBuddy(client))
	// 先注册导入的站点（通用保号），再用 rules/ 覆盖：
	// 有精准签到模板的站点，优先走模板，其余保留通用保号。
	seeds, err := sites.LoadSeeds(filepath.Join(*dataDir, "sites.json"))
	if err != nil {
		slog.Warn("读取站点定义失败", "err", err)
	}
	for _, s := range seeds {
		if s.Kind == "api" {
			reg.Register(sites.NewAPISite(s, client))
		} else {
			reg.Register(sites.NewNexusSite(s, client))
		}
	}
	// 先清掉数据目录里比包内旧的规则副本：它们在加载顺序上会覆盖包内规则，
	// 留着就会出现"升级了但规则没变"的鬼故事（且没有任何报错）。
	if n, err := sites.PruneStaleDataRules(*dataDir, []string{"./rules-extra", "./rules"}); err != nil {
		slog.Warn("清理过期规则副本失败", "err", err)
	} else if n > 0 {
		slog.Info("已清理数据目录里过期的规则副本", "count", n)
	}
	for _, s := range sites.LoadRuleDir("./rules-extra", client) {
		reg.Register(s)
	}
	for _, s := range sites.LoadRuleDir("./rules", client) {
		reg.Register(s)
	}
	// 最后加载数据目录里的规则：那是在线更新下来的，优先级最高，
	// 升级程序包时不会被自带的 rules/ 冲掉。
	updatedRules := sites.LoadRuleDir(filepath.Join(*dataDir, "rules"), client)
	for _, s := range updatedRules {
		reg.Register(s)
	}
	if len(updatedRules) > 0 {
		slog.Info("已加载在线更新的规则", "count", len(updatedRules))
	}
	// 用户 AI 生成的规则（user_rules/）优先级最高：最后注册，覆盖内置与在线规则。
	// 同 id 冲突打警告 —— 那是用户亲自确认过的草稿。热加载（reloadRules）
	// 按同样的顺序注册（server/rules.go registerUserRules），两条路径保持一致。
	userRules := sites.LoadRuleDir(filepath.Join(*dataDir, "user_rules"), client)
	for _, s := range userRules {
		if rs, ok := s.(*sites.RuleSite); ok {
			rs.SetSource("user_ai")
		}
		if _, exists := reg.Get(s.Info().ID); exists {
			slog.Warn("user_rules 规则覆盖既有规则", "rule", s.Info().ID)
		}
		reg.Register(s)
	}
	if len(userRules) > 0 {
		slog.Info("已加载用户 AI 生成的规则", "count", len(userRules))
	}
	// Rousi（PeerGo）用 Go 内核实现覆盖规则库里的同名站点：规则版打 /attendance.php，
	// 而 PeerGo 是 SPA、该路径只返回骨架页，规则版本身跑不通。
	// 必须放在规则加载之后注册 —— Registry 是 map 赋值，后注册的覆盖先注册的。
	reg.Register(sites.NewRousi(client))
	// 示例规则：只有显式给了目录才加载，绝不进正式站点库。
	if *sampleDir != "" {
		samples := sites.LoadRuleDir(*sampleDir, client)
		for _, s := range samples {
			reg.Register(s)
		}
		slog.Info("已加载示例规则（开发用）", "count", len(samples), "dir", *sampleDir)
	}
	slog.Info("站点加载完成", "count", len(reg.All()), "imported", len(seeds))

	// 浏览器能力（P0）：懒启动、默认关闭。
	//
	// 即使设置里关着也把 driver 建出来并注入：这样用户在设置页打开开关后
	// 不用重启进程就能生效（gate 每次执行时读 setting）。driver 自身不启动任何进程，
	// 第一次真正需要浏览器时才拉 Chromium。
	browserDriver := browser.New(browser.Options{})
	defer browserDriver.Close()
	browserRunner := &browserGate{st: st, d: browserDriver}
	// sidecar 执行器：与 browser 并存不合并（s2-tasks.md 的边界）。
	// Root 指向仓库里的 sidecar 目录；部署时按 --sidecar-dir 覆盖。
	sidecarRoot := *sidecarDir
	if sidecarRoot == "" {
		sidecarRoot = "sidecar"
	}
	sidecarRunner := &sidecarGate{st: st, d: sidecar.New(sidecar.Config{
		NodePath: *sidecarNode,
		Root:     sidecarRoot,
		Logf:     func(f string, a ...any) { slog.Info(fmt.Sprintf(f, a...)) },
	})}
	// 规则站点的公共配置：执行器 + 失败自愈开关。
	// 抽成一个函数是为了让"注册"和"配好"始终成对发生 ——
	// 热更新（reloadRules）会重建 RuleSite 实例，必须用同一个函数重新贴一遍。
	setupRuleSite := func(rs *sites.RuleSite) {
		rs.SetBrowserRunner(browserRunner)
		rs.SetSidecarRunner(sidecarRunner)
		// 失败自愈开关：每次执行现读设置，设置页改完立刻生效。
		rs.SetAutoFallbackBrowser(func() bool {
			return st.GetSetting("autoFallbackBrowser", "true") != "false"
		})
	}
	for _, s := range reg.All() {
		if rs, ok := s.(*sites.RuleSite); ok {
			setupRuleSite(rs)
		}
	}

	sch := scheduler.New(st, reg, key, *dataDir)
	sch.Start(context.Background())
	startCloudSync(context.Background(), st, sch)
	sch.StartDigest(context.Background())

	// 启动清理一次，之后每 6 小时按保留天数清一次旧日志。
	go func() {
		purge := func() {
			days, _ := strconv.Atoi(st.GetSetting("logRetention", "30"))
			if n, err := st.PurgeOldRuns(days); err == nil && n > 0 {
				slog.Info("清理过期执行记录", "rows", n)
			}
		}
		purge()
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for range t.C {
			purge()
		}
	}()

	server.StartHealthCheck(*dataDir, func(id string) (string, bool) {
		st, ok := reg.Get(id)
		if !ok {
			return "", false
		}
		info := st.Info()
		// Go 内核站点（workbuddy / rousi）不走首页可达性判断：首页活着不代表接口活着，
		// 反之亦然；它们只由真实执行结果说话。
		if info.Kind == "go" {
			return "", false
		}
		if len(info.AllowedHosts) > 0 {
			return info.AllowedHosts[0], true
		}
		// 没声明固定域名的，退而用站点地址的主机名；模板占位符（{{...}}）跳过。
		if u, err := url.Parse(strings.TrimSpace(info.URL)); err == nil && u.Hostname() != "" &&
			!strings.Contains(u.Hostname(), "{{") {
			return u.Hostname(), true
		}
		return "", false
	}, func() []string {
		all := reg.All()
		ids := make([]string, 0, len(all))
		for _, s := range all {
			ids = append(ids, s.Info().ID)
		}
		return ids
	})

	rulesSvc := rulesync.New(client, *dataDir, ".")
	upd := updater.New(updateMetaURL, version, *dataDir)
	// 记下"正在运行的二进制在哪"，自更新替换的就是这个文件。
	// 拿不到（例如 go run）就让 CanApply=false，前端只提示不提供升级按钮。
	if self, err := os.Executable(); err == nil {
		if rp, err2 := filepath.EvalSymlinks(self); err2 == nil {
			self = rp
		}
		upd.BinPath = self
		upd.SelfTest = func(path, want string) error {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, path, "--version").Output()
			if err != nil {
				return err
			}
			got := strings.TrimSpace(string(out))
			if got != want {
				return fmt.Errorf("自检版本不符：期望 %s，实际 %s", want, got)
			}
			return nil
		}
	}
	srv := server.New(st, reg, sch, key, upd, client, *dataDir, *dist, version, rulesSvc)
	// 热更新会重建 RuleSite：把同一个配置函数交给 server，
	// 让 reloadRules 注册新实例时也贴上执行器与失败自愈开关。
	srv.SetRuleSetup(setupRuleSite)
	// sidecar 能力块：只做便宜检查（设置开关 + node/清单存在），不真起进程
	srv.SetSidecarCaps(func(ctx context.Context) (bool, string) {
		return sidecarRunner.Available(ctx)
	})
	// 真自检只给 ?probe=1 用：设置页「重新检测」按钮，用户决定什么时候付这 2 秒
	srv.SetSidecarProbe(func(ctx context.Context) (bool, string, string) {
		return sidecarRunner.Probe(ctx)
	})
	srv.SetBrowserProbe(browserDriver.ForceProbe)
	srv.SetBrowserCaps(func(ctx context.Context) (bool, string, string, string) {
		if !browserRunner.enabled() {
			return false, "", "", "browser_disabled"
		}
		return browserDriver.Capability(ctx)
	})

	// 规则库地址覆盖（仅开发）：必须在 server.New 之后、任何联网动作之前设置，
	// 这样 manifest 与规则文件两处都走覆盖后的地址。
	if *rulesBase != "" {
		server.SetRulesBaseOverride(*rulesBase)
		slog.Warn("规则库地址已被命令行覆盖，仅限开发测试", "base", *rulesBase)
	}

	// 站点后来升级成 tasks[] 时，把对不上的老任务改绑到新的默认任务。
	// 只改绑定，不动用户的时段/次数/启停/凭据。
	// 放在 fp 回填（backfillAccountFP）之后：改绑要写 task_key，
	// 而唯一索引的重复判定依赖 account_fp 已经填好。
	if rebound, refreshed := srv.SyncTaskBindings(); refreshed > 0 {
		slog.Info("任务绑定同步完成", "rebound", rebound, "kindRefreshed", refreshed)
	}

	// 规则每日比对：只查不落库，有差异记为「待应用」，等用户点「立即更新」才落盘。
	// 首轮延迟 45 秒避开启动高峰，之后每 20 分钟醒一次；函数内部有日界守卫，
	// 同一天第二次及以后的调用只读一行 setting 就返回，实际每自然日只联网一次。
	go func() {
		time.Sleep(45 * time.Second)
		for {
			srv.RunDailyRulesCheck()
			time.Sleep(20 * time.Minute)
		}
	}()

	// 程序自更新：每天在凌晨的随机时刻静默检查一次，有新版就下载校验并替换。
	// 随机是为了避免所有用户的 NAS 在同一秒去打 GitHub。
	// 只在 Linux（fnOS）上跑：Windows 是开发机，替换 exe 没有意义。
	//
	// 每一轮都重新读 settings.autoUpdate：开关在设置页随时能改，改完下一轮就生效，
	// 不用重启进程。关着的时候跳过检查（也不记错误日志 —— 没检查就没有失败）。
	if runtime.GOOS == "linux" && upd.BinPath != "" {
		go func() {
			for {
				time.Sleep(untilRandomHour())
				if st.GetSetting("autoUpdate", "false") != "true" {
					slog.Debug("自动更新已关闭，跳过本轮检查")
					continue
				}
				info := upd.Check(context.Background())
				if !info.HasUpdate {
					if info.Error != "" {
						slog.Warn("自动更新检查失败", "err", info.Error)
					}
					continue
				}
				slog.Info("发现新版本，开始静默更新", "from", version, "to", info.Latest)
				staged, _, err := upd.Stage(context.Background())
				if err != nil {
					slog.Warn("自动更新失败，保持当前版本", "err", err)
					continue
				}
				if err := upd.Apply(staged); err != nil {
					slog.Warn("自动更新替换失败", "err", err)
					continue
				}
				slog.Info("已切换到新版本，进程即将重启", "to", info.Latest)
				time.Sleep(500 * time.Millisecond)
				os.Exit(0)
			}
		}()
	}

	// 飞牛的应用名：manifest 里是常量 renwutong，这里仍读环境变量兜底 ——
	// 将来改 appname 时 socket 名与前缀会自动跟上，不用回来改代码。
	appName := strings.TrimSpace(os.Getenv("TRIM_APPNAME"))
	if appName == "" {
		appName = "renwutong"
	}
	// 飞牛统一网关用 /app/{appname} 前缀转发进来，而所有路由都注册在根路径上。
	// 剥掉前缀再交给路由；直连端口访问（没有前缀）原样通过。
	// 两条通道（TCP 与 socket）共用这一个 handler，前缀兼容对两者同时生效。
	gatewayHandler := gatewayPrefixHandler(srv.Handler(), "/app/"+appName)

	httpSrv := &http.Server{
		Addr:              "0.0.0.0:" + *port,
		Handler:           gatewayHandler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// 飞牛统一网关：网关进程通过 $TRIM_APPDEST/{appname}.sock 访问应用，
	// 这样手机 APP 能复用飞牛的登录态和 HTTPS 域名访问（直连端口在 APP 里不通）。
	// 非飞牛环境（本地 go run / 测试）没有这个环境变量，静默跳过。
	//
	// 用**同一个** httpSrv（同一套 Handler）：两条入口共用一个路由表，
	// 不会出现"socket 上少挂了某个接口"这种双份维护的坑。
	gatewaySock := ""
	if appDest := strings.TrimSpace(os.Getenv("TRIM_APPDEST")); appDest != "" {
		sockPath := filepath.Join(appDest, appName+".sock")
		// 上次异常退出（kill -9 / OOM）可能留下死 socket 文件，先清掉否则 Listen 会失败。
		_ = os.Remove(sockPath)
		if ln, err := net.Listen("unix", sockPath); err != nil {
			// 网关挂了不影响直连端口：降级成 warn，不退出进程。
			slog.Warn("统一网关 socket 监听失败（不影响端口访问）", "path", sockPath, "err", err)
		} else {
			// 网关进程与 app 的 uid 不同，必须放开写权限，否则网关连不上。
			if err := os.Chmod(sockPath, 0o666); err != nil {
				slog.Warn("socket 权限设置失败", "path", sockPath, "err", err)
			}
			gatewaySock = sockPath
			slog.Info("统一网关 socket 已就绪", "path", sockPath)
			go func() {
				if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
					slog.Warn("网关 socket 服务退出", "err", err)
				}
			}()
		}
	}

	go func() {
		slog.Info("服务已启动", "addr", httpSrv.Addr, "version", version)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("服务异常退出", "err", err)
			os.Exit(1)
		}
	}()

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	<-ch
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	// socket 文件在进程退出时清理。
	// **不用 defer**：defer 写在上面那个 if 块里会在块结束时立刻执行（socket 刚建好就被删）。
	// 放在 Shutdown 之后手动删，才是"进程真正要退出时"清理。
	if gatewaySock != "" {
		_ = os.Remove(gatewaySock)
	}
	slog.Info("已退出")
}

// hasPathPrefix 判断 path 是否以 prefix 开头，且**边界完整**。
//
// 不能直接用 strings.HasPrefix：那样 /app/renwutongx 也会被当成 /app/renwutong 命中，
// 结果是别的应用的请求被我们剥掉前缀后错路由进来（500/404 乱飞）。
// 要求下一个字符是 "/" 或路径正好等于 prefix，才算命中。
func hasPathPrefix(path, prefix string) bool {
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	if len(path) == len(prefix) {
		return true
	}
	return path[len(prefix)] == '/'
}

// gatewayPrefixHandler 剥掉飞牛网关带来的 /app/{appname} 前缀。
//
// 三件事都必须对，否则手机 APP 上要么 404 一片、要么白屏：
//  1. 边界完整匹配：/app/renwutongx 不能当成我们的前缀（见 hasPathPrefix）
//  2. 精确命中前缀（无尾斜杠）时 **302 到 prefix+"/"**：
//     页面在 /app/renwutong 时，index.html 里的相对资源 ./assets/x.js 会被浏览器
//     解析成 /app/assets/x.js（丢掉 renwutong 这层）→ 网关不认这个前缀 → 白屏。
//     补一个尾斜杠，相对路径才会解析成 /app/renwutong/assets/x.js。
//  3. 用 Clone 改副本，不就地改 r：http.Server 可能复用 request。
func gatewayPrefixHandler(base http.Handler, prefix string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hasPathPrefix(r.URL.Path, prefix) {
			base.ServeHTTP(w, r)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, prefix)
		if rest == "" {
			// 精确命中前缀（无尾斜杠）：补斜杠，让页面里的相对资源带上前缀。
			http.Redirect(w, r, prefix+"/", http.StatusFound)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = rest
		// RawPath 同步剥前缀，否则 %2F 这类编码路径会绕过路由匹配。
		if r.URL.RawPath != "" {
			r2.URL.RawPath = strings.TrimPrefix(r.URL.RawPath, prefix)
		}
		base.ServeHTTP(w, r2)
	})
}

func runImport(args []string) {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	backup := fs.String("backup", "", "PT-Depiler 备份 zip 路径")
	dataDir := fs.String("data", "./data", "数据目录")
	_ = fs.Parse(args)
	if *backup == "" {
		fmt.Println("用法: renwutong import --backup <备份.zip> [--data ./data]")
		os.Exit(1)
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		fmt.Println("创建数据目录失败:", err)
		os.Exit(1)
	}

	st, err := openStore(*dataDir)
	if err != nil {
		fmt.Println("打开数据库失败:", err)
		os.Exit(1)
	}
	defer st.Close()
	key, err := crypto.LoadOrCreate(*dataDir)
	if err != nil {
		fmt.Println("加载密钥失败:", err)
		os.Exit(1)
	}

	res, err := importer.ImportPTD(*backup)
	if err != nil {
		fmt.Println("解析备份失败:", err)
		os.Exit(1)
	}

	// 合并站点定义（按 ID 覆盖），写盘前剔除任何凭据字段。
	seedPath := filepath.Join(*dataDir, "sites.json")
	existing, _ := sites.LoadSeeds(seedPath)
	merged := map[string]sites.SiteSeed{}
	for _, s := range existing {
		merged[s.ID] = s
	}
	for _, s := range res.Seeds {
		merged[s.ID] = s
	}
	final := make([]sites.SiteSeed, 0, len(merged))
	for _, s := range merged {
		final = append(final, s)
	}
	if err := sites.SaveSeeds(seedPath, final); err != nil {
		fmt.Println("写入站点定义失败:", err)
		os.Exit(1)
	}

	tasks, _ := st.ListTasks()
	have := map[string]bool{}
	for _, t := range tasks {
		have[t.SiteID] = true
	}

	created, skipped, noCred := 0, 0, 0
	for _, seed := range res.Seeds {
		if have[seed.ID] {
			skipped++
			continue
		}
		fields := res.Credentials[seed.ID]
		if len(fields) == 0 {
			noCred++
		}
		id, err := st.CreateTask(seed.ID, seed.Name, "default", "", "",
			1, false, "daily", "03:00", "05:00", map[string]string{}, 0, "")
		if err != nil {
			skipped++
			continue
		}
		enc := map[string]string{}
		for k, v := range fields {
			if e, err := key.Encrypt(id, k, v); err == nil {
				enc[k] = e
			}
		}
		if len(enc) > 0 {
			_ = st.UpdateTaskFields(id, enc)
		}
		next, day := scheduler.NextRunAt("03:00", "05:00", time.Now(), 1, 0)
		_ = st.FinishRun(id, "", "", next, day, 0)
		created++
	}

	fmt.Printf("导入完成：站点 %d 个，新建任务 %d 个，已存在跳过 %d 个\n", len(res.Seeds), created, skipped)
	if noCred > 0 {
		fmt.Printf("其中 %d 个任务缺少凭据，需要到「我的任务 → 编辑」补填\n", noCred)
	}
	for _, w := range res.Warnings {
		fmt.Println("  ·", w)
	}
	fmt.Printf("凭据已用本机主密钥加密写入数据库；%s 只含站点地址与名称，不含任何凭据。\n", seedPath)
}

// initLogger 初始化全局日志器。
//
// fnOS 把 stdout 重定向到 app.log，默认的 slog 文本格式足够；这里显式固定级别为 Info：
// 日常噪声（每 20 分钟一轮的规则比对空转等）走 Debug，默认不落盘，
// 排障时用 RWT_LOG_LEVEL=debug 打开。
func initLogger() {
	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(os.Getenv("RWT_LOG_LEVEL"))) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level})))
}

// startCloudSync 按设置周期自动同步 CookieCloud，每小时看一次是否到点。
//
// 与 scheduler.StartCloudSync 的区别只在一条守卫：设置里打开了开关、但服务器地址或 KEY
// 为空时，直接跳过并且**不写 lastSync**（写了就会被当成同步成功），同时每天最多提醒一次。
// 线上曾因为空配置每小时报一次错、累计 577 行；配置不完整是用户要去设置页处理的事，
// 提醒一次就够了，剩下的交给"配置完整后自然开始同步"。
func startCloudSync(ctx context.Context, st *store.Store, sch *scheduler.Scheduler) {
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		time.Sleep(30 * time.Second)
		var lastWarn time.Time
		for {
			// 周期为 off 只跳过本轮、不退出：设置页改了周期要能生效。
			cron := st.GetSetting("cookiecloudCron", "off")
			if cron != "off" && cron != "" && !cookiecloud.Configured(st.GetSetting("cookiecloudServer", ""), st.GetSetting("cookiecloudKey", "")) {
				if time.Since(lastWarn) >= 24*time.Hour {
					lastWarn = time.Now()
					slog.Warn(cookiecloud.ErrNotConfigured.Error())
				}
			} else if cron != "off" && cron != "" && dueForCloudSync(st, cron) {
				n, err := sch.SyncFromCloud()
				if err != nil {
					slog.Warn("CookieCloud 自动同步失败", "err", err)
				} else {
					slog.Info("CookieCloud 自动同步完成", "updated", n)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// dueForCloudSync 判断按 cron（daily / weekly）与上次同步时间，现在是否该同步。
func dueForCloudSync(st *store.Store, cron string) bool {
	var interval time.Duration
	switch cron {
	case "daily":
		interval = 24 * time.Hour
	case "weekly":
		interval = 7 * 24 * time.Hour
	default:
		return false
	}
	var last int64
	fmt.Sscanf(st.GetSetting("cookiecloudLastSync", "0"), "%d", &last)
	return time.Now().Unix()-last >= int64(interval.Seconds())
}

// untilRandomHour 睡到当天凌晨的随机时刻（02:10–05:10）。
// 固定时刻会让所有 NAS 在同一秒去打 GitHub，随机开窗既能分散压力，
// 又保证"每天一次"落在用户不用机的时候。
func untilRandomHour() time.Duration {
	now := time.Now()
	base := time.Date(now.Year(), now.Month(), now.Day(), 2, 10, 0, 0, now.Location())
	spread := time.Duration(rand.Int63n(int64(3 * time.Hour)))
	target := base.Add(spread)
	if !target.After(now) {
		target = target.Add(24 * time.Hour)
	}
	return time.Until(target)
}

// browserGate 把"设置里有没有开"这层判断挡在 driver 前面。
//
// 为什么不在启动时按 setting 决定注入 nil：那样用户改了开关必须重启进程才生效，
// 而设置页的开关本来就应该即时生效。每次执行读一次 setting 的成本可以忽略
// （单条 SQL，且只在需要浏览器的步骤上读）。
// sidecarGate 把"设置里有没有开"这层判断挡在 driver 前面（与 browserGate 同形）。
//
// 不在启动时按 setting 决定注入 nil 的理由同 browserGate：设置页的开关应当即时生效，
// 不该要求重启进程。
type sidecarGate struct {
	st *store.Store
	d  *sidecar.Driver
}

func (g *sidecarGate) enabled() bool {
	return g.st.GetSetting("sidecarEnabled", "false") == "true"
}

// Probe 透传给 driver；未启用时直接回 sidecar_disabled（不去起进程）。
func (g *sidecarGate) Probe(ctx context.Context) (bool, string, string) {
	if !g.enabled() {
		return false, "sidecar_disabled", ""
	}
	return g.d.Probe(ctx)
}

func (g *sidecarGate) Available(ctx context.Context) (bool, string) {
	if !g.enabled() {
		return false, "sidecar_disabled"
	}
	return g.d.Available(ctx)
}

// RunStep 未启用时直接回 sidecar_disabled（EnvBlocked=true），
// 让任务在列表里显示成"环境未就绪"而不是"失败"。
func (g *sidecarGate) RunStep(ctx context.Context, spec sites.SidecarSpec, vars map[string]string) (sites.SidecarResult, error) {
	if !g.enabled() {
		return sites.SidecarResult{}, &sites.SidecarError{
			Reason: "sidecar_disabled", Kind: "unclassified",
			Msg: "sidecar 未启用（设置 → 任务执行 里打开）",
		}
	}
	return g.d.RunStep(ctx, spec, vars)
}

type browserGate struct {
	st *store.Store
	d  *browser.Driver
}

func (g *browserGate) enabled() bool {
	return g.st.GetSetting("browserEnabled", "false") == "true"
}

func (g *browserGate) Available(ctx context.Context) (bool, string) {
	if !g.enabled() {
		return false, "browser_disabled"
	}
	return g.d.Available(ctx)
}

func (g *browserGate) RunStep(ctx context.Context, spec sites.BrowserSpec, vars map[string]string, cookies []*http.Cookie) (sites.BrowserResult, error) {
	if !g.enabled() {
		return sites.BrowserResult{}, &sites.BrowserError{
			Reason: "browser_disabled",
			Msg:    "浏览器能力未启用，请到设置页打开",
		}
	}
	return g.d.RunStep(ctx, spec, vars, cookies)
}
