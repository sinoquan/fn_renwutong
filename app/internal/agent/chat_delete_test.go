package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDeleteChat 覆盖四条路径：running 拒绝、内存+磁盘一并删除、
// 只在磁盘上的历史会话也能删、不存在返回 ErrNotFound。
func TestDeleteChat(t *testing.T) {
	dir := t.TempDir()
	s := NewService(dir, nil, nil)

	mk := func(id, status string, persist bool) {
		sess := &ChatSession{ID: id, URL: "https://" + id + ".example", Status: status,
			Stage: ChatStageIdle, CreatedAt: time.Now().Unix(), UpdatedAt: time.Now().Unix()}
		s.chats[id] = sess
		if persist {
			s.mu.Lock()
			s.persistChatLocked(sess)
			s.mu.Unlock()
		}
	}
	pathOf := func(id string) string { return filepath.Join(s.chatsDir, id+".json") }

	mk("run1", ChatStatusRunning, true)
	if err := s.DeleteChat("run1"); err == nil || !strings.Contains(err.Error(), "正在处理") {
		t.Fatalf("running 会话应拒绝删除，got %v", err)
	}
	if _, err := os.Stat(pathOf("run1")); err != nil {
		t.Fatalf("拒绝删除时文件不应被删：%v", err)
	}

	mk("done1", ChatStatusAccepted, true)
	if err := s.DeleteChat("done1"); err != nil {
		t.Fatalf("删除已结束会话失败：%v", err)
	}
	if _, ok := s.chats["done1"]; ok {
		t.Fatal("删除后内存里不应再有该会话")
	}
	if _, err := os.Stat(pathOf("done1")); !os.IsNotExist(err) {
		t.Fatalf("删除后磁盘文件应不存在，err=%v", err)
	}

	// 只在磁盘上的历史会话（手工放置 / 内存被清）
	s.mu.Lock()
	s.persistChatLocked(&ChatSession{ID: "disk1", URL: "https://d.example", Status: ChatStatusFailed})
	s.mu.Unlock()
	if err := s.DeleteChat("disk1"); err != nil {
		t.Fatalf("删除仅磁盘存在的会话失败：%v", err)
	}

	if err := s.DeleteChat("nope"); err != ErrNotFound {
		t.Fatalf("不存在的会话应返回 ErrNotFound，got %v", err)
	}
	if err := s.DeleteChat("../x"); err != ErrNotFound {
		t.Fatalf("非法 id 应返回 ErrNotFound，got %v", err)
	}
}
