import { test, expect } from "@playwright/test";
import { Simulation, aggregate, sites, disturbances } from "../src/simulation";
import { Walkthrough } from "../src/demo";
const last = (s: Simulation) => s.getSnapshot().history.at(-1)!.rows;
test("seed replay, pause, bounds and conservation survive long execution", () => {
  const a = new Simulation(),
    b = new Simulation();
  expect(a.getSnapshot()).toEqual(b.getSnapshot());
  const tick = a.getSnapshot().tick;
  a.pulse();
  expect(a.getSnapshot().tick).toBe(tick);
  a.setPlaying(true);
  b.setPlaying(true);
  a.setSpeed(12);
  b.setSpeed(12);
  a.pulse();
  b.pulse();
  expect(a.getSnapshot()).toEqual(b.getSnapshot());
  for (let i = 0; i < 100; i++) a.step(12);
  expect(a.getSnapshot().history).toHaveLength(288);
  for (const f of a.getSnapshot().history)
    for (const r of f.rows) {
      expect(r.requests).toBe(r.admitted + r.rejected);
      expect(r.admitted).toBe(r.metered + r.unknown);
      expect(r.p50).toBeLessThanOrEqual(r.p95);
      expect(r.p95).toBeLessThanOrEqual(r.p99);
      expect(r.metered).toBeGreaterThanOrEqual(0);
    }
  const total = a.getSnapshot().totals;
  expect(total.requests).toBe(total.admitted + total.rejected);
  expect(total.admitted).toBe(total.metered + total.unknown);
  const end = a.getSnapshot().tick;
  a.dispose();
  a.step();
  a.pulse();
  expect(a.getSnapshot().tick).toBe(end);
});
test("all disturbances change the relevant state and explicit recovery ends them", () => {
  for (const kind of Object.keys(
    disturbances,
  ) as (keyof typeof disturbances)[]) {
    const baseline = new Simulation(),
      s = new Simulation();
    baseline.step();
    s.inject(kind, "bom", "checkout-guard");
    const r = last(s).find(
        (r) => r.site === "bom" && r.fn === "checkout-guard",
      )!,
      b = last(baseline).find(
        (r) => r.site === "bom" && r.fn === "checkout-guard",
      )!;
    if (kind === "burst") expect(r.requests).toBeGreaterThan(b.requests * 3);
    if (kind === "neighbor") {
      expect(r.cpu).toBeGreaterThan(b.cpu);
      expect(r.queue).toBeGreaterThan(b.queue);
      expect(r.p99).toBeGreaterThan(b.p99);
    }
    if (kind === "loss") {
      expect(r.errors).toBeGreaterThan(b.errors);
      expect(r.unknown).toBeGreaterThan(0);
      expect(r.lag).toBeGreaterThan(b.lag);
    }
    if (kind === "outage") {
      expect(r.admitted).toBe(0);
      expect(r.ready).toBe(false);
      expect(
        last(s).find((r) => r.site === "blr" && r.fn === "checkout-guard")!
          .requests,
      ).toBeGreaterThan(
        last(baseline).find(
          (r) => r.site === "blr" && r.fn === "checkout-guard",
        )!.requests,
      );
    }
    if (kind === "canary") expect(r.p95).toBeGreaterThan(b.p95);
    if (kind === "stale" || kind === "missing") expect(r.freshness).toBe(kind);
    if (kind === "quota") expect(r.admitted).toBe(0);
    if (kind === "payment") expect(s.getSnapshot().payment).toBe("grace");
    if (kind === "drift") {
      expect(r.drift).toBeGreaterThan(0.2);
      expect(r.errors).toBeGreaterThan(b.errors);
    }
    const incident = s.getSnapshot().incidents.at(-1)!;
    s.acknowledge(incident.id);
    s.resolve(incident.id);
    expect(
      s.getSnapshot().incidents.find((i) => i.id === incident.id)!.end,
    ).toBeDefined();
    if (kind === "payment") expect(s.getSnapshot().payment).toBe("active");
  }
});
test("zero-capacity nodes, site drains, scoped routing, prewarm and accounting controls have causal effects", () => {
  const s = new Simulation();
  for (let i = 0; i < 18; i++) s.control("node", "pnq-" + i);
  expect(
    last(s)
      .filter((r) => r.site === "pnq")
      .reduce((a, r) => a + r.admitted, 0),
  ).toBe(0);
  for (const site of sites) s.control("drain", site.id);
  expect(aggregate(last(s)).admitted).toBe(0);
  const x = new Simulation();
  x.residency("sensor-edge", "bom", "blr");
  x.control("drain", "bom");
  expect(
    last(x)
      .filter((r) => r.fn === "sensor-edge" && r.site !== "blr")
      .reduce((a, r) => a + r.admitted, 0),
  ).toBe(0);
  x.control("replica", "sensor-edge/blr");
  expect(
    last(x).find((r) => r.fn === "sensor-edge" && r.site === "blr")!.cold,
  ).toBe(0.3);
  x.control("budget", "fleet", 0);
  const before = x.getSnapshot().totals.metered;
  x.step(12);
  expect(x.getSnapshot().totals.metered).toBe(before);
  x.control("credit", "fleet", 42);
  expect(x.getSnapshot().credits).toBe(42);
});
test("active incident is never silently evicted and state caps retain bounded history", () => {
  const s = new Simulation();
  s.inject("outage", "bom", "sensor-edge");
  const id = s.getSnapshot().incidents.at(-1)!.id;
  for (let i = 0; i < 80; i++) {
    s.inject("burst", "blr", "checkout-guard");
    s.resolve(s.getSnapshot().incidents.at(-1)!.id);
  }
  expect(
    s.getSnapshot().incidents.find((i) => i.id === id)?.end,
  ).toBeUndefined();
  expect(
    last(s)
      .filter((r) => r.site === "bom")
      .every((r) => r.admitted === 0),
  ).toBe(true);
  expect(s.getSnapshot().events.length).toBeLessThanOrEqual(120);
  expect(s.getSnapshot().incidents.length).toBeLessThanOrEqual(60);
});
test("API and fleet share billing budgets payment and manual-source accounting", async () => {
  const api = new Walkthrough();
  const initial = await api.request<any>("/v1/usage");
  await api.request("/v1/invoke/sensor-edge", { method: "POST" });
  const after = await api.request<any>("/v1/usage");
  expect(after.Metered).toBe(initial.Metered + 1);
  expect(after.ManualSource.metered).toBe(1);
  expect((await api.request<any>("/v1/billing")).Charges).toBe(after.Metered);
  await api.request("/v1/budgets", { method: "POST", body: { Cap: 0 } });
  const before = api.simulation.getSnapshot().totals.metered;
  api.simulation.step();
  expect(api.simulation.getSnapshot().totals.metered).toBe(before);
  await expect(
    api.request("/v1/invoke/sensor-edge", { method: "POST" }),
  ).rejects.toThrow("tenant_quota_exceeded");
  await api.request("/v1/billing/mock-event", {
    method: "POST",
    body: { ID: "credit", Kind: "credit", Amount: 20, Sequence: 1 },
  });
  expect(api.simulation.getSnapshot().credits).toBe(20);
  await api.request("/v1/billing/mock-event", {
    method: "POST",
    body: { ID: "fail", Kind: "failed", Sequence: 2 },
  });
  expect(api.simulation.getSnapshot().payment).toBe("grace");
  api.simulation.inject("payment", "bom", "sensor-edge");
  expect((await api.request<any>("/v1/billing")).State).toBe("grace");
  const unknown = new Walkthrough("unknown");
  const a = unknown.simulation.getSnapshot().totals;
  await expect(
    unknown.request("/v1/invoke/sensor-edge", { method: "POST" }),
  ).rejects.toThrow("unknown");
  const z = unknown.simulation.getSnapshot().totals;
  expect(z.metered).toBe(a.metered);
  expect(z.unknown).toBe(a.unknown + 1);
});
test("manual admission respects fleet capacity and project retirement retains accounting", async () => {
  const api = new Walkthrough();
  for (const site of sites) api.simulation.control("drain", site.id);
  await expect(
    api.request("/v1/invoke/sensor-edge", { method: "POST" }),
  ).rejects.toThrow("no_eligible_capacity");
  api.simulation.control("drain", "bom");
  await api.request("/v1/invoke/sensor-edge", { method: "POST" });
  const before = await api.request<any>("/v1/billing");
  await api.request("/v1/project", { method: "DELETE" });
  expect(await api.request("/v1/endpoints")).toEqual([]);
  expect((await api.request<any>("/v1/billing")).Charges).toBe(before.Charges);
  const metered = api.simulation.getSnapshot().totals.metered;
  api.simulation.step(12);
  expect(api.simulation.getSnapshot().totals.metered).toBe(metered);
});
test("resource mutations retain metadata, protect releases, paginate and revoke fake tokens without secret retention", async () => {
  const api = new Walkthrough();
  await api.request("/v1/secrets", {
    method: "POST",
    body: { ID: "s1", Name: "SECRET_TEST", Value: "never-retain-me" },
  });
  expect(JSON.stringify(api.inventory())).not.toContain("never-retain-me");
  expect(await api.request<any[]>("/v1/secrets/audit")).toHaveLength(1);
  await api.request("/v1/members", {
    method: "PUT",
    body: { Subject: "demo-analyst", Role: "viewer" },
  });
  expect(api.inventory().Members).toContainEqual({
    Subject: "demo-analyst",
    Role: "viewer",
  });
  const a = await api.request<any>("/v1/tokens", {
    method: "POST",
    body: { Purpose: "invocation", Resource: "sensor-edge" },
  });
  const b = await api.request<any>("/v1/tokens/rotate", {
    method: "POST",
    body: { Token: a.token },
  });
  expect(b.token).not.toBe(a.token);
  await expect(
    api.request("/v1/tokens/rotate", {
      method: "POST",
      body: { Token: a.token },
    }),
  ).rejects.toThrow("synthetic_token_invalid");
  await api.request("/v1/tokens/revoke", {
    method: "POST",
    body: { Token: b.token },
  });
  const first = await api.request<any>("/v1/export?section=Endpoints&after=0");
  expect(first.Endpoints.HasMore).toBe(true);
  const second = await api.request<any>(
    "/v1/export?section=Endpoints&after=" + first.Endpoints.Next,
  );
  expect(second.Endpoints.Items.length).toBe(2);
  expect(second.Endpoints.Items[0].ID).not.toBe(first.Endpoints.Items[0].ID);
  await expect(
    api.request("/v1/releases/sensor-v1", { method: "DELETE" }),
  ).rejects.toThrow("conflict");
  await api.request("/v1/endpoints", {
    method: "POST",
    body: { ID: "new-function" },
  });
  expect(
    api.simulation.getSnapshot().workloads.find((w) => w.id === "new-function"),
  ).toMatchObject({ base: 0, published: false });
});
test("canary injection, full promotion, rollback and replica readbacks agree", async () => {
  const api = new Walkthrough();
  api.simulation.inject("canary", "bom", "sensor-edge");
  let replicas = await api.request<any[]>("/v1/releases/sensor-v1/regions");
  expect(replicas[0]).toMatchObject({
    Candidate: "sensor-edge-candidate",
    Percent: 25,
  });
  expect(
    await api.request<any>("/v1/releases/sensor-edge-candidate"),
  ).toMatchObject({ Endpoint: "sensor-edge" });
  api.fleetCanary("sensor-edge", 100);
  expect(await api.request<any>("/v1/endpoints/sensor-edge")).toMatchObject({
    Active: "sensor-edge-candidate",
    Previous: "sensor-v1",
  });
  api.fleetCanary("sensor-edge", 0);
  expect(await api.request<any>("/v1/endpoints/sensor-edge")).toMatchObject({
    Active: "sensor-v1",
  });
  replicas = await api.request<any[]>("/v1/releases/sensor-v1/regions");
  expect(replicas[0]).toMatchObject({ Candidate: "", Percent: 100 });
});
