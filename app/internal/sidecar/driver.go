// Package sidecar 是 sidecar 执行器（stdio 方案）的 Go 侧实现。
//
// 传输方式是**每次 spawn 一个 CLI**（`node run-task.mjs --task -`）：stdin 送 task.json，
// stdout 收 NDJSON。不做常驻 HTTP —— 常驻方案要把进程组回收、端口、token、并发闸
// 再实现一遍，等于把 S1 已验证的东西重新变成未验证的（见 s2-tasks.md 决策 0）。
//
// 本包的三条硬约束（team-lead 附的批准条件，不是"建议"）：
//  1. **并发闸 = 2**，超出**阻塞排队**而不是拒绝：调度器同时放 10 个到点就是 10 个 Chromium。
//     排队超时落 `sidecar_busy`（容量类：不重试、不计失败、不推送）。
//  2. **杀子进程必须杀整组**：`SysProcAttr{Setpgid:true}` + `syscall.Kill(-pid, SIGKILL)`。
//     主程序被 kill -9 时，子进程自己的 `process.on('exit')` 不会执行 ——
//     只杀主进程会留下 Chromium（S1 已实测过）。
//  3. 回退触发条件只记录、不实现：**若单日浏览器任务 > 200 次或平均排队 > 60 s，
//     才考虑改常驻 HTTP+SSE**（见 sidecar-plan.md §2.3）。没有量化条件的"要不要改"
//     最后都会变成偏好之争，所以写在这里而不是只写进文档。
//
// 两个"不这么写就一定卡死"的点，别在重构时删掉：
//   · 超时时长在 `scanner.Scan()` 里是**等不到的** —— 子进程不说话时 Scan 永久阻塞，
//     任何"读完再判断超时"的写法都会退化成"等子进程自己说话"。所以必须有
//     ctx.Done() → killGroup 的看门狗。
//   · 读到终态行就停读，否则管道写满会把子进程卡死（契约要求）。
package sidecar

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"renwutong/internal/sites"
)

// MaxConcurrent 是同时允许在跑的 sidecar 进程数（决策 0 约束 1）。
//
// 2 的依据：单核跑一个 Chromium 峰值 ~430 MB，2 个 ~860 MB，6 核/32 GB 的 NAS 有余量；
// 再多就是拿内存换一点点吞吐，不值。
const MaxConcurrent = 2

// defaultRunTimeout 是单次 run 的总预算上限（含排队以外的执行时间）。
// 调度器另有 120s 的上层超时，这里只防"脚本卡死不退"。
const defaultRunTimeout = 120 * time.Second

// maxNDJSONLine 是单行 NDJSON 的上限：`html.combined` 可达 512 KB，
// 默认 64 KB 的 scanner buffer 会直接报 "token too long"（S1 契约 §2.2）。
const maxNDJSONLine = 2 * 1024 * 1024

// Config 是 Driver 的装配参数。
type Config struct {
	// NodePath node 可执行文件；空则用 PATH 里的 node。
	NodePath string
	// Root sidecar 目录（含 run-task.mjs 与 scripts/）；空则不可用。
	Root string
	// Timeout 单次 run 上限；0 用 defaultRunTimeout。
	Timeout time.Duration
	// Logf 日志输出（默认丢弃）。**stderr 会先脱敏再交给它**。
	Logf func(format string, args ...any)
}

// Driver 实现 sites.SidecarRunner。
type Driver struct {
	cfg Config
	sem chan struct{}
}

// New 构造 Driver。sem 在构造时创建，保证进程内全局并发不超过 MaxConcurrent。
func New(cfg Config) *Driver {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultRunTimeout
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.NodePath == "" {
		cfg.NodePath = "node"
	}
	return &Driver{cfg: cfg, sem: make(chan struct{}, MaxConcurrent)}
}

// Available 报告能否跑 sidecar：node 可执行 + run-task.mjs 与 manifest 存在。
//
// 只做**便宜**的检查，不真起进程：真跑一次要 1.8–2.0 s，放进 /api/overview 的轮询里
// 会把首页拖慢。真正不可用（依赖没装、HOME 不可写）会在 RunStep 里以
// `playwright_missing` / `browser_home_unwritable` 的形式报出来，那些码是环境类。
func (d *Driver) Available(ctx context.Context) (bool, string) {
	if strings.TrimSpace(d.cfg.Root) == "" {
		return false, "sidecar_unavailable"
	}
	if _, err := os.Stat(d.cfg.Root + "/run-task.mjs"); err != nil {
		return false, "sidecar_unavailable"
	}
	if _, err := os.Stat(d.cfg.Root + "/scripts/manifest.json"); err != nil {
		return false, "script_not_whitelisted"
	}
	if _, err := exec.LookPath(d.cfg.NodePath); err != nil {
		return false, "node_missing"
	}
	return true, ""
}

// RunStep 跑一个脚本。
//
// 返回值语义：error 只表示"sidecar 这条路走不通"（起不来/超时/脚本自己报错），
// 业务判定仍由 runSteps 用 Body 走 judgeAll —— 判定权不外移。
func (d *Driver) RunStep(ctx context.Context, spec sites.SidecarSpec, vars map[string]string) (sites.SidecarResult, error) {
	start := time.Now()
	if err := d.acquire(ctx, spec.Timeout()); err != nil {
		return sites.SidecarResult{}, err
	}
	defer func() { <-d.sem }()

	if waited := time.Since(start); waited > 500*time.Millisecond {
		// 排队必须可见：不给这条日志，用户看到的就是"任务卡住不动"
		d.cfg.Logf("sidecar 排队等待 %d ms 后开始（并发上限 %d）", waited.Milliseconds(), MaxConcurrent)
	}

	task, err := buildTask(spec, vars)
	if err != nil {
		return sites.SidecarResult{}, err
	}
	return d.runOnce(ctx, task, spec)
}

// acquire 拿并发许可；拿不到就**阻塞排队**（不是拒绝）。
// 排队本身受 ctx 与 spec 超时双重约束：到点回 `sidecar_busy`（容量类，不算任务失败）。
func (d *Driver) acquire(ctx context.Context, budget time.Duration) error {
	select {
	case d.sem <- struct{}{}:
		return nil
	default:
	}
	wait := d.cfg.Timeout
	if budget > 0 && budget < wait {
		wait = budget
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case d.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return &sites.SidecarError{Reason: "sidecar_timeout", Kind: "unclassified", Msg: "排队时执行被取消"}
	case <-timer.C:
		return &sites.SidecarError{
			Reason: "sidecar_busy", Kind: "unclassified",
			Msg: fmt.Sprintf("sidecar 排队超过 %d ms（并发上限 %d），本次未执行", wait.Milliseconds(), MaxConcurrent),
		}
	}
}

// taskPayload 与 s1-cli-contract.md §1.1 对齐。凭据只在内存里，随 stdin 送进去。
type taskPayload struct {
	RunID        string            `json:"runId"`
	Script       taskScriptRef     `json:"script"`
	Vars         map[string]string `json:"vars"`
	AllowedHosts []string          `json:"allowedHosts,omitempty"`
	TimeoutMs    int               `json:"timeoutMs,omitempty"`
	Headless     bool              `json:"headless"`
	Screenshot   string            `json:"screenshot"`
}

type taskScriptRef struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

func buildTask(spec sites.SidecarSpec, vars map[string]string) (taskPayload, error) {
	if strings.TrimSpace(spec.ID) == "" {
		return taskPayload{}, &sites.SidecarError{Reason: "script_invalid", Kind: "unclassified", Msg: "缺少 script.id"}
	}
	version := strings.TrimSpace(spec.Version)
	if version == "" {
		version = "1.0.0"
	}
	clean := make(map[string]string, len(vars))
	for k, v := range vars {
		clean[k] = v
	}
	return taskPayload{
		RunID:        fmt.Sprintf("go-%d", time.Now().UnixNano()),
		Script:       taskScriptRef{ID: spec.ID, Version: version},
		Vars:         clean,
		AllowedHosts: spec.AllowedHosts,
		TimeoutMs:    spec.TimeoutMs,
		Headless:     true,
		Screenshot:   "off",
	}, nil
}

// ndjsonLine 只解析我们关心的字段（其余原样忽略，避免契约加字段就改解析器）。
type ndjsonLine struct {
	Type    string `json:"type"`
	Reason  string `json:"reason"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Name    string `json:"name"`
	Status  *int   `json:"status"`
	URL     string `json:"url"`
	HTML    *struct {
		Combined string `json:"combined"`
	} `json:"html"`
	Cookies []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"cookies"`
	Data map[string]any `json:"data"`
}

func (d *Driver) runOnce(ctx context.Context, task taskPayload, spec sites.SidecarSpec) (sites.SidecarResult, error) {
	budget := d.cfg.Timeout
	if t := spec.Timeout(); t > 0 && t < budget {
		budget = t
	}
	runCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	cmd := exec.Command(d.cfg.NodePath, "run-task.mjs", "--task", "-")
	cmd.Dir = d.cfg.Root
	// 约束 2：自成进程组（平台相关实现见 proc_unix.go / proc_windows.go）。
	setPgid(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return sites.SidecarResult{}, &sites.SidecarError{Reason: "sidecar_unavailable", Msg: "创建 stdin 管道失败：" + err.Error()}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return sites.SidecarResult{}, &sites.SidecarError{Reason: "sidecar_unavailable", Msg: "创建 stdout 管道失败：" + err.Error()}
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return sites.SidecarResult{}, &sites.SidecarError{Reason: "sidecar_unavailable", Msg: "创建 stderr 管道失败：" + err.Error()}
	}

	if err := cmd.Start(); err != nil {
		reason := "sidecar_unavailable"
		if errors.Is(err, exec.ErrNotFound) {
			reason = "node_missing"
		}
		return sites.SidecarResult{}, &sites.SidecarError{Reason: reason, Msg: "启动 sidecar 失败：" + err.Error()}
	}
	pid := cmd.Process.Pid
	// 看门狗：ctx 到点就整组杀。**必须有** —— 读 stdout 的循环在子进程不说话时会一直阻塞，
	// 若只在循环之后检查超时，卡死的脚本会把整轮拖到调度器 120s 才结束（已实测过一次）。
	watchDone := make(chan struct{})
	go func() {
		select {
		case <-runCtx.Done():
			killGroup(pid)
		case <-watchDone:
		}
	}()
	defer close(watchDone)
	// 任何返回路径都保证整组回收：主程序被 kill -9 时子进程的 exit 钩子不会执行，
	// 所以"父进程主动杀"必须是兜底而非补充。
	defer killGroup(pid)

	// stdin：写完立刻关，sidecar 侧 await readStdin() 才会结束
	go func() {
		defer stdin.Close()
		_ = json.NewEncoder(stdin).Encode(task)
	}()

	// stderr：脱敏后进主程序日志（cookie/token 一类的值不能落到日志里）
	go func() {
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 64*1024), maxNDJSONLine)
		for sc.Scan() {
			d.cfg.Logf("sidecar: %s", maskSecrets(sc.Text()))
		}
	}()

	result := sites.SidecarResult{}
	var terminal error
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), maxNDJSONLine) // 契约：单行可达 512 KB
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec ndjsonLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			// 一行脏数据不该让整轮失败：记日志继续读（契约要求 stdout 纯 NDJSON，
			// 出现脏行说明有 bug，但丢掉终态行会让用户完全看不到结果）。
			d.cfg.Logf("sidecar 输出了非 JSON 行（已跳过）：%s", maskSecrets(line))
			continue
		}
		switch rec.Type {
		case "start":
			d.cfg.Logf("sidecar 就绪：%s", maskSecrets(line))
		case "step":
			// 进度走既有通道，不自造：/api/live 的 step 就是靠它。
			sites.ReportProgress(runCtx, rec.Name)
		case "log":
			d.cfg.Logf("sidecar[log]: %s", maskSecrets(rec.Message))
		case "result":
			result = sites.SidecarResult{
				URL:    rec.URL,
				Body:   bodyOf(rec),
				Status: statusOf(rec),
				Data:   flatData(rec.Data),
			}
			for _, c := range rec.Cookies {
				result.Cookies = append(result.Cookies, &sites.CookiePair{Name: c.Name, Value: c.Value})
			}
		case "error":
			terminal = &sites.SidecarError{Reason: rec.Reason, Kind: rec.Kind, Msg: rec.Message}
		}
		if result.Body != "" || terminal != nil {
			// 读到终态就停止读：继续读会让管道写满、把子进程卡死（契约明确要求）。
			break
		}
	}

	// 等进程退出；超时则整组杀（约束 2）
	waitErr := waitWithTimeout(cmd, runCtx)
	if runCtx.Err() != nil {
		killGroup(pid)
		return sites.SidecarResult{}, &sites.SidecarError{
			// kind 用 unclassified：这是**整次执行**超时，不是某次 goto 到点。
			// 混用 nav_timeout 会让"按 kind 统计失败原因"把所有整次超时算成导航问题。
			Reason: "sidecar_timeout", Kind: "unclassified",
			Msg: fmt.Sprintf("sidecar 超过 %d ms 未结束，已回收进程组", budget.Milliseconds()),
		}
	}
	if terminal != nil {
		return sites.SidecarResult{}, terminal
	}
	if waitErr != nil {
		return sites.SidecarResult{}, &sites.SidecarError{
			Reason: "internal_error", Kind: "unclassified",
			Msg: "sidecar 异常退出：" + waitErr.Error(),
		}
	}
	if result.Body == "" {
		return sites.SidecarResult{}, &sites.SidecarError{
			Reason: "internal_error", Kind: "unclassified",
			Msg: "sidecar 没有输出 result 行（可能崩溃或被 kill）",
		}
	}
	return result, nil
}

// waitWithTimeout 等子进程退出，同时尊重 ctx（ctx 到点由调用方整组杀）。
func waitWithTimeout(cmd *exec.Cmd, ctx context.Context) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func bodyOf(rec ndjsonLine) string {
	if rec.HTML == nil {
		return ""
	}
	return rec.HTML.Combined
}

func statusOf(rec ndjsonLine) int {
	if rec.Status == nil {
		return 0
	}
	return *rec.Status
}

// flatData 把 result.data 的任意值压成字符串（契约 §2.3：只作 result[] 抽取的补充来源）。
func flatData(in map[string]any) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = fmt.Sprint(v)
	}
	return out
}

// secretHeaderRe 先处理"整行都是凭据"的形状：`Authorization: Bearer xxx` 的密钥在第二段，
// 只遮蔽第一个 token 会留下 `Bearer` 后面的真实凭据。
var secretHeaderRe = regexp.MustCompile(`(?i)\b(authorization)\s*[:=]\s*.*$`)

// secretPairRe 处理 `key=value` / `"key":"value"` 两种常见写法。
// 键名带可选引号（JSON 里是 `"token": "x"`），值支持三种：双引号串、单引号串、非空白非分号串。
var secretPairRe = regexp.MustCompile(
	`(?i)("?(?:cookie|cookies|token|pass(?:word)?|secret|session)"?\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s;]+)`)

// maskSecrets 把 stderr 里形如 `cookie=xxx` / `"token":"xxx"` 的值替换成 ***。
//
// 与 sidecar 侧同一口径（契约 §6）：stderr 允许自由文本，但**必须脱敏**。
// 只做"键名命中就遮蔽"这一条，不做更聪明的猜测 —— 猜错会漏。
func maskSecrets(line string) string {
	line = secretHeaderRe.ReplaceAllString(line, "${1}=***")
	return secretPairRe.ReplaceAllString(line, "${1}***")
}

// Probe 真跑一次 sidecar 自检（`node src/probe.mjs --available`），返回
// (available, reason, version)。
//
// 与 Available 的分工：Available 是**便宜检查**（给轮询用）；
// Probe 会真起一次 Chromium（1.8–2.0 s），**只能由用户显式触发**
// （`/api/overview?probe=1` 的「重新检测」按钮），绝不能挂在轮询上。
func (d *Driver) Probe(ctx context.Context) (bool, string, string) {
	if ok, reason := d.Available(ctx); !ok {
		return false, reason, ""
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cctx, d.cfg.NodePath, "src/probe.mjs", "--available")
	cmd.Dir = d.cfg.Root
	setPgid(cmd)
	out, err := cmd.Output()
	if err != nil {
		return false, "sidecar_unavailable", ""
	}
	// probe.mjs 输出一行 NDJSON：{type:"available", ok, reason, version}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec struct {
			Type    string `json:"type"`
			OK      bool   `json:"ok"`
			Reason  string `json:"reason"`
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Type != "available" {
			continue
		}
		if rec.OK {
			return true, "", rec.Version
		}
		return false, rec.Reason, ""
	}
	return false, "sidecar_unavailable", ""
}
