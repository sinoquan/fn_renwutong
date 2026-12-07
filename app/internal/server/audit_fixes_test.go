package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"renwutong/internal/agent"
	"renwutong/internal/model"
	"renwutong/internal/notify"
	"renwutong/internal/sites"
)

// 本文件是「运行数据审计」修复项的回归测试：通知脱敏/默认订阅、detail 收敛、
// 停用任务 nextRunAt、AI Key 清除、会话删除、verifyStatus "na"、alive 三态、日志降噪、
// CookieCloud 空配置提示。

// ---------------------------------------------------------------------------
// 通知：sendkey 脱敏 + 回写还原 + 新渠道默认订阅 manual
// ---------------------------------------------------------------------------

// callRaw 直调任意 handler，返回 recorder（状态码不断言，由用例自己判）。
func callRaw(t *testing.T, h http.HandlerFunc, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req.SetPathValue("id", strings.TrimPrefix(path, "/api/agent/chat/"))
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestNotifySendkeyMaskedAndRestored(t *testing.T) {
	srv := newAITestServer(t)
	full := "SCT1234abcd5678efgh"
	in := map[string]any{
		"channels": []map[string]any{{
			"id": "ch_s1", "type": "serverchan", "name": "Server酱", "enabled": true,
			"config": map[string]string{"sendkey": full},
		}},
		"settings": notify.Settings{QuietStart: "23:00", QuietEnd: "07:00", MaxPerHour: 20},
	}
	// PUT：未勾事件的渠道按默认订阅落库（含 manual）
	rec := callRaw(t, srv.handleNotifyPut, "PUT", "/api/notify", in)
	if rec.Code != 200 {
		t.Fatalf("PUT /api/notify = %d；body=%s", rec.Code, rec.Body.String())
	}
	stored := srv.notifyMgr().LoadChannels()
	if len(stored) != 1 || stored[0].Config["sendkey"] != full {
		t.Fatalf("落库应是完整 sendkey，got %+v", stored)
	}
	if len(stored[0].Events) == 0 || !containsEvent(stored[0].Events, notify.EventManual) {
		t.Fatalf("新渠道默认订阅应含 manual，got %v", stored[0].Events)
	}

	// GET：sendkey 只回前 6 位 + ***
	var got struct {
		Channels []notify.Channel `json:"channels"`
	}
	rec = callRaw(t, srv.handleNotifyGet, "GET", "/api/notify", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Body.String() == "" || strings.Contains(rec.Body.String(), full) {
		t.Fatalf("GET /api/notify 不应包含完整 sendkey：%s", rec.Body.String())
	}
	if got.Channels[0].Config["sendkey"] != "SCT123***" {
		t.Fatalf("sendkey 应脱敏为 SCT123***，got %q", got.Channels[0].Config["sendkey"])
	}

	// 前端把脱敏值原样 PUT 回来：不能把 *** 写进库
	in["channels"].([]map[string]any)[0]["config"] = map[string]string{"sendkey": "SCT123***"}
	if rec := callRaw(t, srv.handleNotifyPut, "PUT", "/api/notify", in); rec.Code != 200 {
		t.Fatalf("回写脱敏值应 200，got %d", rec.Code)
	}
	if again := srv.notifyMgr().LoadChannels(); again[0].Config["sendkey"] != full {
		t.Fatalf("回写脱敏值后库里应仍是完整 sendkey，got %q", again[0].Config["sendkey"])
	}
	// 用户真的换了 key：按新值写入
	in["channels"].([]map[string]any)[0]["config"] = map[string]string{"sendkey": "SCT9999zzzz"}
	callRaw(t, srv.handleNotifyPut, "PUT", "/api/notify", in)
	if again := srv.notifyMgr().LoadChannels(); again[0].Config["sendkey"] != "SCT9999zzzz" {
		t.Fatalf("新 key 应被写入，got %q", again[0].Config["sendkey"])
	}
}

// ---------------------------------------------------------------------------
// 执行记录：detail 截断 + formhash 脱敏
// ---------------------------------------------------------------------------

func TestSanitizeRunText(t *testing.T) {
	raw := "GET https://x.example/plugin.php?id=dsu_paulsign:sign&formhash=0a1B2c3D 页面标题：" + strings.Repeat("很长", 200)
	got := sanitizeRunText(raw, detailLimit)
	if strings.Contains(got, "0a1B2c3D") {
		t.Fatalf("formhash 值应被替换为 ***，got %.80s…", got)
	}
	if !strings.Contains(got, "formhash=***") {
		t.Fatalf("应保留 formhash=*** 占位，got %.80s…", got)
	}
	if r := []rune(got); len(r) > detailLimit+1 {
		t.Fatalf("detail 应截断到 %d 字符（+省略号），got %d", detailLimit, len(r))
	}
	// limit=0 只脱敏不截断
	if got := sanitizeRunText("a formhash=ff00 b", 0); got != "a formhash=*** b" {
		t.Fatalf("limit=0 应只脱敏，got %q", got)
	}
}

// ---------------------------------------------------------------------------
// 停用任务：nextRunAt 置 0
// ---------------------------------------------------------------------------

func TestDisabledTaskNextRunAtZero(t *testing.T) {
	srv := newAITestServer(t)
	id, err := srv.st.CreateTask("demo", "a", "default", "", "", 1, false, "daily", "03:00", "05:00",
		map[string]string{}, 4102444800, "2026-12-05") // 2100 年的时间戳，确保"未过期"
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.st.SetTaskEnabled(id, false); err != nil {
		t.Fatal(err)
	}
	tasks, _ := srv.st.ListTasks()
	views := srv.buildTaskViews(tasks)
	if len(views) != 1 {
		t.Fatalf("应有 1 条任务，got %d", len(views))
	}
	if views[0].NextRunAt != 0 {
		t.Fatalf("停用任务的 nextRunAt 应为 0，got %d", views[0].NextRunAt)
	}
	// 启用的任务不受影响
	if err := srv.st.SetTaskEnabled(id, true); err != nil {
		t.Fatal(err)
	}
	tasks, _ = srv.st.ListTasks()
	if views = srv.buildTaskViews(tasks); views[0].NextRunAt == 0 {
		t.Fatal("启用任务的 nextRunAt 不应被清零")
	}
}

// ---------------------------------------------------------------------------
// DELETE /api/settings/ai/key
// ---------------------------------------------------------------------------

func TestDeleteAIKey(t *testing.T) {
	srv := newAITestServer(t)
	callHandler(t, srv, "PUT", "/api/settings/ai", map[string]string{
		"baseUrl": "http://llm.example.com", "apiKey": "sk-secret", "model": "m",
	}, 200)
	get := callHandler(t, srv, "GET", "/api/settings/ai", nil, 200)
	if get["hasKey"] != true {
		t.Fatalf("保存后 hasKey 应为 true，got %v", get["hasKey"])
	}
	rec := callRaw(t, srv.handleDeleteAIKey, "DELETE", "/api/settings/ai/key", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("DELETE /api/settings/ai/key = %d；body=%s", rec.Code, rec.Body.String())
	}
	get = callHandler(t, srv, "GET", "/api/settings/ai", nil, 200)
	if get["hasKey"] != false {
		t.Fatalf("清除后 hasKey 应为 false，got %v", get["hasKey"])
	}
	if get["baseUrl"] != "http://llm.example.com" || get["model"] != "m" {
		t.Fatalf("清除 key 不应影响 baseUrl/model，got %v", get)
	}
	if srv.st.GetSetting("aiApiKeyEnc", "") != "" {
		t.Fatal("settings 表里的 aiApiKeyEnc 应被清空")
	}
}

// ---------------------------------------------------------------------------
// DELETE /api/agent/chat/{id}
// ---------------------------------------------------------------------------

func TestChatDeleteEndpoint(t *testing.T) {
	srv := newAITestServer(t)
	writeDiskChat(t, srv, agent.ChatSession{ID: "del1", URL: "https://d.example", Status: agent.ChatStatusFailed})
	path := filepath.Join(srv.dataDir, "agent_chats", "del1.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("前置：会话文件应存在，%v", err)
	}
	rec := callRaw(t, srv.handleChatDelete, "DELETE", "/api/agent/chat/del1", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("DELETE /api/agent/chat/del1 = %d；body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("删除后文件不应存在，err=%v", err)
	}
	if rec := callRaw(t, srv.handleChatDelete, "DELETE", "/api/agent/chat/del1", nil); rec.Code != 404 {
		t.Fatalf("重复删除应 404，got %d", rec.Code)
	}
	if rec := callRaw(t, srv.handleChatDelete, "DELETE", "/api/agent/chat/nope", nil); rec.Code != 404 {
		t.Fatalf("不存在的会话应 404，got %d", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// verifyStatus："go" 站点返回 na，且不计入 pending
// ---------------------------------------------------------------------------

// naSite 是一个最小站点实现，用来模拟 Go 内核站点。
type naSite struct{ info model.SiteInfo }

func (s *naSite) Info() model.SiteInfo      { return s.info }
func (s *naSite) Fields() []model.FormField { return nil }
func (s *naSite) Run(_ context.Context, _ map[string]string) (model.RunResult, error) {
	return model.RunResult{Status: model.StatusSuccess}, nil
}

func TestVerifyStatusNAAndStats(t *testing.T) {
	srv := newAITestServer(t)
	srv.reg.Register(&naSite{info: model.SiteInfo{ID: "go1", Name: "Go站", Kind: "go"}})
	srv.reg.Register(&naSite{info: model.SiteInfo{ID: "r1", Name: "规则站", Kind: "rule", VerifyStatus: sites.VerifyPending}})
	srv.reg.Register(&naSite{info: model.SiteInfo{ID: "r2", Name: "空状态规则站", Kind: "rule"}})

	rec := callRaw(t, srv.handleVerifyList, "GET", "/api/verify/list", nil)
	var out struct {
		Sites []verifyItem   `json:"sites"`
		Stats map[string]int `json:"stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for _, it := range out.Sites {
		status[it.ID] = it.Status
	}
	if status["go1"] != "na" {
		t.Fatalf("go 站点 verifyStatus 应为 na，got %q", status["go1"])
	}
	if status["r1"] != sites.VerifyPending || status["r2"] != sites.VerifyPending {
		t.Fatalf("规则站点应为 pending，got %v", status)
	}
	if out.Stats["na"] != 1 || out.Stats["pending"] != 2 || out.Stats["total"] != 3 {
		t.Fatalf("stats 应为 na=1 pending=2 total=3，got %v", out.Stats)
	}

	// overview 的 sites 统计同样排除 na，与验证页口径一致
	rec = callRaw(t, srv.handleOverview, "GET", "/api/overview", nil)
	if rec.Code != 200 {
		t.Fatalf("GET /api/overview = %d；body=%s", rec.Code, rec.Body.String())
	}
	var ov struct {
		Sites map[string]int `json:"sites"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	sitesStat := ov.Sites
	if sitesStat["pending"] != 2 {
		t.Fatalf("overview.sites.pending 应为 2（排除 na），got %v", sitesStat)
	}
	if v, ok := sitesStat["na"]; !ok || v != 1 {
		t.Fatalf("overview.sites.na 应为 1，got %v", sitesStat)
	}

	// /api/sites 与 /api/sites/{id} 也走同一口径：以前直接回空串，
	// 站点抽屉会把内置代码站点说成"未接入"，卡片上「不适用」标签也永远出不来。
	type siteItem struct {
		ID           string `json:"id"`
		VerifyStatus string `json:"verifyStatus"`
	}
	rec = callRaw(t, srv.handleSites, "GET", "/api/sites", nil)
	var list struct {
		Sites []siteItem `json:"sites"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range list.Sites {
		got[it.ID] = it.VerifyStatus
	}
	if got["go1"] != "na" || got["r2"] != sites.VerifyPending || got["r1"] != sites.VerifyPending {
		t.Fatalf("/api/sites 的 verifyStatus 应为 go1=na r1=pending r2=pending，got %v", got)
	}
	req := httptest.NewRequest("GET", "/api/sites/go1", nil)
	req.SetPathValue("id", "go1")
	res := httptest.NewRecorder()
	srv.handleSiteDetail(res, req)
	var detail struct {
		Site siteItem `json:"site"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Site.VerifyStatus != "na" {
		t.Fatalf("/api/sites/go1 的 verifyStatus 应为 na，got %q", detail.Site.VerifyStatus)
	}
}

// ---------------------------------------------------------------------------
// /api/sites：alive 三态
// ---------------------------------------------------------------------------

func TestSitesAliveTriState(t *testing.T) {
	srv := newAITestServer(t)
	srv.reg.Register(&naSite{info: model.SiteInfo{ID: "unknown1", Name: "未巡检", Kind: "rule"}})
	srv.reg.Register(&naSite{info: model.SiteInfo{ID: "dead1", Name: "已死", Kind: "rule"}})
	srv.reg.Register(&naSite{info: model.SiteInfo{ID: "live1", Name: "活着", Kind: "rule"}})
	health.mu.Lock()
	health.alive["dead1"] = false
	health.alive["live1"] = true
	health.mu.Unlock()
	t.Cleanup(func() {
		health.mu.Lock()
		delete(health.alive, "dead1")
		delete(health.alive, "live1")
		health.mu.Unlock()
	})

	rec := callRaw(t, srv.handleSites, "GET", "/api/sites", nil)
	if rec.Code != 200 {
		t.Fatalf("GET /api/sites = %d", rec.Code)
	}
	var out struct {
		Sites []map[string]any `json:"sites"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, s := range out.Sites {
		byID[s["id"].(string)] = s
	}
	if _, has := byID["unknown1"]; !has {
		t.Fatalf("响应缺少 unknown1：%v", byID)
	}
	if v, ok := byID["unknown1"]["alive"]; !ok || v != nil {
		t.Fatalf("未巡检站点 alive 应为 null，got %v", v)
	}
	if byID["unknown1"]["aliveKnown"] != false {
		t.Fatalf("未巡检站点 aliveKnown 应为 false，got %v", byID["unknown1"]["aliveKnown"])
	}
	if v := byID["dead1"]["alive"]; v != false || byID["dead1"]["aliveKnown"] != true {
		t.Fatalf("已死站点应为 alive=false/aliveKnown=true，got %v", byID["dead1"])
	}
	if v := byID["live1"]["alive"]; v != true {
		t.Fatalf("活着站点应为 alive=true，got %v", v)
	}
}

// ---------------------------------------------------------------------------
// 日志降噪：规则比对空转降 Debug；CookieCloud 空配置友好提示
// ---------------------------------------------------------------------------

func TestLogRulesCheckQuietWhenNothingChanged(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	logRulesCheck(&rulesSnapshot{CheckedNow: false})
	if out := buf.String(); !strings.Contains(out, "level=DEBUG") || strings.Contains(out, "level=INFO") {
		t.Fatalf("空转轮次应只记 Debug，got %q", out)
	}
	buf.Reset()
	logRulesCheck(&rulesSnapshot{CheckedNow: true})
	if out := buf.String(); !strings.Contains(out, "level=INFO") {
		t.Fatalf("联网轮次应记 Info，got %q", out)
	}
	buf.Reset()
	logRulesCheck(&rulesSnapshot{Pending: &pendingRules{Total: 2}})
	if out := buf.String(); !strings.Contains(out, "level=INFO") || !strings.Contains(out, "pending=2") {
		t.Fatalf("有待应用条目应记 Info 且带 pending 数，got %q", out)
	}
}

func TestCloudSyncNotConfiguredMessage(t *testing.T) {
	srv := newAITestServer(t)
	_ = srv.st.SetSetting("cookiecloudEnabled", "true")
	_ = srv.st.SetSetting("cookiecloudCron", "daily")
	rec := callRaw(t, srv.handleCloudSync, "POST", "/api/cc/sync", nil)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "CookieCloud 未配置完整") {
		t.Fatalf("空配置应 400 且给出可操作提示，got %d %s", rec.Code, rec.Body.String())
	}
}

func containsEvent(evs []string, want string) bool {
	for _, e := range evs {
		if e == want {
			return true
		}
	}
	return false
}
