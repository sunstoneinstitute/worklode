/// <reference types="vitest/config" />
import { readFileSync } from 'node:fs'
import path from 'node:path'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { type Plugin, defineConfig, loadEnv } from 'vite'

// The SPA's routes (WL-REQ-1305) as one regex, "$param" matching one segment
const spaRoute = new RegExp(
  `^(?:${(JSON.parse(readFileSync(path.resolve(import.meta.dirname, 'src/routes.json'), 'utf8')) as string[])
    .map((r) => r.replace(/\$\w+/g, '[^/]+'))
    .join('|')})/?$`,
)
// Vite's dev client and module graph
const viteOwned = /^\/(?:@|src\/|node_modules\/|__)/

function keepInVite(url: string): boolean {
  const p = url.split('?')[0]
  return viteOwned.test(p) || spaRoute.test(p)
}

/**
 * Takes out the `<style>` that Radix's select draws beside its list, which the
 * server's CSP refuses (WL-REQ-1304); src/index.css has its rules. The build
 * stops when a new version of the library no longer has it in this form.
 */
function noSelectStyle(): Plugin {
  const drawn = /\/\* @__PURE__ \*\/ jsx\(\s*"style",\s*\{\s*dangerouslySetInnerHTML: \{\s*__html: `\[data-radix-select-viewport\][^`]*`\s*\},\s*nonce\s*\}\s*\),/
  return {
    name: 'no-select-style',
    apply: 'build',
    transform: {
      filter: { id: /@radix-ui\/react-select\/dist\/index\.mjs$/ },
      handler(code) {
        if (!drawn.test(code)) this.error('@radix-ui/react-select no longer draws its <style> as noSelectStyle in vite.config.ts expects')
        return { code: code.replace(drawn, ''), map: null }
      },
    },
  }
}

// https://vite.dev/config/
export default defineConfig(({ mode }) => {
  // Includes VITE_* variables from the shell, e.g. `VITE_API_MOCKS=off pnpm dev`
  const env = loadEnv(mode, process.cwd(), 'VITE_')
  const mocksOff = env.VITE_API_MOCKS === 'off'

  return {
    plugins: [react(), tailwindcss(), noSelectStyle()],
    resolve: {
      alias: {
        '@': path.resolve(import.meta.dirname, './src'),
        // The server's CSP refuses the style it would inject
        'react-style-singleton': path.resolve(import.meta.dirname, './src/lib/no-injected-style.ts'),
      },
    },
    build: {
      outDir: '../../internal/webapp/dist',
      emptyOutDir: true,
      // The server serves these files at /static/ (WL-REQ-1304)
      assetsDir: 'static',
      // No data: URIs: the server's CSP allows fonts and images from 'self' only
      assetsInlineLimit: 0,
    },
    server: {
      // With the mock API off, every path except Vite's own and the SPA's routes
      // goes to the Go server, which signs people in and redirects old addresses
      proxy: mocksOff
        ? {
            '/': {
              target: env.VITE_API_TARGET || 'http://localhost:8080',
              bypass: (req) => (keepInVite(req.url ?? '/') ? req.url : undefined),
            },
          }
        : undefined,
    },
    test: {
      environment: 'jsdom',
      globals: true,
      setupFiles: ['./src/test/setup.ts'],
      include: ['src/**/*.{test,spec}.{ts,tsx}'],
      // The default is one worker per core. On a large or shared host (the
      // self-hosted CI runner) the editor tests then starve and time out.
      maxWorkers: 4,
      // Above the 5 s Testing Library wait in src/test/setup.ts, so a test
      // that waits a few times on a slow runner is not cut off first.
      testTimeout: 30_000,
    },
  }
})
