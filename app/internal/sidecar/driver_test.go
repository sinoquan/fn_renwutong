package sidecar

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"renwutong/internal/sites"
)

// 这条测试验的是"Go 侧能把契约里的 NDJSON 解析出来" —— 用假的 run-task.mjs，
// 所以不需要浏览器，Windows 开发机也能跑。
func TestRunStepParsesNDJSON(t *testing.T) {
	var logs []string
	var mu sync.Mutex
	d := New(Config{
		Root: "testdata/ok",
		Logf: func(f string, a ...any) { mu.Lock(); logs = append(logs, f); mu.Unlock() },
	})

	var steps []string
	ctx := sites.WithProgress(context.Background(), func(name string) { steps = append(steps, name) })

	res, err := d.RunStep(ctx, sites.SidecarSpec{ID: "52pojie/login", Version: "1.0.0", TimeoutMs: 15000},
		map[string]string{"cookie": "a=b"})
	if err != nil {
		t.Fatalf("RunStep 出错: %v", err)
	}
	if !strings.Contains(res.Body, "签到成功") {
		t.Fatalf("Body 应取 html.combined，实际 %q", res.Body)
	}
	if res.Status != 200 || res.URL != "https://www.52pojie.cn/index.php" {
		t.Fatalf("status/url 解析错：%d %q", res.Status, res.URL)
	}
	if len(res.Cookies) != 1 || res.Cookies[0].Name != "c_secure" {
		t.Fatalf("cookies 解析错：%+v", res.Cookies)
	}
	if res.Data["uid"] != "12345" {
		t.Fatalf("data 解析错：%+v", res.Data)
	}
	// step 行必须转成 ReportProgress（/api/live 的 step 靠它，不自造通道）
	if len(steps) != 1 || steps[0] != "打开首页" {
		t.Fatalf("step 应通过 sites.ReportProgress 上报，实际 %v", steps)
	}
	// stderr 必须脱敏后再进日志
	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	if strings.Contains(joined, "SECRET_SHOULD_BE_MASKED") {
		t.Fatalf("stderr 里的 cookie 值没被脱敏：%s", joined)
	}
}

func TestRunStepMapsErrorLine(t *testing.T) {
	d := New(Config{Root: "testdata/fail"})
	_, err := d.RunStep(context.Background(), sites.SidecarSpec{ID: "x/y", Version: "1.0.0", TimeoutMs: 15000}, nil)
	if err == nil {
		t.Fatal("error 行应转成 error 返回")
	}
	if got := sites.SidecarReasonOf(err); got != "host_not_allowed" {
		t.Fatalf("reason 应为 host_not_allowed，实际 %q", got)
	}
	if got := sites.SidecarKindOf(err); got != "host_blocked" {
		t.Fatalf("kind 应为 host_blocked，实际 %q", got)
	}
}

// 卡死必须超时并回收：不设超时的话调度器 120s 也被它拖住。
func TestRunStepTimeoutKillsProcess(t *testing.T) {
	d := New(Config{Root: "testdata/hang", Timeout: 600 * time.Millisecond})
	start := time.Now()
	_, err := d.RunStep(context.Background(), sites.SidecarSpec{ID: "x/y", Version: "1.0.0"}, nil)
	if err == nil {
		t.Fatal("应超时报错")
	}
	if got := sites.SidecarReasonOf(err); got != "sidecar_timeout" {
		t.Fatalf("reason 应为 sidecar_timeout，实际 %q", got)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("超时保护没生效，耗时 %v", elapsed)
	}
}

// 并发 3 个、上限 2 个：第 3 个必须**排队**而不是报错（决策 0 约束 1）。
func TestConcurrencyQueuesInsteadOfRejecting(t *testing.T) {
	d := New(Config{Root: "testdata/slow", Timeout: 10 * time.Second})
	start := time.Now()
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = d.RunStep(context.Background(), sites.SidecarSpec{ID: "x/y", Version: "1.0.0"}, nil)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个不该失败（应排队等待）：%v", i+1, err)
		}
	}
	// 每个约 400ms，上限 2 → 至少两批 ≈ 800ms
	if elapsed := time.Since(start); elapsed < 700*time.Millisecond {
		t.Fatalf("看不出排队效果（耗时 %v），并发闸可能没生效", elapsed)
	}
}

func TestMaskSecrets(t *testing.T) {
	cases := map[string]string{
		`cookie=abc123;` + ` path`:  `cookie=***; path`,
		`{"token":"deadbeef"}`:      `{"token":***}`,
		`Authorization: Bearer xyz`: `Authorization=***`,
		`nothing sensitive here`:    `nothing sensitive here`,
	}
	for in, want := range cases {
		if got := maskSecrets(in); got != want {
			t.Fatalf("maskSecrets(%q) = %q，期望 %q", in, got, want)
		}
	}
}
