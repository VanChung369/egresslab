import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig } from 'vitest/config';

export default defineConfig({
  plugins: [sveltekit()],
  server: { host: '127.0.0.1', port: 5173, strictPort: true },
  // UTC: the tests pin clock and date text.
  test: { include: ['src/**/*.test.ts'], environment: 'node', env: { TZ: 'UTC' } }
});
