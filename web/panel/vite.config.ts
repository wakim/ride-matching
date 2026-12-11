import { defineConfig } from 'vitest/config'
import { tanstackStart } from '@tanstack/react-start/plugin/vite'
import { nitro } from 'nitro/vite'
import viteReact from '@vitejs/plugin-react'

export default defineConfig(({ mode }) => ({
  server: { port: 3000, host: true },
  resolve: { tsconfigPaths: true },
  // Keep the SSR/Start plugins out of unit tests: they are only needed to build the app.
  plugins: mode === 'test' ? [] : [tanstackStart(), nitro(), viteReact()],
  test: {
    environment: 'node',
    include: ['src/**/*.test.ts'],
    clearMocks: true,
  },
}))