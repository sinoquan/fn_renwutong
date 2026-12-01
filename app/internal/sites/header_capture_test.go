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

// vpnpn888 的真实解码链路（2026-12-01 实测）：
//
//	base64url 整值 → "<ts>|<b64>|<b64>|" → 跳过第 1 段（时间戳）
//	→ 其余段 base64url 解码并拼接 → gob 字节，**末尾 2 字节 = 验证码明文**
//
// 10 行全部是真实站点下发的 Set-Cookie 值（不含任何账号凭据 token/JWT）：
//   - real_3y/9n/x9/cp/a4：团队 2026-12-01 实测样本（图片字符已核对）；
//   - real_ng/m7/cg/t5/n2：2026-12-01 从 GET https://999865.xyz/captcha?_=<ms>
//     实时抓取的 5 条真实响应（该接口不登录也会下发 vpnpn888；取验证码不是签到，
//     不消耗签到次数）。want 是按实测结构解出的末尾 2 字节。
func TestApplyHeaderCapture_Vpnpn888(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"real_3y", "MTc5NjEwNzMyMXxEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDTTNrPXygbjPhrcsLXsTGkEGz2urs3QrdprE5Rv9zvSt0YhWrug==", "3y"},
		{"real_9n", "MTc5NjEwNzMyMXxEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDT1c0PXwoIpCwalGYNAX7sN2YSAKxBZo1C0K7KqrREJSFmF26gQ==", "9n"},
		{"real_x9", "MTc5NjEwNzMyMnxEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDZURrPXy8i04-ZZh1gwWlefwI0kcxwK_A9QDyUjO3asxFfUQY3w==", "x9"},
		{"real_cp", "MTc5NjEwNzMyM3xEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDWTNBPXyhi2wciLqCMXL-aTU5PnRSeZAOG1Quzj0nfyk8NaNC5A==", "cp"},
		{"real_a4", "MTc5NjEwNzMyM3xEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDWVRRPXwGZNM8iSQLkAxfl6SxyVaG3daT3Wf094ImIx0OI4kXLA==", "a4"},
		{"real_ng", "MTc5NjEwODEwNHxEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDYm1jPXwYIhpwLtSYwtAzvRJ5fulUNhlQMGLiLqE2DTAcHDPFBA==", "ng"},
		{"real_m7", "MTc5NjEwODEwNnxEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDYlRjPXymIDPUtgzg2nW_3s5ZdenHsLAKXzpzhITcGopg8T0dRg==", "m7"},
		{"real_cg", "MTc5NjEwODEwN3xEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDWTJjPXw_WkFSgbzIg7KMS79lFvSXfVM3Jd_e-VL1cHDPYG2_kQ==", "cg"},
		{"real_t5", "MTc5NjEwODExMHxEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDZERVPXyYfTDz9_vCvVmjsZKL29ZxaJ43HaOkNTf0IX0FHSm44Q==", "t5"},
		{"real_n2", "MTc5NjEwODExMXxEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDYmpJPXx4iCWuELRK5o8tknT3I23V9yVxpZwcWMX3dXnt8B7BBQ==", "n2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.Header{}
			// 多条 Set-Cookie：必须只挑中 vpnpn888，别被其它 cookie 干扰
			h.Add("Set-Cookie", "other=1; Path=/; HttpOnly")
			h.Add("Set-Cookie", "vpnpn888="+c.raw+"; Path=/; HttpOnly")
			step := StepSpec{
				Name: "取验证码会话",
				CaptureHeaders: map[string]HeaderCapture{
					"captcha": {Cookie: "vpnpn888", Decode: "base64url", Split: "|", Regex: `([A-Za-z0-9]{2})$`},
				},
			}
			params := map[string]string{}
			applyHeaderCapture(step, h, params)
			if got := params["captcha"]; got != c.want {
				t.Fatalf("captcha = %q，期望 %q", got, c.want)
			}
		})
	}
}

// 取不到 / 解不开 / 结构不对：一律静默跳过，不 panic、不写 params、不影响已有变量。
func TestApplyHeaderCapture_NoWriteOnBadInput(t *testing.T) {
	step := StepSpec{
		Name: "取验证码会话",
		CaptureHeaders: map[string]HeaderCapture{
			"captcha": {Cookie: "vpnpn888", Decode: "base64url", Split: "|", Regex: `([A-Za-z0-9]{2})$`},
			"token":   {Header: "X-Token"},
		},
	}
	cases := []struct {
		name string
		h    http.Header
	}{
		{"无 Set-Cookie", http.Header{}},
		{"cookie 名不匹配", http.Header{"Set-Cookie": {"vpnpn999=abc; Path=/"}}},
		{"base64 损坏", http.Header{"Set-Cookie": {"vpnpn888=@@@@@@; Path=/"}}},
		// "hello" 的 base64url = aGVsbG8=，能解码但没有 | 分隔 → 结构不对
		{"解码后无分隔符", http.Header{"Set-Cookie": {"vpnpn888=aGVsbG8=; Path=/"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			params := map[string]string{"keep": "1"}
			applyHeaderCapture(step, c.h, params)
			if _, ok := params["captcha"]; ok {
				t.Fatal("captcha 不应被写入")
			}
			if _, ok := params["token"]; ok {
				t.Fatal("token 不应被写入")
			}
			if params["keep"] != "1" {
				t.Fatal("不应影响已有变量")
			}
		})
	}
}

// 正则不匹配：解码成功但末尾不是 2 位字母数字 → 不写入。
func TestApplyHeaderCapture_RegexNotMatched(t *testing.T) {
	step := StepSpec{
		CaptureHeaders: map[string]HeaderCapture{
			"v": {Header: "X-Value", Regex: `(\d+)`},
		},
	}
	params := map[string]string{}
	applyHeaderCapture(step, http.Header{"X-Value": {"no-digits-here"}}, params)
	if _, ok := params["v"]; ok {
		t.Fatal("正则不匹配时不应写入")
	}
}

// 直接指定响应头（Header 模式）也能取；decode=base64（标准编码）单独验一次。
func TestApplyHeaderCapture_FromHeaderAndStdBase64(t *testing.T) {
	step := StepSpec{
		CaptureHeaders: map[string]HeaderCapture{
			"plain": {Header: "X-Token"},
			// "3y" 的标准 base64 = M3k=
			"b64": {Header: "X-B64", Decode: "base64"},
		},
	}
	h := http.Header{"X-Token": {"abc123"}, "X-B64": {"M3k="}}
	params := map[string]string{}
	applyHeaderCapture(step, h, params)
	if params["plain"] != "abc123" {
		t.Fatalf("plain = %q，期望 abc123", params["plain"])
	}
	if params["b64"] != "3y" {
		t.Fatalf("b64 = %q，期望 3y", params["b64"])
	}
}

// 回归：不设 CaptureHeaders 时 applyHeaderCapture 什么都不做（551 条老规则走这条）；
// nil header 也不能 panic。
func TestApplyHeaderCapture_NoopWhenUnset(t *testing.T) {
	step := StepSpec{Name: "老规则步骤"}
	params := map[string]string{"__base": "https://x/"}
	applyHeaderCapture(step, http.Header{"Set-Cookie": {"a=b"}}, params)
	if len(params) != 1 {
		t.Fatalf("不应新增变量，实际 %v", params)
	}
	applyHeaderCapture(step, nil, params)
	if len(params) != 1 {
		t.Fatal("nil header 不应改动 params")
	}
}

// 端到端：httptest 下发带 vpnpn888 的 Set-Cookie，第二步用 {{captcha}} 拼 URL ——
// 证明 applyHeaderCapture 真的接进了 runSteps 的 HTTP 分支（不是只加了个函数没人调）。
func TestApplyHeaderCapture_EndToEndRunSteps(t *testing.T) {
	const realVP = "MTc5NjEwNzMyMXxEWDhFQVFMX2dBQUJFQUVRQUFBal80QUFBUVp6ZEhKcGJtY01DUUFIWTJGd2RHTm9ZUVp6ZEhKcGJtY01CQUFDTTNrPXygbjPhrcsLXsTGkEGz2urs3QrdprE5Rv9zvSt0YhWrug=="
	const wantCaptcha = "3y"

	var gotV string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/captcha":
			http.SetCookie(w, &http.Cookie{Name: "vpnpn888", Value: realVP, Path: "/"})
			_, _ = io.WriteString(w, `{"img":"data:image/png;base64,xxx"}`)
		case "/sign":
			gotV = r.URL.Query().Get("v")
			_, _ = io.WriteString(w, `{"message":"签到成功","data":67108864,"status":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	steps := []StepSpec{
		{
			Name: "取验证码会话", Method: "GET", URL: srv.URL + "/captcha",
			CaptureHeaders: map[string]HeaderCapture{
				"captcha": {Cookie: "vpnpn888", Decode: "base64url", Split: "|", Regex: `([A-Za-z0-9]{2})$`},
			},
		},
		{Name: "签到", Method: "GET", URL: srv.URL + "/sign?v={{captcha}}"},
	}
	check := CheckSpec{Success: []string{"签到成功"}}
	site := NewRuleSite(RulePack{
		ID: "hdrcap-demo", Name: "响应头示例", AllowedHosts: []string{"127.0.0.1"},
		Tasks: []RuleTask{{
			Key: "checkin", Name: "签到", Type: model.TypeCheckin,
			Steps: steps, Check: check,
		}},
	}, netx.New())

	res, resps, err := site.runSteps(context.Background(), steps, check, map[string]string{}, false)
	if err != nil {
		t.Fatalf("runSteps 出错: %v", err)
	}
	if res.Status != model.StatusSuccess {
		t.Fatalf("应判定成功，实际 %q（%s）", res.Status, res.Message)
	}
	if len(resps) != 2 {
		t.Fatalf("应有 2 步响应素材，实际 %d", len(resps))
	}
	if gotV != wantCaptcha {
		t.Fatalf("第二步 v = %q，期望 %q（captureHeaders 没生效？）", gotV, wantCaptcha)
	}
}
