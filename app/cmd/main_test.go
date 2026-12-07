package main

import (
	"strconv"
	"testing"
	"time"

	"renwutong/internal/store"
)

// openTestStore 在临时目录开一个库。
func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// TestDueForCloudSync：daily/weekly 按上次同步时间判断是否到点；off/未知周期永不到点。
func TestDueForCloudSync(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().Unix()
	cases := []struct {
		cron  string
		last  int64
		want  bool
		label string
	}{
		{"daily", now - 25*3600, true, "daily 超过 24h 应到点"},
		{"daily", now - 2*3600, false, "daily 未到 24h 不应到点"},
		{"weekly", now - 8*24*3600, true, "weekly 超过 7 天应到点"},
		{"weekly", now - 24*3600, false, "weekly 未到 7 天不应到点"},
		{"off", 0, false, "off 永不到点"},
		{"hourly", 0, false, "未知周期永不到点"},
	}
	for _, c := range cases {
		_ = st.SetSetting("cookiecloudLastSync", strconv.FormatInt(c.last, 10))
		if got := dueForCloudSync(st, c.cron); got != c.want {
			t.Errorf("%s：dueForCloudSync(%s) = %v, want %v", c.label, c.cron, got, c.want)
		}
	}
}

// TestAutoUpdateSwitchReadsSetting：自更新开关每轮从 settings 读，默认关，设置页改完立刻可读。
func TestAutoUpdateSwitchReadsSetting(t *testing.T) {
	st := openTestStore(t)
	if st.GetSetting("autoUpdate", "false") == "true" {
		t.Fatal("默认 autoUpdate 应为关")
	}
	_ = st.SetSetting("autoUpdate", "true")
	if st.GetSetting("autoUpdate", "false") != "true" {
		t.Fatal("设置页改 autoUpdate 后应能立刻读到")
	}
	_ = st.SetSetting("autoUpdate", "false")
	if st.GetSetting("autoUpdate", "false") == "true" {
		t.Fatal("关回去后应立刻读到 false")
	}
}
