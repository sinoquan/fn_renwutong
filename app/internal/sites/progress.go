package sites

import "context"

// 执行进度：把"当前跑到哪一步"从引擎里透出来，给执行控制台用。
//
// 为什么要用 context 而不是给 Site 接口加方法：接口是 6 种站点实现（规则包、
// API 站点、Nexus、内置站点、示例站点、演示站点）共同遵守的契约，为了一个
// 纯展示用的旁路信息加方法，等于逼所有实现都写一个空实现。context 是现成的
// 逐请求传参通道，调度器塞、引擎读，不用动的实现一个都不用改。
//
// 语义约定：
//   - 不塞回调（ctx 里没有）就是 nil，读的地方必须判空 —— 试跑、验证、测试都不塞；
//   - 回调只允许做内存写：它跑在发请求的主路径上，IO/日志慢一点就会拖慢执行；
//   - 步骤名是规则里 step.name 的原文（规则作者写的，通常是中文如「打开签到页」）。

// ProgressFunc 收到"即将执行哪一步"。step 是规则里声明的步骤名，可能为空（作者没写）。
type ProgressFunc func(step string)

type progressKey struct{}

// WithProgress 把一个进度回调塞进 ctx；不塞就是 nil，回调处要判空。
func WithProgress(ctx context.Context, fn ProgressFunc) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, progressKey{}, fn)
}

// progressOf 取出 ctx 里的回调；没有就返回 nil。
func progressOf(ctx context.Context) ProgressFunc {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(progressKey{}).(ProgressFunc)
	return fn
}

// ReportProgress 上报"即将执行 step 这一步"。
//
// 引擎里每一步都走它；站点实现（含测试里的假站点）也可以在合适的时机调用。
// 判空与空串过滤都收在这里：调用方不需要知道"有没有人监听"，
// 也就不用每处都写 `if fn := ...; fn != nil && step != ""`。
func ReportProgress(ctx context.Context, step string) {
	if step == "" {
		return
	}
	if fn := progressOf(ctx); fn != nil {
		fn(step)
	}
}
