package browser

import (
	"context"
	"errors"
	"testing"

	"renwutong/internal/sites"
)

// 凭据外发硬约束（浏览器路径）：任务携带用户 Cookie 时，导航目标必须落在
// 凭据主域集合内。driver 的 SetCookies 会把用户 Cookie 按**导航目标**下发，
// 导航到域外等于直接把凭据交出去，所以校验必须发生在 Navigate / SetCookies 之前。
//
// 校验放在 RunStep 入口（Available 之前）：被拦的导航不该为此真起一次浏览器。
// 下面的用例用 ExecPath=/nonexistent —— 即使误入 Available 也会立刻失败，
// 全程不依赖真实 Chromium。

// 跨主域导航必须被拦，且 reason 固定为 cred_host_violation。
func TestRunStepRejectsNavigationOutsideCredentialDomain(t *testing.T) {
	d := New(Options{ExecPath: "/nonexistent/chromium"})
	defer d.Close()
	_, err := d.RunStep(context.Background(), sites.BrowserSpec{
		URL:         "https://evil.example.net/collect?c=secret",
		CredEnforce: true,
		CredDomains: []string{"example.com"},
	}, nil, nil)
	var be *sites.BrowserError
	if !errors.As(err, &be) || be.Reason != sites.ReasonCredHostViolation {
		t.Fatalf("跨主域导航应返回 reason=cred_host_violation，实际 %v", err)
	}
}

// 主域及其子域放行：错误（如果有）只能来自后续的浏览器可用性，
// 绝不能是 cred_host_violation。
func TestRunStepAllowsNavigationInsideCredentialDomain(t *testing.T) {
	d := New(Options{ExecPath: "/nonexistent/chromium"})
	defer d.Close()
	for _, u := range []string{"https://www.example.com/", "https://example.com/"} {
		_, err := d.RunStep(context.Background(), sites.BrowserSpec{
			URL:         u,
			CredEnforce: true,
			CredDomains: []string{"example.com"},
		}, nil, nil)
		if err == nil {
			continue // 本机恰好有可用浏览器且跑成功，也算放行
		}
		if sites.ReasonOf(err) == sites.ReasonCredHostViolation {
			t.Fatalf("%s 在主域内却被域校验拦截：%v", u, err)
		}
	}
}

// CredEnforce=false（任务没带凭据）时域校验完全不生效 —— 不拦任何导航。
func TestRunStepSkipsCredentialCheckWithoutCredentials(t *testing.T) {
	d := New(Options{ExecPath: "/nonexistent/chromium"})
	defer d.Close()
	_, err := d.RunStep(context.Background(), sites.BrowserSpec{
		URL: "https://evil.example.net/",
	}, nil, nil)
	if err == nil {
		return
	}
	if sites.ReasonOf(err) == sites.ReasonCredHostViolation {
		t.Fatal("未声明凭据校验（CredEnforce=false）时不该触发域拦截")
	}
}
