package agent

import (
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// contributeRulePack 只解析投稿需要的字段（不含凭据值 —— 草稿里本来也只有字段名）。
type contributeRulePack struct {
	ID      string `yaml:"id"`
	Name    string `yaml:"name"`
	Summary string `yaml:"summary"`
	Fields  []struct {
		Key   string `yaml:"key"`
		Label string `yaml:"label"`
	} `yaml:"fields"`
}

// ContributeChat 生成一份投稿包 markdown：站点说明、规则 YAML、试跑结论、
// 需要的凭据清单。只生成内容，不联网、不落库 —— 用户复制后自行去 GitHub 提交；
// 应用内自动投稿与审核流是 P2，接口按 {ok, content} 预留。
func (s *Service) ContributeChat(id string) (string, error) {
	s.mu.Lock()
	c, ok := s.chats[id]
	if !ok {
		s.mu.Unlock()
		return "", ErrNotFound
	}
	if c.Draft == nil || strings.TrimSpace(c.Draft.YAML) == "" {
		s.mu.Unlock()
		return "", fmt.Errorf("该会话还没有规则草稿")
	}
	yamlText := c.Draft.YAML
	trial := c.Draft.Trial
	url := c.URL
	s.mu.Unlock()

	var pack contributeRulePack
	_ = yaml.Unmarshal([]byte(yamlText), &pack)
	name := firstNonEmpty(pack.Name, pack.ID, "未命名站点")

	var sb strings.Builder
	sb.WriteString("# 规则投稿：" + name + "\n\n")
	sb.WriteString("- 站点地址：" + url + "\n")
	if pack.ID != "" {
		sb.WriteString("- 规则 ID：" + pack.ID + "\n")
	}
	sb.WriteString("- 试跑结论：" + trialLabel(trial.Status))
	if trial.CheckResult != "" {
		sb.WriteString("（" + trial.CheckResult + "）")
	}
	sb.WriteString("\n")
	// 凭据清单只列字段名与用途说明，绝不出现值。
	if len(pack.Fields) > 0 {
		var names []string
		for _, f := range pack.Fields {
			label := firstNonEmpty(f.Label, f.Key)
			names = append(names, label)
		}
		sb.WriteString("- 需要凭据：" + strings.Join(names, "、") + "\n")
	} else {
		sb.WriteString("- 需要凭据：无\n")
	}

	sb.WriteString("\n## 规则 YAML\n\n```yaml\n" + strings.TrimRight(yamlText, "\n") + "\n```\n\n")
	sb.WriteString("## 投稿说明\n\n" +
		fmt.Sprintf("由任务通「AI 帮我接入」于 %s 生成，已在投稿人本机以自己的账号试跑（结论见上）。\n"+
			"规则库收录前会经过人工审核；YAML 中只包含凭据字段名，不含任何账号凭据值。\n",
			time.Now().Format("2006-01-02")))
	return sb.String(), nil
}
