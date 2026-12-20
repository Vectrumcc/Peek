import { existsSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig, type Plugin } from 'vite'

// The Go binary embeds web/dist; web/dist/.gitkeep is tracked so the embed
// compiles before the first build. emptyOutDir removes it, so recreate it.
function keepGitkeep(): Plugin {
  let outDir = 'dist'
  return {
    name: 'aihead-keep-gitkeep',
    apply: 'build',
    configResolved(c) {
      outDir = path.resolve(c.root, c.build.outDir)
    },
    closeBundle() {
      const f = path.join(outDir, '.gitkeep')
      if (!existsSync(f)) writeFileSync(f, '')
    },
  }
}

const hub = 'http://127.0.0.1:8080'

export default defineConfig({
  plugins: [react(), tailwindcss(), keepGitkeep()],
  resolve: { alias: { '@': path.resolve(import.meta.dirname, 'src') } },
  build: { outDir: 'dist', emptyOutDir: true, chunkSizeWarningLimit: 1000 },
  server: {
    // Keys starting with ^ are regular expressions: /mcp must not match the
    // SPA's /mcp-servers route.
    proxy: Object.fromEntries(
      ['^/api/', '^/mcp(/|$)', '^/v1/', '^/dl/', '^/install\\.sh'].map((p) => [p, { target: hub, changeOrigin: false }]),
    ),
  },
})
