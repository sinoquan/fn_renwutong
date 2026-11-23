package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"
)

// 升级是一个"下载几分钟 + 校验 + 替换 + 重启"的长任务，
// 不能用一次 HTTP 请求去等：慢线路实测要 5 分多钟，浏览器和反代都会先超时。
// 所以拆成"启动任务 → 前端轮询状态"。
type updateState struct {
	mu      sync.Mutex
	running bool
	phase   string // downloading / verifying / restarting / failed / done
	got     int64
	total   int64
	to      string
	err     string
	started int64
}

func (s *Server) updateSnapshot() map[string]any {
	u := &s.updState
	u.mu.Lock()
	defer u.mu.Unlock()
	pct := 0
	if u.total > 0 {
		pct = int(u.got * 100 / u.total)
		if pct > 100 {
			pct = 100
		}
	}
	return map[string]any{
		"running": u.running, "phase": u.phase, "percent": pct,
		"got": u.got, "total": u.total, "to": u.to, "error": u.err, "startedAt": u.started,
	}
}

// handleUpdateApply 只负责"启动"升级任务，立刻返回；真正的替换由脚本在后台完成。
func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	u := &s.updState
	u.mu.Lock()
	if u.running {
		u.mu.Unlock()
		fail(w, 409, "升级正在进行中")
		return
	}
	if s.upd.BinPath == "" {
		u.mu.Unlock()
		fail(w, 400, "当前运行方式不支持自升级，请用安装包覆盖")
		return
	}
	u.running = true
	u.phase = "downloading"
	u.got, u.total, u.err = 0, 0, ""
	u.to = ""
	u.started = time.Now().Unix()
	u.mu.Unlock()

	go func() {
		defer func() { u.mu.Lock(); u.running = false; u.mu.Unlock() }()
		ctx := context.Background()

		staged, m, err := s.upd.StageWithProgress(ctx, func(got, total int64) {
			u.mu.Lock()
			u.got, u.total = got, total
			u.mu.Unlock()
		})
		if err != nil {
			u.mu.Lock()
			u.phase, u.err = "failed", err.Error()
			u.mu.Unlock()
			slog.Warn("升级失败", "err", err)
			return
		}
		u.mu.Lock()
		u.phase, u.to = "restarting", m.Version
		u.mu.Unlock()

		if err := s.upd.Apply(staged); err != nil {
			u.mu.Lock()
			u.phase, u.err = "failed", err.Error()
			u.mu.Unlock()
			slog.Warn("升级替换失败", "err", err)
			return
		}
		slog.Info("升级就绪，进程即将重启", "from", s.version, "to", m.Version)
		time.Sleep(1200 * time.Millisecond)
		os.Exit(0)
	}()

	writeJSON(w, 200, map[string]any{"started": true})
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.updateSnapshot())
}

var _ = fmt.Sprintf
