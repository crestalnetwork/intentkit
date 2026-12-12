import { defineConfig, devices } from "@playwright/test";

// Screenshot regression tests for key pages at desktop and phone widths,
// plus desktop in dark mode.
// The backend is mocked (e2e/mockApi.ts), so only the dev server is needed.
// Baselines are kept per platform: macOS ones for local runs
// (`npm run test:e2e:update`) and Linux ones for CI, rendered in Docker
// (`npm run test:e2e:docker:update`). Refresh both when the UI changes.
const desktop = { ...devices["Desktop Chrome"], viewport: { width: 1280, height: 800 } };

export default defineConfig({
  testDir: "./e2e",
  snapshotPathTemplate: "{testDir}/__screenshots__/{platform}/{projectName}/{arg}{ext}",
  fullyParallel: true,
  reporter: [["list"]],
  expect: {
    // The dev server compiles each route on its first visit.
    timeout: 15_000,
    toHaveScreenshot: { maxDiffPixels: 10, threshold: 0.05, stylePath: "./e2e/screenshot.css" },
  },
  use: {
    baseURL: "http://localhost:3000",
    locale: "en-US",
    timezoneId: "UTC",
    colorScheme: "light",
  },
  projects: [
    { name: "desktop", use: desktop },
    {
      // Page screenshots with the OS in dark mode (the default "system" theme).
      name: "desktop-dark",
      testMatch: /pages\.spec\.ts/,
      use: { ...desktop, colorScheme: "dark" },
    },
    {
      name: "mobile",
      use: { ...devices["iPhone 13"], defaultBrowserType: "chromium" },
    },
  ],
  webServer: {
    command: "npm run dev",
    url: "http://localhost:3000",
    reuseExistingServer: true,
    timeout: 120_000,
  },
});
