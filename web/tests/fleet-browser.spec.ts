import { test, expect, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { writeFileSync } from "node:fs";
import { operations } from "../src/catalog";
const evidence = "../docs/evidence/phase-14";
const nav: Record<string, string> = {
  overview: "Overview",
  functions: "Functions",
  activity: "Activity",
  usage: "Usage & billing",
  regions: "Regions",
  models: "Models & policy",
  settings: "Settings",
  help: "Help & evidence",
};
async function route(page: Page, name: string) {
  await page.getByRole("link", { name: nav[name], exact: true }).click();
  await expect(
    page.getByRole("heading", { name: nav[name], exact: true, level: 1 }),
  ).toBeVisible();
  if (["functions", "activity"].includes(name)) {
    const exploration = page.locator(".fleet-exploration");
    if (!(await exploration.evaluate((el) => (el as HTMLDetailsElement).open)))
      await exploration.locator(":scope > summary").click();
  }
}
test("fleet clock, filters, keyboard chart, incident recovery and route-specific controls remain isolated", async ({
  page,
}) => {
  const network: string[] = [];
  page.on("request", (r) => {
    if (r.url().includes("/v1/") || r.method() !== "GET") network.push(r.url());
  });
  await page.goto("/");
  const clock = page.locator(".fleet-clock");
  const initial = await clock.innerText();
  await page.waitForTimeout(1700);
  expect(await clock.innerText()).toBe(initial);
  await page.getByRole("button", { name: "Step +5 min", exact: true }).click();
  expect(await clock.innerText()).not.toBe(initial);
  await page
    .getByRole("button", { name: "Play simulation", exact: true })
    .click();
  await expect(clock).toContainText("Pause simulation");
  await page.waitForTimeout(1650);
  await page
    .getByRole("button", { name: "Pause simulation", exact: true })
    .click();
  const paused = await clock.innerText();
  await page.waitForTimeout(1700);
  expect(await clock.innerText()).toBe(paused);
  await page.getByLabel("Datacenter filter").selectOption("bom");
  await page.getByLabel("Workload filter").selectOption("checkout-guard");
  await page.getByLabel("History range").selectOption("12");
  await page.getByLabel("Chart metric").selectOption("p99");
  await page
    .getByRole("slider", { name: "Inspect sample", exact: true })
    .focus();
  await page.keyboard.press("Home");
  await expect(
    page.getByRole("slider", { name: "Inspect sample", exact: true }),
  ).toHaveValue("0");
  await page.getByText("Chart data table", { exact: true }).click();
  await expect(
    page.getByRole("region", { name: "Chart sample values" }).getByRole("row"),
  ).toHaveCount(13);
  await page.getByLabel("Inject scenario").selectOption("outage");
  await page
    .getByRole("button", { name: "Inject incident", exact: true })
    .click();
  await expect(page.locator(".incident-list")).toContainText("Regional outage");
  await page
    .locator(".incident-list article")
    .first()
    .getByRole("button", { name: "Inspect in chart", exact: true })
    .click();
  await expect(page.getByLabel("Datacenter filter")).toHaveValue("bom");
  await expect(page.getByLabel("Workload filter")).toHaveValue(
    "checkout-guard",
  );
  await expect(page.locator(".chart-selection")).toContainText(
    /Selected sample/,
  );
  await expect(page.locator(".chart-selection")).toContainText(
    /Incident .* records Regional outage/,
  );
  await expect(page.locator(".chart-selection")).toContainText(
    /timing alone does not establish cause/,
  );
  await expect(
    page.getByRole("button", { name: "Inspecting in chart", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await page
    .getByRole("slider", { name: "Inspect sample", exact: true })
    .focus();
  await page.keyboard.press("Home");
  await expect(page.locator(".chart-selection")).not.toContainText(
    /Incident .* records Regional outage/,
  );
  await page.getByLabel("Datacenter filter").selectOption("maa");
  await expect(page.locator(".chart-selection")).not.toContainText(
    /Incident .* records Regional outage/,
  );
  await page.getByLabel("Datacenter filter").selectOption("bom");
  await page.getByRole("button", { name: /Recover incident/ }).click();
  await expect(page.locator(".incident-list")).toContainText("recovered");
  await route(page, "regions");
  await expect(page.getByLabel("Datacenter filter")).toHaveValue("bom");
  await page
    .getByRole("button", { name: "Drain datacenter", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Restore datacenter", exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Restore datacenter", exact: true })
    .click();
  await page.getByRole("button", { name: "Drain node", exact: true }).click();
  await page.getByRole("button", { name: "Restore node", exact: true }).click();
  await route(page, "functions");
  await page
    .getByRole("button", { name: "Prewarm workload", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Remove prewarm", exact: true }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Apply canary split", exact: true })
    .click();
  await expect(page.getByText(/25% candidate traffic/)).toBeVisible();
  await page
    .getByRole("button", { name: "Rollback simulated canary", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Apply residency policy", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Prepare failover replica", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Set workload demand", exact: true })
    .click();
  await route(page, "models");
  await page
    .getByRole("button", { name: "Score synthetic sample", exact: true })
    .click();
  await expect(page.getByText(/Probability .*threshold/)).toBeVisible();
  await page
    .getByRole("button", { name: "Run simulated holdout", exact: true })
    .click();
  await expect(page.getByText(/fixed synthetic holdout/)).toBeVisible();
  await route(page, "usage");
  await page.getByLabel("Fleet invocation ceiling").fill("0");
  await page
    .getByRole("button", { name: "Apply fleet ceiling", exact: true })
    .click();
  await expect(
    page.getByText("Current ceiling: 0.", { exact: false }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Apply fleet credit", exact: true })
    .click();
  await route(page, "settings");
  await expect(
    page.getByRole("heading", { name: "Simulation resource inventory" }),
  ).toBeVisible();
  await route(page, "help");
  await page
    .getByRole("button", { name: "Stop simulated admission", exact: true })
    .click();
  await expect(
    page.getByRole("button", {
      name: "Resume simulated admission",
      exact: true,
    }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Resume simulated admission", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Play simulation", exact: true })
    .click();
  await page.getByRole("button", { name: "Reset demo", exact: true }).click();
  await expect(
    page.getByRole("button", { name: "Play simulation", exact: true }),
  ).toBeVisible();
  await page.waitForTimeout(1700);
  await expect(page.locator(".fleet-clock")).toContainText("23:55 IST");
  await page
    .getByRole("button", { name: "Connect to backend", exact: true })
    .click();
  await expect(page.getByTestId("fleet")).toHaveCount(0);
  expect(network).toEqual([]);
});
test("all catalog forms execute meaningful operations and expose bounded readbacks", async ({
  page,
}) => {
  test.setTimeout(120000);
  await page.goto("/");
  const done: string[] = [];
  let token = "";
  async function submit(
    group: string,
    id: string,
    values: Record<string, string> = {},
  ) {
    await route(page, group);
    const op = operations[group].find((o) => o.id === id)!;
    const box = page.locator("details.operation").filter({
      has: page
        .locator("summary")
        .filter({ hasText: new RegExp("^" + op.title) }),
    });
    await box.locator("summary").click();
    for (const [key, value] of Object.entries(values)) {
      const f = op.fields.find((f) => f.name === key)!;
      const input = box.getByLabel(
        f.label + (f.optional ? " (optional)" : ""),
        { exact: true },
      );
      if (f.choices)
        await box
          .getByRole("combobox", { name: new RegExp("^" + f.label) })
          .selectOption(value);
      else if (f.type === "checkbox") await input.setChecked(value === "true");
      else await input.fill(value);
    }
    if (op.dangerous)
      await box.getByLabel("Type DELETE to confirm").fill("DELETE");
    await box.getByRole("button", { name: op.title, exact: true }).click();
    if (["suspend", "delete-tenant"].includes(id)) {
      await expect(
        page.getByRole("heading", { name: "Simulated organization disabled" }),
      ).toBeVisible();
      done.push(id);
      return box;
    }
    await expect(box.getByRole("status").first()).toContainText("Completed");
    await expect(box.getByRole("alert")).toHaveCount(0);
    if (id === "token" || id === "rotate")
      token = await box.getByLabel("Issued token (memory only)").inputValue();
    done.push(id);
    console.log("catalog:", id);
    return box;
  }
  await submit("functions", "endpoint", { ID: "form-demo" });
  await expect(
    page
      .getByLabel("Workload filter")
      .getByRole("option", { name: "form-demo", exact: true }),
  ).toHaveCount(1);
  await submit("functions", "config", { ID: "form-config" });
  await submit("functions", "release", {
    ID: "form-release",
    Endpoint: "form-demo",
    Artifact: "sensor-code",
    Config: "form-config",
  });
  await submit("functions", "inspect-release", { ":release": "form-release" });
  await submit("functions", "inspect-artifact");
  await submit("regions", "regions");
  await submit("regions", "residency");
  await submit("regions", "prepare");
  await submit("regions", "traffic");
  await submit("usage", "budget", { Cap: "1000000000" });
  await submit("usage", "checkout");
  await submit("usage", "payment", {
    ID: "form-credit",
    Kind: "credit",
    Amount: "73",
  });
  await expect(page.getByText(/73 credits/)).toHaveCount(2); // Both fleet and invoice readbacks reconcile.
  await submit("settings", "project");
  await expect(
    page
      .getByRole("combobox", { name: "Project", exact: true })
      .getByRole("option", { name: "experiments", exact: true }),
  ).toHaveCount(1);
  await submit("settings", "member");
  await submit("settings", "secret", { Value: "synthetic-value-cleared" });
  await expect(page.getByLabel("Secret value", { exact: true })).toHaveValue(
    "",
  );
  await submit("settings", "audit");
  await submit("settings", "token");
  const old = token;
  await submit("settings", "rotate", { Token: old });
  expect(token).not.toBe(old);
  await submit("settings", "revoke", { Token: token });
  await submit("settings", "export", { Section: "Endpoints", After: "3" });
  await submit("functions", "delete-release", { ":release": "form-release" });
  await submit("settings", "delete-project");
  await expect(page.getByLabel("Demo resource inventory")).not.toBeVisible();
  for (const id of ["suspend", "delete-tenant"]) {
    await page.getByRole("button", { name: "Reset demo", exact: true }).click();
    await submit("settings", id);
    await expect(
      page.getByRole("heading", { name: "Simulated organization disabled" }),
    ).toBeVisible();
  }
  expect(done.sort()).toEqual(
    Object.values(operations)
      .flat()
      .map((o) => o.id)
      .sort(),
  );
  writeFileSync(
    `${evidence}/fleet-catalog-coverage.json`,
    JSON.stringify(
      {
        actions: done,
        assertion:
          "every catalog form submitted and completed; representative state/readbacks checked",
      },
      null,
      2,
    ),
  );
});
test("fleet routes are readable in both themes and viewports; missing telemetry is a gap", async ({
  page,
}) => {
  test.setTimeout(120000);
  await page.goto("/");
  const results = [];
  for (const theme of ["light", "dark"])
    for (const [size, width, height] of [
      ["desktop", 1440, 1000],
      ["mobile", 390, 844],
    ] as const) {
      await page.setViewportSize({ width, height });
      await page.getByLabel("Color theme").selectOption(theme);
      for (const name of Object.keys(nav)) {
        await route(page, name);
        expect(
          await page.evaluate(
            () => document.documentElement.scrollWidth <= innerWidth,
          ),
        ).toBe(true);
        const axe = await new AxeBuilder({ page })
          .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
          .analyze();
        expect(axe.violations).toEqual([]);
        results.push({ theme, size, route: name, violations: axe.violations });
        if (["overview", "regions", "models"].includes(name))
          await page.screenshot({
            path: `${evidence}/fleet-${name}-${theme}-${size}.png`,
            fullPage: true,
          });
      }
    }
  await route(page, "overview");
  await page.getByLabel("Datacenter filter").selectOption("bom");
  await page.getByLabel("Inject scenario").selectOption("missing");
  await page
    .getByRole("button", { name: "Inject incident", exact: true })
    .click();
  await page
    .getByRole("slider", { name: "Inspect sample", exact: true })
    .focus();
  await page.keyboard.press("End");
  await expect(page.locator(".chart-selection")).toContainText(
    "No current telemetry",
  );
  await expect(page.locator(".chart-selection")).toContainText(
    "Current telemetry coverage: 0/5 series",
  );
  await expect(page.locator(".fleet-kpis")).toContainText("0/5");
  await expect(page.locator(".chart-heading")).toContainText(
    "No current telemetry",
  );
  await expect(
    page.getByText("Telemetry unavailable; no fresh hardware metrics"),
  ).toBeVisible();
  await page.emulateMedia({ reducedMotion: "reduce" });
  expect(
    await page
      .locator(".chart-line")
      .evaluate((el) => getComputedStyle(el).animationName),
  ).toBe("none");
  writeFileSync(
    `${evidence}/fleet-accessibility.json`,
    JSON.stringify(results, null, 2),
  );
});
