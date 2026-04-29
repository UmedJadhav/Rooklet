import { test, expect } from "@playwright/test";

test("routine route navigation is immediate and preserves heading focus", async ({
  page,
}) => {
  await page.goto("/");
  await page.getByRole("link", { name: "Functions", exact: true }).click();
  const heading = page.getByRole("heading", { name: "Functions", level: 1 });
  await expect(heading).toBeFocused();
  expect(
    await page
      .locator(".route-view")
      .evaluate((element) => getComputedStyle(element).animationName),
  ).toBe("none");
});

test("press feedback is subtle and reduced motion keeps color and disclosure feedback", async ({
  page,
}) => {
  await page.goto("/");
  const pressButton = page.locator(".page-title button");
  await pressButton.hover();
  await page.mouse.down();
  const pressedTransform = await pressButton.evaluate(
    (element) => getComputedStyle(element).transform,
  );
  expect(pressedTransform).not.toBe("none");
  await page.mouse.up();

  await page.emulateMedia({ reducedMotion: "reduce" });
  await pressButton.hover();
  await page.mouse.down();
  const reducedPress = await pressButton.evaluate((element) => {
    const style = getComputedStyle(element);
    return { transform: style.transform, properties: style.transitionProperty };
  });
  expect(reducedPress.transform).toBe("none");
  expect(reducedPress.properties).toContain("color");
  expect(reducedPress.properties).not.toContain("transform");
  await page.mouse.up();
  const functions = page.getByRole("link", { name: "Functions", exact: true });
  await functions.click();
  const operation = page
    .locator(".operation > summary")
    .filter({ hasText: /^Create release/ });
  expect(
    await operation.evaluate(
      (element) => getComputedStyle(element).transitionProperty,
    ),
  ).toContain("color");
  await operation.focus();
  expect(
    await pressButton.evaluate(
      (element) => getComputedStyle(element).transform,
    ),
  ).toBe("none");
});
