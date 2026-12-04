package browser

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"renwutong/internal/sites"
)

// 默认参数：单实例、并发 1、空闲 90s 退出。理由都写在 prd-browser.md §2.4。
const (
	DefaultStepTimeout = 45 * time.Second
	DefaultIdleTimeout = 90 * time.Second
	DefaultQueueLimit  = 3
	maxBodyBytes       = 512 * 1024
)

// Options 是 driver 的可调项。零值全部走默认。
type Options struct {
	ExecPath    string        // 缺省由 findExecPath 决定
	StepTimeout time.Duration // 单步超时
	IdleTimeout time.Duration // 空闲多久杀进程
	QueueLimit  int           // 排队上限，超出直接报 browser_busy
}

// Driver 实现 sites.BrowserRunner，是本进程里唯一的浏览器持有者。
//
// 为什么单实例 + 并发 1：目标机 6 核 / 32 GB，单实例实测 RSS≈500 MB；
// 2 实例要多花 1 GB 和 2 个核，而"需要浏览器"的站点本来就少，收益极低。
// 池化的复杂度（端口、临时目录、进程组、崩溃隔离）现在不值得付。
type Driver struct {
	opts Options

	sem   chan struct{} // 容量 1
	queue atomic.Int32  // 当前等待者
	busy  atomic.Int32  // 正在执行的步骤数（>0 时不许回收）
	// lastUse 是最后一次使用的时间（UnixNano）。回收由独立 ticker 判，
	// 不用 time.AfterFunc —— AfterFunc 只在"重置"时可靠，而真正的风险是
	// "有人在用的时候把会话杀了"和"没人用却一直不杀"，ticker + busy 判据能同时挡住。
	lastUse atomic.Int64

	mu        sync.Mutex
	baseCtx   context.Context // 整进程生命周期
	p         *proc
	tabCtx    context.Context // 复用的页面上下文（每步 Navigate 覆盖）
	cancelTab context.CancelFunc
	watch     *pageWatch
	probe     *sitesProbe
	closed    bool
}

// sitesProbe 缓存探测结果，避免每个 /api/overview 请求都起一次浏览器。
type sitesProbe struct {
	capable bool
	reason  string
	path    string
	version string
	at      time.Time
}

// New 建 driver。此时不会启动浏览器（懒启动，第一次 RunStep 或 Available 才起）。
func New(opts Options) *Driver {
	if opts.StepTimeout <= 0 {
		opts.StepTimeout = DefaultStepTimeout
	}
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = DefaultIdleTimeout
	}
	if opts.QueueLimit <= 0 {
		opts.QueueLimit = DefaultQueueLimit
	}
	d := &Driver{
		opts:    opts,
		sem:     make(chan struct{}, 1),
		baseCtx: context.Background(),
	}
	d.touch()
	d.startReaper()
	return d
}

// Available 报告"本机现在能不能跑浏览器步骤"。
//
// 判据不是"文件存在"，而是**真的起一次并取回 DOM** —— 实测缺 HOME 时 Chromium
// 会静默退出、退出码 0、stdout 空，只查文件会得到一条全绿但什么都抓不到的流水线。
func (d *Driver) Available(ctx context.Context) (bool, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// 缓存要过期：一次瞬时失败（比如探测时正好内存紧张）不该让"不可用"粘住不放。
	const probeTTL = 5 * time.Minute
	if d.probe != nil && time.Since(d.probe.at) < probeTTL {
		return d.probe.capable, d.probe.reason
	}
	// 用进程级 ctx 探测：探测动作（--version 是 exec.CommandContext）不能挂在
	// 某一次 HTTP 请求的 ctx 上，否则请求一断就把探测判成失败、还缓存下来。
	info, _ := probeLight(d.baseCtx)
	p := &sitesProbe{path: info.Path, version: info.Version, at: time.Now()}
	if !info.Capable {
		p.capable, p.reason = false, info.Reason
		d.probe = p
		return false, p.reason
	}
	if err := d.ensureLocked(ctx); err != nil {
		p.capable, p.reason = false, reasonOrDefault(err, "browser_launch_failed")
		d.probe = p
		return false, p.reason
	}
	p.capable = true
	d.probe = p
	return true, ""
}

// Capability 给 /api/overview 用：路径、版本、是否可用、原因。
func (d *Driver) Capability(ctx context.Context) (capable bool, path, version, reason string) {
	ok, rs := d.Available(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.probe != nil {
		return ok, d.probe.path, d.probe.version, rs
	}
	return ok, "", "", rs
}

// ForceProbe 丢弃缓存重新探测（设置页「重新检测」）。
func (d *Driver) ForceProbe() {
	d.mu.Lock()
	d.probe = nil
	d.mu.Unlock()
}

// RunStep 打开一个页面，返回渲染后的 HTML 与 cookie。
func (d *Driver) RunStep(ctx context.Context, spec sites.BrowserSpec, vars map[string]string, cookies []*http.Cookie) (sites.BrowserResult, error) {
	var zero sites.BrowserResult

	// 凭据外发硬约束（凭据只发站点主域，见 sites/credhost.go）：任务携带用户
	// Cookie 时，导航目标必须落在凭据主域内 —— SetCookies 会把用户 Cookie 按
	// 导航目标下发，导航到域外等于直接把凭据交出去。
	// 必须放在 Available 之前：策略违规不该为此真起一次浏览器（Available 会
	// 启动进程探测），而且Available 失败的环境码不该掩盖策略违规。
	if spec.CredEnforce {
		navHost := ""
		if u, e := url.Parse(normalizeNavURL(spec.URL)); e == nil {
			navHost = u.Hostname()
		}
		if !sites.HostAllowedForCredentials(navHost, spec.CredDomains) {
			return zero, &sites.BrowserError{
				Reason: sites.ReasonCredHostViolation,
				Msg:    "安全拦截：导航目标 " + short(spec.URL, 120) + " 不在站点主域范围内，已阻止",
			}
		}
	}

	if ok, reason := d.Available(ctx); !ok {
		return zero, &sites.BrowserError{
			Reason: reasonOrDefault(nil, reason),
			Msg:    "本机没有可用的浏览器（" + reason + "）",
		}
	}

	// 排队上限：宁可明确报忙，也不让任务无声卡住。
	if int(d.queue.Add(1)) > d.opts.QueueLimit {
		d.queue.Add(-1)
		return zero, sites.ErrBrowserBusy
	}
	defer d.queue.Add(-1)

	// 信号量只在入口拿一次。runStep 里的"会话重建后重试"是递归调用，
	// 如果把 sem 放在 runStep 里，重试会自己等自己 → 死锁。
	select {
	case d.sem <- struct{}{}:
	case <-ctx.Done():
		return zero, sites.ErrBrowserTimeout
	}
	defer func() { <-d.sem }()

	// busy 期间回收协程不许杀会话（否则正在跑的步骤会被自己人干掉）
	d.busy.Add(1)
	defer d.busy.Add(-1)
	d.touch()

	rawURL := normalizeNavURL(spec.URL)
	return d.runStep(ctx, spec, rawURL, cookies, false)
}

// normalizeNavURL 补全导航地址的 scheme：chromedp.Navigate 只吃绝对 URL。
// 原实现内联在 RunStep 里；凭据域校验需要在入口提前解析目标 host，抽成函数共用。
func normalizeNavURL(rawURL string) string {
	if u, e := url.Parse(rawURL); e == nil && u.Scheme != "" {
		return rawURL
	}
	return "https://" + strings.TrimPrefix(rawURL, "//")
}

// runStep 是 RunStep 的实现，retried 表示"会话重建后已重试过一次"。
func (d *Driver) runStep(ctx context.Context, spec sites.BrowserSpec, rawURL string, cookies []*http.Cookie, retried bool) (sites.BrowserResult, error) {
	var out sites.BrowserResult

	// 前置条件（可用性 / 排队 / 信号量 / busy 计数）都在 RunStep 入口处理，
	// 这里只负责"打开这个页面并拿回结果"。重试时会重新进本函数，不重复占信号量。
	d.mu.Lock()
	err := d.ensureLocked(ctx)
	tabCtx, watch := d.tabCtx, d.watch
	d.mu.Unlock()
	if err != nil {
		return out, &sites.BrowserError{Reason: reasonOrDefault(err, "browser_launch_failed"), Msg: err.Error()}
	}

	stepCtx, cancel := context.WithTimeout(tabCtx, d.opts.StepTimeout)
	defer cancel()

	watch.reset()
	var html string
	actions := []chromedp.Action{
		chromedp.ActionFunc(func(c context.Context) error {
			if len(cookies) > 0 {
				if err := network.SetCookies(toCDP(rawURL, cookies)).Do(c); err != nil {
					return err
				}
			}
			if len(spec.Headers) > 0 {
				h := network.Headers{}
				for k, v := range spec.Headers {
					// UA 与 Cookie 由我们统一处理，规则里写了也不生效（避免两处真相）
					switch strings.ToLower(k) {
					case "user-agent", "cookie", "host", "content-length":
						continue
					}
					h[k] = v
				}
				if err := network.SetExtraHTTPHeaders(h).Do(c); err != nil {
					return err
				}
			}
			return nil
		}),
		chromedp.Navigate(rawURL),
	}
	actions = append(actions, waitAction(spec.Wait, watch)...)
	// 取渲染后的 HTML（这一步也顺带保证页面已经可以查询 DOM）
	actions = append(actions, chromedp.OuterHTML("html", &html, chromedp.ByQuery))

	if err := chromedp.Run(stepCtx, actions...); err != nil {
		// 会话死了（tabCtx 被取消）→ 重建一次再试。这类失败以前会被误报成
		// "页面操作失败：context canceled"，用户与开发者都无从下手。
		if sessionDead(tabCtx, err) && !retried {
			d.retryOnce()
			return d.runStep(ctx, spec, rawURL, cookies, true)
		}
		return out, classifyStepErr(tabCtx, stepCtx, err, d.alive())
	}

	// cookie 回读（P0 只回灌 cookiejar，不回写任务凭据）
	var cdpCookies []*network.Cookie
	if err := chromedp.Run(stepCtx, chromedp.ActionFunc(func(c context.Context) error {
		cs, e := network.GetCookies().Do(c)
		cdpCookies = cs
		return e
	})); err == nil {
		out.Cookies = fromCDP(rawURL, cdpCookies)
	}

	out.URL = rawURL
	out.Status = watch.status()
	out.Body = truncateUTF8(html, maxBodyBytes)
	d.touch()
	return out, nil
}

// Close 收掉浏览器并清临时目录，供进程退出时调用。
func (d *Driver) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	p, cancelTab := d.p, d.cancelTab
	d.p, d.cancelTab, d.tabCtx, d.watch = nil, nil, nil, nil
	d.mu.Unlock()
	if cancelTab != nil {
		cancelTab()
	}
	if p != nil {
		p.stop()
	}
	return nil
}

// ---------- 内部 ----------

// ensureLocked 保证有一个活着的浏览器与可用的页面上下文。调用方必须持有 d.mu。
func (d *Driver) ensureLocked(ctx context.Context) error {
	if d.closed {
		return &sites.BrowserError{Reason: "browser_unavailable", Msg: "浏览器已关闭"}
	}
	if d.p != nil && d.p.alive() && d.tabCtx != nil {
		return nil
	}
	d.dropLocked()

	execPath := d.opts.ExecPath
	if execPath == "" {
		execPath = findExecPath()
	}
	if execPath == "" {
		return &sites.BrowserError{Reason: "browser_missing", Msg: "没有找到 Chromium"}
	}
	// 等 ws 地址用长生命周期 ctx：这里绝不能用请求 ctx，
	// 否则请求一返回就把启动中的等待一起取消掉。
	p, err := startProc(d.baseCtx, execPath)
	if err != nil {
		return &sites.BrowserError{Reason: "browser_launch_failed", Msg: short(err.Error(), 200)}
	}
	allocCtx, cancelAlloc := chromedp.NewRemoteAllocator(d.baseCtx, p.ws())
	tabCtx, cancelTab := chromedp.NewContext(allocCtx)
	watch := newPageWatch()
	// 事件订阅必须在第一次 Run 之前挂上，否则会漏掉首个文档响应。
	chromedp.ListenTarget(tabCtx, watch.handle)

	// ★ 关键：**第一次 Run 必须用 tabCtx 本身**。
	//
	// chromedp 把"浏览器/页面会话"绑在**首次 Run 用的那个 ctx** 上：一旦它被
	// cancel，整个会话立刻死，后续每次 Run 都返回 context canceled。
	// 早期版本在这里传了带 20s 超时的子 ctx（hctx）并 defer cancel ——
	// 健康检查一结束就把会话取消，于是"探测成功、执行永远 context canceled"，
	// 同时进程没人回收。这个 bug 就是 NAS T6 三次全失败的原因。
	//
	// tabCtx 派生自 d.baseCtx（Background，进程级），只有 Close/回收才取消。
	if err := chromedp.Run(tabCtx, chromedp.ActionFunc(func(c context.Context) error {
		return network.Enable().Do(c)
	})); err != nil {
		cancelTab()
		cancelAlloc()
		p.stop()
		return &sites.BrowserError{Reason: "browser_launch_failed", Msg: "浏览器连上了但会话初始化失败：" + short(err.Error(), 160)}
	}

	// 健康检查：真的打开一次空白页并取回 DOM，才算"活"。
	// 子 ctx 现在只影响"这次等待"，取消它不会关掉会话（会话绑在 tabCtx 上）。
	hctx, hcancel := context.WithTimeout(tabCtx, 20*time.Second)
	defer hcancel()
	var probeHTML string
	if err := chromedp.Run(hctx,
		chromedp.Navigate("about:blank"),
		chromedp.OuterHTML("html", &probeHTML, chromedp.ByQuery),
	); err != nil {
		cancelTab()
		cancelAlloc()
		p.stop()
		return &sites.BrowserError{Reason: "browser_launch_failed", Msg: "浏览器起来了但打不开页面：" + short(err.Error(), 160)}
	}

	d.p = p
	d.tabCtx = tabCtx
	d.cancelTab = func() { cancelTab(); cancelAlloc() }
	d.watch = watch
	return nil
}

// dropLocked 收拾当前实例（进程 + 上下文）。调用方必须持有 d.mu。
func (d *Driver) dropLocked() {
	if d.cancelTab != nil {
		d.cancelTab()
	}
	if d.p != nil {
		d.p.stop()
	}
	d.p, d.cancelTab, d.tabCtx, d.watch = nil, nil, nil, nil
}

func (d *Driver) alive() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.p != nil && d.p.alive()
}

// retryOnce 丢掉当前会话，下次 ensureLocked 会重建（进程残留也一并收掉）。
func (d *Driver) retryOnce() {
	d.mu.Lock()
	d.dropLocked()
	d.mu.Unlock()
}

// sessionDead 判断这次失败是不是"会话本身没了"，而不是"这一步做错了"。
//
// 判据：tabCtx 已被取消（或错误串就是 context canceled）——这类失败重建会话后能自愈；
// 而 browser_timeout（单步超时）不该重试，重试只会把 45s 变成 90s。
func sessionDead(tabCtx context.Context, err error) bool {
	if tabCtx != nil && tabCtx.Err() != nil {
		return true
	}
	return errors.Is(err, context.Canceled)
}

// classifyStepErr 把一次失败的步骤翻译成可判断的 reason + 人能看懂的 message。
//
// 早期版本这里只有一句 "页面操作失败：context canceled"，NAS 联调时三种完全不同的
// 病因（会话被取消 / 单步超时 / 页面脚本报错）长得一模一样，只能靠猜。现在分开。
func classifyStepErr(tabCtx, stepCtx context.Context, err error, procAlive bool) error {
	raw := short(err.Error(), 200)
	switch {
	case !procAlive:
		return &sites.BrowserError{Reason: "browser_crashed", Msg: "浏览器进程已退出：" + raw}
	case errors.Is(stepCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		return &sites.BrowserError{Reason: "browser_timeout", Msg: "页面加载超时：" + raw}
	case sessionDead(tabCtx, err):
		// 走到这里说明重试过一次仍然会话死亡 —— 不是偶发，是环境问题
		return &sites.BrowserError{Reason: "browser_session_lost", Msg: "浏览器会话已断开（重建后仍失败）：" + raw}
	default:
		return &sites.BrowserError{Reason: "browser_step_failed", Msg: "页面操作失败：" + raw}
	}
}

// touch 记录"刚用过"，由回收协程据此判断空闲。
func (d *Driver) touch() { d.lastUse.Store(time.Now().UnixNano()) }

// startReaper 起一个后台协程定期检查空闲并回收浏览器进程。
//
// 为什么不用 time.AfterFunc：它只在"被重置"时才准；而这个场景真正的两个风险是
//   ① 有人在用的时候把会话杀了（AfterFunc 到期时无法判断是否在用）；
//   ② 没人用却一直不杀（一旦某次 reset 漏掉，就永久泄漏 —— NAS 上 9 个进程活着
//      几分钟就是这么来的）。
// ticker + busy 计数 + lastUse 时间戳能同时挡住这两个。
func (d *Driver) startReaper() {
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-d.baseCtx.Done():
				return
			case <-t.C:
				d.mu.Lock()
				if d.closed || d.p == nil {
					d.mu.Unlock()
					continue
				}
				idleFor := time.Since(time.Unix(0, d.lastUse.Load()))
				if d.busy.Load() == 0 && idleFor >= d.opts.IdleTimeout {
					d.dropLocked()
				}
				d.mu.Unlock()
			}
		}
	}()
}

// waitAction 按 spec.Wait 生成等待动作。
func waitAction(wait string, w *pageWatch) []chromedp.Action {
	wait = strings.TrimSpace(wait)
	switch {
	case wait == "" || strings.EqualFold(wait, "load"):
		return nil // Navigate 本身等 load
	case strings.EqualFold(wait, "networkidle"):
		return []chromedp.Action{chromedp.ActionFunc(func(ctx context.Context) error {
			return w.waitIdle(ctx, 500*time.Millisecond)
		})}
	case strings.HasPrefix(wait, "selector:"):
		sel := strings.TrimSpace(strings.TrimPrefix(wait, "selector:"))
		if sel == "" {
			return nil
		}
		return []chromedp.Action{chromedp.WaitReady(sel, chromedp.ByQuery)}
	default:
		if d, err := time.ParseDuration(wait); err == nil && d > 0 {
			return []chromedp.Action{chromedp.Sleep(d)}
		}
		return nil
	}
}

// pageWatch 收集导航过程中的状态码与在途请求数（networkidle 要用）。
type pageWatch struct {
	mu       sync.Mutex
	code     int
	inflight int
	lastSeen time.Time
}

func newPageWatch() *pageWatch { return &pageWatch{lastSeen: time.Now()} }

func (w *pageWatch) handle(ev any) {
	switch e := ev.(type) {
	case *network.EventResponseReceived:
		if e.Type == network.ResourceTypeDocument && e.Response != nil {
			w.mu.Lock()
			w.code = int(e.Response.Status)
			w.mu.Unlock()
		}
	case *network.EventRequestWillBeSent:
		w.mu.Lock()
		w.inflight++
		w.lastSeen = time.Now()
		w.mu.Unlock()
	case *network.EventLoadingFinished, *network.EventLoadingFailed:
		w.mu.Lock()
		if w.inflight > 0 {
			w.inflight--
		}
		w.lastSeen = time.Now()
		w.mu.Unlock()
	}
}

func (w *pageWatch) reset() {
	w.mu.Lock()
	w.code, w.inflight, w.lastSeen = 0, 0, time.Now()
	w.mu.Unlock()
}

func (w *pageWatch) status() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.code
}

// waitIdle 等到"在途请求为 0 且持续 quiet 这么久"。
func (w *pageWatch) waitIdle(ctx context.Context, quiet time.Duration) error {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			w.mu.Lock()
			idle := w.inflight == 0 && time.Since(w.lastSeen) >= quiet
			w.mu.Unlock()
			if idle {
				return nil
			}
		}
	}
}

func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s[len(s)-1:]) {
		s = s[:len(s)-1]
	}
	// 逐字节回退直到整体合法（最多回退 3 次，UTF-8 单字符最长 4 字节）
	for i := 0; i < 4 && len(s) > 0; i++ {
		if utf8.ValidString(s) {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

func reasonOrDefault(err error, fallback string) string {
	if r := sites.ReasonOf(err); r != "" {
		return r
	}
	return fallback
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
