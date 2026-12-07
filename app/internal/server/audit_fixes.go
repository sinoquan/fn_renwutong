package server

import (
	"net/http"
	"regexp"

	"renwutong/internal/model"
	"renwutong/internal/sites"
)

// 本文件收口"运行数据审计"里几条跨接口的输出口径：
//   - 执行记录 detail 的脱敏与截断（/api/runs、/api/overview、/api/live、任务详情共用）；
//   - verifyStatus 的 "na" 口径（Go 内核站点不参与验证统计）。

// detailLimit 是执行记录 detail 下发的最大字符数。
// 规则引擎会把整段页面标题（线上见过 901 字）塞进 detail，列表页根本用不上。
const detailLimit = 300

// formhashRe 匹配 URL 查询串里的 Discuz formhash（既是 CSRF token 也是会话凭据的一部分）。
var formhashRe = regexp.MustCompile(`formhash=[0-9a-fA-F]+`)

// sanitizeRunText 把执行记录里的文本收敛到可下发形态：
//   - 把 formhash=<hex> 替换成 formhash=***；
//   - limit > 0 时按字符截断并加省略号。
func sanitizeRunText(s string, limit int) string {
	s = formhashRe.ReplaceAllString(s, "formhash=***")
	if limit <= 0 {
		return s
	}
	return trimRunes(s, limit)
}

// VerifyNA 是 Go 内核站点的 verifyStatus：它们不走"验证工作台"那套流程
// （没有可探测的固定域名/任务入口），既不是待验证也不是已验证。
const VerifyNA = "na"

// verifyStatusOf 给出站点对外的验证状态。
// Go 内核站点（workbuddy / rousi / demo）的 VerifyStatus 历来为空串，
// 前端既无法渲染也不该被算进"待验证"。
func verifyStatusOf(info model.SiteInfo) string {
	if info.Kind == "go" {
		return VerifyNA
	}
	if info.VerifyStatus == "" {
		return sites.VerifyPending
	}
	return info.VerifyStatus
}

// countVerifyStatus 把一个站点的验证状态计入统计。
// 只认 verified / blocked / pending；"na" 单独计数，**不**并入 pending，
// 这样首页的 sites.pending 与验证页的 pending 口径一致。
func countVerifyStatus(stat map[string]int, status string) {
	switch status {
	case sites.VerifyVerified:
		stat["verified"]++
	case sites.VerifyBlocked:
		stat["blocked"]++
	case VerifyNA:
		stat["na"]++
	default:
		stat["pending"]++
	}
}

// handleDeleteAIKey 清除已保存的 AI API Key（DELETE /api/settings/ai/key）。
//
// Key 的密文存在 settings.aiApiKeyEnc（keyring 只是主密钥，没有按 task/field 分条的记录，
// 删条目 = 删这一行密文）。baseUrl/model 不动；删后 GET /api/settings/ai 的 hasKey=false。
func (s *Server) handleDeleteAIKey(w http.ResponseWriter, r *http.Request) {
	if err := s.st.SetSetting("aiApiKeyEnc", ""); err != nil {
		fail(w, 500, "清除失败："+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
