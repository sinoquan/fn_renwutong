package sites

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 站点能力：由规则结构决定，是客观事实，不随执行结果变化。
const (
	// CapCheckin 表示规则里存在真实的任务请求（提交或任务类地址），
	// 站点有自己的任务/领奖接口。
	CapCheckin = "checkin"
	// CapKeepalive 表示规则只访问页面，没有提交动作。对 PT 站来说这就是“保号”，
	// 对其它站来说意味着它本身没有任务功能，只能维持活跃。
	CapKeepalive = "keepalive"
)

// 验证状态：由真实执行结果或人工判断决定。
const (
	// VerifyPending 还没用真实账号跑通。
	VerifyPending = "pending"
	// VerifyVerified 用真实账号跑通了。
	VerifyVerified = "verified"
	// VerifyBlocked 站点侧拦截或已失效，纯请求过不去。
	VerifyBlocked = "blocked"
)

// VerifyRecord 是一条验证结论。
type VerifyRecord struct {
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
	At     int64  `json:"at,omitempty"`
}

var (
	verifyMu   sync.RWMutex
	verifyData = map[string]VerifyRecord{}
	verifyPath string
)

// LoadVerify 读取验证结果。文件不存在不算错误——首次运行就是空的。
func LoadVerify(path string) {
	verifyMu.Lock()
	defer verifyMu.Unlock()
	verifyPath = path
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	_ = json.Unmarshal(b, &verifyData)
}

// VerifyOf 查某个站点的验证记录。
func VerifyOf(id string) (VerifyRecord, bool) {
	verifyMu.RLock()
	defer verifyMu.RUnlock()
	v, ok := verifyData[id]
	return v, ok
}

// SetVerify 写入一条验证结论并立即落盘。
// 状态没变化时不重复写，避免 41 个任务每天各写一次盘。
func SetVerify(id, status, note string) error {
	verifyMu.Lock()
	if old, ok := verifyData[id]; ok && old.Status == status && old.Note == note {
		verifyMu.Unlock()
		return nil
	}
	verifyData[id] = VerifyRecord{Status: status, Note: note, At: time.Now().Unix()}
	data, err := json.MarshalIndent(verifyData, "", " ")
	p := verifyPath
	verifyMu.Unlock()
	if err != nil {
		return err
	}
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644)
}

// BackfillVerify 用历史执行记录回填验证状态。
// 只在 site-verify.json 首次生成时调用一次，之后以文件为准。
func BackfillVerify(last map[string][2]string) int {
	n := 0
	for id, v := range last {
		switch v[0] {
		case "success", "already":
			_ = SetVerify(id, VerifyVerified, "")
			n++
		case "manual":
			_ = SetVerify(id, VerifyBlocked, v[1])
			n++
		}
	}
	return n
}

// VerifyStats 汇总各状态数量，供首页展示“可用站点 / 待验证”。
func VerifyStats(ids []string, caps map[string]string) map[string]int {
	out := map[string]int{VerifyVerified: 0, VerifyPending: 0, VerifyBlocked: 0}
	for _, id := range ids {
		st, _ := ResolveVerify(id, caps[id])
		out[st]++
	}
	return out
}

// ResolveVerify 给出站点最终的验证状态：有执行记录以记录为准，
// 没有记录时默认待验证。
func ResolveVerify(id, capability string) (status, note string) {
	if v, ok := VerifyOf(id); ok && v.Status != "" {
		return v.Status, v.Note
	}
	// 能力说明由「能力」列单独展示，这里不重复；
	// 留空是为了让前端优先显示真实的上次执行结果（比如 HTTP 502）。
	return VerifyPending, ""
}

// checkinKeywords 命中任意一个就认为这个地址与任务相关。
// 注意：任务标识经常写在 query 里（Discuz 的 plugin.php?id=dsu_paulsign:sign、
// 米sign 的 id=k_misign:sign、?my-sign.htm），所以必须连 query 一起看，
// 只剥掉协议和域名。
var checkinKeywords = []string{
	"attendance", "checkin", "check-in", "check_in", "qiandao",
	"sign", "clock", "mission", "daily", "bonus", "credit",
}

// LooksLikeCheckin 判断一个地址是否指向任务类接口。
// 只看地址，不看请求方法——POST 到 admin-ajax.php 或充值页也很常见，
// 用方法当证据会把“充值”“登录”误判成任务。
func LooksLikeCheckin(raw string) bool {
	if i := strings.Index(raw, "://"); i > 0 {
		raw = raw[i+3:]
	}
	// 去掉域名部分，保留 path + query
	if j := strings.IndexAny(raw, "/?"); j >= 0 {
		raw = raw[j:]
	} else {
		return false
	}
	low := strings.ToLower(raw)
	for _, kw := range checkinKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}
