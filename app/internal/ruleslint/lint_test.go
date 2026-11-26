package ruleslint

import (
	"os"
	"testing"
)

// TestRulesLint 扫描全部存量规则，把「引用了未声明模板变量」的清单打出来。
//
// **刻意不让它阻塞主线测试**：存量违规必然存在（规则库里已知有一批变量没声明），
// 如果它 t.Error，`go test ./...` 会一直红，后面就没人看它了。
// 所以默认只 t.Log 打印清单、不失败；要当门禁时设 RULES_LINT_STRICT=1。
//
// 用法：
//
//	go test -run TestRulesLint -v ./internal/ruleslint/          # 只看清单
//	RULES_LINT_STRICT=1 go test -run TestRulesLint ./internal/ruleslint/   # 当门禁
func TestRulesLint(t *testing.T) {
	dirs := []string{"../../rules", "../../rules-extra"}
	strict := os.Getenv("RULES_LINT_STRICT") == "1"

	total, files := 0, 0
	for _, dir := range dirs {
		viol, scanned, err := LintDir(dir)
		if err != nil {
			t.Fatalf("扫描 %s 失败：%v", dir, err)
		}
		files += len(scanned)
		total += len(viol)
		if len(viol) == 0 {
			continue
		}
		t.Logf("===== %s：%d 条违规 =====", dir, len(viol))
		// 按文件聚合输出，便于人一条条改
		curFile := ""
		for _, v := range viol {
			if v.File != curFile {
				curFile = v.File
				t.Logf("-- %s", curFile)
			}
			t.Logf("   %s", v)
		}
	}

	// 分类统计：让 lead 一眼看出"哪些是规则该修、哪些是引擎不支持"
	byKind := map[string]int{}
	for _, dir := range dirs {
		viol, _, _ := LintDir(dir)
		for _, v := range viol {
			byKind[v.Kind]++
		}
	}
	t.Logf("扫描 %d 个规则文件，共 %d 条违规（missing_var=%d, unsupported_expr=%d, needs_loop=%d）",
		files, total, byKind["missing_var"], byKind["unsupported_expr"], byKind["needs_loop"])

	if strict && total > 0 {
		t.Fatalf("规则里有 %d 处引用了未声明的模板变量（RULES_LINT_STRICT=1）", total)
	}
}
