import { test, expect, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { writeFileSync } from "node:fs";
async function fakeSession(page: Page, role = "owner") {
  let expired = false;
  const mutations: string[] = [];
  await page.route("**/v1/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname;
    if (req.method() !== "GET") mutations.push(path);
    const data =
      path === "/v1/me"
        ? {
            Role: role,
            TenantAdmin: role === "owner",
            Scope: { Tenant: "tenant-a", Project: "default" },
            Expires: 0,
          }
        : path === "/v1/endpoints"
          ? [{ ID: "example", Active: "r1", Previous: "", Generation: 1 }]
          : path === "/v1/organizations"
            ? [{ ID: "tenant-a", Role: role }]
            : path === "/v1/projects"
              ? ["default"]
              : path === "/v1/logs"
                ? [
                    {
                      ID: "xss",
                      Code: "succeeded",
                      Sequence: 1,
                      Micros: 10,
                      Logs: '<img src=x onerror="window.xss=true">',
                      At: 0,
                    },
                  ]
                : path === "/v1/usage"
                  ? { Metered: 0, Unknown: 0, Reserved: 0, Events: [], Next: 0 }
                  : path === "/v1/tokens"
                    ? { token: "fake-invocation" }
                    : [];
    if (path === "/v1/me" && expired) {
      await route.fulfill({ status: 404, json: { error: "not_found" } });
      return;
    }
    if (path.startsWith("/v1/invoke/")) {
      await route.abort("connectionreset");
      return;
    }
    await route.fulfill({ json: data });
  });
  await page.goto("/");
  await page
    .getByRole("button", { name: "Connect to backend", exact: true })
    .click();
  await page
    .getByLabel("Provider credential or scoped management token")
    .fill("fake-provider");
  await page.getByLabel("Organization ID", { exact: true }).fill("tenant-a");
  await page
    .getByRole("button", { name: "Connect existing workspace" })
    .click();
  await expect(
    page.getByRole("heading", { name: "Overview", level: 1 }),
  ).toBeVisible();
  return {
    mutations,
    expire: () => {
      expired = true;
    },
  };
}
test("viewer controls disabled; expiry and mode/scope clear credentials; text logs cannot execute HTML", async ({
  page,
}) => {
  const session = await fakeSession(page, "viewer");
  await page.getByRole("link", { name: "Functions", exact: true }).click();
  await expect(
    page.getByRole("button", { name: "Upload and validate" }),
  ).toBeDisabled();
  await expect(
    page.getByRole("button", { name: "Publish release" }),
  ).toBeDisabled();
  await page.getByRole("link", { name: "Activity", exact: true }).click();
  await page.getByText("View log", { exact: true }).click();
  await expect(page.locator("pre")).toContainText("<img src=x");
  expect(await page.evaluate(() => "xss" in window)).toBe(false);
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  session.expire();
  await page.getByRole("button", { name: "Revalidate session" }).click();
  await expect(
    page.getByLabel("Provider credential or scoped management token"),
  ).toHaveValue("");
  expect(session.mutations).toEqual([]);
  expect(
    await page.evaluate(() => [
      Object.keys(localStorage).filter((key) => key !== "rooklet-appearance")
        .length,
      sessionStorage.length,
    ]),
  ).toEqual([0, 0]);
});
test("dropped invocation remains unknown across navigation and never replays", async ({
  page,
}) => {
  const session = await fakeSession(page);
  await page.getByRole("link", { name: "Functions", exact: true }).click();
  await page.getByRole("button", { name: "Invoke function" }).click();
  await expect(page.getByRole("alert").first()).toContainText(
    "Outcome requires inspection",
  );
  await page
    .getByRole("link", { name: "Usage & billing", exact: true })
    .click();
  await expect(page.getByRole("alert").first()).toContainText("Do not replay");
  expect(session.mutations.filter((p) => p.includes("/invoke/"))).toHaveLength(
    1,
  );
  await page
    .getByRole("button", { name: "Open walkthrough", exact: true })
    .click();
  await expect(
    page.getByText("Outcome requires inspection", { exact: false }),
  ).toHaveCount(0);
});
test("functions expose setup before release actions; usage distinguishes empty ledger pages and telemetry", async ({
  page,
}) => {
  await page.goto("/");
  await page.getByRole("link", { name: "Functions", exact: true }).click();
  for (const theme of ["light", "dark"]) {
    await page.getByLabel("Color theme").selectOption(theme);
    for (const [width, height] of [
      [1440, 1000],
      [390, 844],
    ] as const) {
      await page.setViewportSize({ width, height });
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
      await page.screenshot({
        path: `../docs/evidence/phase-14/workflow-functions-${theme}-${width}.png`,
        fullPage: true,
      });
    }
  }
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.getByLabel("Color theme").selectOption("light");
  const setup = page.getByRole("heading", {
    name: "Create a function and configuration",
  });
  const upload = page.getByRole("heading", {
    name: "Upload an immutable artifact",
  });
  const positions = await page
    .locator(".panel-head h2")
    .evaluateAll((nodes) => nodes.map((node) => node.textContent ?? ""));
  expect(positions.indexOf("Create a function and configuration")).toBeLessThan(
    positions.indexOf("Upload an immutable artifact"),
  );
  expect(positions.indexOf("Upload an immutable artifact")).toBeLessThan(
    positions.indexOf("Release and artifact operations"),
  );
  await expect(
    page.getByText(/create its configuration, upload and validate an artifact/),
  ).toBeVisible();
  await page
    .getByRole("link", { name: "Usage & billing", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Start with the durable ledger" }),
  ).toBeVisible();
  await expect(
    page
      .locator(".panel")
      .filter({ has: page.getByRole("heading", { name: "Ledger events" }) })
      .getByText(/No ledger events are available in this page/),
  ).toBeVisible();
  await expect(
    page.getByText(/logs and sampled telemetry help investigate behavior/),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Invoice preview" }),
  ).toBeVisible();
  await expect(
    page.getByText(/Mock count-based billing; no real payment collection/),
  ).toBeVisible();
  const axe = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(axe.violations).toEqual([]);
  await page.screenshot({
    path: "../docs/evidence/phase-14/workflow-usage-ledger.png",
    fullPage: true,
  });
});
test("canary preserves stable, displays candidate percentage, rollback removes candidate", async ({
  page,
}) => {
  await page.goto("/");
  await page
    .getByRole("combobox", { name: "Scenario", exact: true })
    .selectOption("rollback");
  const guide = page.getByRole("region", { name: "Guided walkthrough" });
  for (let i = 0; i < 7; i++) await guide.locator(".guide-step button").click();
  const table = guide.getByRole("table", { name: "Regional readiness" });
  await expect(table.getByRole("row").nth(1)).toContainText("release-v1");
  await expect(table.getByRole("row").nth(1)).toContainText("release-v2");
  await expect(
    table.getByRole("row").nth(1).getByRole("cell").nth(5),
  ).toHaveText("25");
  await guide.locator(".guide-step button").click();
  await expect(
    table.getByRole("row").nth(1).getByRole("cell").nth(4),
  ).toHaveText("None");
  await expect(
    table.getByRole("row").nth(1).getByRole("cell").nth(5),
  ).toHaveText("100");
});
test("interactive forms and error state pass representative axe checks", async ({
  page,
}) => {
  await page.goto("/");
  const results = [];
  for (const [nav, summary] of [
    ["Functions", "Create release"],
    ["Settings", "Create secret version"],
    ["Usage & billing", "Simulate payment event"],
  ] as const) {
    await page.getByRole("link", { name: nav, exact: true }).click();
    await page
      .locator(".operation > summary")
      .filter({ hasText: new RegExp("^" + summary) })
      .click();
    const axe = await new AxeBuilder({ page })
      .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
      .analyze();
    results.push({ screen: nav, violations: axe.violations });
    expect(axe.violations).toEqual([]);
    await page.screenshot({
      path: `../docs/evidence/phase-14/${nav.split(" ")[0].toLowerCase()}-desktop.png`,
      fullPage: true,
    });
  }
  await page
    .getByRole("combobox", { name: "Scenario", exact: true })
    .selectOption("validation");
  const guide = page.getByRole("region", { name: "Guided walkthrough" });
  await guide.locator(".guide-step button").click();
  await guide.locator(".guide-step button").click();
  await expect(guide.getByText(/Expected validation failure/)).toBeVisible();
  const axe = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(axe.violations).toEqual([]);
  results.push({ screen: "validation failure", violations: axe.violations });
  writeFileSync(
    "../docs/evidence/phase-14/interactive-accessibility.json",
    JSON.stringify(results, null, 2),
  );
});
