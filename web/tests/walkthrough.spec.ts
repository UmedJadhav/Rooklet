import { test, expect, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { mkdirSync, writeFileSync } from "node:fs";
const evidence = "../docs/evidence/phase-14";
const scenarios = [
  "success",
  "validation",
  "quota",
  "unknown",
  "rollback",
  "payment",
];
async function finish(page: Page) {
  const guide = page.getByRole("region", { name: "Guided walkthrough" });
  let actions = 0;
  while (
    !(await guide.getByText("Scenario complete", { exact: true }).isVisible())
  ) {
    await guide.locator(".guide-step button").click();
    actions++;
    expect(actions).toBeLessThanOrEqual(8);
    await expect(guide.getByRole("status").first()).not.toHaveText("Working…");
  }
  return actions;
}
for (const scenario of scenarios)
  test(`walkthrough ${scenario}: deterministic reset and zero network`, async ({
    page,
  }) => {
    const requests: string[] = [];
    page.on("request", (r) => {
      if (r.url().includes("/v1/") || r.method() !== "GET")
        requests.push(r.method() + " " + new URL(r.url()).pathname);
    });
    await page.goto("/");
    await page
      .getByRole("combobox", { name: "Scenario", exact: true })
      .selectOption(scenario);
    const actions = await finish(page);
    if (scenario === "unknown")
      await expect(
        page.getByText(/Outcome unknown. Do not replay/),
      ).toBeVisible();
    if (scenario === "quota")
      await expect(page.getByText(/Expected quota rejection/)).toBeVisible();
    if (scenario === "validation")
      await expect(page.getByText(/Expected validation failure/)).toBeVisible();
    if (["success", "rollback"].includes(scenario)) {
      await page.getByRole("link", { name: "Activity", exact: true }).click();
      await expect(
        page.getByText("succeeded", { exact: true }).first(),
      ).toBeVisible();
    }
    await page.getByRole("button", { name: "Reset demo", exact: true }).click();
    await expect(
      page
        .getByRole("region", { name: "Guided walkthrough" })
        .locator(".guide-step strong"),
    ).toHaveText(scenario === "payment" ? "Mock checkout" : "Create function");
    expect(await finish(page)).toBe(actions);
    await page
      .getByRole("button", { name: "Connect to backend", exact: true })
      .click();
    await expect(
      page.getByLabel("Provider credential or scoped management token"),
    ).toHaveValue("");
    await page
      .getByRole("button", { name: "Open walkthrough", exact: true })
      .click();
    expect(requests).toEqual([]);
  });
test("scope switch clears forms/results; keyboard and mobile/desktop axe and screenshots", async ({
  page,
}) => {
  mkdirSync(evidence, { recursive: true });
  await page.goto("/");
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await page
    .getByRole("combobox", { name: "Project", exact: true })
    .selectOption("sandbox");
  await page.getByRole("link", { name: "Functions", exact: true }).click();
  await expect(page.getByText("No functions in this page")).toBeVisible();
  await page
    .getByLabel("Artifact ID", { exact: true })
    .first()
    .fill("scoped-private-id");
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await page
    .getByRole("combobox", { name: "Project", exact: true })
    .selectOption("default");
  await page.getByRole("link", { name: "Functions", exact: true }).click();
  await expect(
    page.getByLabel("Artifact ID", { exact: true }).first(),
  ).toHaveValue("code-v1");
  await page.getByRole("link", { name: "Overview", exact: true }).click();
  const results = [];
  for (const [name, width, height] of [
    ["desktop", 1440, 1000],
    ["mobile", 390, 844],
  ] as const) {
    await page.setViewportSize({ width, height });
    await page.screenshot({ path: `${evidence}/${name}.png`, fullPage: true });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    const axe = await new AxeBuilder({ page })
      .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
      .analyze();
    results.push({ viewport: name, violations: axe.violations });
    expect(axe.violations).toEqual([]);
  }
  writeFileSync(
    `${evidence}/accessibility.json`,
    JSON.stringify(results, null, 2),
  );
  await page.goto("/");
  await expect(
    page.getByRole("heading", { name: "Overview", exact: true }),
  ).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(
    page.getByRole("button", { name: "Refresh data" }),
  ).toBeFocused();
  await page.getByRole("link", { name: "Functions", exact: true }).focus();
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("heading", { name: "Functions", exact: true, level: 1 }),
  ).toBeFocused();
  await page.getByLabel("Artifact ID", { exact: true }).first().focus();
  await page.keyboard.press("ControlOrMeta+A");
  await page.keyboard.type("keyboard-artifact");
  await expect(
    page.getByLabel("Artifact ID", { exact: true }).first(),
  ).toHaveValue("keyboard-artifact");
});
