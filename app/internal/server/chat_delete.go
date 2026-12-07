package server

import (
	"errors"
	"net/http"

	"renwutong/internal/agent"
)

// handleChatDelete 删除一个对话会话（DELETE /api/agent/chat/{id} → {ok}）。
//
// 磁盘文件与内存态都由 agent.Service.DeleteChat 负责；这里只做 HTTP 映射：
//   - 会话正在处理 → 409，带上原因（前端直接展示）；
//   - 会话不存在 → 404。
func (s *Server) handleChatDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.agentSvc.DeleteChat(id); err != nil {
		switch {
		case errors.Is(err, agent.ErrNotFound):
			fail(w, 404, "会话不存在")
		default:
			fail(w, 409, err.Error())
		}
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
