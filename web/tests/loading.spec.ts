import { test, expect } from "@playwright/test";
import { readFileSync, writeFileSync } from "node:fs";
import { gzipSync } from "node:zlib";
test("bundle and local Chromium loading stay within declared budgets", async ({
  page,
  browserName,
}) => {
  const bytes = ["app.js", "index.css"].reduce(
    (sum, name) =>
      sum +
      gzipSync(readFileSync("../internal/control/console/" + name)).length,
    0,
  );
  expect(bytes).toBeLessThanOrEqual(120 * 1024);
  const samples = [];
  for (let i = 0; i < 5; i++) {
    await page.goto("/");
    await expect(
      page.getByRole("heading", { name: "Overview", level: 1 }),
    ).toBeVisible();
    await page.evaluate(
      () =>
        new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
        ),
    );
    const measurement = await page.evaluate(() => ({
      paint:
        performance.getEntriesByName("first-contentful-paint")[0]?.startTime ??
        null,
      ready: performance.now(),
      requests: performance.getEntriesByType("resource").length,
    }));
    expect(measurement.ready).toBeLessThan(2000);
    expect(measurement.paint).not.toBeNull();
    expect(measurement.paint!).toBeLessThan(2000);
    expect(measurement.requests).toBeLessThanOrEqual(20);
    samples.push(measurement);
  }
  writeFileSync(
    "../docs/evidence/phase-14/loading.json",
    JSON.stringify(
      {
        browser: browserName,
        environment:
          "Local macOS arm64, static loopback HTTP, no throttling, five navigations; not a network or geographic SLO",
        budget: { gzipBytes: 120 * 1024, localReadyMs: 2000, requests: 20 },
        gzipBytes: bytes,
        samples,
      },
      null,
      2,
    ),
  );
});
