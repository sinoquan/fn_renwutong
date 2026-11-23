package sites

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// 引擎要在"每发一个请求之前"回报步骤名，顺序与规则声明一致。
// 执行控制台就是靠这条回调显示"正在打开签到页 → 正在提交签到"。
func TestWithProgressReportsEachStep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html>签到成功</html>`)
	}))
	defer srv.Close()

	site := NewRuleSite(RulePack{
		ID: "progress-demo", Name: "进度示例", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
			Steps: []StepSpec{
				{Name: "打开签到页", Method: "GET", URL: srv.URL + "/sign"},
				{Name: "提交签到", Method: "GET", URL: srv.URL + "/sign?do=1"},
				{Name: "", Method: "GET", URL: srv.URL + "/no-name"}, // 没名字的步骤不上报
			},
			Check: CheckSpec{Success: []string{"签到成功"}, Already: []string{"已经签到"}},
		}},
	}, netx.New())

	var got []string
	ctx := WithProgress(context.Background(), func(step string) { got = append(got, step) })
	res, err := site.RunTask(ctx, "checkin", nil)
	if err != nil {
		t.Fatalf("RunTask 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("应判定成功，实际 %q（%s）", res.Status, res.Message)
	}
	want := []string{"打开签到页", "提交签到"}
	if len(got) != len(want) {
		t.Fatalf("上报步骤数不对：得到 %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 步应为 %q，实际 %q（全部：%v）", i+1, want[i], got[i], got)
		}
	}
}

// 不塞回调（试跑 / 验证 / 单测）时不能 panic，执行结果也不能受影响。
func TestProgressWithoutCallback(t *testing.T) {
	if fn := progressOf(context.Background()); fn != nil {
		t.Fatal("没塞回调时应返回 nil")
	}
	if fn := progressOf(nil); fn != nil {
		t.Fatal("ctx 为 nil 时应返回 nil，而不是 panic")
	}
	// 塞 nil 回调等价于没塞（避免调用方还要写 if）
	ctx := WithProgress(context.Background(), nil)
	if fn := progressOf(ctx); fn != nil {
		t.Fatal("塞 nil 回调应等价于没塞")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<html>签到成功</html>`)
	}))
	defer srv.Close()
	site := NewRuleSite(RulePack{
		ID: "progress-noctx", Name: "无回调", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Type: model.TypeCheckin,
			Steps: []StepSpec{{Name: "打开签到页", Method: "GET", URL: srv.URL + "/sign"}},
			Check: CheckSpec{Success: []string{"签到成功"}},
		}},
	}, netx.New())
	res, err := site.RunTask(context.Background(), "checkin", nil)
	if err != nil || res.Status != model.StatusSuccess {
		t.Fatalf("没有回调时执行应照常成功，实际 %v / %q", err, res.Status)
	}
}
