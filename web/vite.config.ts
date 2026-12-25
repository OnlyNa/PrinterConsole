import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins: [vue()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    target: 'es2022',
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (id.includes('node_modules')) {
            if (id.includes('@xterm')) return 'vendor-xterm'
            if (id.includes('@novnc')) return 'vendor-novnc'
            if (
              id.includes('naive-ui') ||
              id.includes('vueuc') ||
              id.includes('vooks') ||
              id.includes('css-render') ||
              id.includes('seemly')
            ) {
              return 'vendor-naive'
            }
            if (id.includes('/vue/') || id.includes('\\vue\\') || id.includes('@vue') || id.includes('pinia')) {
              return 'vendor-vue'
            }
          }
        },
      },
    },
  },
  server: {
    host: '127.0.0.1',
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:8080',
      '/ws': {
        target: 'ws://127.0.0.1:8080',
        ws: true,
      },
      '/mcp': 'http://127.0.0.1:8080',
    },
  },
})
