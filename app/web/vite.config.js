import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins: [vue()],
  server: {
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:35432'
    }
  },
  // base 必须是相对路径：走飞牛统一网关时页面在 /app/renwutong/ 下，
  // 若用绝对路径 /assets/x.js，浏览器会去 fnOS 根目录找 → 404 白屏。
  // './' 在直连（/）和网关（/app/renwutong/）两种情况下都能正确解析。
  base: './',
  build: {
    outDir: 'dist',
    emptyOutDir: true
  }
})
