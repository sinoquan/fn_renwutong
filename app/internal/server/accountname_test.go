package server

import (
	"testing"

	"renwutong/internal/model"
	"renwutong/internal/sites"
)

// 造一个真实 RuleSite：占位判定要读 summary 与 specsFor（任务名回落链）两处，
// 用假结构体测不到真正的回落结果。
func newNameTestSite(t *testing.T) *sites.RuleSite {
	t.Helper()
	return sites.NewRuleSite(sites.RulePack{
		ID: "qd-gm", Name: "如此玩GM基地论坛", Summary: "每日签到",
		Category: "other", AllowedHosts: []string{"www.ruciwan.com"},
		Steps: []sites.StepSpec{{Name: "打开首页", Method: "GET", URL: "https://www.ruciwan.com/"}},
	}, nil)
}

// 账号名占位判定：站点名 / siteId / 站点摘要 / 该站点任务名都算"没起名"。
func TestAccountNameIsPlaceholder(t *testing.T) {
	site := newNameTestSite(t)
	const siteID, siteName = "qd-gm", "如此玩GM基地论坛"

	placeholders := []string{
		siteName, // 后端曾经把站点名写成默认账号名
		siteID,   // 规则下架时的回落值
		"每日签到",   // 站点摘要 = 老规则的任务名
		" 每日签到 ", // 带空白也要认
	}
	for _, v := range placeholders {
		if !accountNameIsPlaceholder(v, site, siteID, siteName) {
			t.Fatalf("%q 应判为占位值（站点名/摘要/任务名）", v)
		}
		if got := normalizeAccountName(v, site, siteID, siteName); got != "" {
			t.Fatalf("%q 应归一成空串，实际 %q", v, got)
		}
	}

	// 用户真起的名字必须保留
	real := []string{"我的大号", "主号2", "老妈"}
	for _, v := range real {
		if accountNameIsPlaceholder(v, site, siteID, siteName) {
			t.Fatalf("%q 不是占位值，不该被归一", v)
		}
		if got := normalizeAccountName(v, site, siteID, siteName); got != v {
			t.Fatalf("%q 应原样保留，实际 %q", v, got)
		}
	}

	// 空串本来就没名字，不算"占位命中"，但归一结果仍是空串
	if accountNameIsPlaceholder("", site, siteID, siteName) {
		t.Fatal("空串不该算占位命中")
	}
	if got := normalizeAccountName("   ", site, siteID, siteName); got != "" {
		t.Fatalf("纯空白应归一成空串，实际 %q", got)
	}
}

// 规则已下架（site 为 nil）：只能按站点名/siteId 判，绝不能空指针。
func TestAccountNameNilSite(t *testing.T) {
	if got := normalizeAccountName("HDHome", nil, "hdhome", "HDHome"); got != "" {
		t.Fatalf("等于站点名时仍应归一成空串，实际 %q", got)
	}
	if got := normalizeAccountName("我的大号", nil, "hdhome", "HDHome"); got != "我的大号" {
		t.Fatalf("用户起的名字应保留，实际 %q", got)
	}
	if got := siteDisplayName(nil, false, "hdhome"); got != "hdhome" {
		t.Fatalf("规则下架时站点名应退回 siteId，实际 %q", got)
	}
}

// tasks[] 站点：任务名来自规则，仍要能被识别成占位值。
func TestAccountNameMatchesDeclaredTaskName(t *testing.T) {
	site := sites.NewRuleSite(sites.RulePack{
		ID: "hdhome", Name: "HDHome", Summary: "每日任务", AllowedHosts: []string{"hdhome.org"},
		Tasks: []sites.RuleTask{{
			Key: "checkin", Name: "每日签到", Type: model.TypeCheckin,
			Steps: []sites.StepSpec{{Method: "GET", URL: "https://hdhome.org/attendance.php"}},
			Check: sites.CheckSpec{Success: []string{"ok"}},
		}},
	}, nil)
	if got := normalizeAccountName("每日签到", site, "hdhome", "HDHome"); got != "" {
		t.Fatalf("等于规则 tasks[].name 的名字应归一成空串，实际 %q", got)
	}
	if got := normalizeAccountName("备用号", site, "hdhome", "HDHome"); got != "备用号" {
		t.Fatalf("用户起的名字应保留，实际 %q", got)
	}
}
