package browser

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"

	"renwutong/internal/sites"
)

// buildEnv 必须是"完整替换"：不能出现继承来的 HOME/XDG_*。
// 这条单测防的是"有人图省事改回 chromedp.Env() 追加写法"的回归 ——
// 那种写法下 glibc getenv 取第一个匹配，继承的 HOME 会赢，
// 浏览器于是静默退出（退出码 0），排查看起来像玄学。
func TestBuildEnvReplacesHome(t *testing.T) {
	t.Setenv("HOME", "/home/inherited")
	env := buildEnv("/tmp/xxx")
	got := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("环境项格式错误：%q", kv)
		}
		if _, dup := got[k]; dup {
			t.Fatalf("重复的键 %q（会造成取哪个的歧义）", k)
		}
		got[k] = v
	}
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
		if got[k] != "/tmp/xxx" {
			t.Fatalf("%s = %q，期望 /tmp/xxx", k, got[k])
		}
	}
	if len(got) != len(env) {
		t.Fatalf("环境项有重复键")
	}
}

func TestParseAndHeader(t *testing.T) {
	cs := sites.ParseCookieHeader("a=1; b=x=y")
	if h := cookieHeader(cs); h != "a=1; b=x=y" {
		t.Fatalf("cookieHeader = %q", h)
	}
}

func TestToFromCDP(t *testing.T) {
	pageURL := "https://www.52pojie.cn/forum.php"
	params := toCDP(pageURL, []*http.Cookie{{Name: "sid", Value: "abc"}})
	if len(params) != 1 || params[0].Name != "sid" || params[0].URL != pageURL {
		t.Fatalf("toCDP 结果不对：%+v", params)
	}

	cdpCookies := []*network.Cookie{
		{Name: "sid", Value: "abc", Domain: "www.52pojie.cn"},
		{Name: "other", Value: "x", Domain: "example.com"},
		{Name: "root", Value: "y", Domain: ".52pojie.cn"},
	}
	back := fromCDP(pageURL, cdpCookies)
	names := []string{}
	for _, c := range back {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "sid,root" {
		t.Fatalf("fromCDP 过滤结果 = %v，期望只留本站与父域", names)
	}
}

func TestDomainMatches(t *testing.T) {
	cases := []struct {
		host, domain string
		want         bool
	}{
		{"www.52pojie.cn", "www.52pojie.cn", true},
		{"www.52pojie.cn", ".52pojie.cn", true},
		{"52pojie.cn", "www.52pojie.cn", false},
		{"www.52pojie.cn", "", true}, // host-only
	}
	for _, c := range cases {
		if got := domainMatches(c.host, c.domain); got != c.want {
			t.Fatalf("domainMatches(%q,%q)=%v want %v", c.host, c.domain, got, c.want)
		}
	}
}

func TestTruncateUTF8(t *testing.T) {
	long := strings.Repeat("中", 200000) // 600000 字节 > 512KB
	got := truncateUTF8(long, maxBodyBytes)
	if len(got) > maxBodyBytes {
		t.Fatalf("截断后仍超长：%d", len(got))
	}
	if !isValidUTF8(got) {
		t.Fatalf("截断后不是合法 UTF-8（会在 capture 正则里炸）")
	}
}

func isValidUTF8(s string) bool {
	for _, r := range s {
		if r == '\uFFFD' {
			return false
		}
	}
	return true
}

// 没有浏览器/未启用时，RunStep 必须快速返回可读的 BrowserError，而不是卡住。
func TestRunStepUnavailableFast(t *testing.T) {
	d := New(Options{ExecPath: "/nonexistent/chromium"})
	defer d.Close()
	_, err := d.RunStep(context.Background(), sites.BrowserSpec{URL: "https://example.com/"}, nil, nil)
	if err == nil {
		t.Fatal("期望返回错误")
	}
	if r := sites.ReasonOf(err); r == "" {
		t.Fatalf("错误里没有 reason：%v", err)
	}
}

func TestMemAvailable(t *testing.T) {
	if _, ok := os.LookupEnv("RENWUTONG_SKIP"); ok {
		t.Skip()
	}
	// Linux 上应能读到；其它平台读到 ok=false 也算正常
	if _, ok := memAvailable(); !ok {
		t.Log("memAvailable 不可用（非 Linux 或 /proc 缺失），跳过")
	}
}

// 回归：会话必须能在"多次不同请求 ctx"之间存活。
//
// 这是 NAS 上 T6 全失败的形状 —— 早期实现把浏览器会话绑在了首次 Run 用的
// 带超时子 ctx 上，那个 ctx 一 cancel，后面每次 Run 都 context canceled。
// 这个用例在两个不同请求 ctx 之间连续跑两次，第二次的请求 ctx 在调用后立刻取消，
// 任何"会话绑在请求 ctx 上"的实现都会在这里挂。
//
// 没有 chromium 的机器（开发机）自动跳过 —— 它在 NAS / CI（装了 chromium）上才有意义。
func TestSessionSurvivesRequestCancel(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过（需要真实浏览器）")
	}
	if findExecPath() == "" {
		t.Skip("本机没有 chromium，跳过真实会话测试")
	}
	d := New(Options{IdleTimeout: 2 * time.Second, StepTimeout: 30 * time.Second})
	defer d.Close()

	for i := 0; i < 2; i++ {
		reqCtx, cancel := context.WithCancel(context.Background())
		_, err := d.RunStep(reqCtx, sites.BrowserSpec{URL: "about:blank", Wait: "load"}, nil, nil)
		cancel() // 请求结束（正是这一步把老实现搞死的）
		if err != nil {
			t.Fatalf("第 %d 次 RunStep 失败（会话可能绑在了请求 ctx 上）：%v", i+1, err)
		}
	}
}

// 回归：空闲回收必须真的把进程收掉（NAS 上曾出现 9 个 chromium 常驻）。
func TestIdleReaperKillsProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过（需要真实浏览器）")
	}
	if findExecPath() == "" {
		t.Skip("本机没有 chromium，跳过真实回收测试")
	}
	d := New(Options{IdleTimeout: 1 * time.Second, StepTimeout: 30 * time.Second})
	defer d.Close()
	if _, err := d.RunStep(context.Background(), sites.BrowserSpec{URL: "about:blank"}, nil, nil); err != nil {
		t.Fatalf("预热失败：%v", err)
	}
	d.mu.Lock()
	p := d.p
	d.mu.Unlock()
	if p == nil {
		t.Fatal("期望已启动浏览器")
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if !p.alive() {
			return // 回收成功
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("空闲超时后浏览器进程仍存活（回收没生效）")
}
