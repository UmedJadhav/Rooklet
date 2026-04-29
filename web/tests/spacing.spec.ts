import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { mkdirSync, writeFileSync } from "node:fs";
const names = [
  "Overview",
  "Functions",
  "Activity",
  "Usage & billing",
  "Regions",
  "Models & policy",
  "Settings",
  "Help & evidence",
];
test("shared spacing system fits eight routes across desktop tablet mobile and both themes", async ({
  page,
}) => {
  test.setTimeout(180000);
  mkdirSync("../docs/evidence/phase-14/spacing", { recursive: true });
  const records = [];
  await page.goto("/");
  for (const theme of ["light", "dark"])
    for (const [size, width, height, padding, gutter] of [
      ["desktop", 1440, 1000, 24, 32],
      ["tablet", 834, 1112, 20, 24],
      ["mobile", 390, 844, 16, 16],
    ] as const) {
      await page.setViewportSize({ width, height });
      await page.getByLabel("Color theme").selectOption(theme);
      for (const name of names) {
        await page.getByRole("link", { name, exact: true }).click();
        if (["Functions", "Activity"].includes(name)) {
          const exploration = page.locator(".fleet-exploration");
          if (
            !(await exploration.evaluate(
              (el) => (el as HTMLDetailsElement).open,
            ))
          )
            await exploration.locator(":scope > summary").click();
        }
        if (name === "Functions")
          await page
            .locator(".operation > summary")
            .filter({ hasText: /^Create release/ })
            .click();
        if (name === "Settings")
          await page
            .locator(".operation > summary")
            .filter({ hasText: /^Create secret version/ })
            .click();
        await page.evaluate(
          () =>
            new Promise<void>((resolve) =>
              requestAnimationFrame(() =>
                requestAnimationFrame(() => resolve()),
              ),
            ),
        );
        if (name === "Activity") {
          const table = page.locator(".route-view .table-wrap");
          await expect(table).toBeVisible();
          const box = await table.boundingBox();
          expect(box!.height).toBeLessThanOrEqual(481);
          await table.focus();
          await page.keyboard.press("PageDown");
          await expect
            .poll(() => table.evaluate((el) => el.scrollTop))
            .toBeGreaterThan(0);
          await table.evaluate((el) => (el.scrollTop = 0));
        }
        const geometry = await page.evaluate(() => {
          const root = document.querySelector("main")!,
            card = document.querySelector(".panel")!,
            chart = document.querySelector(".fleet-chart");
          const s = getComputedStyle(card),
            m = getComputedStyle(root);
          const controls = [
            ...root.querySelectorAll(
              "input:not([type=checkbox]):not([type=range]),select,button",
            ),
          ]
            .filter(
              (el) => el.getClientRects().length && !el.closest(".site-map"),
            )
            .map((el) => ({
              height: el.getBoundingClientRect().height,
              text:
                el.getAttribute("aria-label") || el.textContent?.slice(0, 40),
            }));
          return {
            overflow: document.documentElement.scrollWidth > innerWidth,
            padding: parseFloat(s.paddingLeft),
            gutter: parseFloat(m.paddingLeft),
            radius: s.borderRadius,
            surface: s.backgroundColor,
            chartSurface: chart
              ? getComputedStyle(chart).backgroundColor
              : s.backgroundColor,
            controls,
          };
        });
        console.log("layout", theme, size, name, geometry.overflow);
        if (geometry.overflow) {
          console.log(
            "overflow detail",
            await page.evaluate(() => ({
              width: innerWidth,
              scroll: document.documentElement.scrollWidth,
              x: scrollX,
              elements: [...document.querySelectorAll("*")]
                .filter(
                  (el) =>
                    el.getClientRects().length &&
                    el.getBoundingClientRect().right > innerWidth + 1 &&
                    !el.closest("nav,.table-wrap"),
                )
                .slice(0, 30)
                .map((el) => ({
                  tag: el.tagName,
                  cls: el.getAttribute("class"),
                  text: el.textContent?.slice(0, 45),
                  left: el.getBoundingClientRect().left,
                  right: el.getBoundingClientRect().right,
                  width: el.getBoundingClientRect().width,
                })),
            })),
          );
          await page.screenshot({
            path: "../docs/evidence/phase-14/spacing-overflow.png",
            fullPage: true,
          });
        }
        expect(geometry.overflow).toBe(false);
        expect(geometry.padding).toBe(padding);
        expect(geometry.gutter).toBe(gutter);
        expect(geometry.radius).toBe("12px");
        expect(geometry.chartSurface).toBe(geometry.surface);
        for (const control of geometry.controls)
          expect(
            control.height,
            JSON.stringify(control),
          ).toBeGreaterThanOrEqual(43.5);
        const axe = await new AxeBuilder({ page })
          .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
          .analyze();
        expect(axe.violations).toEqual([]);
        const route = name.split(" ")[0].toLowerCase();
        await page.screenshot({
          path: `../docs/evidence/phase-14/spacing/${route}-${theme}-${size}.png`,
          fullPage: true,
        });
        records.push({
          route: name,
          theme,
          size,
          geometry,
          violations: axe.violations,
        });
      }
    }
  writeFileSync(
    "../docs/evidence/phase-14/spacing/results.json",
    JSON.stringify(records, null, 2),
  );
});

test("replay disclaimer has balanced rendered gaps including reported Regions width", async ({
  page,
}) => {
  const records = [];
  await page.goto("/");
  for (const theme of ["light", "dark"])
    for (const width of [1440, 1091, 834, 390]) {
      await page.setViewportSize({ width, height: 1000 });
      await page.getByLabel("Color theme").selectOption(theme);
      await page.getByRole("link", { name: "Regions", exact: true }).click();
      const gaps = await page.evaluate(() => {
        const clock = document
          .querySelector(".fleet-clock")!
          .getBoundingClientRect();
        const note = document
          .querySelector(".fleet-disclaimer")!
          .getBoundingClientRect();
        const filters = document
          .querySelector(".fleet-filters")!
          .getBoundingClientRect();
        return {
          above: note.top - clock.bottom,
          below: filters.top - note.bottom,
        };
      });
      const expected = width > 1100 ? 24 : width > 760 ? 20 : 16;
      expect(gaps.above).toBe(expected);
      expect(gaps.below).toBe(expected);
      const response = await page.request.get("/console/index.css");
      expect(response.headers()["cache-control"]).toBe("no-store");
      await page.screenshot({
        path: `../docs/evidence/phase-14/spacing/regions-gap-${theme}-${width}.png`,
        fullPage: true,
      });
      records.push({ theme, width, gaps });
    }
  writeFileSync(
    "../docs/evidence/phase-14/spacing/adjacent-gaps.json",
    JSON.stringify(records, null, 2),
  );
});

test("expanded fleet tables and block helper notes retain readable separation", async ({
  page,
}) => {
  const records = [];
  await page.goto("/");
  for (const theme of ["light", "dark"])
    for (const width of [1440, 1091, 834, 390]) {
      await page.setViewportSize({ width, height: 1000 });
      await page.getByLabel("Color theme").selectOption(theme);
      for (const route of [
        "Regions",
        "Usage & billing",
        "Models & policy",
        "Help & evidence",
      ]) {
        await page.getByRole("link", { name: route, exact: true }).click();
        if (route === "Regions") {
          await page
            .getByText("Actor and worker simulation", { exact: true })
            .click();
          await page
            .getByText("Inspect current workload samples (30)", { exact: true })
            .click();
        }
        const helperSelector =
          ".fleet :is(.table-wrap, .fleet-kpis, .score-bins, button) + p";
        await expect(
          page.getByRole("heading", { name: route, exact: true, level: 1 }),
        ).toBeVisible();
        await expect(page.locator(helperSelector).first()).toBeVisible();
        if (route === "Regions") {
          for (const label of ["Synthetic actors", "Workload telemetry"]) {
            const table = page.getByRole("region", {
              name: label,
              exact: true,
            });
            await expect(table).toBeVisible();
            await expect(table.locator("..")).toHaveAttribute("open", "");
            await expect(table.locator("+ p")).toBeVisible();
          }
        }
        const notes = await page
          .locator(
            ".fleet :is(.table-wrap, .fleet-kpis, .score-bins, button) + p",
          )
          .evaluateAll((elements) =>
            elements
              .filter((el) => el.getClientRects().length)
              .map((el) => ({
                text: el.textContent,
                gap:
                  el.getBoundingClientRect().top -
                  el.previousElementSibling!.getBoundingClientRect().bottom,
              })),
          );
        expect(notes.length).toBeGreaterThan(0);
        for (const note of notes) expect(note.gap, note.text!).toBe(16);
        if (route === "Regions") {
          const actors = page
            .getByRole("region", { name: "Synthetic actors", exact: true })
            .locator("..");
          await actors.screenshot({
            path: `../docs/evidence/phase-14/spacing/expanded-actors-${theme}-${width}.png`,
          });
          expect(
            notes.some((n) => n.text?.includes("UI-only actor model")),
          ).toBe(true);
          expect(
            notes.some((n) => n.text?.includes("Admission counts are exact")),
          ).toBe(true);
          const axe = await new AxeBuilder({ page })
            .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
            .analyze();
          expect(axe.violations).toEqual([]);
        }
        records.push({ theme, width, route, notes });
      }
    }
  writeFileSync(
    "../docs/evidence/phase-14/spacing/helper-note-gaps.json",
    JSON.stringify(records, null, 2),
  );
});
