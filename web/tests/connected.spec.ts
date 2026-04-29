import { test, expect, type Page } from "@playwright/test";
import { readFileSync } from "node:fs";
test.use({
  baseURL: "http://127.0.0.1:4174",
  trace: "off",
  screenshot: "off",
  video: "off",
});
test.skip(
  process.env.ROOKLET_CONNECTED !== "1",
  "Requires the existing private Linux PoC and explicit CA-verifying proxy on 4174",
);
async function operation(
  page: Page,
  title: string,
  fields: Record<string, string> = {},
) {
  const box = page
    .locator(".operation")
    .filter({
      has: page.locator("summary").filter({ hasText: new RegExp("^" + title) }),
    })
    .first();
  if ((await box.getAttribute("open")) === null)
    await box.locator("summary").click();
  for (const [name, value] of Object.entries(fields)) {
    const input = box.getByLabel(name, { exact: true });
    if ((await input.evaluate((e) => e.tagName)) === "SELECT")
      await input.selectOption(value);
    else await input.fill(value);
  }
  const response = page.waitForResponse(
    (r) => r.url().includes("/v1/") && r.request().method() !== "GET",
  );
  await box.getByRole("button", { name: title, exact: true }).click();
  expect((await response).status()).toBe(200);
  if (title !== "Delete project")
    await expect(box.locator(".feedback")).toContainText("Completed");
  return box;
}
async function clickMutation(page: Page, label: string, path: string) {
  const response = page.waitForResponse(
    (r) => r.url().endsWith(path) && r.request().method() !== "GET",
  );
  await page.getByRole("button", { name: label, exact: true }).click();
  expect((await response).status()).toBe(200);
}
test("real Linux connected journey: onboard, project, upload, preview, publish, invoke, rollback, usage and delete", async ({
  page,
}) => {
  test.setTimeout(180000);
  const token = readFileSync("../.cache/local-poc/owner.token", "utf8").trim();
  const project = "ui-" + Date.now();
  let tenant = "";
  let created = false;
  try {
    await page.goto("/");
    await page
      .getByRole("button", { name: "Connect to backend", exact: true })
      .click();
    await page
      .getByLabel("Provider credential or scoped management token")
      .fill(token);
    const onboard = page.waitForResponse((r) =>
      r.url().endsWith("/v1/onboard"),
    );
    await page
      .getByRole("button", { name: "Onboard with provider credential" })
      .click();
    const scope = await (await onboard).json();
    tenant = scope.Tenant;
    await expect(
      page.getByRole("heading", { name: "Overview", level: 1 }),
    ).toBeVisible();
    await page.getByRole("link", { name: "Settings", exact: true }).click();
    await operation(page, "Create project", { "Project ID": project });
    created = true;
    await page
      .getByRole("button", { name: "Switch organization or project" })
      .click();
    await page
      .getByLabel("Provider credential or scoped management token")
      .fill(token);
    await page
      .getByLabel("Organization ID", { exact: true })
      .fill(scope.Tenant);
    await page.getByLabel("Project ID", { exact: true }).fill(project);
    await page
      .getByRole("button", { name: "Connect existing workspace" })
      .click();
    await page.getByRole("link", { name: "Functions", exact: true }).click();
    await operation(page, "Create function", { "Function ID": "hello" });
    await operation(page, "Create configuration");
    await page
      .getByLabel("Artifact file")
      .setInputFiles("../artifacts/function.wasm");
    await clickMutation(
      page,
      "Upload and validate",
      "/v1/artifacts/code-v1/finalize",
    );
    await expect(
      page.getByText("code-v1: ready", { exact: true }),
    ).toBeVisible();
    await operation(page, "Create release");
    await page
      .getByRole("combobox", { name: "Selected function" })
      .selectOption("hello");
    await clickMutation(
      page,
      "Preview release",
      "/v1/releases/release-v1/preview",
    );
    await expect(
      page.getByRole("heading", { name: "Guest response · HTTP 200" }),
    ).toBeVisible();
    await clickMutation(page, "Publish release", "/v1/endpoints/hello/active");
    await clickMutation(page, "Invoke function", "/v1/invoke/hello");
    await expect(
      page.getByRole("heading", { name: "Guest response · HTTP 200" }),
    ).toBeVisible();
    await operation(page, "Create release", { "Release ID": "release-v2" });
    await page
      .getByLabel("Release ID", { exact: true })
      .last()
      .fill("release-v2");
    await clickMutation(page, "Publish release", "/v1/endpoints/hello/active");
    await page.getByLabel("Confirm rollback to release-v1").check();
    await clickMutation(
      page,
      "Roll back release",
      "/v1/endpoints/hello/active",
    );
    await page.getByRole("link", { name: "Activity", exact: true }).click();
    await expect(
      page.getByText("succeeded", { exact: true }).first(),
    ).toBeVisible();
    await page
      .getByRole("link", { name: "Usage & billing", exact: true })
      .click();
    await expect(
      page.locator(".stat").filter({ hasText: "Metered" }).locator("strong"),
    ).toHaveText("1");
    await page.screenshot({
      path: "../docs/evidence/phase-14/connected-usage.png",
      fullPage: true,
    });
    await page.getByRole("link", { name: "Settings", exact: true }).click();
    await operation(page, "Create secret version", {
      "Secret version ID": "ui-secret",
      "Environment name": "SECRET_UI",
      "Secret value": "synthetic-only",
    });
    await expect(page.getByLabel("Secret value", { exact: true })).toHaveValue(
      "",
    );
    await page.getByRole("link", { name: "Functions", exact: true }).click();
    await operation(page, "Create function", { "Function ID": "sensor" });
    await page
      .getByLabel("Artifact ID", { exact: true })
      .first()
      .fill("model-code");
    await page
      .getByLabel("Artifact file")
      .setInputFiles("../artifacts/model.wasm");
    await clickMutation(
      page,
      "Upload and validate",
      "/v1/artifacts/model-code/finalize",
    );
    await expect(
      page.getByText("model-code: ready", { exact: true }),
    ).toBeVisible();
    await page
      .getByLabel("Artifact ID", { exact: true })
      .first()
      .fill("sensor-model");
    await page
      .getByRole("combobox", { name: "Artifact kind" })
      .selectOption("model");
    await page
      .getByLabel("Artifact file")
      .setInputFiles("../models/sensor-v1/bundle.json");
    await clickMutation(
      page,
      "Upload and validate",
      "/v1/artifacts/sensor-model/finalize",
    );
    await expect(
      page.getByText("sensor-model: ready", { exact: true }),
    ).toBeVisible();
    await operation(page, "Create release", {
      "Release ID": "sensor-v1",
      "Function ID": "sensor",
      "Code artifact ID": "model-code",
      "Model artifact ID (optional)": "sensor-model",
      "Secret version IDs (comma separated) (optional)": "ui-secret",
    });
    await page
      .getByRole("combobox", { name: "Selected function" })
      .selectOption("sensor");
    await page
      .getByLabel("Release ID", { exact: true })
      .last()
      .fill("sensor-v1");
    await page
      .getByRole("combobox", { name: "HTTP method" })
      .selectOption("POST");
    const bundle = JSON.parse(
      readFileSync("../models/sensor-v1/bundle.json", "utf8"),
    );
    const golden = JSON.parse(
      readFileSync("../models/sensor-v1/golden.json", "utf8"),
    )[0];
    await page.getByLabel("Request body (up to 64 KiB in this console)").fill(
      JSON.stringify({
        version: bundle.version,
        features: bundle.features.map((f: string, i: number) => ({
          name: f,
          value: golden.features[i],
        })),
      }),
    );
    await clickMutation(page, "Publish release", "/v1/endpoints/sensor/active");
    const inference = page.waitForResponse((r) =>
      r.url().endsWith("/v1/invoke/sensor"),
    );
    await clickMutation(page, "Invoke function", "/v1/invoke/sensor");
    const envelope = await (await inference).json();
    const prediction = JSON.parse(
      Buffer.from(envelope.Body, "base64").toString("utf8"),
    );
    expect(prediction.probability).toBeCloseTo(golden.probability, 10);
    await page.screenshot({
      path: "../docs/evidence/phase-14/connected-model.png",
      fullPage: true,
    });
    await page
      .getByRole("link", { name: "Models & policy", exact: true })
      .click();
    await expect(
      page.getByRole("table", { name: "Model observations" }),
    ).toBeVisible();
    await page.getByRole("link", { name: "Settings", exact: true }).click();
    await operation(page, "Delete project", {
      "Type DELETE to confirm": "DELETE",
    });
    await expect(
      page.getByLabel("Provider credential or scoped management token"),
    ).toHaveValue("");
  } finally {
    if (created) {
      const response = await page.request.delete(
        "http://127.0.0.1:4174/v1/project",
        {
          headers: {
            Authorization: "Bearer " + token,
            "X-Tenant-ID": tenant,
            "X-Project-ID": project,
          },
          data: {},
        },
      );
      expect([200, 404]).toContain(response.status());
    }
  }
});
