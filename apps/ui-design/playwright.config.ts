import { defineConfig, devices } from '@playwright/test';

const port = process.env.MOLR_TEST_PORT ?? process.env.MOLR_UI_DESIGN_TEST_PORT ?? '5188';
const baseURL = process.env.PLAYWRIGHT_BASE_URL ?? `http://127.0.0.1:${port}`;
// Hosted macOS runners can spend most of the test budget loading Vite modules in parallel.
const macCI = process.env.CI && process.platform === 'darwin';
export default defineConfig({
  forbidOnly: !!process.env.CI,
  testDir: './tests',
  fullyParallel: true,
  workers: macCI ? 1 : process.env.CI ? 2 : 3,
  reporter: 'list',
  timeout: macCI ? 60_000 : 30_000,
  use: {
    baseURL,
    // Match WebUI and local verification with Chromium's full headless browser.
    channel: 'chromium',
    locale: 'en-US',
    timezoneId: 'Asia/Shanghai',
    launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || undefined },
    screenshot: 'only-on-failure',
    trace: 'retain-on-failure',
  },
  projects: [
    { name: 'desktop', use: { viewport: { width: 1360, height: 1000 }, colorScheme: 'light' } },
    { name: 'mobile', use: { ...devices['Pixel 7'], defaultBrowserType: 'chromium', colorScheme: 'dark' } },
  ],
  webServer: {
    command: `npm run dev -- --port ${port}`,
    url: baseURL,
    reuseExistingServer: false,
  },
});
