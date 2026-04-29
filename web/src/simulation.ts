// UI-only discrete-event model. No network, wall-clock sampling, customer data or real prices.
export const sites = [
  {
    id: "bom",
    name: "Mumbai",
    racks: 8,
    nodes: 48,
    cores: 1536,
    memory: 6144,
    x: 20,
    y: 47,
  },
  {
    id: "blr",
    name: "Bengaluru",
    racks: 6,
    nodes: 36,
    cores: 1152,
    memory: 4608,
    x: 30,
    y: 85,
  },
  {
    id: "hyd",
    name: "Hyderabad",
    racks: 5,
    nodes: 30,
    cores: 960,
    memory: 3840,
    x: 70,
    y: 59,
  },
  {
    id: "maa",
    name: "Chennai",
    racks: 4,
    nodes: 24,
    cores: 768,
    memory: 3072,
    x: 75,
    y: 85,
  },
  {
    id: "del",
    name: "Delhi NCR",
    racks: 7,
    nodes: 42,
    cores: 1344,
    memory: 5376,
    x: 43,
    y: 20,
  },
  {
    id: "pnq",
    name: "Pune",
    racks: 3,
    nodes: 18,
    cores: 576,
    memory: 2304,
    x: 30,
    y: 66,
  },
] as const;
export const workloads = [
  {
    id: "sensor-edge",
    name: "Factory sensor inference",
    kind: "model",
    base: 85,
    latency: 17,
  },
  {
    id: "checkout-guard",
    name: "Checkout risk scoring",
    kind: "model",
    base: 110,
    latency: 24,
  },
  {
    id: "image-resize",
    name: "Catalogue image resize",
    kind: "function",
    base: 65,
    latency: 38,
  },
  {
    id: "webhook-router",
    name: "Merchant webhooks",
    kind: "function",
    base: 150,
    latency: 11,
  },
  {
    id: "search-rank",
    name: "Search ranking",
    kind: "model",
    base: 90,
    latency: 29,
  },
] as const;
export const disturbances = {
  burst: "Flash-sale traffic burst",
  neighbor: "Noisy neighbor / CPU saturation",
  loss: "Packet loss",
  outage: "Regional outage",
  canary: "Canary regression",
  stale: "Stale telemetry",
  missing: "Missing telemetry",
  quota: "Quota exhausted",
  payment: "Payment failure",
  drift: "Model drift",
} as const;
export type Disturbance = keyof typeof disturbances;
export type Incident = {
  id: number;
  kind: Disturbance;
  site: string;
  fn: string;
  start: number;
  end?: number;
  acknowledged: boolean;
};
export type Reading = {
  tick: number;
  site: string;
  fn: string;
  requests: number;
  admitted: number;
  metered: number;
  unknown: number;
  rejected: number;
  rps: number;
  p50: number;
  p95: number;
  p99: number;
  cpu: number;
  memory: number;
  queue: number;
  errors: number;
  cache: number;
  cold: number;
  lag: number;
  drift: number;
  freshness: "current" | "stale" | "missing";
  ready: boolean;
};
export type Frame = { tick: number; rows: Reading[] };
export type Totals = {
  requests: number;
  admitted: number;
  metered: number;
  unknown: number;
  rejected: number;
};
export type Workload = {
  id: string;
  name: string;
  kind: string;
  base: number;
  latency: number;
  published?: boolean;
};
export type Snapshot = {
  workloads: Workload[];
  manual: Totals;
  workloadTotals: Record<string, Totals>;
  workloadBudgets: Record<string, number>;
  tick: number;
  playing: boolean;
  speed: number;
  history: Frame[];
  incidents: Incident[];
  events: { tick: number; message: string }[];
  totals: Totals;
  budget: number;
  credits: number;
  payment: string;
  stopped: boolean;
  drained: string[];
  nodeDrains: string[];
  warm: string[];
  canaries: Record<string, number>;
  replicas: string[];
  policies: Record<string, { home: string; failover: string }>;
  evaluation: string;
};
const empty = (): Totals => ({
  requests: 0,
  admitted: 0,
  metered: 0,
  unknown: 0,
  rejected: 0,
});
const limit = (n: number, a: number, b: number) => Math.max(a, Math.min(b, n));
const round = (n: number) => Math.round(n * 100) / 100;
// Hash noise depends only on seed, tick and series; reading or rendering never advances it.
function noise(seed: number, tick: number, series: number) {
  let x =
    (seed ^
      Math.imul(tick + 1, 0x45d9f3b) ^
      Math.imul(series + 1, 0x27d4eb2d)) >>>
    0;
  x ^= x >>> 16;
  x = Math.imul(x, 0x45d9f3b);
  x ^= x >>> 16;
  return (x >>> 0) / 4294967296;
}
export function timeLabel(tick: number) {
  // Epoch is 00:00 IST on a fictional replay day; one step = five minutes.
  return (
    new Date(Date.UTC(2026, 9, 4, 0, tick * 5)).toISOString().slice(11, 16) +
    " IST"
  );
}
export function aggregate(rows: Reading[]) {
  const requests = rows.reduce((a, r) => a + r.requests, 0);
  const mean = (key: keyof Reading) => {
    const latency = ["p50", "p95", "p99"].includes(key);
    const weight = (r: Reading) =>
      latency
        ? r.admitted
        : ["cpu", "memory", "lag", "drift"].includes(key)
          ? 1
          : r.requests;
    return (
      rows.reduce((a, r) => a + Number(r[key]) * weight(r), 0) /
      Math.max(
        1,
        rows.reduce((a, r) => a + weight(r), 0),
      )
    );
  };
  return {
    ...empty(),
    ...Object.fromEntries(
      ["requests", "admitted", "metered", "unknown", "rejected"].map((k) => [
        k,
        rows.reduce((a, r) => a + Number(r[k as keyof Reading]), 0),
      ]),
    ),
    rps: requests / 300,
    p50: mean("p50"),
    p95: mean("p95"),
    p99: mean("p99"),
    cpu: mean("cpu"),
    memory: mean("memory"),
    queue: rows.reduce((a, r) => a + r.queue, 0),
    errors: requests
      ? (rows.reduce((a, r) => a + r.errors, 0) / requests) * 100
      : 0,
    cache: mean("cache"),
    cold: mean("cold"),
    drift: mean("drift"),
    lag: mean("lag"),
  };
}
export class Simulation {
  private listeners = new Set<() => void>();
  private closed = false;
  private nextIncident = 1;
  private state: Snapshot;
  constructor(readonly seed = 1404) {
    this.state = {
      workloads: workloads.map((w) => ({ ...w })),
      manual: empty(),
      workloadTotals: {},
      workloadBudgets: {},
      tick: -1,
      playing: false,
      speed: 1,
      history: [],
      incidents: [],
      events: [],
      totals: empty(),
      budget: 1_000_000_000,
      credits: 0,
      payment: "active",
      stopped: false,
      drained: [],
      nodeDrains: [],
      warm: [],
      canaries: {},
      replicas: [],
      policies: {},
      evaluation: "No evaluation in this session",
    };
    // A day of replay, including reproducible prior burst and loss incidents.
    this.state.incidents = [
      {
        id: this.nextIncident++,
        kind: "burst",
        site: "bom",
        fn: "checkout-guard",
        start: 96,
        end: 106,
        acknowledged: true,
      },
      {
        id: this.nextIncident++,
        kind: "loss",
        site: "maa",
        fn: "webhook-router",
        start: 220,
        end: 227,
        acknowledged: true,
      },
    ];
    for (let i = 0; i < 288; i++) this.advanceOne();
    this.state.events = [
      { tick: 227, message: "Chennai packet loss recovered (seeded history)" },
      { tick: 220, message: "Chennai packet loss began (seeded history)" },
      { tick: 106, message: "Mumbai sale burst settled (seeded history)" },
    ];
  }
  getSnapshot = () => this.state;
  subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };
  private emit() {
    this.state = { ...this.state };
    for (const fn of this.listeners) fn();
  }
  private event(message: string) {
    this.state.events = [
      { tick: this.state.tick, message },
      ...this.state.events,
    ].slice(0, 120);
  }
  private active(
    kind: Disturbance,
    site?: string,
    fn?: string,
    tick = this.state.tick,
  ) {
    return this.state.incidents.some(
      (i) =>
        i.kind === kind &&
        i.start <= tick &&
        (i.end === undefined || i.end > tick) &&
        (!site || i.site === site) &&
        (!fn || i.fn === fn),
    );
  }
  setPlaying(value: boolean) {
    if (this.closed) return;
    this.state.playing = value;
    this.emit();
  }
  setSpeed(value: number) {
    if (this.closed) return;
    if (![1, 3, 12].includes(value)) return;
    this.state.speed = value;
    this.emit();
  }
  step(count = 1) {
    if (this.closed) return;
    for (let i = 0; i < limit(Math.floor(count), 1, 12); i++) this.advanceOne();
    this.emit();
  }
  pulse() {
    if (this.state.playing) this.step(this.state.speed);
  }
  inject(kind: Disturbance, site: string, fn: string) {
    if (
      this.closed ||
      !(kind in disturbances) ||
      !sites.some((s) => s.id === site) ||
      !this.state.workloads.some((w) => w.id === fn)
    )
      return;
    if (this.active(kind, site, fn)) return;
    if (this.state.incidents.filter((i) => i.end === undefined).length >= 40)
      return;
    this.state.incidents = [
      ...this.state.incidents.filter((i) => i.end === undefined),
      ...this.state.incidents.filter((i) => i.end !== undefined).slice(-19),
      {
        id: this.nextIncident++,
        kind,
        site,
        fn,
        start: this.state.tick + 1,
        acknowledged: false,
      },
    ];
    if (kind === "canary")
      this.state.canaries = { ...this.state.canaries, [fn]: 25 };
    if (kind === "payment") this.state.payment = "grace";
    this.event(`Injected ${disturbances[kind]} · ${site} / ${fn}`);
    this.step();
  }
  resolve(id: number) {
    if (this.closed) return;
    const i = this.state.incidents.find((i) => i.id === id);
    if (!i || i.end !== undefined) return;
    this.state.incidents = this.state.incidents.map((i) =>
      i.id === id ? { ...i, end: this.state.tick + 1 } : i,
    );
    if (i.kind === "payment")
      this.state.payment = this.state.incidents.some(
        (i) => i.kind === "payment" && i.end === undefined,
      )
        ? "grace"
        : "active";
    if (i.kind === "canary")
      this.state.canaries = { ...this.state.canaries, [i.fn]: 0 };
    this.event(`Recovered ${disturbances[i.kind]} · ${i.site}`);
    this.step();
  }
  acknowledge(id: number) {
    if (this.closed) return;
    this.state.incidents = this.state.incidents.map((i) =>
      i.id === id ? { ...i, acknowledged: true } : i,
    );
    this.event(`Acknowledged incident ${id}`);
    this.emit();
  }
  control(
    kind:
      | "drain"
      | "node"
      | "warm"
      | "stop"
      | "budget"
      | "credit"
      | "canary"
      | "replica"
      | "evaluate"
      | "traffic",
    target: string,
    value = 0,
  ) {
    if (this.closed || !Number.isFinite(value)) return;
    const toggle = (items: string[]) =>
      items.includes(target)
        ? items.filter((x) => x !== target)
        : [...items, target];
    if (kind === "drain") this.state.drained = toggle(this.state.drained);
    if (kind === "node" && sites.some((s) => target.startsWith(s.id + "-")))
      this.state.nodeDrains = toggle(this.state.nodeDrains);
    if (kind === "warm") this.state.warm = toggle(this.state.warm);
    if (kind === "stop") this.state.stopped = !this.state.stopped;
    if (kind === "traffic")
      this.state.workloads = this.state.workloads.map((w) =>
        w.id === target ? { ...w, base: limit(value, 0, 1000) } : w,
      );
    if (kind === "budget") this.state.budget = Math.max(0, Math.floor(value));
    if (kind === "credit") this.state.credits += Math.max(0, Math.floor(value));
    if (kind === "canary") {
      this.state.canaries = {
        ...this.state.canaries,
        [target]: limit(value, 0, 100),
      };
      if (value === 0)
        this.state.incidents = this.state.incidents.map((i) =>
          i.kind === "canary" && i.fn === target && i.end === undefined
            ? { ...i, end: this.state.tick + 1 }
            : i,
        );
    }
    if (kind === "replica")
      this.state.replicas = [
        ...new Set([...this.state.replicas, target]),
      ].slice(-60);
    if (kind === "evaluate") {
      const drift = this.active("drift", undefined, target);
      this.state.evaluation = `${target} · fixed synthetic holdout n=1000 · precision ${drift ? "0.71" : "0.94"} · recall ${drift ? "0.66" : "0.91"} · ${drift ? "drift investigation required" : "within illustrative threshold"} · ${timeLabel(this.state.tick)}`;
    }
    this.event(`${kind}: ${target}${value ? ` → ${value}` : ""}`);
    this.step();
  }
  residency(fn: string, home: string, failover: string) {
    if (this.closed) return;
    if (
      !sites.some((s) => s.id === home) ||
      !sites.some((s) => s.id === failover) ||
      home === failover
    )
      throw new Error("Choose distinct simulated home and failover sites");
    this.state.policies = { ...this.state.policies, [fn]: { home, failover } };
    this.event(`Residency ${fn}: ${home} → ${failover}`);
    this.step();
  }
  private advanceOne() {
    const tick = ++this.state.tick;
    const blocked = (site: string) =>
      this.state.drained.includes(site) ||
      this.active("outage", site, undefined, tick) ||
      this.state.nodeDrains.filter((n) => n.startsWith(site + "-")).length >=
        sites.find((s) => s.id === site)!.nodes;
    const capacities = sites.map(
      (s) =>
        s.nodes -
        this.state.nodeDrains.filter((n) => n.startsWith(s.id + "-")).length,
    );
    const open = sites.filter((s) => !blocked(s.id));
    const rows: Reading[] = [];
    let available = Math.max(
      0,
      this.state.budget - this.state.totals.metered - this.state.totals.unknown,
    );
    this.state.workloads.forEach((w, wi) => {
      const cycle =
        0.74 + 0.28 * Math.sin((((tick % 288) - 72) / 288) * Math.PI * 2);
      const demand = Math.round(
        w.base * cycle * (0.92 + noise(this.seed, tick, wi) * 0.16) * 300,
      );
      const policy = this.state.policies[w.id];
      const eligible = policy
        ? open.filter((s) => s.id === policy.home || s.id === policy.failover)
        : open;
      const weight = (site: string) =>
        policy ? (site === policy.home ? 9 : 1) : 1;
      const denom = eligible.reduce((a, s) => a + weight(s.id), 0);
      sites.forEach((s, si) => {
        const unavailable = blocked(s.id);
        const assigned = eligible.some((x) => x.id === s.id);
        // If every eligible site is unavailable, retain rejected demand at the home site.
        const share = assigned
          ? weight(s.id) / Math.max(1, denom)
          : !eligible.length && s.id === (policy?.home ?? sites[0].id)
            ? 1
            : 0;
        const burst = this.active("burst", s.id, w.id, tick) ? 3.2 : 1;
        const requests = Math.round(demand * share * burst);
        const neighbor = this.active("neighbor", s.id, undefined, tick);
        const loss = this.active("loss", s.id, undefined, tick);
        const regression = this.active("canary", s.id, w.id, tick)
          ? (this.state.canaries[w.id] ?? 25) / 100
          : 0;
        const drifting = this.active("drift", s.id, w.id, tick);
        const cpu = unavailable
          ? 0
          : limit(
              24 +
                (requests / 300) *
                  2.1 *
                  (s.nodes / Math.max(1, capacities[si])) +
                (neighbor ? 63 : 0) +
                noise(this.seed, tick, si + 31) * 7,
              0,
              100,
            );
        const queue = Math.round(Math.max(0, cpu - 72) * 9);
        const cold =
          this.state.warm.includes(w.id) ||
          this.state.replicas.includes(`${w.id}/${s.id}`)
            ? 0.3
            : round(
                1.3 +
                  (burst - 1) * 4 +
                  (queue ? 3 : 0) +
                  noise(this.seed, tick, wi + 73) * 1.2,
              );
        const cache = limit(96 - cold * 2 - (loss ? 11 : 0), 0, 100);
        const p50 =
          w.latency * (1 + (cpu / 100) ** 3) +
          cold * 0.7 +
          (loss ? 25 : 0) +
          regression * 75;
        const p95 =
          p50 * 1.8 +
          queue * 0.6 +
          cold * 3 +
          (loss ? 75 : 0) +
          noise(this.seed, tick, si + wi * 9) * 9;
        const errorRate = limit(
          0.001 +
            (loss ? 0.09 : 0) +
            (drifting ? 0.025 : 0) +
            regression * 0.18 +
            Math.max(0, cpu - 90) * 0.004,
          0,
          1,
        );
        const denied =
          w.published === false ||
          unavailable ||
          this.state.stopped ||
          this.active("quota", s.id, w.id, tick) ||
          this.state.payment === "canceled";
        const used = this.state.workloadTotals[w.id];
        const scopedRemaining = Math.max(
          0,
          (this.state.workloadBudgets[w.id] ?? Infinity) -
            (used?.metered ?? 0) -
            (used?.unknown ?? 0) -
            rows
              .filter((r) => r.fn === w.id)
              .reduce((a, r) => a + r.admitted, 0),
        );
        const admitted = denied
          ? 0
          : Math.min(requests, available, scopedRemaining);
        available -= admitted;
        const unknown = loss ? Math.round(admitted * 0.002) : 0;
        const errors = Math.round(admitted * errorRate);
        const metered = admitted - unknown;
        rows.push({
          tick,
          site: s.id,
          fn: w.id,
          requests,
          admitted,
          metered,
          unknown,
          rejected: requests - admitted,
          rps: requests / 300,
          p50: admitted ? round(p50) : 0,
          p95: admitted ? round(p95) : 0,
          p99: admitted ? round(p95 * 1.65 + queue) : 0,
          cpu: round(cpu),
          memory: unavailable
            ? 0
            : round(limit(31 + cpu * 0.49 + (wi === 2 ? 8 : 0), 0, 98)),
          queue,
          errors,
          cache: round(cache),
          cold,
          lag: unavailable
            ? 300
            : round(
                loss ? 38 + noise(this.seed, tick, si) * 10 : 0.2 + queue / 25,
              ),
          drift: this.active("drift", s.id, w.id, tick)
            ? 0.43
            : round(0.03 + noise(this.seed, tick, wi + 100) * 0.03),
          freshness: this.active("missing", s.id, undefined, tick)
            ? "missing"
            : this.active("stale", s.id, undefined, tick)
              ? "stale"
              : "current",
          ready: !unavailable && !loss,
        });
      });
    });
    this.state.history = [...this.state.history.slice(-287), { tick, rows }];
    const totals = { ...this.state.totals };
    for (const row of rows)
      for (const key of Object.keys(totals) as (keyof Totals)[])
        totals[key] += row[key];
    this.state.totals = totals;
    const per = { ...this.state.workloadTotals };
    for (const row of rows) {
      const next = { ...(per[row.fn] ?? empty()) };
      for (const k of Object.keys(next) as (keyof Totals)[]) next[k] += row[k];
      per[row.fn] = next;
    }
    this.state.workloadTotals = per;
  }
  addWorkload(id: string) {
    if (!this.state.workloads.some((w) => w.id === id)) {
      this.state.workloads = [
        ...this.state.workloads,
        {
          id,
          name: "Manually deployed function",
          kind: "function",
          base: 0,
          latency: 20,
          published: false,
        },
      ];
      this.emit();
    }
  }
  publish(id: string) {
    this.state.workloads = this.state.workloads.map((w) =>
      w.id === id ? { ...w, published: true } : w,
    );
    this.emit();
  }
  workloadBudget(id: string, cap: number) {
    this.state.workloadBudgets = {
      ...this.state.workloadBudgets,
      [id]: Math.max(0, Math.floor(cap)),
    };
    this.emit();
  }
  admissionAllowed(fn: string) {
    const policy = this.state.policies[fn];
    return sites.some(
      (s) =>
        (!policy || s.id === policy.home || s.id === policy.failover) &&
        !this.state.drained.includes(s.id) &&
        !this.active("outage", s.id) &&
        !this.active("quota", s.id, fn) &&
        this.state.nodeDrains.filter((n) => n.startsWith(s.id + "-")).length <
          s.nodes,
    );
  }
  retireWorkloads() {
    this.state.workloads = this.state.workloads.map((w) => ({
      ...w,
      base: 0,
      published: false,
    }));
    this.emit();
  }
  clearWorkloads() {
    this.state.workloads = [];
    this.state.history = this.state.history.map((f) => ({ ...f, rows: [] }));
    this.state.totals = empty();
    this.state.manual = empty();
    this.state.workloadTotals = {};
    this.emit();
  }
  setPayment(value: string) {
    if (this.closed) return;
    if (value === "active")
      this.state.incidents = this.state.incidents.map((i) =>
        i.kind === "payment" && i.end === undefined
          ? { ...i, end: this.state.tick }
          : i,
      );
    this.state.payment = value;
    this.event(`Account payment: ${value}`);
    this.emit();
  }
  recordManual(unknown: boolean, fn: string) {
    const delta = {
      requests: 1,
      admitted: 1,
      metered: unknown ? 0 : 1,
      unknown: unknown ? 1 : 0,
      rejected: 0,
    };
    this.state.totals = { ...this.state.totals };
    this.state.manual = { ...this.state.manual };
    for (const k of Object.keys(delta) as (keyof Totals)[]) {
      this.state.totals[k] += delta[k];
      this.state.manual[k] += delta[k];
    }
    const own = { ...(this.state.workloadTotals[fn] ?? empty()) };
    for (const k of Object.keys(delta) as (keyof Totals)[]) own[k] += delta[k];
    this.state.workloadTotals = { ...this.state.workloadTotals, [fn]: own };
    this.emit();
  }
  dispose() {
    this.closed = true;
    this.listeners.clear();
    this.state = { ...this.state, playing: false };
  }
}
