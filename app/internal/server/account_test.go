package server

import "testing"

func TestAccountFingerprint(t *testing.T) {
	// 1) 同凭据两次同值
	a := AccountFingerprint(map[string]string{"cookie": "uid=1; pass=abc;"})
	b := AccountFingerprint(map[string]string{"cookie": "uid=1; pass=abc"})
	if a == "" || a != b {
		t.Fatalf("同一份 cookie（末尾分号不同）应得到同一个指纹: %q vs %q", a, b)
	}
	if len(a) != 16 {
		t.Fatalf("指纹应为 16 位 hex，实际 %q（%d 位）", a, len(a))
	}

	// 2) 换 cookie 变值
	c := AccountFingerprint(map[string]string{"cookie": "uid=2; pass=abc"})
	if c == a {
		t.Fatal("不同 cookie 不应得到同一个指纹")
	}

	// 3) 空 fields → 空指纹（无凭据站天然只允许一条任务）
	if got := AccountFingerprint(nil); got != "" {
		t.Fatalf("空凭据应返回空串，实际 %q", got)
	}
	if got := AccountFingerprint(map[string]string{"cookie": "   "}); got != "" {
		t.Fatalf("只有空白也应返回空串，实际 %q", got)
	}

	// 4) 稳定身份字段优先：cookie 变了但 username 没变 → 指纹不变
	idA := AccountFingerprint(map[string]string{"username": "Alice", "cookie": "x"})
	idB := AccountFingerprint(map[string]string{"username": "alice", "cookie": "y"})
	if idA == "" || idA != idB {
		t.Fatalf("有 username 时应以 username 为准（大小写不敏感），实际 %q vs %q", idA, idB)
	}

	// 5) 只有 cookie 时才退化到凭据哈希
	onlyCookie := AccountFingerprint(map[string]string{"cookie": "uid=1; pass=abc"})
	if onlyCookie != a {
		t.Fatalf("没有身份字段时应退化为 cookie 哈希，实际 %q vs %q", onlyCookie, a)
	}
}

// 改名绝不能改变指纹，否则用户改个任务名就能绕过唯一约束（C4⑤）。
func TestAccountFingerprintIgnoresName(t *testing.T) {
	fields := map[string]string{"cookie": "uid=1; pass=abc"}
	before := AccountFingerprint(fields)
	// 名字从来不是指纹的输入，这里用注释固化这条约束：
	// AccountFingerprint 只接收凭据 map，签名上就没有 name 的位置。
	fields["name"] = "改个名"
	after := AccountFingerprint(fields)
	if before != after {
		t.Fatalf("改名不应改变指纹: %q vs %q", before, after)
	}
}

// 规则里的字段名有三种历史写法：cookie / cookies / cookie_str。
// 三个都必须参与指纹计算，否则声明 cookies 的规则（PT 系）算出来恒为空指纹，
// 唯一索引对它形同虚设 —— 同一账号能重复建同类型任务（PRD §7 B1-a）。
func TestAccountFingerprintCookieAliases(t *testing.T) {
	const val = "uid=1; pass=abc"
	for _, key := range []string{"cookie", "cookies", "cookie_str"} {
		got := AccountFingerprint(map[string]string{key: val})
		if got == "" {
			t.Fatalf("字段 %q 必须参与指纹，实际得到空串", key)
		}
		if len(got) != 16 {
			t.Fatalf("字段 %q 的指纹应为 16 位 hex，实际 %q", key, got)
		}
		// 同一字段同一内容必须稳定（回填/重算依赖这一点）
		if again := AccountFingerprint(map[string]string{key: val}); again != got {
			t.Fatalf("字段 %q 的指纹不稳定: %q vs %q", key, got, again)
		}
	}
	// 不同字段名是不同的输入，指纹不应相同（避免"换字段名不改身份"的误判）
	seen := map[string]string{}
	for _, key := range []string{"cookie", "cookies", "cookie_str"} {
		got := AccountFingerprint(map[string]string{key: val})
		if prev, dup := seen[got]; dup {
			t.Fatalf("字段 %q 与 %q 算出了同一个指纹 %q", key, prev, got)
		}
		seen[got] = key
	}
}
