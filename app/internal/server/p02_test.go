package server

// P0.2 两个接口的 handler 测试：
//   - GET /api/logs/tail：文件缺失 → missing=true；尾部 n 行按文件顺序；
//     n 超上限 clamp 到 1000；>1MB 大文件只读尾部（半行丢弃）。
//   - GET /api/agent/chat/list：内存活跃会话与磁盘历史合并去重（内存优先）、
//     updatedAt 倒序、title 的 Note/URL 回退、100 条上限。

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"renwutong/internal/agent"
	"renwutong/internal/ai"
)

// ---------------------------------------------------------------------------
// GET /api/logs/tail
// ---------------------------------------------------------------------------

// callLogsTail 直调 handler，返回解码后的响应。
func callLogsTail(t *testing.T, srv *Server, query string) (lines []string, missing bool) {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/logs/tail"+query, nil)
	rec := httptest.NewRecorder()
	srv.handleLogsTail(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET /api/logs/tail%s = %d；body=%s", query, rec.Code, rec.Body.String())
	}
	var out struct {
		Lines   []string `json:"lines"`
		Missing bool     `json:"missing"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON：%v；body=%s", err, rec.Body.String())
	}
	return out.Lines, out.Missing
}

func TestLogsTailMissing(t *testing.T) {
	srv := newAITestServer(t) // dataDir 是空临时目录，app.log 不存在（本地开发常态）
	lines, missing := callLogsTail(t, srv, "")
	if !missing {
		t.Fatal("文件不存在时 missing 应为 true")
	}
	if len(lines) != 0 {
		t.Fatalf("missing 时 lines 应为空，got %d 条", len(lines))
	}
}

func TestLogsTailOrderAndDefault(t *testing.T) {
	srv := newAITestServer(t)
	var b strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&b, "2026/12/04 22:07:%02d INFO 站点巡检完成 idx=%02d\n", i, i)
	}
	if err := os.WriteFile(filepath.Join(srv.dataDir, "app.log"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	// 默认 n=300：30 行全量、保文件顺序（时间正序）。
	lines, missing := callLogsTail(t, srv, "")
	if missing {
		t.Fatal("文件存在时 missing 应为 false")
	}
	if len(lines) != 30 {
		t.Fatalf("默认参数应返回全部 30 行，got %d", len(lines))
	}
	if !strings.Contains(lines[0], "idx=00") || !strings.Contains(lines[29], "idx=29") {
		t.Fatalf("顺序不是文件序：首=%q 末=%q", lines[0], lines[29])
	}

	// ?n=10：最后 10 行、保文件顺序。
	lines, _ = callLogsTail(t, srv, "?n=10")
	if len(lines) != 10 {
		t.Fatalf("n=10 应返回 10 行，got %d", len(lines))
	}
	if !strings.Contains(lines[0], "idx=20") || !strings.Contains(lines[9], "idx=29") {
		t.Fatalf("尾 10 行内容不对：首=%q 末=%q", lines[0], lines[9])
	}

	// ?n=1000：超过实际行数 → 全量。
	lines, _ = callLogsTail(t, srv, "?n=1000")
	if len(lines) != 30 {
		t.Fatalf("n=1000 应返回全部 30 行，got %d", len(lines))
	}

	// 非法 n（负数/非数字）回落默认 300。
	lines, _ = callLogsTail(t, srv, "?n=-5")
	if len(lines) != 30 {
		t.Fatalf("非法 n 应回落默认值，got %d 行", len(lines))
	}
}

func TestLogsTailClampAndBigFile(t *testing.T) {
	srv := newAITestServer(t)

	// ① 1100 行 × 190B ≈ 209KB：?n=2000 被 clamp 到 1000。
	var b strings.Builder
	for i := 0; i < 1100; i++ {
		fmt.Fprintf(&b, "row-%04d %s\n", i, strings.Repeat("x", 180))
	}
	if err := os.WriteFile(filepath.Join(srv.dataDir, "app.log"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, _ := callLogsTail(t, srv, "?n=2000")
	if len(lines) != 1000 {
		t.Fatalf("n=2000 应 clamp 到 1000 行，got %d", len(lines))
	}
	if !strings.Contains(lines[0], "row-0100") || !strings.Contains(lines[999], "row-1099") {
		t.Fatalf("clamp 后取的不是最后 1000 行：首=%q 末=%q", lines[0], lines[999])
	}

	// ② 2600 行 × 510B ≈ 1.26MB > 1MB：只读尾部，第一条不能是半行。
	var c strings.Builder
	for i := 0; i < 2600; i++ {
		fmt.Fprintf(&c, "big-%04d %s\n", i, strings.Repeat("y", 500))
	}
	if err := os.WriteFile(filepath.Join(srv.dataDir, "app.log"), []byte(c.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, _ = callLogsTail(t, srv, "?n=1000")
	if len(lines) != 1000 {
		t.Fatalf("大文件应返回 1000 行，got %d", len(lines))
	}
	firstIdx := -1
	for i, ln := range lines {
		// 每行必须完整："big-XXXX " + 500 个 y（去掉换行符后恰好 509 字节）。
		if !strings.HasPrefix(ln, "big-") || len(ln) != 509 {
			t.Fatalf("第 %d 行是半行/脏行（len=%d）：%q", i, len(ln), trimRunes(ln, 60))
		}
		if i == 0 {
			num, err := strconv.Atoi(strings.TrimPrefix(ln[:8], "big-"))
			if err != nil {
				t.Fatalf("首行格式异常：%q", trimRunes(ln, 60))
			}
			firstIdx = num
		}
	}
	// 文件最后一行必须在尾部返回里。
	if !strings.Contains(lines[999], "big-2599") {
		t.Fatalf("末行 = %q, want big-2599", trimRunes(lines[999], 60))
	}
	// 截断生效：首行号必须远大于 0（约 1600，500 只是保守下限）。
	if firstIdx < 500 {
		t.Fatalf("大文件首行号 = %d，说明没有只读尾部 1MB", firstIdx)
	}
}

// ---------------------------------------------------------------------------
// GET /api/agent/chat/list
// ---------------------------------------------------------------------------

type chatListItem struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Stage     string `json:"stage"`
	URL       string `json:"url"`
	UpdatedAt int64  `json:"updatedAt"`
	CreatedAt int64  `json:"createdAt"`
}

type chatListResp struct {
	Sessions []chatListItem `json:"sessions"`
}

// callChatList 直调 handler，返回解码后的响应。
func callChatList(t *testing.T, srv *Server) chatListResp {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/agent/chat/list", nil)
	rec := httptest.NewRecorder()
	srv.handleChatList(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET /api/agent/chat/list = %d；body=%s", rec.Code, rec.Body.String())
	}
	var out chatListResp
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON：%v；body=%s", err, rec.Body.String())
	}
	return out
}

// writeDiskChat 往 agent_chats 目录铺一个磁盘会话文件（列表接口的磁盘数据源）。
func writeDiskChat(t *testing.T, srv *Server, c agent.ChatSession) {
	t.Helper()
	dir := filepath.Join(srv.dataDir, "agent_chats")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, c.ID+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestChatListMergeSortTitle(t *testing.T) {
	srv := newAITestServer(t)
	// 会话开场 fetch 失败即 chatFail（LLM 桩不会被调用，factory 返回 nil 即可）。
	srv.agentSvc.SetClientFactory(func(agent.AISettings) ai.Client { return nil })
	// 存 AI 配置（否则 StartChat 400 ErrNoSettings）。
	callHandler(t, srv, "PUT", "/api/settings/ai", map[string]string{
		"baseUrl": "http://llm.example.com", "apiKey": "k", "model": "m",
	}, 200)

	// ① 空状态：没有会话时不报错、空数组。
	if got := callChatList(t, srv); len(got.Sessions) != 0 {
		t.Fatalf("空状态应返回空列表，got %d", len(got.Sessions))
	}

	// ② 内存活跃会话：真实走一轮（站点拒连 → failed）。同时它会落盘，
	//    天然构成「同 id 内存+磁盘两处」的去重用例。
	note := "http://127.0.0.1:1/ 帮我接入测试站"
	created := chatCall(t, srv, "POST", "/api/agent/chat", "",
		map[string]string{"text": note}, 200)
	memID, _ := created["id"].(string)
	if memID == "" {
		t.Fatalf("创建会话没有返回 id：%v", created)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, _ := srv.agentSvc.Chat(memID)
		if c != nil && c.Status != agent.ChatStatusRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("内存会话超时未结束")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// ③ 磁盘历史会话 ×2：一个 title 走 URL 回退（Note 空），一个用 Note。
	//    updatedAt 一个极大（排最前）、一个中等（排最后）。
	writeDiskChat(t, srv, agent.ChatSession{
		ID: "disk-url-fallback", URL: "http://fallback.example.com",
		Status: agent.ChatStatusReady, Stage: agent.ChatStageIdle,
		UpdatedAt: time.Now().Add(time.Hour).Unix() * 1000, CreatedAt: 100,
	})
	writeDiskChat(t, srv, agent.ChatSession{
		ID: "disk-note-title", URL: "http://note.example.com",
		Note:   "北洋园的号，Cookie 最新的那个",
		Status: agent.ChatStatusAccepted, Stage: agent.ChatStageIdle,
		UpdatedAt: 50, CreatedAt: 40,
	})

	got := callChatList(t, srv)
	if len(got.Sessions) != 3 {
		t.Fatalf("应返回 3 条会话（内存 1 + 磁盘 2，内存去重），got %d：%v", len(got.Sessions), got.Sessions)
	}

	// 排序：updatedAt 严格非递增。disk-url-fallback（极大值）必须第一。
	if got.Sessions[0].ID != "disk-url-fallback" {
		t.Fatalf("updatedAt 最大的会话应排第一，got[0] = %s", got.Sessions[0].ID)
	}
	for i := 1; i < len(got.Sessions); i++ {
		if got.Sessions[i].UpdatedAt > got.Sessions[i-1].UpdatedAt {
			t.Fatalf("列表未按 updatedAt 倒序：[%d] %s(%d) > [%d] %s(%d)",
				i, got.Sessions[i].ID, got.Sessions[i].UpdatedAt,
				i-1, got.Sessions[i-1].ID, got.Sessions[i-1].UpdatedAt)
		}
	}

	// title 回退与内存优先。
	byID := map[string]chatListItem{}
	for _, it := range got.Sessions {
		byID[it.ID] = it
	}
	if it, ok := byID["disk-url-fallback"]; !ok || it.Title != "http://fallback.example.com" {
		t.Fatalf("Note 为空时 title 应回落 URL：%+v", byID["disk-url-fallback"])
	}
	if it, ok := byID["disk-note-title"]; !ok || it.Title != "北洋园的号，Cookie 最新的那个" {
		t.Fatalf("Note 非空时 title 应用 Note：%+v", byID["disk-note-title"])
	}
	if it, ok := byID[memID]; !ok {
		t.Fatal("内存活跃会话不在列表里")
	} else {
		if it.Title != note {
			t.Fatalf("内存会话 title = %q, want %q（用户首句）", it.Title, note)
		}
		if it.Status != agent.ChatStatusFailed {
			t.Fatalf("内存会话 status = %q, want failed", it.Status)
		}
	}
}

func TestChatListLimit(t *testing.T) {
	srv := newAITestServer(t)
	// 铺 105 个磁盘会话：updatedAt = 2000+i 递增，列表只留最新 100 条。
	for i := 0; i < 105; i++ {
		writeDiskChat(t, srv, agent.ChatSession{
			ID:     fmt.Sprintf("disk-%03d", i),
			URL:    fmt.Sprintf("http://s%03d.example.com", i),
			Status: agent.ChatStatusFailed, Stage: agent.ChatStageIdle,
			CreatedAt: int64(1000 + i), UpdatedAt: int64(2000 + i),
		})
	}
	got := callChatList(t, srv)
	if len(got.Sessions) != 100 {
		t.Fatalf("105 个会话应只返回 100 条，got %d", len(got.Sessions))
	}
	if got.Sessions[0].ID != "disk-104" || got.Sessions[99].ID != "disk-005" {
		t.Fatalf("截断保留的应是 updatedAt 最新 100 条：首=%s 末=%s",
			got.Sessions[0].ID, got.Sessions[99].ID)
	}
}
