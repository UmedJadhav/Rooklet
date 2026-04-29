import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { writeFileSync } from "node:fs";
test("system appearance responds to OS; manual choice persists through routes, modes and reset without sensitive storage", async ({
  page,
}) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await expect(page.getByRole("combobox", { name: "Color theme" })).toHaveValue(
    "system",
  );
  await page
    .getByRole("combobox", { name: "Color theme" })
    .selectOption("light");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await page
    .getByRole("link", { name: "Models & policy", exact: true })
    .click();
  await page.getByRole("button", { name: "Reset demo", exact: true }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await page
    .getByRole("button", { name: "Connect to backend", exact: true })
    .click();
  await page
    .getByLabel("Provider credential or scoped management token")
    .fill("never-persist-this");
  await page
    .getByRole("button", { name: "Open walkthrough", exact: true })
    .click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  expect(await page.evaluate(() => ({ ...localStorage }))).toEqual({
    "rooklet-appearance": "light",
  });
  expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
  await page
    .getByRole("combobox", { name: "Color theme" })
    .selectOption("system");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page.emulateMedia({ colorScheme: "light" });
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await page
    .getByRole("combobox", { name: "Color theme" })
    .selectOption("dark");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
});
test("dark and light surfaces/forms retain accessible contrast and mobile layout", async ({
  page,
}) => {
  await page.goto("/");
  const results = [];
  for (const theme of ["light", "dark"]) {
    await page
      .getByRole("combobox", { name: "Color theme" })
      .selectOption(theme);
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
        "Settings",
      ]) {
        await page.getByRole("link", { name: screen, exact: true }).click();
        if (screen === "Functions")
          await page
            .locator(".operation > summary")
            .filter({ hasText: /^Create release/ })
            .click();
        if (screen === "Settings")
          await page
            .locator(".operation > summary")
            .filter({ hasText: /^Create secret version/ })
            .click();
        expect(
          await page.evaluate(
            () => document.documentElement.scrollWidth <= innerWidth,
          ),
        ).toBe(true);
        const axe = await new AxeBuilder({ page })
          .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
          .analyze();
        results.push({ theme, size, screen, violations: axe.violations });
        expect(axe.violations).toEqual([]);
        if (
          theme === "dark" &&
          ["Overview", "Models & policy", "Functions"].includes(screen)
        )
          await page.screenshot({
            path: `../docs/evidence/phase-14/dark-${screen.split(" ")[0].toLowerCase()}-${size}.png`,
            fullPage: true,
          });
      }
    }
  }
  writeFileSync(
    "../docs/evidence/phase-14/theme-accessibility.json",
    JSON.stringify(results, null, 2),
  );
});
test("dark button hover retains accessible contrast", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Color theme").selectOption("dark");
  const button = page.getByRole("button", {
    name: "Connect to backend",
    exact: true,
  });
  const box = await button.boundingBox();
  expect(box).not.toBeNull();
  await page.mouse.move(box!.x + box!.width / 2, box!.y + box!.height / 2, {
    steps: 8,
  });
  await expect(button).toHaveCSS("background-color", "rgb(41, 73, 113)");
  const colors = await button.evaluate((element) => ({
    foreground: getComputedStyle(element).color,
    background: getComputedStyle(element).backgroundColor,
  }));
  const luminance = (color: string) => {
    const [r, g, b] = color
      .match(/\d+/g)!
      .map(Number)
      .map((value) => {
        const channel = value / 255;
        return channel <= 0.04045
          ? channel / 12.92
          : ((channel + 0.055) / 1.055) ** 2.4;
      });
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  const foreground = luminance(colors.foreground);
  const background = luminance(colors.background);
  expect(
    (Math.max(foreground, background) + 0.05) /
      (Math.min(foreground, background) + 0.05),
  ).toBeGreaterThanOrEqual(4.5);
  const axe = await new AxeBuilder({ page })
    .include(".modebar button:nth-child(2)")
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(
    axe.violations,
    `${colors.foreground} on ${colors.background}`,
  ).toEqual([]);
});
