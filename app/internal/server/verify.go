package server

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"

	"renwutong/internal/model"
	"renwutong/internal/netx"
	"renwutong/internal/sites"
)

// verifyItem 是「验证」页一行需要的信息。
type verifyItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Host        string `json:"host"`
	Category    string `json:"category"`
	CategoryTxt string `json:"categoryText"`
	Capability  string `json:"capability"`
	Status      string `json:"verifyStatus"`
	Note        string `json:"verifyNote"`
	HasTask     bool   `json:"hasTask"`
	TaskID      int64  `json:"taskId"`
	LastStatus  string `json:"lastStatus"`
	LastMessage string `json:"lastMessage"`
	AliveKnown  bool   `json:"aliveKnown"`
	Alive       bool   `json:"alive"`
}

// handleVerifyList 列出全部站点及其验证状态，供验证工作台和首页统计使用。
func (s *Server) handleVerifyList(w http.ResponseWriter, r *http.Request) {
	tasks, _ := s.st.ListTasks()
	bySite := map[string]*taskBrief{}
	for _, t := range tasks {
		bySite[t.SiteID] = &taskBrief{ID: t.ID, Status: t.LastStatus, Message: t.LastMessage}
	}

	all := s.reg.All()
	out := make([]verifyItem, 0, len(all))
	stats := map[string]int{"total": 0, "verified": 0, "pending": 0, "blocked": 0,
		"checkin": 0, "keepalive": 0, "withTask": 0}
	for _, site := range all {
		info := site.Info()
		host := ""
		if len(info.AllowedHosts) > 0 {
			host = info.AllowedHosts[0]
		}
		cat := info.Category
		// 模板给不出“这是什么站”，用抓到的画像补分类
		if m, ok := sites.LookupMeta(info.ID); ok && m.Category != "" {
			cat = model.Category(m.Category)
		}
		it := verifyItem{
			ID: info.ID, Name: info.Name, URL: info.URL, Host: host,
			Category: string(cat), CategoryTxt: sites.CategoryLabel(cat),
			Capability: info.Capability, Status: info.VerifyStatus, Note: info.VerifyNote,
		}
		if t, ok := bySite[info.ID]; ok {
			it.HasTask, it.TaskID = true, t.ID
			it.LastStatus, it.LastMessage = t.Status, t.Message
			stats["withTask"]++
		}
		if v, known := AliveOf(info.ID); known {
			it.AliveKnown, it.Alive = true, v
		}
		stats["total"]++
		switch info.Capability {
		case sites.CapCheckin:
			stats["checkin"]++
		default:
			stats["keepalive"]++
		}
		switch info.VerifyStatus {
		case sites.VerifyVerified:
			stats["verified"]++
		case sites.VerifyBlocked:
			stats["blocked"]++
		default:
			stats["pending"]++
		}
		out = append(out, it)
	}
	// 已验证的排最前——这一页的意义就是“哪些能用了”。
	order := map[string]int{sites.VerifyVerified: 0, sites.VerifyBlocked: 1, sites.VerifyPending: 2}
	sort.SliceStable(out, func(i, j int) bool {
		if order[out[i].Status] != order[out[j].Status] {
			return order[out[i].Status] < order[out[j].Status]
		}
		if out[i].HasTask != out[j].HasTask {
			return out[i].HasTask
		}
		return out[i].Name < out[j].Name
	})
	writeJSON(w, 200, map[string]any{"sites": out, "stats": stats})
}

type taskBrief struct {
	ID      int64
	Status  string
	Message string
}

// handleVerifyRun 批量验证。
// mode=task  有凭据：真实执行任务，跑完由调度器自动写回验证状态。
// mode=probe 无凭据：只探测首页可达性与任务入口，不能证明任务可用。
func (s *Server) handleVerifyRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string   `json:"mode"`
		IDs  []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}
	if len(req.IDs) == 0 {
		fail(w, 400, "没有选中站点")
		return
	}
	if len(req.IDs) > 60 {
		req.IDs = req.IDs[:60]
	}

	if req.Mode == "" || req.Mode == "task" {
		tasks, _ := s.st.ListTasks()
		taskOf := map[string]int64{}
		for _, t := range tasks {
			taskOf[t.SiteID] = t.ID
		}
		submitted := 0
		skipped := []map[string]string{}
		for _, id := range req.IDs {
			taskID := taskOf[id]
			if taskID == 0 {
				skipped = append(skipped, map[string]string{"id": id, "reason": "这个站点还没添加账号，只能做探测"})
				continue
			}
			if err := s.sch.RunNow(taskID); err != nil {
				skipped = append(skipped, map[string]string{"id": id, "reason": err.Error()})
				continue
			}
			submitted++
		}
		writeJSON(w, 200, map[string]any{"submitted": submitted, "skipped": skipped})
		return
	}

	// probe：同步并发探测，结果直接落盘
	type result struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	taskSet := map[string]bool{}
	if tasks, err := s.st.ListTasks(); err == nil {
		for _, t := range tasks {
			taskSet[t.SiteID] = true
		}
	}
	results := make([]result, 0, len(req.IDs))
	var mu sync.Mutex
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, id := range req.IDs {
		site, ok := s.reg.Get(id)
		if !ok {
			continue
		}
		info := site.Info()
		if len(info.AllowedHosts) == 0 {
			mu.Lock()
			results = append(results, result{ID: id, Status: sites.VerifyPending, Note: "规则里没有固定域名，无法探测"})
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(id, host, proxy string, hasTask bool) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			st, note := probeSite(s.client, host, proxy)
			// 已经加了账号的站点，状态只由真实执行决定。
			// 探测看到的人机验证不代表任务过不去——Cookie 里带 cf_clearance 是可以过的。
			if !hasTask {
				_ = sites.SetVerify(id, st, note)
			}
			mu.Lock()
			results = append(results, result{ID: id, Status: st, Note: note})
			mu.Unlock()
		}(id, info.AllowedHosts[0], "", taskSet[id])
	}
	wg.Wait()
	writeJSON(w, 200, map[string]any{"results": results})
}

// probeSite 只访问首页，判断域名是否还活着、是否是 Cloudflare 挑战页。
// 它不能证明任务接口可用——那只靠真实账号执行才能确定。
func probeSite(client *netx.Client, host, proxy string) (string, string) {
	for _, scheme := range []string{"https", "http"} {
		u := scheme + "://" + host + "/"
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("User-Agent", netx.PickUA())
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		resp, err := client.Do(req, []string{host}, proxy)
		if err != nil {
			cancel()
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		resp.Body.Close()
		cancel()
		body := decodeHTML(b)
		low := strings.ToLower(body)

		if resp.StatusCode == 403 && (strings.Contains(low, "just a moment") || strings.Contains(low, "cf-browser-verification")) {
			// 不是失效：把浏览器里含 cf_clearance 的 Cookie 填进来仍可能过。
			return sites.VerifyPending, "首页有人机验证，普通请求打不开；带 cf_clearance 的 Cookie 可以再试"
		}
		if resp.StatusCode >= 500 {
			return sites.VerifyBlocked, "站点返回 HTTP " + strconv.Itoa(resp.StatusCode) + "，源站异常或已关闭"
		}
		// 首页能打开，再看有没有任务入口的痕迹
		suffix := pageSuffix(body)
		for _, kw := range []string{"签到", "attendance", "checkin", "sign-in", "每日签到", "打卡"} {
			if strings.Contains(low, kw) {
				return sites.VerifyPending, "首页可达，页面上有任务入口（填账号后可验证）" + suffix
			}
		}
		return sites.VerifyPending, "首页可达，未发现任务字样" + suffix
	}
	return sites.VerifyBlocked, "域名连不上，可能已停用或换域名"
}

// pageSuffix 从首页里抠出标题与站点自述，拼成一句人话。
// 规则库里的 summary 大多是「每日任务」这种模板文案，判断不了这站是干嘛的；
// 真正能说明用途的是它自己的 <title> 和 meta description。
func pageSuffix(body string) string {
	var parts []string
	if m := htmlTitleRe.FindStringSubmatch(body); len(m) > 1 {
		t := strings.TrimSpace(html.UnescapeString(stripTags(m[1])))
		if t != "" {
			parts = append(parts, "标题："+clipRunes(t, 60))
		}
	}
	for _, re := range []*regexp.Regexp{metaDescReA, metaDescReB} {
		if m := re.FindStringSubmatch(body); len(m) > 1 {
			d := strings.TrimSpace(html.UnescapeString(stripTags(m[1])))
			if d != "" && !strings.EqualFold(d, partsTitle(parts)) {
				parts = append(parts, "简介："+clipRunes(d, 80))
			}
			break
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " · " + strings.Join(parts, " · ")
}

func partsTitle(parts []string) string {
	for _, p := range parts {
		if strings.HasPrefix(p, "标题：") {
			return strings.TrimPrefix(p, "标题：")
		}
	}
	return ""
}

var (
	htmlTitleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	metaDescReA = regexp.MustCompile(`(?is)<meta[^>]+name=["']description["'][^>]*content=["']([^"']*)["']`)
	metaDescReB = regexp.MustCompile(`(?is)<meta[^>]+content=["']([^"']*)["'][^>]*name=["']description["']`)
	tagRe       = regexp.MustCompile(`(?s)<[^>]*>`)
)

func stripTags(s string) string { return tagRe.ReplaceAllString(s, " ") }

func clipRunes(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// decodeHTML 处理 GBK/GB2312 站点。
// 国内这些老站大量是 GBK，按 UTF-8 硬读会把标题变成一串 �，
// 而标题恰恰是判断"这站是干嘛的"的唯一线索，丢了就没法逐站核对。
func decodeHTML(b []byte) string {
	head := b
	if len(head) > 2048 {
		head = head[:2048]
	}
	lh := bytes.ToLower(head)
	gbk := bytes.Contains(lh, []byte("charset=gbk")) ||
		bytes.Contains(lh, []byte("charset=gb2312")) ||
		bytes.Contains(lh, []byte("charset=gb18030"))
	if gbk {
		if out, _, err := transform.Bytes(simplifiedchinese.GBK.NewDecoder(), b); err == nil {
			return string(out)
		}
	}
	return string(b)
}
