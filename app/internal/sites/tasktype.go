package sites

import (
	"net/url"
	"strings"

	"renwutong/internal/model"
)

// taskTypes 7 类任务类型的唯一真源。文案逐字对齐 PRD §2.1，
// tone 是 CSS class 后缀（.tt-blue 等），不传色值——主题换色时前端一处改。
//
// 默认时段统一是「白天 08:00–22:00」：签到/保活这类任务放在白天跑，用户白天
// 才用得上站点、也方便当场看到结果；凌晨跑只在自己机器上安静，出问题时没人
// 第一时间知道。次数默认 1 次/天，游戏类保持 2 次。
var taskTypes = []model.TaskType{
	{Type: model.TypeCheckin, Label: "签到", Tone: "blue", DefaultRuns: 1, DefaultWindow: [2]string{"08:00", "22:00"}},
	{Type: model.TypeLogin, Label: "模拟登录", Tone: "cyan", DefaultRuns: 1, DefaultWindow: [2]string{"08:00", "22:00"}},
	{Type: model.TypeReward, Label: "领积分", Tone: "gold", DefaultRuns: 1, DefaultWindow: [2]string{"08:00", "22:00"}},
	{Type: model.TypeGame, Label: "游戏", Tone: "purple", DefaultRuns: 2, DefaultWindow: [2]string{"08:00", "22:00"}},
	{Type: model.TypeCoupon, Label: "领券", Tone: "orange", DefaultRuns: 1, DefaultWindow: [2]string{"08:00", "22:00"}},
	{Type: model.TypeKeepalive, Label: "保活", Tone: "gray", DefaultRuns: 1, DefaultWindow: [2]string{"08:00", "22:00"}},
	{Type: model.TypeCustom, Label: "自定义", Tone: "slate", DefaultRuns: 1, DefaultWindow: [2]string{"08:00", "22:00"}},
}

// TaskTypes 返回枚举副本，供接口下发。返回副本是为了让调用方无法改到全局表。
func TaskTypes() []model.TaskType {
	out := make([]model.TaskType, len(taskTypes))
	copy(out, taskTypes)
	return out
}

// TaskTypeLabel 只查文案，找不到时回落到 custom 的文案（与降级规则一致）。
func TaskTypeLabel(t string) string {
	for _, tt := range taskTypes {
		if tt.Type == t {
			return tt.Label
		}
	}
	return "自定义"
}

// TaskTypeDefaultRuns 与 TaskTypeLabel 同理，主要给服务端兜底用。
func TaskTypeDefaultRuns(t string) int {
	for _, tt := range taskTypes {
		if tt.Type == t {
			return tt.DefaultRuns
		}
	}
	return 1
}

// TaskTypeDefaultWindow 默认时段，找不到时回落到白天 08:00–22:00（与枚举里的默认一致）。
func TaskTypeDefaultWindow(t string) [2]string {
	for _, tt := range taskTypes {
		if tt.Type == t {
			return tt.DefaultWindow
		}
	}
	return [2]string{"08:00", "22:00"}
}

// ValidTaskType 判断 type 是否在 7 类枚举内。不在的按降级规则处理。
func ValidTaskType(t string) bool {
	for _, tt := range taskTypes {
		if tt.Type == t {
			return true
		}
	}
	return false
}

// TaskDisplayName 是「这条任务叫什么」的唯一回落链，按顺序取第一个非空：
//
//  1. 规则里 tasks[].name（如「每日签到」）
//  2. 规则 summary（老规则只有站点级 steps 时，summary 往往正是「每日签到」）
//  3. 任务类型中文名（签到 / 模拟登录 / 保活 …）
//  4. 「默认任务」
//
// 为什么**不能**回落到站点名：列表里"站点"和"任务"是两列，一旦任务名等于站点名，
// 用户看到的是同一个词出现两次，既不知道这是什么任务，也让账号标签串味
// （前端把 name 直接当账号标签显示）。宁可显示笼统的「默认任务」也不重复站点名。
func TaskDisplayName(name, summary, typ string) string {
	if v := strings.TrimSpace(name); v != "" {
		return v
	}
	if v := strings.TrimSpace(summary); v != "" {
		return v
	}
	if v := strings.TrimSpace(TaskTypeLabel(typ)); v != "" {
		return v
	}
	return "默认任务"
}

// inferType 为没有 tasks[] 的老规则推断任务类型（PRD §3.2）。
// 复用已有的 LooksLikeCheckin，不新写关键词表——两处用同一份判定，
// 站点卡片的"能力"与任务徽标才不会互相打架。
func inferType(steps []StepSpec) string {
	for _, st := range steps {
		if LooksLikeCheckin(st.URL) {
			return model.TypeCheckin
		}
	}
	allGetHome := len(steps) > 0
	for _, st := range steps {
		if strings.ToUpper(defaultStr(st.Method, "GET")) != "GET" {
			allGetHome = false
			break
		}
		u, err := url.Parse(strings.TrimSpace(st.URL))
		if err != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
			allGetHome = false
			break
		}
	}
	if allGetHome {
		return model.TypeKeepalive
	}
	return model.TypeCustom
}
