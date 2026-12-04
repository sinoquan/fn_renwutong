package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// writeReport 把草稿与验证结论落盘到 agent_runs/<id>/report.json。
// 只写用户自己数据目录里的排查材料：不含凭据、不含原始 HTML。
func (s *Service) writeReport(run *Run, an *Analysis, probes []ProbeResult, draft *Draft) error {
	rep := map[string]any{
		"id":   run.ID,
		"url":  run.URL,
		"note": run.Note,
		"analysis": map[string]any{
			"siteName":     an.SiteName,
			"siteDesc":     an.SiteDesc,
			"signinHints":  an.SigninHints,
			"fieldsNeeded": an.FieldsNeeded,
		},
		"probes": probes,
		"draft": map[string]any{
			"lint":  draft.Lint,
			"trial": draft.Trial,
		},
		"finishedAt": s.now().Unix(),
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.runDir(run.ID), "report.json"), b, 0o600)
}
