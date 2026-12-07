package cookiecloud

import (
	"errors"
	"strings"
	"testing"
)

// TestFetchAllNotConfigured：服务器地址或 KEY 为空时返回 ErrNotConfigured（带可操作文案），
// 而不是一句"为空"让人猜；Configured 是自动同步循环据此跳过的判据。
func TestFetchAllNotConfigured(t *testing.T) {
	if Configured("", "key") || Configured("http://x/cc", "  ") || Configured("", "") {
		t.Fatal("server/key 任一为空时 Configured 应为 false")
	}
	if !Configured("http://x/cc", "key") {
		t.Fatal("server/key 齐全时 Configured 应为 true")
	}
	for _, c := range [][3]string{{"", "k", "pw"}, {"http://x/cc", "", "pw"}, {"", "", ""}} {
		_, err := FetchAll(c[0], c[1], c[2])
		if !errors.Is(err, ErrNotConfigured) {
			t.Errorf("FetchAll(%q,%q) 应返回 ErrNotConfigured，got %v", c[0], c[1], err)
		}
	}
	if !strings.Contains(ErrNotConfigured.Error(), "请在设置里填写服务器地址和 KEY") {
		t.Fatalf("错误文案应告诉用户怎么做，got %q", ErrNotConfigured.Error())
	}
}
