package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"renwutong/internal/rulesync"
)

// 进度接口的契约形状：前端按 ok/running/done/total 四个字段渲染，改字段等于破坏前端。
// 这条测试钉住形状，避免以后"顺手"改成嵌套结构。
func TestRulesApplyProgressShape(t *testing.T) {
	dir := t.TempDir()
	s := &Server{rules: rulesync.New(nil, dir, dir)}

	rec := httptest.NewRecorder()
	s.handleRulesApplyProgress(rec, httptest.NewRequest(http.MethodGet, "/api/rules/apply-progress", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码应为 200，实际 %d", rec.Code)
	}

	var body struct {
		OK      bool `json:"ok"`
		Running bool `json:"running"`
		Done    int  `json:"done"`
		Total   int  `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是合法 JSON: %v（%s）", err, rec.Body.String())
	}
	if !body.OK {
		t.Fatal("ok 应为 true")
	}
	if body.Running || body.Done != 0 || body.Total != 0 {
		t.Fatalf("空闲时应 running=false done=0 total=0，实际 %+v", body)
	}
}
