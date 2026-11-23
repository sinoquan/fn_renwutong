package server

import (
	"strings"

	"renwutong/internal/sites"
)

// 账号名的「占位值」判定。
//
// 背景：任务的 name 列被复用成了"账号名"。历史上它被塞进过两种它不该有的东西：
//   - 后端建任务时的默认值 site.Info().Name（见 handleCreateTask）；
//   - 前端把"任务名"当账号名传上来（「每日签到」这类）。
//
// 前端把 name 直接当账号标签显示，于是列表里出现「每日签到」当账号名、
// 或账号名和站点名一字不差——用户根本分不清那是谁的名字。
//
// 判定原则（宁可当占位，也不要把任务名/站点名显示成账号名）：
//   - 等于 siteId、站点名、站点摘要；
//   - 等于该站点任意一条任务的名字（规则声明的 tasks[].name 或回落后的显示名）。
//
// 返回 true 表示"这不是用户起的名字"，调用方应下发/保存空串。
// 前端已经按空串处理：同站点多账号回落「账号 2 / 账号 3」，只有一个账号就不显示。
func accountNameIsPlaceholder(name string, site sites.Site, siteID, siteName string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false // 空串本来就是"没名字"，不用再判
	}
	if name == siteID || name == siteName {
		return true
	}
	if site == nil {
		return false // 规则已下架：拿不到摘要与任务名，只能按站点名判
	}
	info := site.Info()
	if s := strings.TrimSpace(info.Summary); s != "" && name == s {
		return true
	}
	for _, sp := range specsFor(site) {
		if v := strings.TrimSpace(sp.Name); v != "" && name == v {
			return true
		}
	}
	return false
}

// normalizeAccountName 是上面判定的便捷包装：占位值一律归成空串。
func normalizeAccountName(name string, site sites.Site, siteID, siteName string) string {
	if accountNameIsPlaceholder(name, site, siteID, siteName) {
		return ""
	}
	return strings.TrimSpace(name)
}

// siteDisplayName 取站点名，仅用于占位判定。规则已下架时退回 siteId
// （此时 site 是 nil，任何 site.Info() 调用都会空指针）。
func siteDisplayName(site sites.Site, hasSite bool, siteID string) string {
	if hasSite && site != nil {
		return site.Info().Name
	}
	return siteID
}
