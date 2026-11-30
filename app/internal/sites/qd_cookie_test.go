package sites

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"

	"renwutong/internal/model"
)

// 贴吧 /sign/add 的真实响应样本（2026-12-01 实测）。
// 中文 error 是 \uXXXX 转义，所以规则判据只能用 JSON 里的 ASCII 字面量。
const (
	tiebaBodyTBS      = `{"tbs":"0d8938b5aa097f851796063477","is_login":1}`
	tiebaBodyTBSGuest = `{"tbs":"0d8938b5aa097f851796063477","is_login":0}`
	tiebaBodySuccess  = `{"no":0,"error":"","data":{"errno":0,"errmsg":"success",` +
		`"sign_version":2,"ie":"gbk","is_block":0,"finfo":{"forum_info":` +
		`{"forum_id":27417212,"forum_name":"\u963f\u91cc\u4e91\u76d8"},` +
		`"current_rank_info":{"sign_count":200}}}`
	tiebaBodyAlready = `{"no":1101,"error":"\u4eb2\uff0c\u4f60\u4e4b\u524d\u5df2\u7ecf\u7b7e\u8fc7\u4e86","data":""}`
)

// loadTiebaCheck 从规则文件本身读 check —— 规则是唯一真相源，
// 测试里另抄一份判据的话，规则改了测试还绿，就失去意义了。
func loadTiebaCheck(t *testing.T) CheckSpec {
	t.Helper()
	raw, err := os.ReadFile("../../rules-extra/qd-cookie.yaml")
	if err != nil {
		t.Fatalf("读不到 qd-cookie.yaml: %v", err)
	}
	var pack RulePack
	if err := yaml.Unmarshal(raw, &pack); err != nil {
		t.Fatalf("解析规则失败: %v", err)
	}
	tasks, _, _ := resolveTasks(pack)
	if len(tasks) != 1 {
		t.Fatalf("应有 1 条任务，实际 %d", len(tasks))
	}
	return tasks[0].Check
}

func TestTiebaRuleJudgesRealResponses(t *testing.T) {
	c := loadTiebaCheck(t)
	cases := []struct {
		name   string
		bodies []string
		want   string
	}{
		{
			name:   "全部签到成功",
			bodies: []string{tiebaBodyTBS, tiebaBodySuccess},
			want:   model.StatusSuccess,
		},
		{
			name:   "部分已签部分成功（批量签到的日常形态）",
			bodies: []string{tiebaBodyTBS, tiebaBodySuccess, tiebaBodyAlready},
			want:   model.StatusAlready,
		},
		{
			name:   "全部已签",
			bodies: []string{tiebaBodyTBS, tiebaBodyAlready},
			want:   model.StatusAlready,
		},
		{
			// notLogin 优先级最高：Cookie 失效时不能被其它吧的成功盖过去。
			name:   "Cookie 失效",
			bodies: []string{tiebaBodyTBSGuest, tiebaBodySuccess},
			want:   model.StatusNotLogin,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := judgeAll(tc.bodies, tc.bodies[len(tc.bodies)-1], c)
			if got.Status != tc.want {
				t.Fatalf("判定 = %s，期望 %s（%s）", got.Status, tc.want, got.Message)
			}
		})
	}
}

// reward: [] 必须真的挡住兜底抽取：成功响应里的 sign_count / forum_id
// 是累计数字，不是当日收益，抽出来会显示成「+200 积分」误导用户。
func TestTiebaRuleNeverExtractsReward(t *testing.T) {
	c := loadTiebaCheck(t)
	if !c.RewardDeclared {
		t.Fatal("规则没有声明 reward 键，reward: [] 的意图无法被区分")
	}
	if len(c.Reward) != 0 {
		t.Fatalf("reward 应为空数组，实际 %v", c.Reward)
	}
	for _, bodies := range [][]string{
		{tiebaBodyTBS, tiebaBodySuccess},
		{tiebaBodyTBS, tiebaBodyAlready},
	} {
		if got := rewardFrom(c, bodies); got != "" {
			t.Errorf("rewardFrom = %q，期望空串", got)
		}
	}
}
