package server

import (
	"testing"
	"time"
)

// state 内存 store 的并发安全 + TTL。
func TestWBLoginStateStoreTTL(t *testing.T) {
	s := newWBLoginStateStore()
	s.put("s1")
	if !s.exists("s1") {
		t.Fatal("刚 put 的 state 应存在")
	}
	s.remove("s1")
	if s.exists("s1") {
		t.Fatal("remove 后应不存在")
	}
	// 过期：塞一个"很久以前"的
	s.items["old"] = time.Now().Add(-11 * time.Minute)
	if s.exists("old") {
		t.Fatal("过期 state 应被判不存在")
	}
	// put 会顺手清过期项
	s.put("s2")
	if _, ok := s.items["old"]; ok {
		t.Fatal("put 应清掉过期项")
	}
}
