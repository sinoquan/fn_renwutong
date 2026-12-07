package server

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"renwutong/internal/netx"
)

// 站点健康巡检：站点会关停、换域名，一次性体检管不了多久，
// 所以做成每周自动扫一遍，失效的在站点库里标灰。
type healthState struct {
	mu        sync.RWMutex
	alive     map[string]bool
	checkedAt map[string]int64
	lastSweep int64
}

var health = &healthState{alive: map[string]bool{}, checkedAt: map[string]int64{}}

func healthFilePath(dataDir string) string { return filepath.Join(dataDir, "site-alive.json") }

type aliveRecord struct {
	Host  string `json:"host"`
	Name  string `json:"name"`
	Alive bool   `json:"alive"`
	Code  int    `json:"code"`
}

// loadHealth 读取历史巡检结果，并把结果灌进内存。
func loadHealth(dataDir string) {
	b, err := os.ReadFile(healthFilePath(dataDir))
	if err != nil {
		return
	}
	var rec map[string]aliveRecord
	if json.Unmarshal(b, &rec) != nil {
		return
	}
	health.mu.Lock()
	defer health.mu.Unlock()
	for id, r := range rec {
		health.alive[id] = r.Alive
	}
}

// AliveOf 返回站点存活状态：true 正常、false 已失效、ok=false 表示还没测过。
func AliveOf(id string) (bool, bool) {
	health.mu.RLock()
	defer health.mu.RUnlock()
	v, ok := health.alive[id]
	return v, ok
}

// StartHealthCheck 启动后台巡检：启动时补一次，之后每 7 天一次。
//
// hostOf 给出可探测站点的域名（不可探测返回 false）；list 返回注册表里全部站点 id。
// 以前只巡上一轮已经巡过的 id（242/553），从未进过结果文件的站点永远轮不到；
// 现在每轮从 list() 出发，凡是 hostOf 认可的都纳入。
func StartHealthCheck(dataDir string, hostOf func(id string) (string, bool), list func() []string) {
	loadHealth(dataDir)
	go func() {
		time.Sleep(90 * time.Second) // 让服务先稳定跑起来
		sweep(dataDir, hostOf, list)
		t := time.NewTicker(7 * 24 * time.Hour)
		defer t.Stop()
		for range t.C {
			sweep(dataDir, hostOf, list)
		}
	}()
}

func sweep(dataDir string, hostOf func(id string) (string, bool), list func() []string) {
	health.mu.RLock()
	last := health.lastSweep
	health.mu.RUnlock()
	if time.Now().Unix()-last < 6*24*3600 {
		return
	}
	slog.Info("开始站点巡检")
	client := &http.Client{
		// 单次 8s：500 多个站分批并发，超时再长会把一轮巡检拖到几十分钟。
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:     &tls.Config{InsecureSkipVerify: true},
			MaxIdleConnsPerHost: 2,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 4 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}

	ids := list()
	if len(ids) == 0 {
		return
	}

	// 上限 8 并发：对 NAS 友好，也不让一个慢站点拖住整轮（有 8s 超时兜底）。
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	var mu sync.Mutex
	rec := map[string]aliveRecord{}

	for _, id := range ids {
		host, ok := hostOf(id)
		if !ok || host == "" || strings.Contains(host, "{{") {
			continue
		}
		wg.Add(1)
		go func(id, host string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ok := probeHost(client, host)
			mu.Lock()
			rec[id] = aliveRecord{Host: host, Alive: ok}
			mu.Unlock()
		}(id, host)
	}
	wg.Wait()

	health.mu.Lock()
	for id, r := range rec {
		health.alive[id] = r.Alive
		health.checkedAt[id] = time.Now().Unix()
	}
	health.lastSweep = time.Now().Unix()
	health.mu.Unlock()

	if b, err := json.MarshalIndent(rec, "", " "); err == nil {
		_ = os.WriteFile(healthFilePath(dataDir), b, 0o600)
	}
	dead := 0
	for _, r := range rec {
		if !r.Alive {
			dead++
		}
	}
	slog.Info("站点巡检完成", "checked", len(rec), "dead", dead)
}

// probeHost 只要域名和端口通就算活着：4xx 说明站点还在，只是没登录。
func probeHost(client *http.Client, host string) bool {
	for _, scheme := range []string{"https", "http"} {
		req, err := http.NewRequest("GET", scheme+"://"+host+"/", nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", netx.PickUA())
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 8*1024))
		resp.Body.Close()
		return resp.StatusCode < 500
	}
	return false
}
