package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"renwutong/internal/notify"
)

// StartDigest 每天在用户设定的时间推一次「昨天怎么样」。
//
// 为什么按分钟轮询而不是定时器：改了时间要立刻生效，重算定时器不如每分钟比对一次简单。
// 发送成功后把日期写进 settings，重启当天不会重复推。
func (s *Scheduler) StartDigest(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				s.maybeDigest(now)
			}
		}
	}()
}

func (s *Scheduler) maybeDigest(now time.Time) {
	cfg := s.notifier.LoadSettings()
	if !cfg.DailyEnabled {
		return
	}
	hhmm := now.Format("15:04")
	// 允许 1 分钟的误差：轮询落在 XX:00:03 也要能触发。
	if hhmm != cfg.DailyTime && hhmm != shifted(cfg.DailyTime, 1) {
		return
	}
	today := now.Format("2006-01-02")
	if s.st.GetSetting("notifyDigestDay", "") == today {
		return
	}

	since := now.Add(-24 * time.Hour).Unix()
	total, success, failed, sites, err := s.st.DigestStats(since, 5)
	if err != nil {
		slog.Warn("统计日报数据失败", "err", err)
		return
	}
	if total == 0 {
		// 昨天一条都没跑（新装/全停用）：不发空日报，省得用户以为是噪音。
		_ = s.st.SetSetting("notifyDigestDay", today)
		return
	}

	lines := []string{
		fmt.Sprintf("共执行 %d 次，成功 %d，失败 %d", total, success, failed),
	}
	if len(sites) > 0 {
		lines = append(lines, "失败最多的站点："+strings.Join(sites, "、"))
	} else {
		lines = append(lines, "没有失败，一切正常。")
	}
	ev := notify.Event{
		Kind:     notify.EventDigest,
		SiteName: "每日汇总",
		TaskName: "",
		Message:  strings.Join(lines, "；"),
	}
	if n := s.notifier.Dispatch(context.Background(), []notify.Event{ev}); n > 0 {
		slog.Info("已发送每日汇总", "channels", n, "total", total)
	}
	_ = s.st.SetSetting("notifyDigestDay", today)
}

// shifted 把 "09:00" 往后推 n 分钟，用于容忍轮询误差。
func shifted(hhmm string, addMin int) string {
	p := strings.Split(hhmm, ":")
	if len(p) != 2 {
		return ""
	}
	h, err1 := strconv.Atoi(p[0])
	m, err2 := strconv.Atoi(p[1])
	if err1 != nil || err2 != nil {
		return ""
	}
	t := h*60 + m + addMin
	t = (t + 24*60) % (24 * 60)
	return fmt.Sprintf("%02d:%02d", t/60, t%60)
}
