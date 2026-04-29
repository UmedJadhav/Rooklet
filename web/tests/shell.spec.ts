import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";

const routes = [
  "Overview",
  "Functions",
  "Activity",
  "Usage & billing",
  "Regions",
  "Models & policy",
  "Settings",
  "Help & evidence",
];

function contrastRatio(foreground: string, background: string) {
  const luminance = (color: string) => {
    const channels = color
      .match(/[\d.]+/g)!
      .slice(0, 3)
      .map(Number);
    const [red, green, blue] = channels.map((channel) => {
      const value = channel / 255;
      return value <= 0.04045
        ? value / 12.92
        : ((value + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
  };
  const values = [luminance(foreground), luminance(background)].sort(
    (a, b) => b - a,
  );
  return (values[0] + 0.05) / (values[1] + 0.05);
}

test("application shell stays legible, navigable and accessible across themes and widths", async ({
  page,
}) => {
  test.setTimeout(180000);
  await page.goto("/#help");

  for (const theme of ["light", "dark"]) {
    await page.getByLabel("Color theme").selectOption(theme);

    for (const [width, height] of [
      [390, 844],
      [834, 1112],
      [1440, 1000],
    ]) {
      await page.setViewportSize({ width, height });

      for (const name of routes) {
        const link = page.getByRole("link", { name, exact: true });
        await link.click();
        await expect(link).toHaveAttribute("aria-current", "page");
        await expect(
          page.getByRole("heading", { name, exact: true, level: 1 }),
        ).toBeFocused();

        const shell = await page.evaluate(() => {
          const main = document.querySelector("main")!;
          const modeLabel = document.querySelector(".modebar strong")!;
          const pocBadge = document.querySelector(".sidebar .version")!;
          const selected = document.querySelector(
            '.sidebar nav a[aria-current="page"]',
          )!;
          return {
            overflow: document.documentElement.scrollWidth > innerWidth,
            modeLabelColor: getComputedStyle(modeLabel).color,
            modeLabelSurface: getComputedStyle(modeLabel.closest(".modebar")!)
              .backgroundColor,
            pocBadgeColor: getComputedStyle(pocBadge).color,
            pocBadgeSurface: getComputedStyle(pocBadge).backgroundColor,
            sidebarSurface: getComputedStyle(pocBadge.closest(".sidebar")!)
              .backgroundColor,
            activeWeight: getComputedStyle(selected).fontWeight,
            activeIndicator: getComputedStyle(selected).boxShadow,
            headingSize: getComputedStyle(main.querySelector("h1")!).fontSize,
          };
        });
        expect(shell.overflow, `${theme} ${width}px ${name}`).toBe(false);
        expect(
          contrastRatio(shell.modeLabelColor, shell.modeLabelSurface),
          `${theme} mode label contrast`,
        ).toBeGreaterThanOrEqual(4.5);
        expect(
          contrastRatio(shell.pocBadgeColor, shell.sidebarSurface),
          `${theme} POC badge contrast`,
        ).toBeGreaterThanOrEqual(4.5);
        expect(
          shell.activeWeight === "650" || shell.activeIndicator !== "none",
          `${theme} ${width}px ${name} active navigation`,
        ).toBe(true);

        const axe = await new AxeBuilder({ page })
          .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
          .analyze();
        expect(axe.violations, `${theme} ${width}px ${name}`).toEqual([]);
      }
    }
  }
});
