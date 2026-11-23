package browser

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// execCandidates 是我们认的浏览器路径，按优先级排。
// 与 chromedp 的 findExecPath 不同：它找不到会回落成字符串 "google-chrome" 然后在启动时
// 报一个看不懂的错，我们宁可在这里就把"没装"说清楚。
var execCandidates = []string{
	"/usr/bin/chromium",
	"/usr/bin/chromium-browser",
	"/usr/bin/google-chrome",
	"/usr/bin/google-chrome-stable",
	"/snap/bin/chromium",
	"/usr/local/bin/chromium",
}

// minMemBytes 是起浏览器前要求的最小可用内存（MemAvailable）。
// 单实例实测 RSS ≈500 MB，留 1.2 GB 余量；不足时明确报不可用，
// 而不是硬起后被 OOM killer 杀掉（那种现象比"明确报不可用"难查得多）。
const minMemBytes uint64 = 1200 << 20

// minMajorVersion 低于它直接判不可用（--headless=new 在 110 之前不稳定）。
const minMajorVersion = 110

// Info 是一次探测的结果。
type Info struct {
	Capable  bool
	Path     string
	Version  string
	Reason   string // Capable=false 时非空
	ProbedAt time.Time
}

// findExecPath 返回第一个存在且可执行的候选路径。
func findExecPath() string {
	for _, p := range execCandidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	// 兜底：PATH 里找（有些发行版装的是 chromium 而不是绝对路径在候选里）
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// versionOf 跑一次 --version 并解析主版本号。
func versionOf(ctx context.Context, path string) (string, int, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, path, "--version").Output()
	if err != nil {
		return "", 0, err
	}
	ver := strings.TrimSpace(string(out))
	major := 0
	for _, f := range strings.Fields(ver) {
		if i := strings.IndexFunc(f, func(r rune) bool { return r >= '0' && r <= '9' }); i >= 0 {
			num := f[i:]
			if j := strings.IndexFunc(num, func(r rune) bool { return r < '0' || r > '9' }); j >= 0 {
				num = num[:j]
			}
			if n, e := strconv.Atoi(num); e == nil {
				major = n
				break
			}
		}
	}
	return ver, major, nil
}

// memAvailable 读 /proc/meminfo 的 MemAvailable（KB → byte）。读不到返回 ok=false。
func memAvailable() (uint64, bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0, false
		}
		return kb * 1024, true
	}
	return 0, false
}

// probeLight 只做"看文件 + 看版本 + 看内存"，不起进程。
// 起进程那一半在 driver.Available 里，因为需要 chromedp 客户端。
func probeLight(ctx context.Context) (Info, int) {
	info := Info{ProbedAt: time.Now()}
	path := findExecPath()
	if path == "" {
		info.Reason = "browser_missing"
		return info, 0
	}
	ver, major, err := versionOf(ctx, path)
	if err != nil {
		info.Path = path
		info.Reason = "browser_version_failed"
		return info, 0
	}
	info.Path = path
	info.Version = ver
	if major < minMajorVersion {
		info.Reason = "browser_unsupported_version"
		return info, major
	}
	if avail, ok := memAvailable(); ok && avail < minMemBytes {
		info.Reason = "browser_low_memory"
		return info, major
	}
	info.Capable = true
	return info, major
}

// proc 是一个活着的浏览器进程。我们自己 launch（而不是交给 chromedp 的 ExecAllocator），
// 原因见 startProc 的注释。
type proc struct {
	cmd    *exec.Cmd
	home   string
	wsURL  string
	tail   []string // 最近若干行 stderr，失败时给用户看
	mu     sync.Mutex
	exited chan struct{}
}

const stderrTailLines = 12

// startProc 自己拉起 Chromium 并返回它的 CDP WebSocket 地址。
//
// 为什么不交给 chromedp 的 ExecAllocator：
//  1. 它把 HOME 之类的环境变量"追加"到 os.Environ() 之后（allocate.go:196-199），
//     而 glibc getenv 取第一个匹配 —— 继承来的 HOME 会赢，压不住。
//     我们自己赋值 cmd.Env（完全替换），才真的把 HOME 指到临时目录。
//  2. 实测不带 HOME 时 crashpad 起不来，Chromium 静默退出、退出码 0、stdout 空。
//     这种"假活"必须在启动阶段就发现，所以 ws 地址由我们自己从 stderr 抓。
//  3. 进程组（Setpgid）与 Pdeathsig 也归我们管，退出时 kill(-pgid) 才收得干净。
func startProc(ctx context.Context, execPath string) (*proc, error) {
	home, err := os.MkdirTemp("", "renwutong-browser-")
	if err != nil {
		return nil, fmt.Errorf("创建临时目录失败：%w", err)
	}
	profile := filepath.Join(home, "profile")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		os.RemoveAll(home)
		return nil, fmt.Errorf("创建 profile 目录失败：%w", err)
	}
	_ = os.Chmod(home, 0o700)

	args := []string{
		"--headless=new",
		"--no-sandbox",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--disable-breakpad",
		"--disable-crash-reporter",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-blink-features=AutomationControlled",
		"--remote-debugging-port=0",
		"--user-data-dir=" + profile,
		"--window-size=1366,768",
		"--lang=zh-CN",
		"about:blank",
	}
	cmd := exec.Command(execPath, args...)
	// 环境完全替换：不继承主进程的 HOME/XDG_*（见上面第 1 点）。
	cmd.Env = buildEnv(home)
	setProcAttr(cmd)

	stderr, err := cmd.StderrPipe()
	if err != nil {
		os.RemoveAll(home)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		os.RemoveAll(home)
		return nil, fmt.Errorf("浏览器启动失败：%w", err)
	}

	p := &proc{cmd: cmd, home: home, exited: make(chan struct{})}
	go p.drainStderr(stderr)

	// 等 "DevTools listening on ws://..."，最多 20s。
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if ws := p.ws(); ws != "" {
			return p, nil
		}
		select {
		case <-p.exited:
			return p, fmt.Errorf("浏览器启动即退出：%s", p.tailText())
		case <-ctx.Done():
			p.stop()
			return p, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	p.stop()
	return p, fmt.Errorf("等待调试端口超时：%s", p.tailText())
}

// buildEnv 造出浏览器进程的完整环境变量表。
//
// 必须是"完整替换"而不是"追加"：实测不设 HOME 时 crashpad 起不来，
// Chromium 静默退出、退出码 0、stdout 空。而 chromedp 的 Env() 是 append 到
// os.Environ() 之后，glibc 的 getenv 取第一个匹配 —— 继承来的 HOME 会赢。
// 所以这里返回的就是 cmd.Env 的全部内容，调用方直接赋值，不做合并。
func buildEnv(home string) []string {
	return []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_CACHE_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"TMPDIR=" + home,
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"LANG=C.UTF-8",
	}
}

// drainStderr 必须一直读到 EOF：不读的话管道写满会把浏览器卡死。
// 顺带抓 ws 地址、留最后若干行给失败提示。
func (p *proc) drainStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 256*1024)
	for sc.Scan() {
		line := sc.Text()
		p.mu.Lock()
		p.tail = append(p.tail, line)
		if len(p.tail) > stderrTailLines {
			p.tail = p.tail[len(p.tail)-stderrTailLines:]
		}
		if p.wsURL == "" {
			if i := strings.Index(line, "ws://"); i >= 0 {
				p.wsURL = strings.TrimSpace(line[i:])
			}
		}
		p.mu.Unlock()
	}
	// stderr 关闭 ≈ 进程已退出（或正在退出）。等 Wait 收尸。
	_ = p.cmd.Wait()
	close(p.exited)
}

func (p *proc) ws() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wsURL
}

func (p *proc) tailText() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.tail, " | ")
}

// alive 判断进程是否还在。
func (p *proc) alive() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

// stop 收掉整个进程组并删临时目录。先 SIGTERM，5s 不退再 SIGKILL。
func (p *proc) stop() {
	pid := 0
	if p.cmd.Process != nil {
		pid = p.cmd.Process.Pid
	}
	if pid > 0 {
		killGroup(pid, false)
		select {
		case <-p.exited:
		case <-time.After(5 * time.Second):
			killGroup(pid, true)
			select {
			case <-p.exited:
			case <-time.After(2 * time.Second):
			}
		}
	}
	if p.home != "" {
		_ = os.RemoveAll(p.home)
	}
}
