import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { writeFileSync } from "node:fs";
test("blue/orange core screens at desktop/mobile are accessible and fit viewport", async ({
  page,
}) => {
  const findings = [];
  await page.goto("/");
  for (const [size, width, height] of [
    ["desktop", 1440, 1000],
    ["mobile", 390, 844],
  ] as const) {
    await page.setViewportSize({ width, height });
    for (const screen of [
      "Overview",
      "Functions",
      "Usage & billing",
      "Models & policy",
    ]) {
      await page.getByRole("link", { name: screen, exact: true }).click();
      await expect(
        page.getByRole("heading", { name: screen, level: 1 }),
      ).toBeVisible();
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
      const axe = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      findings.push({ size, screen, violations: axe.violations });
      expect(axe.violations).toEqual([]);
      await page.screenshot({
        path: `../docs/evidence/phase-14/polish-${screen.split(" ")[0].toLowerCase()}-${size}.png`,
        fullPage: true,
      });
    }
  }
  writeFileSync(
    "../docs/evidence/phase-14/polish-accessibility.json",
    JSON.stringify(findings, null, 2),
  );
});
test("real pending reads use skeletons; empty/error are distinct; reduced motion stops shimmer", async ({
  page,
}) => {
  let release!: () => void;
  const gate = new Promise<void>((r) => (release = r));
  let fail = false;
  let noSnapshot = false;
  await page.route("**/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === "/v1/model-metrics" || path === "/v1/policy-shadow") {
      await gate;
      if (path === "/v1/model-metrics" && !fail) {
        await route.fulfill({ json: noSnapshot ? null : [] });
        return;
      }
      await route.fulfill({
        status: fail ? 503 : 200,
        json: fail ? { error: "temporarily_unavailable" } : [],
      });
      return;
    }
    await route.fulfill({
      json:
        path === "/v1/me"
          ? {
              Role: "owner",
              TenantAdmin: true,
              Scope: { Tenant: "test", Project: "default" },
            }
          : path === "/v1/usage"
            ? { Metered: 0, Unknown: 0, Reserved: 0, Events: [], Next: 0 }
            : [],
    });
  });
  await page.goto("/");
  await page
    .getByRole("button", { name: "Connect to backend", exact: true })
    .click();
  await page
    .getByLabel("Provider credential or scoped management token")
    .fill("test-only");
  await page.getByLabel("Organization ID", { exact: true }).fill("test");
  await page
    .getByRole("button", { name: "Connect existing workspace" })
    .click();
  await page
    .getByRole("link", { name: "Models & policy", exact: true })
    .click();
  await expect(
    page.getByRole("status", { name: "Loading current data" }),
  ).toHaveCount(2);
  const skeleton = page.locator(".skeleton").first();
  expect(
    await skeleton.evaluate(
      (e) => getComputedStyle(e, "::after").animationName,
    ),
  ).toBe("shimmer");
  await page.screenshot({
    path: "../docs/evidence/phase-14/models-loading.png",
    fullPage: true,
  });
  await page.emulateMedia({ reducedMotion: "reduce" });
  expect(
    await skeleton.evaluate(
      (e) => getComputedStyle(e, "::after").animationName,
    ),
  ).toBe("none");
  expect(
    await page
      .locator(".route-view")
      .evaluate((e) => getComputedStyle(e).animationName),
  ).toBe("none");
  release();
  await expect(
    page.getByRole("status", { name: "Loading current data" }),
  ).toHaveCount(0);
  await expect(
    page.getByText(/No records available in this scope/),
  ).toHaveCount(2);
  noSnapshot = true;
  await page.getByRole("button", { name: "Refresh data" }).click();
  await expect(
    page.getByText(/API returned no snapshot body. State is unknown/),
  ).toBeVisible();
  await expect(
    page.getByText(/No records available in this scope/),
  ).toHaveCount(1);
  fail = true;
  await page.getByRole("button", { name: "Refresh data" }).click();
  await expect(page.getByRole("alert")).toHaveCount(2);
  await expect(
    page.getByRole("status", { name: "Loading current data" }),
  ).toHaveCount(0);
  const axe = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(axe.violations).toEqual([]);
});
