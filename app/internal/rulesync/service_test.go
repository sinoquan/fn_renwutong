package rulesync

import (
	"os"
	"path/filepath"
	"testing"
)

// writeFile 写一个文件，父目录不存在就建。
func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写文件失败: %v", err)
	}
}

// TestApplyAcceptsTasksOnlyRule 守住一个曾经真实发生过的缺陷：
// 规则 v2 可以只有 tasks[]、没有站点级 steps，而 Apply 的落盘校验当初只认
// 站点级 steps，导致所有多任务规则在下载阶段被判「规则缺少名称或执行步骤」。
// 首装 310 条里只要有这类规则，用户就会永久缺装，且日志只有一行 failed。
func TestApplyAcceptsTasksOnlyRule(t *testing.T) {
	old := applyRetryPause
	applyRetryPause = 0 // 测试里不等 2.5 秒
	defer func() { applyRetryPause = old }()

	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	data := filepath.Join(root, "data")

	writeFile(t, filepath.Join(repo, "rules", "multi.yaml"), `id: multi
name: 多任务站
version: 1.0.0
defaultTask: checkin
tasks:
  - key: checkin
    name: 签到
    type: checkin
    steps:
      - name: 签到
        method: GET
        url: "https://multi.example.com/attendance.php"
`)
	// 既没有站点级 steps 也没有 tasks[].steps：必须仍然被拒。
	writeFile(t, filepath.Join(repo, "rules", "empty.yaml"), `id: empty
name: 空步骤站
version: 1.0.0
`)

	svc := New(nil, data, root)
	out, err := svc.Apply(repo, &Manifest{
		Version: "t1",
		Rules: []Entry{
			{ID: "multi", Name: "多任务站", Version: "1.0.0", File: "rules/multi.yaml"},
			{ID: "empty", Name: "空步骤站", Version: "1.0.0", File: "rules/empty.yaml"},
			{ID: "gone", Name: "文件不存在", Version: "1.0.0", File: "rules/gone.yaml"},
		},
	})
	if err != nil {
		t.Fatalf("Apply 报错: %v", err)
	}
	if out.Added != 1 || len(out.Changed) != 1 || out.Changed[0] != "multi" {
		t.Fatalf("tasks[] 规则应落盘成功，得到 added=%d changed=%v", out.Added, out.Changed)
	}
	if _, err := os.Stat(filepath.Join(data, "rules", "multi.yaml")); err != nil {
		t.Fatalf("multi.yaml 没写到本地: %v", err)
	}
	if out.StillFailed != 2 || len(out.Failed) != 2 {
		t.Fatalf("应剩 2 条失败，得到 still=%d failed=%v", out.StillFailed, out.Failed)
	}
	// 重试只针对失败项：成功的那条不该被算进 retried 计数。
	if out.RetriedOK != 0 {
		t.Fatalf("永久失败项重试也不该成功，retriedOk=%d", out.RetriedOK)
	}
	if out.Reload != true {
		t.Fatalf("有落盘成功就必须要求热加载")
	}
}

// TestApplySkipsSameVersion 保证版本一致的条目一个请求都不发：
// 310 条串行下载本来就慢，重复 Apply 时绝不能重下一遍。
func TestApplySkipsSameVersion(t *testing.T) {
	old := applyRetryPause
	applyRetryPause = 0
	defer func() { applyRetryPause = old }()

	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	data := filepath.Join(root, "data")
	writeFile(t, filepath.Join(repo, "rules", "a.yaml"), `id: a
name: 站点A
version: 2.0.0
steps:
  - name: 签到
    method: GET
    url: "https://a.example.com/"
`)
	svc := New(nil, data, root)
	m := &Manifest{Version: "t1", Rules: []Entry{{ID: "a", Name: "站点A", Version: "2.0.0", File: "rules/a.yaml"}}}

	if _, err := svc.Apply(repo, m); err != nil {
		t.Fatalf("首次 Apply 报错: %v", err)
	}
	// 把仓库里的文件删掉：如果第二次还想下载，就会变成失败项。
	if err := os.Remove(filepath.Join(repo, "rules", "a.yaml")); err != nil {
		t.Fatalf("删仓库文件失败: %v", err)
	}
	out, err := svc.Apply(repo, m)
	if err != nil {
		t.Fatalf("二次 Apply 报错: %v", err)
	}
	if out.Added != 0 || out.Updated != 0 || len(out.Failed) != 0 {
		t.Fatalf("版本一致时不该有任何动作，得到 added=%d updated=%d failed=%v", out.Added, out.Updated, out.Failed)
	}
	if out.Reload {
		t.Fatalf("没有任何落盘时不该要求热加载")
	}
}

// TestApplyRemovesDroppedRules 守住「规则下架」这条路径：
// 清单里已经没有的 id，本地缓存必须真删掉，否则 data/rules 优先级高于包内 rules/，
// 那个站点会永远留在列表里删不掉（用户只能看着一个死站天天跑）。
func TestApplyRemovesDroppedRules(t *testing.T) {
	old := applyRetryPause
	applyRetryPause = 0
	defer func() { applyRetryPause = old }()

	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	data := filepath.Join(root, "data")

	// 仓库里只剩 keep 一条
	writeFile(t, filepath.Join(repo, "rules", "keep.yaml"), `id: keep
name: 保留站
version: 1.0.0
steps:
  - name: 首页
    method: GET
    url: "https://keep.example.com/"
check:
  success: [ok]
`)
	// 本地缓存里还有一个已经被下架的 drop，外加一个不是我们管的文件
	writeFile(t, filepath.Join(data, "rules", "drop.yaml"), `id: drop
name: 已下架
version: 1.0.0
steps:
  - name: 首页
    method: GET
    url: "https://drop.example.com/"
check:
  success: [ok]
`)
	writeFile(t, filepath.Join(data, "rules", "notes.txt"), "手写的说明，不该被删")

	svc := New(nil, data, root)
	out, err := svc.Apply(repo, &Manifest{
		Version: "t1",
		Rules:   []Entry{{ID: "keep", Name: "保留站", Version: "1.0.0", File: "rules/keep.yaml"}},
	})
	if err != nil {
		t.Fatalf("Apply 报错: %v", err)
	}
	if out.Removed != 1 {
		t.Fatalf("应删掉 1 条下架规则，得到 removed=%d", out.Removed)
	}
	if _, err := os.Stat(filepath.Join(data, "rules", "drop.yaml")); !os.IsNotExist(err) {
		t.Fatalf("下架的 drop.yaml 应被删除")
	}
	if _, err := os.Stat(filepath.Join(data, "rules", "keep.yaml")); err != nil {
		t.Fatalf("keep.yaml 不该被删: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "rules", "notes.txt")); err != nil {
		t.Fatalf("非 .yaml 的手写文件不该被删: %v", err)
	}
	if !out.Reload {
		t.Fatalf("删了规则也要热加载，否则站点还在内存里")
	}
}
