import { defineConfig } from 'vitest/config'

export default defineConfig({
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./vitest.setup.js'],
    // The dashboard formats dates in the viewer's own language, and several
    // tests expect the English month names. Node reads its locale from the
    // environment once, at process start; vitest starts each forked worker with
    // these values. testLocale.test.js checks that they arrived in time.
    env: { LC_ALL: 'en_US.UTF-8' },
  },
})
