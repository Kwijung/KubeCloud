import { defineConfig } from "@playwright/test";
import { SESSION_FILE } from "./e2e/login";

// UI end-to-end tests against a deployed console, e.g.
// FJORD_UI_URL=http://192.168.160.64:30080 FJORD_E2E_USER=admin FJORD_E2E_PASSWORD=... npx playwright test
// The *-screens tests answer the API themselves and need no login.
const login = Boolean(process.env.FJORD_E2E_USER);

export default defineConfig({
  testDir: "./e2e",
  globalSetup: login ? "./e2e/login.ts" : undefined,
  timeout: 15 * 60 * 1000,
  expect: { timeout: 30 * 1000 },
  fullyParallel: false,
  workers: 1,
  reporter: [["list"]],
  use: {
    baseURL: process.env.FJORD_UI_URL ?? "http://localhost:5173",
    storageState: login ? SESSION_FILE : undefined,
    locale: "ko-KR",
    viewport: { width: 1440, height: 1000 },
    actionTimeout: 60 * 1000,
    trace: "retain-on-failure",
  },
});
