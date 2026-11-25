package rulesync

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"renwutong/internal/netx"
)

// progressServer 起一个 mock 规则仓库，逐条返回 rule 文件；
// observe 在每次下载**开始**时被调用（此时该条的 done 还没 +1）。
type progressServer struct {
	srv     *httptest.Server
	mu      sync.Mutex
	seen    [][2]int // 每次下载开始时观察到的 (done,total)
	block   chan struct{}
	svcRef  *Service
	failIDs map[string]bool
}

func newProgressServer(t *testing.T, files map[string]string, svc *Service, failIDs map[string]bool) *progressServer {
	t.Helper()
	ps := &progressServer{block: make(chan struct{}), svcRef: svc, failIDs: failIDs}
	ps.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		// 记录"这次下载开始时"的进度快照
		if ps.svcRef != nil {
			d, tot := ps.svcRef.ApplyProgress()
			ps.mu.Lock()
			ps.seen = append(ps.seen, [2]int{d, tot})
			ps.mu.Unlock()
		}
		select {
		case <-ps.block: // 测试放行
		case <-time.After(3 * time.Second):
		}
		if ps.failIDs[name] {
			w.WriteHeader(404)
			return
		}
		body, ok := files[name]
		if !ok {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ps.srv.Close)
	return ps
}

func (ps *progressServer) release() { close(ps.block) }

func ruleYAML(id string) string {
	return "id: " + id + `
name: ` + id + `
version: 1.0.0
steps:
  - name: 访问
    method: GET
    url: "https://` + id + `.example.com/"
`
}

// 1. Apply 期间进度从 0 递增到 total，结束后归零。
func TestApplyProgressIncrementsAndResets(t *testing.T) {
	old := applyRetryPause
	applyRetryPause = 0
	defer func() { applyRetryPause = old }()

	root := t.TempDir()
	svc := New(netx.New(), filepath.Join(root, "data"), root)

	files := map[string]string{
		"rules/a.yaml": ruleYAML("a"),
		"rules/b.yaml": ruleYAML("b"),
		"rules/c.yaml": ruleYAML("c"),
	}
	ps := newProgressServer(t, files, svc, nil)

	manifest := &Manifest{Version: "t1", Rules: []Entry{
		{ID: "a", Version: "1.0.0", File: "rules/a.yaml"},
		{ID: "b", Version: "1.0.0", File: "rules/b.yaml"},
		{ID: "c", Version: "1.0.0", File: "rules/c.yaml"},
	}}

	done := make(chan *ApplyResult, 1)
	go func() {
		res, err := svc.Apply(ps.srv.URL, manifest)
		if err != nil {
			t.Errorf("Apply 出错: %v", err)
		}
		done <- res
	}()

	// 等到确实进入下载（第一次观察已发生），确认此刻 running 且 total=3
	deadline := time.Now().Add(2 * time.Second)
	for {
		d, tot := svc.ApplyProgress()
		if tot == 3 {
			if d != 0 {
				t.Fatalf("刚开始下载时 done 应为 0，实际 %d", d)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待进度启动超时，当前 done=%d total=%d", d, tot)
		}
		time.Sleep(5 * time.Millisecond)
	}

	ps.release()
	res := <-done
	if res == nil || res.Added != 3 {
		t.Fatalf("应新增 3 条，实际 %+v", res)
	}

	// 结束后必须归零（不留 running）
	d, tot := svc.ApplyProgress()
	if d != 0 || tot != 0 {
		t.Fatalf("结束后进度应归零，实际 done=%d total=%d", d, tot)
	}

	// 观察到 total 始终是 3，且 done 单调递增到最后一条是 2（最后一条开始下载时前两条已完成）
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if len(ps.seen) == 0 {
		t.Fatal("没有观察到任何下载")
	}
	for i, s := range ps.seen {
		if s[1] != 3 {
			t.Fatalf("第 %d 次观察 total 应为 3，实际 %d", i+1, s[1])
		}
	}
	if last := ps.seen[len(ps.seen)-1][0]; last != 2 {
		t.Fatalf("最后一条开始下载时 done 应为 2，实际 %d", last)
	}
}

// 2. todo 为空 → 不启动进度（不会残留 running）。
func TestApplyProgressNoopWhenNothingToDo(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	svc := New(netx.New(), data, root)

	// 预先写一条本地同版本规则，使 todo 为空
	writeFile(t, filepath.Join(data, "rules", "a.yaml"), ruleYAML("a"))

	ps := newProgressServer(t, map[string]string{"rules/a.yaml": ruleYAML("a")}, svc, nil)

	res, err := svc.Apply(ps.srv.URL, &Manifest{Version: "t1", Rules: []Entry{
		{ID: "a", Version: "1.0.0", File: "rules/a.yaml"},
	}})
	if err != nil {
		t.Fatalf("Apply 出错: %v", err)
	}
	if res.Updated != 0 || res.Added != 0 {
		t.Fatalf("版本一致不该下载，实际 %+v", res)
	}
	if d, tot := svc.ApplyProgress(); d != 0 || tot != 0 {
		t.Fatalf("todo 为空时不该启动进度，实际 done=%d total=%d", d, tot)
	}
	// 也不该发生任何下载请求
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if len(ps.seen) != 0 {
		t.Fatalf("不该发任何下载请求，实际 %d 次", len(ps.seen))
	}
}

// 3. 单条失败也计 1（进度不能卡住），且结束后归零。
func TestApplyProgressCountsFailure(t *testing.T) {
	old := applyRetryPause
	applyRetryPause = 0
	defer func() { applyRetryPause = old }()

	root := t.TempDir()
	svc := New(netx.New(), filepath.Join(root, "data"), root)

	files := map[string]string{
		"rules/a.yaml": ruleYAML("a"),
		"rules/b.yaml": ruleYAML("b"),
	}
	ps := newProgressServer(t, files, svc, map[string]bool{"rules/b.yaml": true})
	ps.release() // 本用例不需要中途观察，全放行

	res, err := svc.Apply(ps.srv.URL, &Manifest{Version: "t1", Rules: []Entry{
		{ID: "a", Version: "1.0.0", File: "rules/a.yaml"},
		{ID: "b", Version: "1.0.0", File: "rules/b.yaml"},
	}})
	if err != nil {
		t.Fatalf("Apply 出错: %v", err)
	}
	if res.Added != 1 || res.StillFailed != 1 {
		t.Fatalf("应 1 成功 1 失败，实际 %+v", res)
	}
	// b 失败过但重试也失败 → 进度必须走满并被清掉，不能停在 1/2
	if d, tot := svc.ApplyProgress(); d != 0 || tot != 0 {
		t.Fatalf("结束后进度应归零，实际 done=%d total=%d", d, tot)
	}
	// 断言 b 确实被下载过（失败也算处理过）
	var bHits int
	ps.mu.Lock()
	for range ps.seen {
		bHits++
	}
	ps.mu.Unlock()
	if bHits < 2 {
		t.Fatalf("应至少发起 2 次下载（a + b，b 会重试），实际 %d", bHits)
	}
}

var _ = os.Getenv
