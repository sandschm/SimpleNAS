/// <reference types="vitest/config" />
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'

// Dev proxy target: a running SimpleNAS instance (e.g. https://nas.local).
const target = process.env.VITE_API_TARGET || 'http://localhost:8080'

export default defineConfig({
  plugins: [vue()],
  resolve: { alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) } },
  build: { outDir: 'dist', emptyOutDir: true, sourcemap: false, chunkSizeWarningLimit: 900 },
  server: {
    port: 5173,
    // Only plugin UI assets go to the NAS; the SPA route /plugins itself stays local.
    proxy: { '/api': { target, changeOrigin: true, secure: false }, '^/plugins/[^/]+/ui/': { target, changeOrigin: true, secure: false } },
  },
  // Unit tests for the pure helpers in src/lib (no DOM needed).
  test: {
    include: ['src/**/*.test.ts'],
    environment: 'node',
  },
})
