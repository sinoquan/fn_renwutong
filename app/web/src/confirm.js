// 应用内的确认弹窗。
//
// 为什么不用原生 confirm()：它由浏览器/WebView 自己画，位置在窗口顶部，
// 样式和站点完全脱节，看着像"跳到了另一个页面"；而且没法改按钮文案、没法突出危险操作。
// 这里用一个全局单例 + Promise，调用方写 `if (!await askConfirm({...})) return` 就行。
import { reactive } from 'vue'

export const confirmState = reactive({
  open: false,
  title: '确认操作',
  message: '',
  detail: '',        // 次要说明，灰色小字
  okText: '确定',
  cancelText: '取消',
  danger: false,     // 危险操作：确认按钮变红
  _resolve: null
})

export function askConfirm(opts = {}) {
  return new Promise(resolve => {
    Object.assign(confirmState, {
      title: '确认操作',
      message: '',
      detail: '',
      okText: '确定',
      cancelText: '取消',
      danger: false
    }, opts)
    confirmState._resolve = resolve
    confirmState.open = true
  })
}

export function settleConfirm(ok) {
  const fn = confirmState._resolve
  confirmState.open = false
  confirmState._resolve = null
  if (fn) fn(ok)
}
