package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// echoPath 把收到的 URL.Path 原样回显，用来断言"前缀到底剥成什么"。
func echoPath() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 故意用一个不可能的路径标记走没走通配，避免误判
		w.Header().Set("X-Got-Path", r.URL.Path)
		if r.URL.RawPath != "" {
			w.Header().Set("X-Got-RawPath", r.URL.RawPath)
		}
		w.WriteHeader(http.StatusOK)
	})
}

func TestGatewayPrefixHandler(t *testing.T) {
	h := gatewayPrefixHandler(echoPath(), "/app/renwutong")

	cases := []struct {
		name     string
		path     string
		wantPath string
		wantCode int
	}{
		{name: "直连无前缀原样通过", path: "/api/settings", wantPath: "/api/settings", wantCode: 200},
		{name: "带前缀剥掉", path: "/app/renwutong/api/settings", wantPath: "/api/settings", wantCode: 200},
		{name: "带前缀静态资源", path: "/app/renwutong/assets/x.js", wantPath: "/assets/x.js", wantCode: 200},
		{name: "前缀+尾斜杠→根", path: "/app/renwutong/", wantPath: "/", wantCode: 200},
		// 精确命中前缀必须补斜杠重定向，否则相对资源丢前缀导致白屏
		{name: "精确命中前缀→302", path: "/app/renwutong", wantCode: http.StatusFound},
		// 边界：/app/renwutongx 不是我们的前缀，绝不能剥
		{name: "相似前缀不误伤", path: "/app/renwutongx/api/settings", wantPath: "/app/renwutongx/api/settings", wantCode: 200},
		{name: "根路径不动", path: "/", wantPath: "/", wantCode: 200},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, c.path, nil)
			h.ServeHTTP(rec, req)

			if rec.Code != c.wantCode {
				t.Fatalf("状态码应为 %d，实际 %d", c.wantCode, rec.Code)
			}
			if c.wantCode == http.StatusFound {
				if loc := rec.Header().Get("Location"); loc != "/app/renwutong/" {
					t.Fatalf("重定向目标应为 /app/renwutong/，实际 %q", loc)
				}
				return
			}
			if got := rec.Header().Get("X-Got-Path"); got != c.wantPath {
				t.Fatalf("下游看到的路径应为 %q，实际 %q", c.wantPath, got)
			}
		})
	}
}

// RawPath（编码路径）也要同步剥前缀，否则 %2F 能绕开路由匹配。
func TestGatewayPrefixHandlerRawPath(t *testing.T) {
	h := gatewayPrefixHandler(echoPath(), "/app/renwutong")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/app/renwutong/api%2Fsettings", nil)
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get("X-Got-Path"); got != "/api/settings" {
		t.Fatalf("Path 应剥成 /api/settings，实际 %q", got)
	}
	if got := rec.Header().Get("X-Got-RawPath"); got != "/api%2Fsettings" {
		t.Fatalf("RawPath 应剥成 /api%%2Fsettings，实际 %q", got)
	}
}

// 原始 request 不能被就地改（http.Server 可能复用）。
func TestGatewayPrefixHandlerDoesNotMutateRequest(t *testing.T) {
	h := gatewayPrefixHandler(echoPath(), "/app/renwutong")
	req := httptest.NewRequest(http.MethodGet, "/app/renwutong/api/settings", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if req.URL.Path != "/app/renwutong/api/settings" {
		t.Fatalf("原 request 不该被改，实际 %q", req.URL.Path)
	}
}

func TestHasPathPrefix(t *testing.T) {
	cases := []struct {
		path, prefix string
		want         bool
	}{
		{"/app/renwutong", "/app/renwutong", true},
		{"/app/renwutong/", "/app/renwutong", true},
		{"/app/renwutong/api", "/app/renwutong", true},
		{"/app/renwutongx", "/app/renwutong", false},
		{"/app/renwutongx/api", "/app/renwutong", false},
		{"/api/settings", "/app/renwutong", false},
		{"/", "/app/renwutong", false},
	}
	for _, c := range cases {
		if got := hasPathPrefix(c.path, c.prefix); got != c.want {
			t.Fatalf("hasPathPrefix(%q,%q)=%v，期望 %v", c.path, c.prefix, got, c.want)
		}
	}
}
