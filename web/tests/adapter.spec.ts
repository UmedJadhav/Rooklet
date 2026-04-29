import { test, expect } from "@playwright/test";
import { Connected, APIError } from "../src/api";
import { Walkthrough } from "../src/demo";
import { operations } from "../src/catalog";
test("mutation transport loss is unknown; known HTTP conflict remains known; no replay", async () => {
  const original = globalThis.fetch;
  let calls = 0;
  try {
    globalThis.fetch = async () => {
      calls++;
      throw new TypeError("connection lost");
    };
    const api = new Connected({ token: "test", tenant: "a", project: "p" });
    await expect(
      api.request("/v1/releases", { method: "POST" }),
    ).rejects.toThrow("Outcome unknown");
    expect(calls).toBe(1);
    globalThis.fetch = async () =>
      new Response('{"error":"conflict"}', { status: 409 });
    await expect(
      api.request("/v1/releases", { method: "POST" }),
    ).rejects.toBeInstanceOf(APIError);
    globalThis.fetch = async () => new Response("broken", { status: 200 });
    await expect(
      api.request("/v1/releases", { method: "POST" }),
    ).rejects.toThrow("Outcome unknown");
    api.dispose();
    await expect(api.request("/v1/me")).rejects.toThrow("Session closed");
  } finally {
    globalThis.fetch = original;
  }
});
test("synthetic credit is idempotent and independent of entitlement order", async () => {
  const api = new Walkthrough();
  const post = (body: unknown) =>
    api.request("/v1/billing/mock-event", { method: "POST", body });
  await post({
    ID: "paid",
    Kind: "paid",
    Sequence: 5,
    Amount: 0,
    At: 1791072000,
  });
  const credit = {
    ID: "credit",
    Kind: "credit",
    Sequence: 1,
    Amount: 2,
    At: 1791072000,
  };
  await post(credit);
  await post(credit);
  expect(await api.request("/v1/billing")).toMatchObject({
    State: "active",
    LastSequence: 5,
    Credits: 2,
  });
  expect(
    operations.usage
      .find((o) => o.id === "payment")!
      .fields.find((f) => f.name === "Kind")!.choices,
  ).toContain("canceled");
  await post({
    ID: "cancel",
    Kind: "canceled",
    Sequence: 6,
    Amount: 0,
    At: 1791072000,
  });
  expect(await api.request("/v1/billing")).toMatchObject({ State: "canceled" });
});
test("simulated logs respect newest cursor and failures; no fetch exists", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = async () => {
    throw new Error("network forbidden");
  };
  try {
    const api = new Walkthrough();
    await api.request("/v1/invoke/sensor-edge", { method: "POST" });
    expect(
      await api.request("/v1/logs?before=0&failures=0&source=manual"),
    ).toHaveLength(1);
    expect(
      await api.request("/v1/logs?before=0&failures=1&source=manual"),
    ).toHaveLength(0);
    expect(await api.request("/v1/logs?before=1")).toHaveLength(0);
  } finally {
    globalThis.fetch = original;
  }
});
