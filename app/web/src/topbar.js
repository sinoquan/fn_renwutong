// 顶栏状态：左「标题 + 副标题」、右「最多 2 个按钮」。
// 标题由 App.vue 的 meta 决定，其余由当前页面通过 inject 注入的 setter 声明。
//
// owner 的作用：切换页面时新旧组件的 mount/unmount 顺序不保证，
// 旧页面卸载时的 clear 不能把新页面刚声明的按钮清掉，所以 clear 要带上自己的 token。
import { inject, reactive } from 'vue'

export const TOPBAR_KEY = Symbol('topbar')

// sub 允许包含 <b> 用于强调数字（内容只由各页面的数字拼出，不接受外部输入）
export const topbar = reactive({ sub: '', buttons: [] })

let owner = null

// buttons: [{ label, primary, danger, disabled, onClick }]
export function setTopbar(cfg, who) {
  owner = who || null
  topbar.sub = (cfg && cfg.sub) || ''
  topbar.buttons = (cfg && cfg.buttons) || []
}

export function clearTopbar(who) {
  if (who && owner && owner !== who) return
  owner = null
  topbar.sub = ''
  topbar.buttons = []
}

// 页面里：const tb = useTopbar() → tb.set({ sub, buttons }, token) / tb.clear(token)
export function useTopbar() {
  return inject(TOPBAR_KEY, { set: setTopbar, clear: clearTopbar, state: topbar })
}
