package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"renwutong/internal/model"
	"renwutong/internal/sites"
)

// probeResult 是一次试跑的结果。刻意与 model.Run 结构不同：
// 试跑不落库、不产生执行记录，所以没有 run id / 时间戳这些"历史"字段。
type probeResult struct {
	Key      string              `json:"key"`
	Type     string              `json:"type"`
	Status   string              `json:"status"`
	Message  string              `json:"message"`
	Detail   string              `json:"detail,omitempty"`
	Duration int64               `json:"durationMs"`
	Results  []model.ResultValue `json:"results,omitempty"`
	// Reward 本次试跑抽到的奖励（「九零币 21」）；抽不到就不出现。
	// 试跑不落库，但奖励是"这次到底得了什么"最直观的证据，规则作者需要它。
	Reward string `json:"reward,omitempty"`
	Error  string `json:"error,omitempty"`
}

// handleProbeTask 用任务里已存的凭据，试跑站点声明的任意任务类型，**不写库、不产生执行记录**。
//
// 为什么需要它：规则作者要逐个站点核对「签到 / 模拟登录 / 保活」到底跑成什么样，
// 而凭据是加密在库里的，外部没法新建任务去试另一个类型。
// 这个接口在服务端解密后直接跑，跑完就丢，不会污染用户的执行历史和统计。
//
// 执行路径与调度器**逐字对齐**（模拟登录类型强制预热 + 停顿），
// 否则试跑结果与真实执行不一致，等于白测。
func (s *Server) handleProbeTask(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		fail(w, 400, "任务 ID 不合法")
		return
	}
	var req struct {
		Keys []string `json:"keys"`
		// Dump 为 true 时，把每一步的原始响应写到 data 目录，供排查规则用。
		Dump bool `json:"dump"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, "参数格式错误")
		return
	}

	task, err := s.st.GetTask(id)
	if err != nil || task == nil {
		fail(w, 404, "任务不存在")
		return
	}
	site, ok := s.reg.Get(task.SiteID)
	if !ok {
		fail(w, 404, "站点不存在")
		return
	}

	fields := make(map[string]string, len(task.Fields))
	for k, v := range task.Fields {
		plain, derr := s.key.Decrypt(task.ID, k, v)
		if derr != nil {
			fail(w, 500, "凭据不可解，请恢复密钥文件或重新填写")
			return
		}
		fields[k] = plain
	}

	// 不给 keys 就试跑该站点声明的全部任务；顺序按规则声明来。
	specs := specsFor(site)
	keys := req.Keys
	if len(keys) == 0 {
		for _, sp := range specs {
			keys = append(keys, sp.Key)
		}
	}
	byKey := make(map[string]model.TaskSpec, len(specs))
	for _, sp := range specs {
		byKey[sp.Key] = sp
	}

	out := make([]probeResult, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		spec, exists := byKey[k]
		if !exists {
			out = append(out, probeResult{Key: k, Status: "invalid", Message: "该站点没有这个任务"})
			continue
		}
		started := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		// 与 scheduler.runTask 完全一致：模拟登录类型先预热再停顿，
		// 这条不复制就会测出一个"真实执行永远拿不到"的结果。
		if spec.Type == model.TypeLogin {
			if wp, ok := site.(sites.Warmer); ok {
				_ = wp.Warmup(ctx)
				time.Sleep(1500 * time.Millisecond)
			}
		}
		res, rerr := sites.RunTask(ctx, site, k, fields)
		cancel()
		pr := probeResult{
			Key: k, Type: spec.Type, Status: res.Status, Message: res.Message,
			Detail: res.Detail, Duration: time.Since(started).Milliseconds(), Results: res.Results,
			Reward: res.Reward,
		}
		if rerr != nil {
			pr.Error = rerr.Error()
		}
		out = append(out, pr)
	}

	// dump：把每一步的原始 HTML 写到 data 目录，供规则排查（仅本次调用触发）。
	// 各家签到插件的真实请求只能从页面里看出来，看不到 HTML 就只能靠猜。
	if req.Dump {
		if br, ok := site.(interface{ LastStepBodies() []sites.StepBody }); ok {
			for i, b := range br.LastStepBodies() {
				name := fmt.Sprintf("%s-%d.html", sanitizeFile(b.Name), i+1)
				path := filepath.Join(s.dataDir, "dump-"+name)
				_ = os.WriteFile(path, []byte("<!-- "+b.URL+" -->\n"+b.Body), 0644)
				slog.Info("已导出步骤响应", "path", path, "step", b.Name)
			}
		}
	}
	slog.Info("站点试跑完成", "task", id, "site", task.SiteID, "keys", len(out))
	writeJSON(w, 200, map[string]any{"taskId": id, "siteId": task.SiteID, "results": out})
}

// sanitizeFile 把步骤名变成安全的文件名（中文步骤名很多，只保留字母数字和横线）。
func sanitizeFile(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "step"
	}
	if len(out) > 24 {
		out = out[:24]
	}
	return out
}
