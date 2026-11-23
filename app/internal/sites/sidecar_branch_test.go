package sites

import (
	"context"
	"errors"
	"testing"

	"renwutong/internal/model"
)

// fakeSidecar 实现 SidecarRunner，用来验证"transport: sidecar 的步骤走 runner，
// 产出汇合成 stepResp，判定仍由 judgeAll 做"。
type fakeSidecar struct {
	res    SidecarResult
	err    error
	called int
	spec   SidecarSpec
}

func (f *fakeSidecar) Available(context.Context) (bool, string) { return true, "" }

func (f *fakeSidecar) RunStep(_ context.Context, spec SidecarSpec, _ map[string]string) (SidecarResult, error) {
	f.called++
	f.spec = spec
	return f.res, f.err
}

func sidecarRule() RulePack {
	return RulePack{
		ID: "scdemo", Name: "SC 示例", AllowedHosts: []string{"a.test"},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "签到", Type: model.TypeCheckin,
			Steps: []StepSpec{{
				Name: "用脚本签到", Transport: "sidecar",
				Script: &SidecarSpec{ID: "demo/checkin", Version: "1.0.0"},
				URL:    "https://a.test/sign",
			}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}
}

// 正常路径：脚本给的 html.combined 当 stepResp.Body，判定走 judgeAll。
func TestSidecarBranchFeedsJudgeAll(t *testing.T) {
	site := NewRuleSite(sidecarRule(), nil)
	runner := &fakeSidecar{res: SidecarResult{
		URL: "https://a.test/sign", Status: 200,
		Body:    `<html>签到成功</html>`,
		Cookies: []*CookiePair{{Name: "c_secure", Value: "v1"}},
		Data:    map[string]string{"uid": "42"},
	}}
	site.SetSidecarRunner(runner)

	var steps []string
	ctx := WithProgress(context.Background(), func(n string) { steps = append(steps, n) })
	res, err := site.Run(ctx, map[string]string{"cookie": "a=b"})
	if err != nil {
		t.Fatalf("Run 出错: %v", err)
	}
	if runner.called != 1 {
		t.Fatalf("sidecar runner 应被调用 1 次，实际 %d", runner.called)
	}
	// URL 与 allowedHosts 必须由 runSteps 填进去（脚本自己不知道规则里的域名）
	if runner.spec.URL != "https://a.test/sign" {
		t.Fatalf("spec.URL 应为展开后的地址，实际 %q", runner.spec.URL)
	}
	if len(runner.spec.AllowedHosts) != 1 || runner.spec.AllowedHosts[0] != "a.test" {
		t.Fatalf("spec.AllowedHosts 应来自规则声明，实际 %v", runner.spec.AllowedHosts)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("应判定成功（判定权在 judgeAll），实际 %q：%s", res.Status, res.Message)
	}
	if len(steps) != 1 || steps[0] != "用脚本签到" {
		t.Fatalf("步骤名应通过 ReportProgress 上报，实际 %v", steps)
	}
}

// 失败路径：runner 的分类必须原样进 RunResult（reason 决定策略）。
func TestSidecarBranchMapsReason(t *testing.T) {
	site := NewRuleSite(sidecarRule(), nil)
	site.SetSidecarRunner(&fakeSidecar{err: &SidecarError{
		Reason: "host_not_allowed", Kind: "host_blocked", Msg: "被网络白名单拦截",
	}})
	res, err := site.Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("Run 不该返回 error（失败是结果，不是异常）: %v", err)
	}
	if res.Status != model.StatusFailed || res.Reason != "host_not_allowed" {
		t.Fatalf("应 failed + host_not_allowed，实际 %q / %q", res.Status, res.Reason)
	}
	if EnvBlockedReason(res.Reason) {
		t.Fatal("host_not_allowed 不是环境类")
	}
	if res.Data["kind"] != "host_blocked" {
		t.Fatalf("kind 应进 Data 供排障，实际 %v", res.Data)
	}
}

// 没注入 runner（未启用 / 本机没有 sidecar）→ sidecar_disabled，且算环境类。
func TestSidecarBranchWithoutRunner(t *testing.T) {
	site := NewRuleSite(sidecarRule(), nil)
	res, err := site.Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("Run 不该返回 error: %v", err)
	}
	if res.Reason != "sidecar_disabled" {
		t.Fatalf("应报 sidecar_disabled，实际 %q", res.Reason)
	}
	if !res.EnvBlocked || !EnvBlockedReason("sidecar_disabled") {
		t.Fatal("sidecar_disabled 应属环境类（打开设置就能好）")
	}
}

var _ = errors.Is
