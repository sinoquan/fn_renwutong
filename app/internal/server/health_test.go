package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestHealthSweepCoversAllListed：巡检以 list() 为准，而不是只巡上一轮结果文件里的 id。
// 三个站点：两个可探测（一个活、一个 5xx），一个没有域名（跳过）。
func TestHealthSweepCoversAllListed(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer live.Close()
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
	}))
	defer dead.Close()

	// 隔离全局 health 状态
	health.mu.Lock()
	prevAlive, prevSweep := health.alive, health.lastSweep
	health.alive = map[string]bool{"stale-from-old-file": true}
	health.lastSweep = 0
	health.mu.Unlock()
	t.Cleanup(func() {
		health.mu.Lock()
		health.alive, health.lastSweep = prevAlive, prevSweep
		health.mu.Unlock()
	})

	hostOf := func(id string) (string, bool) {
		switch id {
		case "a":
			return strings.TrimPrefix(live.URL, "http://"), true
		case "b":
			return strings.TrimPrefix(dead.URL, "http://"), true
		}
		return "", false
	}
	sweep(t.TempDir(), hostOf, func() []string { return []string{"a", "b", "no-host", "stale-from-old-file"} })

	if v, ok := AliveOf("a"); !ok || !v {
		t.Fatalf("新站点 a 应被巡检且判定存活，got alive=%v known=%v", v, ok)
	}
	if v, ok := AliveOf("b"); !ok || v {
		t.Fatalf("5xx 站点 b 应被巡检且判定失效，got alive=%v known=%v", v, ok)
	}
	if _, ok := AliveOf("no-host"); ok {
		t.Fatal("没有域名的站点不应被巡检")
	}
	health.mu.RLock()
	last := health.lastSweep
	health.mu.RUnlock()
	if time.Now().Unix()-last > 60 {
		t.Fatalf("巡检完成后应记录 lastSweep，got %d", last)
	}
}
