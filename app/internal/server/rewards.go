package server

import (
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 各站对「魔力」的叫法不同；裸数字按站点补单位，和前端 Tasks.vue 的映射保持一致。
// 每一条都核对过站点页面原文（2026-11-30 全量审计）：agsvpt 页面写「冰晶 [ 使用 ]:」、
// ptlgs 写「工分 [ 使用 ]:」、springsunday 写「[ 茉莉: 815.7K ]」；其余裸数字站点
// 的页面都是「魔力值 …[签到已得N]」，落到默认的魔力。
var rewardMagicNames = map[string]string{
	"audiences":      "爆米花",
	"dicmusic":       "积分",
	"hhanclub":       "憨豆",
	"qd-90wd":        "九零币",
	"agsvpt":         "冰晶",
	"ptlgs":          "工分",
	"springsunday":   "茉莉",
	"qd-tpl-51066":   "金币",   // 不移之火：奖励规则页原文「基础奖励: 1~2 枚金币」
	"qd-invites-fun": "药丸",   // invites.fun：money_name = "[money] 药丸"
	"qd-33iq":        "学识",   // 33IQ：签到文案「获得 +N 学识奖励」，规则 reward 抠 score
	"qd-mc":          "知识碎片", // MC百科：语言包「获得知识碎片 %s 个！」，规则 reward 抠 amount
}

// 文案末尾的数字（允许千分位和小数）："九零币 21" / "魔力值 1,090,966.2" / "70"
// 超过这个数基本可以断定是"账号余额"，不是"本次签到所得"
const balanceLikeThreshold = 100_000

// 已知币种白名单：像"连续签到第 20 天"这种文案会被解析成 unit="连续签到第"，
// 它不是收益，直接丢掉。
var knownRewardUnits = map[string]bool{
	"魔力": true, "憨豆": true, "积分": true, "爆米花": true,
	"金币": true, "论坛币": true, "九零币": true, "鸿鹄币": true, "经验": true,
	"冰晶": true, "工分": true, "茉莉": true, "药丸": true,
	"学识": true, "知识碎片": true,
	// 流量站点（qd-tpl-89910）签到给的是流量字节数，parseRewardUnit 会按 1024 进制
	// 换成 B/KB/MB/GB。聚合是按 unit 分组（dayUnit{day,unit}）的，流量单独成类、
	// 不与魔力/积分相加，所以加进白名单不污染其它币种口径，还能在首页「今天到账」看到。
	"B": true, "KB": true, "MB": true, "GB": true,
}

var rewardAmountRe = regexp.MustCompile(`([0-9][0-9,]*(?:\.[0-9]+)?)\s*$`)

// parseRewardUnit 把奖励文案拆成「币种 + 数值」。
// 裸数字（PT 站最常见）按站点补单位，补不到就当「魔力」。
func parseRewardUnit(reward, siteID string) (unit string, amount float64, ok bool) {
	txt := strings.TrimSpace(reward)
	if txt == "" {
		return "", 0, false
	}
	m := rewardAmountRe.FindStringSubmatch(txt)
	if m == nil {
		return "", 0, false
	}
	num, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
	if err != nil {
		return "", 0, false
	}
	unit = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(txt[:len(txt)-len(m[0])]), "+"))
	unit = strings.TrimSuffix(unit, "值") // 魔力值 → 魔力
	if unit == "" {
		// 流量站点：签到成功的 reward 是本次获得的流量字节数（{"data":67108864}），
		// 直接显示「+67108864」没有意义。按 1024 进制换成 GB/MB/KB/B，
		// 与前端 Tasks.vue / TaskDetailPanel.vue / Home.vue 的换算保持一致。
		if siteID == "qd-tpl-89910" {
			size, u := formatTrafficBytes(num)
			return u, size, true
		}
		if v, hit := rewardMagicNames[siteID]; hit {
			unit = v
		} else if strings.HasPrefix(siteID, "qd-") {
			// 论坛（Discuz 签到插件）返回的是裸数字，语义是积分/经验，不是魔力
			unit = "积分"
		} else {
			unit = "魔力"
		}
	}
	return unit, num, true
}

// formatTrafficBytes 把字节数按 1024 进制转成人类可读的数值 + 单位。
// >=1 GiB→GB、>=1 MiB→MB、>=1 KiB→KB、否则 B；数值保留最多 2 位小数。
// 与前端 Tasks.vue / TaskDetailPanel.vue / Home.vue 的换算保持同一取整规则。
func formatTrafficBytes(n float64) (float64, string) {
	switch {
	case n >= 1<<30:
		return math.Round(n/(1<<30)*100) / 100, "GB"
	case n >= 1<<20:
		return math.Round(n/(1<<20)*100) / 100, "MB"
	case n >= 1<<10:
		return math.Round(n/(1<<10)*100) / 100, "KB"
	default:
		return n, "B"
	}
}

type rewardPoint struct {
	Day   string  `json:"day"`
	Unit  string  `json:"unit"`
	Earn  float64 `json:"earn"`
	Sites int     `json:"sites"`
}

// rewardDailyPoint 是某个站点某一天的收益（卡片迷你 sparkline 用）
type rewardDailyPoint struct {
	Day  string  `json:"day"`
	Earn float64 `json:"earn"`
}

type rewardSiteRow struct {
	SiteID string  `json:"siteId"`
	Name   string  `json:"name"`
	Unit   string  `json:"unit"`
	Total  float64 `json:"total"`
	Days   int     `json:"days"`
	// Daily 按日期升序，只含有收益的天（前端按它画 sparkline）
	Daily []rewardDailyPoint `json:"daily"`
	// 内部用：统计"有收益的不同天数" + 每日累计
	last     map[string]struct{}
	dailyAcc map[string]float64
}

// handleStatsRewards 按天 × 币种聚合近 N 天的收益，并给出各站累计。
// 同币种才相加，不跨币种硬加总（魔力 + 憨豆没有意义）。
func (s *Server) handleStatsRewards(w http.ResponseWriter, r *http.Request) {
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 365 {
			days = n
		}
	}
	since := time.Now().AddDate(0, 0, -days+1).Truncate(24 * time.Hour).Unix()
	rows, err := s.st.RewardRunsSince(since)
	if err != nil {
		fail(w, 500, "读取收益记录失败")
		return
	}

	type dayUnit struct{ day, unit string }
	agg := map[dayUnit]*rewardPoint{}
	// 按「日期+币种」统计去重站点数：原来用 map[unit]，跨天会共用集合导致后面几天 sites=0
	siteDay := map[dayUnit]map[string]struct{}{}
	siteAgg := map[string]*rewardSiteRow{}

	// 同一任务同一天可能跑多次（手动重跑 / 定时 + 手动），收益只算一次，
	// 否则「1PTBar 一天 +70」会被累加成 +140。
	seenTaskDay := map[string]struct{}{}

	for _, row := range rows {
		day0 := time.Unix(row.StartedAt, 0).Format("2006-01-02")
		dedupKey := strconv.FormatInt(row.TaskID, 10) + "|" + day0
		if _, dup := seenTaskDay[dedupKey]; dup {
			continue
		}

		unit, amt, ok := parseRewardUnit(row.Reward, row.SiteID)
		if !ok {
			continue
		}
		// 两道过滤：
		// ① task_kind=login 的 reward 是账号余额（在 SQL 里排掉了）
		// ② 历史记录（改「本次签到获得」规则之前跑的）即使是 checkin，
		//    reward 也抓到了余额（千万级）。真实签到收益只有几百到几千，
		//    所以再用一个上限兜住。10 万这个数远高于正常签到、远低于余额。
		if amt >= balanceLikeThreshold {
			continue
		}
		if !knownRewardUnits[unit] {
			continue
		}
		// 通过全部过滤才算"这个任务今天已经计过"，避免无效记录把有效记录挡掉
		seenTaskDay[dedupKey] = struct{}{}
		day := time.Unix(row.StartedAt, 0).Format("2006-01-02")

		k := dayUnit{day, unit}
		p := agg[k]
		if p == nil {
			p = &rewardPoint{Day: day, Unit: unit}
			agg[k] = p
		}
		p.Earn += amt
		if siteDay[k] == nil {
			siteDay[k] = map[string]struct{}{}
		}
		if _, seen := siteDay[k][row.SiteID]; !seen {
			siteDay[k][row.SiteID] = struct{}{}
			p.Sites++
		}

		sk := row.SiteID + "|" + unit
		sr := siteAgg[sk]
		if sr == nil {
			name := row.SiteID
			if info, hit := s.reg.Get(row.SiteID); hit {
				if n := info.Info().Name; n != "" {
					name = n
				}
			}
			sr = &rewardSiteRow{SiteID: row.SiteID, Name: name, Unit: unit, last: map[string]struct{}{}, dailyAcc: map[string]float64{}}
			siteAgg[sk] = sr
		}
		sr.Total += amt
		sr.dailyAcc[day] += amt
		if _, seen := sr.last[day]; !seen {
			sr.last[day] = struct{}{}
			sr.Days++
		}
	}

	series := make([]*rewardPoint, 0, len(agg))
	for _, p := range agg {
		series = append(series, p)
	}
	sort.Slice(series, func(i, j int) bool {
		if series[i].Day != series[j].Day {
			return series[i].Day < series[j].Day
		}
		return series[i].Unit < series[j].Unit
	})

	bySite := make([]*rewardSiteRow, 0, len(siteAgg))
	for _, v := range siteAgg {
		if len(v.dailyAcc) > 0 {
			v.Daily = make([]rewardDailyPoint, 0, len(v.dailyAcc))
			for d, e := range v.dailyAcc {
				v.Daily = append(v.Daily, rewardDailyPoint{Day: d, Earn: e})
			}
			sort.Slice(v.Daily, func(i, j int) bool { return v.Daily[i].Day < v.Daily[j].Day })
		}
		bySite = append(bySite, v)
	}
	sort.Slice(bySite, func(i, j int) bool { return bySite[i].Total > bySite[j].Total })
	if len(bySite) > 50 {
		bySite = bySite[:50]
	}

	writeJSON(w, 200, map[string]any{"days": days, "series": series, "bySite": bySite})
}
