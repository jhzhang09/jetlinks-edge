import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'
import fs from 'node:fs'
import path from 'node:path'

function keepGitkeep(): Plugin {
  return {
    name: 'keep-gitkeep',
    closeBundle() {
      const distDir = path.resolve(import.meta.dirname, './dist')
      fs.mkdirSync(distDir, { recursive: true })
      fs.writeFileSync(path.join(distDir, '.gitkeep'), '')
    }
  }
}

// 边缘网关前端构建配置。
// 开发时通过 vite proxy 把 /api 转发到 127.0.0.1:7001。
// 生产构建产物在 web/dist 目录，JetLinks Edge 启动时会挂载为静态文件。
export default defineConfig({
  plugins: [vue(), keepGitkeep()],
  resolve: {
    alias: {
		  '@': path.resolve(import.meta.dirname, './src')
    }
  },
  server: {
    host: '0.0.0.0',
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:7001',
        changeOrigin: true
      }
    }
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    chunkSizeWarningLimit: 1500,
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: 'naive-ui', test: /node_modules[\\/]naive-ui/ },
            { name: 'vue-vendor', test: /node_modules[\\/](vue|vue-router|pinia|axios)/ }
          ]
        }
      }
    }
  }
})
