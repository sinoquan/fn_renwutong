package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DeleteChat 删除一个会话：从内存移除并删掉 agent_chats/<id>.json。
//
// running 中的会话拒绝删除：流水线 goroutine 还持有它，并且会在下一步把状态
// 重新写回磁盘 —— 这时删文件只是删了个寂寞，下一次 persist 又把它变出来。
// 让用户等这一轮结束再删，语义最清楚。
//
// 会话既不在内存、磁盘上也没有文件时返回 ErrNotFound。
func (s *Service) DeleteChat(id string) error {
	id = strings.TrimSpace(id)
	// id 直接拼文件路径：只接受生成器会产出的字符集，杜绝 ../ 之类穿越。
	if id == "" || len(id) > 64 || strings.ContainsAny(id, `/\.`) {
		return ErrNotFound
	}
	for _, r := range id {
		if !(r == '-' || r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return ErrNotFound
		}
	}
	s.mu.Lock()
	c, inMem := s.chats[id]
	if inMem && c.Status == ChatStatusRunning {
		s.mu.Unlock()
		return errors.New("会话正在处理，稍后再删")
	}
	if inMem {
		delete(s.chats, id)
	}
	s.mu.Unlock()

	path := filepath.Join(s.chatsDir, id+".json")
	err := os.Remove(path)
	if err != nil {
		if os.IsNotExist(err) && !inMem {
			return ErrNotFound
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("删除会话文件失败: %w", err)
		}
	}
	return nil
}
