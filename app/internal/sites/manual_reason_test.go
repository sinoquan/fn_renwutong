package sites

import (
	"context"
	"testing"

	"renwutong/internal/model"
)

// manualSite 模拟"任何"站点实现返回 StatusManual 但没写 reason 的情况 ——
// 线上 10 多个 manual 生产点长这样，逐个补字段必然会漏，所以收口在 RunTask 边界。
type manualSite struct{ withReason string }

func (m *manualSite) Info() model.SiteInfo {
	return model.SiteInfo{ID: "m", Name: "m", AllowedHosts: []string{"m.test"}}
}
func (m *manualSite) Fields() []model.FormField { return nil }
func (m *manualSite) Run(context.Context, map[string]string) (model.RunResult, error) {
	return model.RunResult{Status: model.StatusManual, Message: "任务页要求人机验证", Reason: m.withReason}, nil
}

// 边界收口：StatusManual 且没带 reason → 统一补 manual_required。
// 不补的话它会落到 defaultRunPolicy（计失败），"必须人点一下"的站三天后被自动停用。
func TestRunTaskFillsManualReason(t *testing.T) {
	res, err := RunTask(context.Background(), &manualSite{}, "", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Reason != ReasonManualRequired {
		t.Fatalf("StatusManual 应补 reason=%q，实际 %q", ReasonManualRequired, res.Reason)
	}

	// 已有 reason 的不覆盖（未来某种 manual 若有更具体的码，应当保留）
	res, _ = RunTask(context.Background(), &manualSite{withReason: "captcha_required"}, "", nil)
	if res.Reason != "captcha_required" {
		t.Fatalf("已有的 reason 不该被覆盖，实际 %q", res.Reason)
	}

	// 非 manual 状态不受影响
	success := &fixedResult{res: model.RunResult{Status: model.StatusSuccess}}
	res, _ = RunTask(context.Background(), success, "", nil)
	if res.Reason != "" {
		t.Fatalf("成功结果不该被补 reason，实际 %q", res.Reason)
	}
}

type fixedResult struct{ res model.RunResult }

func (f *fixedResult) Info() model.SiteInfo      { return model.SiteInfo{ID: "f", Name: "f"} }
func (f *fixedResult) Fields() []model.FormField { return nil }
func (f *fixedResult) Run(context.Context, map[string]string) (model.RunResult, error) {
	return f.res, nil
}
