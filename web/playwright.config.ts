import { defineConfig } from "@playwright/test";
export default defineConfig({
  testDir: "./tests",
  timeout: 60000,
  workers: 1,
  reporter: [["list"]],
  use: {
    baseURL: process.env.ROOKLET_UI_URL ?? "http://127.0.0.1:4173",
    viewport: { width: 1440, height: 1000 },
    trace: "retain-on-failure",
  },
  webServer: {
    command:
      "python3 ../scripts/console-server.py --assets ../internal/control/console",
    url: "http://127.0.0.1:4173",
    reuseExistingServer: true,
  },
});
