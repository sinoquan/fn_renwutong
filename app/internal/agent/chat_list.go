package agent

// P0.2 会话列表：AI 助手支持多会话（并行接入/历史回看）的查询层。
//
// 数据来源合并两处：
//   - 内存 s.chats：活跃会话的权威来源（锁内快照，避免与流水线 goroutine 竞争）；
//   - 磁盘 agent_chats/<id>.json：补齐不在内存的会话。正常情况下 recoverChats
//     已把全部历史载回内存，这里兜底手工放置/异常遗留的文件。
//
// 去重以 id 为键，内存优先 —— 内存里的状态比磁盘新（磁盘只在状态变更时写）。
//
// 列表只取轻量字段，绝不带 Messages/Draft/凭据。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// chatListLimit 列表返回上限：够回看历史了，再多前端也滚不到底。
const chatListLimit = 100

// ChatSummary 是会话列表项（GET /api/agent/chat/list 的元素，契约字段名逐字一致）。
type ChatSummary struct {
	ID        string `json:"id"`
	Title     string `json:"title"` // Note 非空用 Note，否则 URL
	Status    string `json:"status"`
	Stage     string `json:"stage"`
	URL       string `json:"url"`
	UpdatedAt int64  `json:"updatedAt"`
	CreatedAt int64  `json:"createdAt"`
}

// chatTitleOf 列表标题：用户首句（脱敏后的 Note）优先，其次站点地址，
// 最后回退到首条用户消息（Note 为空的会话）。统一截到 chatTitleLimit 个字符。
func chatTitleOf(c *ChatSession) string {
	if n := strings.TrimSpace(c.Note); n != "" {
		return clipTitle(n)
	}
	if u := strings.TrimSpace(c.URL); u != "" {
		return clipTitle(u)
	}
	for _, m := range c.Messages {
		if m.Role == ChatRoleUser && m.Kind == ChatKindText && strings.TrimSpace(m.Text) != "" {
			return clipTitle(m.Text)
		}
	}
	return c.ID
}

// clipTitle 把标题压成一行并截到 chatTitleLimit 个字符。
func clipTitle(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	r := []rune(s)
	if len(r) > chatTitleLimit {
		return string(r[:chatTitleLimit]) + "…"
	}
	return s
}

// ListChatSummaries 返回全部会话的列表快照，按 UpdatedAt 倒序、最多 chatListLimit 条。
func (s *Service) ListChatSummaries() []ChatSummary {
	// ① 内存活跃会话：锁内快照（只拷贝轻量小结构，不 clone 整个会话，
	//    也不在这里做磁盘 IO —— 全局锁是流水线发布状态的必经之路）。
	s.mu.Lock()
	byID := make(map[string]ChatSummary, len(s.chats))
	for _, c := range s.chats {
		byID[c.ID] = ChatSummary{
			ID:        c.ID,
			Title:     chatTitleOf(c),
			Status:    c.Status,
			Stage:     c.Stage,
			URL:       c.URL,
			UpdatedAt: c.UpdatedAt,
			CreatedAt: c.CreatedAt,
		}
	}
	s.mu.Unlock()

	// ② 锁外扫磁盘补齐不在内存的（内存优先，跳过已有 id）。
	//    半截文件/非法内容跳过，不让单个坏文件拖垮整个列表。
	entries, err := os.ReadDir(s.chatsDir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(s.chatsDir, e.Name()))
			if err != nil {
				continue
			}
			var c ChatSession
			if err := json.Unmarshal(b, &c); err != nil || c.ID == "" {
				continue
			}
			if _, ok := byID[c.ID]; ok {
				continue
			}
			byID[c.ID] = ChatSummary{
				ID:        c.ID,
				Title:     chatTitleOf(&c),
				Status:    c.Status,
				Stage:     c.Stage,
				URL:       c.URL,
				UpdatedAt: c.UpdatedAt,
				CreatedAt: c.CreatedAt,
			}
		}
	}

	// ③ UpdatedAt 倒序（CreatedAt/ID 做次级键，保证同秒时顺序稳定），截断上限。
	out := make([]ChatSummary, 0, len(byID))
	for _, it := range byID {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > chatListLimit {
		out = out[:chatListLimit]
	}
	return out
}
