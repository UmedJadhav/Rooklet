import { expect, test, type Page } from "@playwright/test";

async function position(page: Page, selector: string) {
  return page.evaluate((target) => {
    const element = document.querySelector(target);
    if (!element) throw new Error("Missing element: " + target);
    return { top: element.getBoundingClientRect().top, scroll: scrollY };
  }, selector);
}

test("incident inspection opens the selected chart sample instead of losing the user", async ({
  page,
}) => {
  await page.setViewportSize({ width: 740, height: 987 });
  await page.goto("/#walkthrough-guide");
  const inspect = page
    .getByRole("button", { name: "Inspect in chart", exact: true })
    .first();
  await inspect.scrollIntoViewIfNeeded();
  await inspect.click();
  await expect(
    page.getByRole("button", { name: "Inspecting in chart", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await expect(page.locator(".chart-selection")).toContainText(
    /Incident .* records/,
  );
  await expect
    .poll(async () => page.evaluate(() => document.activeElement?.className))
    .toBe("fleet-chart");
  const chart = await position(page, ".fleet-chart");
  expect(chart.top).toBeGreaterThanOrEqual(-2);
  expect(chart.top).toBeLessThan(80);
  await page
    .getByRole("button", { name: "Inspecting in chart", exact: true })
    .click();
  await expect
    .poll(async () => (await position(page, ".fleet-chart")).top)
    .toBeGreaterThanOrEqual(-2);
  expect((await position(page, ".fleet-chart")).top).toBeLessThan(80);
});

test("Help incident inspection opens Overview where a chart exists", async ({
  page,
}) => {
  await page.goto("/#help");
  await page
    .getByRole("button", { name: "Inspect in chart", exact: true })
    .first()
    .click();
  await expect(page).toHaveURL(/#overview$/);
  await expect(page.locator(".chart-selection")).toContainText(
    /Incident .* records/,
  );
  await expect
    .poll(async () => page.evaluate(() => document.activeElement?.className))
    .toBe("fleet-chart");
});

test("chart pointer inspection updates exact evidence without changing the route or scroll", async ({
  page,
}) => {
  await page.setViewportSize({ width: 740, height: 987 });
  await page.goto("/#activity");
  await page.locator(".fleet-exploration > summary").click();
  const chart = page.locator(".fleet-chart svg");
  await chart.scrollIntoViewIfNeeded();
  const before = await position(page, ".fleet-chart");
  const box = await chart.boundingBox();
  expect(box).not.toBeNull();
  await page.mouse.move(box!.x + box!.width * 0.3, box!.y + box!.height * 0.5);
  await expect(page.locator(".chart-hover-reading")).toContainText(
    "click to select",
  );
  const hover = await page.locator(".chart-hover-reading").innerText();
  await page.mouse.click(box!.x + box!.width * 0.3, box!.y + box!.height * 0.5);
  await expect(page.locator(".chart-selection")).toContainText(
    hover.split(" · ")[0],
  );
  expect(await page.evaluate(() => location.hash)).toBe("#activity");
  const after = await position(page, ".fleet-chart");
  expect(Math.abs(after.top - before.top)).toBeLessThan(3);
  expect(Math.abs(after.scroll - before.scroll)).toBeLessThan(3);
});

test("operator timeline has scannable time and event columns", async ({
  page,
}) => {
  await page.goto("/#activity");
  await page.locator(".fleet-exploration > summary").click();
  const timeline = page.locator(".operator-timeline");
  await timeline.locator("summary").click();
  await expect(timeline.locator("li")).toHaveCount(3);
  await expect(timeline.locator("li").first().locator("time")).toContainText(
    "IST",
  );
  await expect(timeline.locator("li").first().locator("span")).not.toBeEmpty();
});

test("guide copy names all six actions", async ({ page }) => {
  await page.goto("/#walkthrough-guide");
  await expect(page.locator(".guide")).toContainText(
    "Build → validate → bind release → preview → publish → invoke",
  );
});

test("routine controls across routes do not teleport the active control", async ({
  page,
}) => {
  await page.setViewportSize({ width: 740, height: 987 });
  const checks = [
    { route: "overview", name: "Step +5 min" },
    { route: "regions", name: "Drain datacenter" },
    { route: "functions", name: "Prewarm workload" },
    { route: "usage", name: "Apply fleet ceiling" },
    { route: "models", name: "Score synthetic sample" },
    { route: "help", name: "Stop simulated admission" },
  ];
  for (const { route, name } of checks) {
    await page.goto("/#" + route);
    if (route === "functions")
      await page.locator(".fleet-exploration > summary").click();
    const control = page.getByRole("button", { name, exact: true });
    await control.scrollIntoViewIfNeeded();
    const before = await control.boundingBox();
    expect(before, name).not.toBeNull();
    await control.click();
    const after = await page.evaluate(() => {
      const element = document.activeElement;
      return element?.getBoundingClientRect().toJSON() ?? null;
    });
    expect(after, name).not.toBeNull();
    expect(Math.abs(after!.y - before!.y), route + " / " + name).toBeLessThan(
      80,
    );
    expect(await page.evaluate(() => location.hash)).toBe("#" + route);
  }
});
