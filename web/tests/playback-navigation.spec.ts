import { test, expect } from "@playwright/test";
import { writeFileSync } from "node:fs";

test("sidebar pointer navigation and expanded details survive live replay ticks", async ({
  page,
}) => {
  test.setTimeout(120000);
  const errors: string[] = [];
  const network: string[] = [];
  const records = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("request", (request) => {
    if (request.url().includes("/v1/") || request.method() !== "GET")
      network.push(request.url());
  });
  for (const width of [1440, 1091, 390]) {
    const height = width === 390 ? 844 : 1000;
    await page.setViewportSize({ width, height });
    await page.goto("/#activity");
    await page
      .getByText("Fleet telemetry and simulation controls", { exact: true })
      .click();
    await page.getByLabel("Datacenter filter").selectOption("bom");
    await page
      .getByText("Fleet telemetry and simulation controls", { exact: true })
      .click();
    await page.getByLabel("Replay speed").selectOption("12");
    const clock = page.locator(".fleet-clock span");
    const initial = await clock.innerText();
    await page
      .getByRole("button", { name: "Play simulation", exact: true })
      .click();
    for (const [id, name] of [
      ["overview", "Overview"],
      ["functions", "Functions"],
      ["activity", "Activity"],
      ["usage", "Usage & billing"],
      ["models", "Models & policy"],
      ["settings", "Settings"],
      ["help", "Help & evidence"],
      ["regions", "Regions"],
    ]) {
      const before = await clock.innerText();
      const link = page.getByRole("link", { name, exact: true });
      await link.scrollIntoViewIfNeeded();
      const box = (await link.boundingBox())!;
      const point = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
      expect(
        await page.evaluate(
          ({ x, y }) =>
            document.elementFromPoint(x, y)?.closest("a")?.getAttribute("href"),
          point,
        ),
      ).toBe(`#${id}`);
      await page.mouse.click(point.x, point.y);
      await expect(page).toHaveURL(new RegExp(`#${id}$`));
      await expect(
        page.getByRole("heading", { name, exact: true, level: 1 }),
      ).toBeVisible();
      await expect(link).toHaveAttribute("aria-current", "page");
      if (["functions", "activity"].includes(id)) {
        const workflow = page.locator(".route-view h2").first();
        await expect(workflow).toHaveText(
          id === "functions" ? "Functions" : "Execution activity",
        );
        const box = (await workflow.boundingBox())!;
        expect(box.y).toBeGreaterThanOrEqual(0);
        expect(box.y + box.height).toBeLessThan(height);
        await page.screenshot({
          path: `../docs/evidence/phase-14/workflow-${id}-${width}.png`,
        });
      }
      await expect(
        page.getByRole("button", { name: "Pause simulation", exact: true }),
      ).toBeVisible();
      await expect.poll(() => clock.innerText()).not.toBe(before);
      await expect(
        page.getByRole("heading", { name, exact: true, level: 1 }),
      ).toBeVisible();
      await expect(page.getByLabel("Replay speed")).toHaveValue("12");
      if (!["settings", "help"].includes(id))
        await expect(page.getByLabel("Datacenter filter")).toHaveValue("bom");
      records.push({ width, route: id, clock: await clock.innerText() });
    }
    const table = page.getByRole("region", {
      name: "Synthetic actors",
      exact: true,
    });
    await page
      .getByText("Actor and worker simulation", { exact: true })
      .click();
    await expect(table).toBeVisible();
    for (let tick = 0; tick < 2; tick++) {
      const before = await clock.innerText();
      await expect.poll(() => clock.innerText()).not.toBe(before);
      await expect(table.locator("..")).toHaveAttribute("open", "");
      await expect(table).toBeVisible();
    }
    expect(await clock.innerText()).not.toBe(initial);
    await page
      .getByRole("button", { name: "Pause simulation", exact: true })
      .click();
    const paused = await clock.innerText();
    await page.waitForTimeout(1600);
    expect(await clock.innerText()).toBe(paused);
  }
  expect(errors).toEqual([]);
  expect(network).toEqual([]);
  writeFileSync(
    "../docs/evidence/phase-14/playback-navigation.json",
    JSON.stringify({ records, errors, network }, null, 2),
  );
});

test("guided progress survives compact and dashboard routes during playback", async ({
  page,
}) => {
  await page.goto("/#overview");
  const guide = page.getByRole("region", { name: "Guided walkthrough" });
  await guide.locator(".guide-step button").click();
  await expect(guide.locator(".guide-step strong")).toHaveText(
    "Validate sample",
  );
  const result = await guide.innerText();
  await page
    .getByRole("button", { name: "Play simulation", exact: true })
    .click();
  for (const name of [
    "Functions",
    "Activity",
    "Overview",
    "Regions",
    "Functions",
  ]) {
    await page.getByRole("link", { name, exact: true }).click();
    await expect(
      page.getByRole("heading", { name, exact: true, level: 1 }),
    ).toBeVisible();
    await expect(guide.locator(".guide-step strong")).toHaveText(
      "Validate sample",
    );
    expect(await guide.innerText()).toBe(result);
    const clock = page.locator(".fleet-clock span");
    const before = await clock.innerText();
    await expect.poll(() => clock.innerText()).not.toBe(before);
    await expect(guide.locator(".guide-step strong")).toHaveText(
      "Validate sample",
    );
  }
  await page
    .getByRole("link", { name: "Guided walkthrough", exact: true })
    .click();
  await expect(guide).toBeInViewport();
  await guide.locator(".guide-step button").click();
  await expect(guide.locator(".guide-step strong")).toHaveText("Bind release");
  await page
    .getByRole("button", { name: "Pause simulation", exact: true })
    .click();
});
