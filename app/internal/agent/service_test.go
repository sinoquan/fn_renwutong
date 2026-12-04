package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"renwutong/internal/ai"
	"renwutong/internal/netx"
)

func TestStartBusyWhileRunning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body>hi</body></html>")
	}))
	defer srv.Close()

	block := make(chan struct{})
	m := &mockLLM{chatFn: func(ai.ChatRequest) (string, error) {
		<-block
		return "", errors.New("stop")
	}}
	svc := newTestService(t, t.TempDir(), m)

	id1, err := svc.Start(context.Background(), StartRequest{URL: srv.URL})
	if err != nil {
		t.Fatalf("first Start() err = %v", err)
	}
	// 运行中再发起：409 语义（ErrBusy）
	_, err = svc.Start(context.Background(), StartRequest{URL: srv.URL})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
	close(block)
	run := waitFor(t, svc, id1, 10*time.Second)
	if run.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", run.Status)
	}
	// 结束后可以再次发起
	id2, err := svc.Start(context.Background(), StartRequest{URL: srv.URL})
	if err != nil {
		t.Fatalf("second Start() err = %v", err)
	}
	waitFor(t, svc, id2, 10*time.Second)
}

func TestRunningID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body>hi</body></html>")
	}))
	defer srv.Close()

	block := make(chan struct{})
	m := &mockLLM{chatFn: func(ai.ChatRequest) (string, error) {
		<-block
		return "", errors.New("stop")
	}}
	svc := newTestService(t, t.TempDir(), m)

	if got := svc.RunningID(); got != "" {
		t.Fatalf("空闲时 RunningID = %q, want 空串", got)
	}
	id, err := svc.Start(context.Background(), StartRequest{URL: srv.URL})
	if err != nil {
		t.Fatalf("Start() err = %v", err)
	}
	if got := svc.RunningID(); got != id {
		t.Fatalf("运行中 RunningID = %q, want %q", got, id)
	}
	close(block)
	waitFor(t, svc, id, 10*time.Second)
	if got := svc.RunningID(); got != "" {
		t.Fatalf("结束后 RunningID = %q, want 空串", got)
	}
}

func TestStartWithoutAISettings(t *testing.T) {
	svc := NewService(t.TempDir(), fakeProv{}, netx.New())
	_, err := svc.Start(context.Background(), StartRequest{URL: "http://example.com"})
	if !errors.Is(err, ErrNoSettings) {
		t.Fatalf("err = %v, want ErrNoSettings", err)
	}
	// provider 报错（如 key 解密失败）也要透传
	svc2 := NewService(t.TempDir(), fakeProv{err: errors.New("key 坏了")}, netx.New())
	_, err = svc2.Start(context.Background(), StartRequest{URL: "http://example.com"})
	if err == nil || !strings.Contains(err.Error(), "key 坏了") {
		t.Fatalf("err = %v, want 透传 provider 错误", err)
	}
}

func TestStartRejectsInvalidURL(t *testing.T) {
	svc := NewService(t.TempDir(), fakeProv{set: testSettings()}, netx.New())
	for _, u := range []string{"", "ftp://example.com", "example.com"} {
		if _, err := svc.Start(context.Background(), StartRequest{URL: u}); err == nil {
			t.Errorf("URL %q 应被拒绝", u)
		}
	}
}

func TestRestartMarksRunningAsFailed(t *testing.T) {
	dir := t.TempDir()
	id := "20250101-000000-abcd"
	d := filepath.Join(dir, "agent_runs", id)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"id":"` + id + `","url":"http://example.com","status":"running",
		"steps":[{"name":"访问站点","status":"running","at":1}]}`
	if err := os.WriteFile(filepath.Join(d, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dir, fakeProv{set: testSettings()}, netx.New())
	run, ok := svc.Get(id)
	if !ok {
		t.Fatal("历史任务没有被加载")
	}
	if run.Status != StatusFailed {
		t.Errorf("status = %s, want failed", run.Status)
	}
	if !strings.Contains(run.Error, "进程重启") {
		t.Errorf("error = %q, want 说明进程重启", run.Error)
	}
	for _, st := range run.Steps {
		if st.Name == "访问站点" && st.Status != StepFailed {
			t.Errorf("running 步骤未改判: %+v", st)
		}
	}
	// 改判结果必须写回磁盘，避免下次重启又看到 running
	b, err := os.ReadFile(filepath.Join(d, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"failed"`) {
		t.Errorf("state.json 未回写 failed 状态: %s", string(b))
	}
}

func TestGetUnknownRun(t *testing.T) {
	svc := NewService(t.TempDir(), fakeProv{set: testSettings()}, netx.New())
	if _, ok := svc.Get("no-such-id"); ok {
		t.Error("不存在的任务不应返回 ok")
	}
	if err := svc.Accept("no-such-id"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Accept 未知任务 err = %v, want ErrNotFound", err)
	}
}

func TestAcceptNotSupportedInP0(t *testing.T) {
	dir := t.TempDir()
	id := "20250101-000001-abcd"
	d := filepath.Join(dir, "agent_runs", id)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"id":"` + id + `","url":"http://example.com","status":"done","steps":[]}`
	if err := os.WriteFile(filepath.Join(d, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(dir, fakeProv{set: testSettings()}, netx.New())
	if err := svc.Accept(id); !errors.Is(err, ErrAcceptNotSupported) {
		t.Errorf("Accept err = %v, want ErrAcceptNotSupported", err)
	}
}

func TestGetReturnsCredentialFreeClone(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(dir, fakeProv{set: testSettings()}, netx.New())
	svc.runs["x"] = &Run{ID: "x", Status: StatusRunning, Credentials: map[string]string{"cookie": "secret"}}
	got, ok := svc.Get("x")
	if !ok {
		t.Fatal("run missing")
	}
	if got.Credentials != nil {
		t.Errorf("Get 快照带出了凭据: %v", got.Credentials)
	}
}
