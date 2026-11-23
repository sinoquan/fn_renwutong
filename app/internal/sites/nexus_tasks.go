package sites

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"renwutong/internal/model"
	"renwutong/internal/netx"
)

// NexusPHP 系站点的多种任务（v2.0.3）。
//
// 为什么键名是 default 而不是 login：
// 老任务的 task_key 一律是 'default'，它现在的行为就是「带 Cookie 访问首页并判定登录态」。
// 把这条件原样命名为 default，升级时一个任务都不用改绑（不会出现「任务已改绑」的抖动，
// 也不会有改绑撞唯一索引导致 rule_missing 的风险）。新用户看到的是任务名，不是 key。
const (
	NexusTaskDefault   = "default"   // 模拟登录：访问首页并校验登录态（= 老行为）
	NexusTaskCheckin   = "checkin"   // 每日签到：抓 formhash 后 POST attendance.php
	NexusTaskKeepalive = "keepalive" // 保活：只访问首页，不判定登录
)

func nexusTaskName(key string) string {
	switch key {
	case NexusTaskCheckin:
		return "每日签到"
	case NexusTaskKeepalive:
		return "保活"
	default:
		return "模拟登录"
	}
}

// TaskSpecs 让 PT 站在任务中心里出现三个可勾选项。
func (n *NexusSite) TaskSpecs() []model.TaskSpec {
	if n.seed.AuthType == "passkey" {
		return nil
	}
	return []model.TaskSpec{
		{
			Key: NexusTaskDefault, Name: "模拟登录", Type: model.TypeLogin,
			TypeLabel: TaskTypeLabel(model.TypeLogin), IsDefault: true,
			Description: "先访问首页、停顿后再确认 Cookie 仍有效；失效会立刻提示你重填",
			Result:      []model.ResultSpec{},
		},
		{
			Key: NexusTaskCheckin, Name: "每日签到", Type: model.TypeCheckin,
			TypeLabel:   TaskTypeLabel(model.TypeCheckin),
			Description: "打开签到页领取每日签到奖励；站点没开签到入口时会提示改用保活",
			Result:      []model.ResultSpec{},
		},
		{
			Key: NexusTaskKeepalive, Name: "保活", Type: model.TypeKeepalive,
			TypeLabel:   TaskTypeLabel(model.TypeKeepalive),
			Description: "只定时访问首页留活跃记录，不判定登录态；适合不想动账号的场景",
			Result:      []model.ResultSpec{},
		},
	}
}

func (n *NexusSite) HasTask(key string) bool {
	switch key {
	case NexusTaskDefault, NexusTaskCheckin, NexusTaskKeepalive:
		return n.seed.AuthType != "passkey"
	}
	return false
}

func (n *NexusSite) RunTask(ctx context.Context, taskKey string, p map[string]string) (model.RunResult, error) {
	switch taskKey {
	case "", NexusTaskDefault:
		// 老行为逐字保留：Run 里就是「访问首页 + 判定登录态」。
		return n.Run(ctx, p)
	case NexusTaskKeepalive:
		return n.runKeepalive(ctx, p)
	case NexusTaskCheckin:
		return n.runCheckin(ctx, p)
	}
	return model.RunResult{
		Status:  model.StatusRuleMissing,
		Message: "规则里已经没有这个任务了，可删除或等待规则更新",
	}, nil
}

// nexusGet 是 PT 站通用的带 Cookie GET，返回响应体与状态码。
func (n *NexusSite) nexusGet(ctx context.Context, target, cookie string) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("User-Agent", netx.PickUA())
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := n.client.Do(req, allowedFor(n.seed.URL), n.seed.Proxy)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	return string(b), resp.StatusCode, nil
}

// runKeepalive 只确认站点可达。首页对未登录用户同样返回 200，
// 所以这里刻意不判登录态 —— 那正是「模拟登录」要干的事。
func (n *NexusSite) runKeepalive(ctx context.Context, p map[string]string) (model.RunResult, error) {
	cookie := strings.TrimSpace(p["cookie"])
	if cookie == "" {
		return model.RunResult{Status: model.StatusNotLogin, Message: "未填写 Cookie"}, nil
	}
	target := strings.TrimRight(n.seed.URL, "/") + "/index.php"
	body, code, err := n.nexusGet(ctx, target, cookie)
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "网络请求失败：" + clip(err.Error(), 160)}, nil
	}
	if code >= 200 && code < 400 {
		return model.RunResult{
			Status:  model.StatusSuccess,
			Message: fmt.Sprintf("访问正常（HTTP %d）", code),
			Detail:  clip(body, 256),
		}, nil
	}
	return model.RunResult{
		Status:  model.StatusFailed,
		Message: fmt.Sprintf("站点返回 HTTP %d", code),
		Detail:  clip(body, 256),
	}, nil
}

// formhash 在页面里的属性顺序各站不同，两种写法都要认
// （北洋园PT 就是 value 在前、name 在后，只认一种会漏）。
var (
	formhashReA = regexp.MustCompile(`name=["']formhash["'][^>]*?value=["']([0-9a-zA-Z]+)["']`)
	formhashReB = regexp.MustCompile(`value=["']([0-9a-zA-Z]+)["'][^>]*?name=["']formhash["']`)
)

func findFormhash(body string) string {
	if m := formhashReA.FindStringSubmatch(body); len(m) > 1 {
		return m[1]
	}
	if m := formhashReB.FindStringSubmatch(body); len(m) > 1 {
		return m[1]
	}
	return ""
}

// 有些站 attendance.php 不存在但服务器回了 200 + 一个 404 错误页（DICMusic 就是）。
func looksLike404(body, text string) bool {
	low := strings.ToLower(body)
	if !strings.Contains(low, "404") && !strings.Contains(text, "404") {
		return false
	}
	for _, w := range []string{"错误", "錯誤", "error", "not found", "頁面不存在", "页面不存在"} {
		if strings.Contains(low, w) || strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// 简繁双写：PT 站一大半是繁体界面，只写简体等于没写。
var (
	nexusAlreadyWords = []string{
		"已簽到", "已签到", "已經簽到", "已经签到", "今日已簽到", "今日已签到",
		"今天已簽到", "今天已签到", "不能重複簽到", "不能重复签到", "您已經簽到", "您已经签到",
	}
	nexusSuccessWords = []string{
		"簽到成功", "签到成功", "簽到獲得", "签到获得", "獲得魔力", "获得魔力",
		"獲得積分", "获得积分", "獲得金幣", "获得金币", "簽到已得", "签到已得", "簽到獎勵", "签到奖励",
	}
)

func hitAny(text, raw string, words []string) bool {
	for _, w := range words {
		if strings.Contains(text, w) || strings.Contains(raw, w) {
			return true
		}
	}
	return false
}

// runCheckin 走 NexusPHP 的 attendance.php 签到。
//
// 关键：formhash 要从**签到页自己**里取，不能从首页取。
// 实测 32 个 PT 站的首页都没有 formhash（NexusPHP 只在带表单的页面输出它），
// 早先版本从首页抓，结果这 32 个站全被判成「不是标准 NexusPHP」。
//
// 另外有一批站的 attendance.php 是"点一下就算签到"的 GET：
// 打开即返回「签到成功，获得 X」，所以先按文本判定，判不出来才去 POST。
func (n *NexusSite) runCheckin(ctx context.Context, p map[string]string) (model.RunResult, error) {
	cookie := strings.TrimSpace(p["cookie"])
	if cookie == "" {
		return model.RunResult{Status: model.StatusNotLogin, Message: "未填写 Cookie"}, nil
	}
	base := strings.TrimRight(n.seed.URL, "/")
	target := base + "/attendance.php"

	body, code, err := n.nexusGet(ctx, target, cookie)
	if err != nil {
		msg := clip(err.Error(), 160)
		if strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline") {
			msg = "连接超时：站点不可达，检查网络或代理"
		}
		return model.RunResult{Status: model.StatusFailed, Message: "网络请求失败：" + msg}, nil
	}
	switch code {
	case 404:
		return model.RunResult{
			Status:  model.StatusManual,
			Message: "该站没有开启签到入口（attendance.php 不存在），用「模拟登录」或「保活」即可",
		}, nil
	case 401, 403:
		return model.RunResult{
			Status:  model.StatusManual,
			Message: fmt.Sprintf("签到页拒绝了请求（HTTP %d），通常开启了访问防护，需要浏览器或代理", code),
		}, nil
	case 500, 502, 503, 520, 521, 522, 523, 524:
		return model.RunResult{
			Status:  model.StatusFailed,
			Message: fmt.Sprintf("站点源站异常（HTTP %d），不是凭据问题", code),
			Detail:  clip(body, 256),
		}, nil
	}

	text := htmlToText(body)
	if hitAny(text, body, nexusAlreadyWords) {
		return model.RunResult{Status: model.StatusAlready, Message: "今日已完成", Detail: clip(text, 256)}, nil
	}
	if hitAny(text, body, nexusSuccessWords) {
		return model.RunResult{Status: model.StatusSuccess, Message: "签到成功", Detail: clip(text, 256)}, nil
	}
	if judgeNexus(body) == model.StatusNotLogin {
		return model.RunResult{Status: model.StatusNotLogin, Message: "登录态已失效，请重新复制 Cookie"}, nil
	}
	if looksLike404(body, text) {
		return model.RunResult{
			Status:  model.StatusManual,
			Message: "该站没有开启签到入口（attendance.php 返回 404），用「模拟登录」或「保活」即可",
			Detail:  clip(text, 200),
		}, nil
	}

	formhash := findFormhash(body)
	if formhash == "" {
		return model.RunResult{
			Status:  model.StatusManual,
			Message: "签到页里既没有 formhash，也没有签到结果字样，该站的签到接口形态需要单独适配",
			Detail:  clip(text, 256),
		}, nil
	}

	form := url.Values{}
	form.Set("formhash", formhash)
	form.Set("type", "1")
	form.Set("submit", "签到")
	req, err := http.NewRequestWithContext(ctx, "POST", target, strings.NewReader(form.Encode()))
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "请求构造失败"}, nil
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("User-Agent", netx.PickUA())
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", target)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	resp, err := n.client.Do(req, allowedFor(n.seed.URL), n.seed.Proxy)
	if err != nil {
		return model.RunResult{Status: model.StatusFailed, Message: "网络请求失败：" + clip(err.Error(), 160)}, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	body2 := string(b)
	text2 := htmlToText(body2)

	if hitAny(text2, body2, nexusAlreadyWords) {
		return model.RunResult{Status: model.StatusAlready, Message: "今日已完成", Detail: clip(text2, 256)}, nil
	}
	if hitAny(text2, body2, nexusSuccessWords) {
		return model.RunResult{Status: model.StatusSuccess, Message: "签到成功", Detail: clip(text2, 256)}, nil
	}
	if judgeNexus(body2) == model.StatusNotLogin {
		return model.RunResult{Status: model.StatusNotLogin, Message: "登录态已失效，请重新复制 Cookie"}, nil
	}
	return model.RunResult{
		Status:  model.StatusManual,
		Message: "提交签到后返回内容无法识别，建议改用「模拟登录」或「保活」",
		Detail:  clip(text2, 256),
	}, nil
}
