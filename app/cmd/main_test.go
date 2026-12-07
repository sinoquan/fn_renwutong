package main

import (
	"testing"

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
