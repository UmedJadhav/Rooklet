import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { writeFileSync } from "node:fs";

test("generated and manual log snapshots remain readable across live eviction and deliberate query changes", async ({
  page,
}) => {
  const errors: string[] = [];
  const records = [];
  page.on("pageerror", (e) => errors.push(e.message));
  for (const theme of ["light", "dark"])
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 1000 });
      await page.goto("/");
      await page
        .getByRole("button", { name: "Reset demo", exact: true })
        .click();
      await page.getByLabel("Color theme").selectOption(theme);
      await page.getByRole("link", { name: "Activity", exact: true }).click();
      const table = page.locator(".route-view table");
      const columns = () =>
        table
          .locator("th")
          .evaluateAll((cells) =>
            cells.map((c) => c.getBoundingClientRect().width),
          );
      const before = await columns();
      const row = table.getByRole("row").nth(1);
      const id = await row.locator("td").first().innerText();
      await row.getByRole("button", { name: "View log" }).click();
      const inspector = page.getByRole("region", {
        name: "Selected invocation log",
      });
      const text = inspector.getByLabel("Response text");
      await expect(text).toBeFocused();
      await expect(text).toContainText("Synthetic five-minute cohort");
      const snapshot = await text.innerText();
      expect(await columns()).toEqual(before);
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
      expect((await text.boundingBox())!.width).toBeGreaterThan(
        width === 390 ? 200 : 600,
      );
      await page.getByLabel("Replay speed").selectOption("12");
      const clock = page.locator(".fleet-clock span");
      const tick = await clock.innerText();
      await page
        .getByRole("button", { name: "Play simulation", exact: true })
        .click();
      await expect.poll(() => clock.innerText()).not.toBe(tick);
      await expect(table.getByText(id, { exact: true })).toHaveCount(0);
      await expect(inspector).toContainText(id);
      await expect(text).toHaveText(snapshot);
      await page
        .getByRole("button", { name: "Pause simulation", exact: true })
        .click();
      await inspector.screenshot({
        path: `../docs/evidence/phase-14/log-inspector-${theme}-${width}.png`,
      });
      expect(
        (
          await new AxeBuilder({ page })
            .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
            .analyze()
        ).violations,
      ).toEqual([]);
      await inspector.getByRole("button", { name: "Close log" }).click();
      await expect(inspector).toHaveCount(0);
      await expect(
        page.getByRole("region", { name: "Scrollable table", exact: true }),
      ).toBeFocused();
      await table.getByRole("button", { name: "View log" }).first().click();
      await page.getByLabel("Activity source").selectOption("manual");
      await expect(inspector).toHaveCount(0);
      await expect(
        page.getByText("No retained records in this page.", { exact: true }),
      ).toBeVisible();
      records.push({
        theme,
        width,
        id,
        columnsStable: true,
        retainedAfterEviction: true,
      });
    }
  const guide = page.getByRole("region", { name: "Guided walkthrough" });
  for (let i = 0; i < 6; i++) {
    await guide.locator(".guide-step button").click();
    await expect(guide.getByRole("status").first()).not.toHaveText("Working…");
  }
  const manual = page
    .locator(".route-view table")
    .getByRole("button", { name: "View log" })
    .first();
  await manual.click();
  const inspector = page.getByRole("region", {
    name: "Selected invocation log",
  });
  await expect(inspector).toContainText(
    "Synthetic function completed. No Wasm was executed.",
  );
  const manualClock = page.locator(".fleet-clock span");
  const manualTick = await manualClock.innerText();
  await page
    .getByRole("button", { name: "Play simulation", exact: true })
    .click();
  await expect.poll(() => manualClock.innerText()).not.toBe(manualTick);
  await expect(inspector).toContainText(
    "Synthetic function completed. No Wasm was executed.",
  );
  await page
    .getByRole("button", { name: "Pause simulation", exact: true })
    .click();
  await page.getByLabel("Failures only").check();
  await expect(inspector).toHaveCount(0);
  await page.getByLabel("Failures only").uncheck();
  await manual.click();
  await page
    .getByRole("button", { name: "Older records", exact: true })
    .click();
  await expect(inspector).toHaveCount(0);
  await page.getByRole("button", { name: "Newest", exact: true }).click();
  await manual.click();
  await page.getByRole("button", { name: "Newest", exact: true }).click();
  await expect(inspector).toHaveCount(0);
  expect(errors).toEqual([]);
  writeFileSync(
    "../docs/evidence/phase-14/log-inspector-results.json",
    JSON.stringify({ records, errors }, null, 2),
  );
});

test("log inspector handles empty malformed long error text and read failure as plain text", async ({
  page,
}) => {
  let fail = false;
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  const logs = [
    "",
    null,
    { unexpected: true },
    '<img src=x onerror="window.logXss=true">\n' + "x".repeat(9000),
  ];
  await page.route("**/v1/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === "/v1/logs" && fail)
      return route.fulfill({
        status: 503,
        json: { error: "logs_unavailable" },
      });
    return route.fulfill({
      json:
        path === "/v1/me"
          ? {
              Role: "viewer",
              Scope: { Tenant: "a", Project: "default" },
              Expires: 0,
            }
          : path === "/v1/logs"
            ? logs.map((Logs, i) => ({
                ID: `record-${i}`,
                Code: "execution_outcome_unknown",
                Sequence: 10 - i,
                Micros: 0,
                At: 0,
                Logs,
              }))
            : [],
    });
  });
  await page.goto("/");
  await page
    .getByRole("button", { name: "Connect to backend", exact: true })
    .click();
  await page
    .getByLabel("Provider credential or scoped management token")
    .fill("fake");
  await page.getByLabel("Organization ID", { exact: true }).fill("a");
  await page
    .getByRole("button", { name: "Connect existing workspace" })
    .click();
  await page.getByRole("link", { name: "Activity", exact: true }).click();
  const inspector = page.getByRole("region", {
    name: "Selected invocation log",
  });
  for (let i = 0; i < logs.length; i++) {
    const row = page
      .locator(".route-view tr")
      .filter({ hasText: `record-${i}` });
    await row.getByRole("button", { name: "View log" }).click();
    const text = inspector.getByLabel("Response text");
    await expect(text).toBeFocused();
    if (i < 2)
      await expect(text).toHaveText("No retained log text for this record.");
    else if (i === 2)
      await expect(text).toHaveText("Log data unavailable for this record.");
    else {
      expect((await text.innerText()).length).toBe(8192);
      await expect(inspector).toContainText(
        "Showing the first 8,192 characters.",
      );
      expect(await page.evaluate(() => "logXss" in window)).toBe(false);
    }
    await inspector.getByRole("button", { name: "Close log" }).click();
    await expect(row.getByRole("button", { name: "View log" })).toBeFocused();
  }
  await page.getByRole("button", { name: "View log" }).first().click();
  fail = true;
  await page.getByRole("button", { name: "Refresh data" }).click();
  await expect(page.getByRole("alert")).toContainText("logs_unavailable");
  await expect(inspector).toContainText("Captured when opened");
  await page.getByRole("link", { name: "Functions", exact: true }).click();
  await expect(inspector).toHaveCount(0);
  expect(errors).toEqual([]);
});
