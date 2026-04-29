import { Simulation, workloads, sites } from "./simulation";
import {
  APIError,
  type Adapter,
  type Artifact,
  type Endpoint,
  type Invoice,
  type Release,
  type RequestOptions,
  type Usage,
} from "./api";
export const scenarios = [
  [
    "success",
    "Ship your first function",
    "Build → validate → bind release → preview → publish → invoke. Only connected mode executes real Wasm.",
  ],
  [
    "validation",
    "Validation failure",
    "An invalid artifact never becomes a releasable version. Inspect the validator state.",
  ],
  [
    "quota",
    "Quota rejection",
    "An exhausted count budget rejects admission before execution. No charge is added.",
  ],
  [
    "unknown",
    "Timeout / unknown result",
    "Missing completion evidence does not prove execution stopped. Inspect usage; never blindly replay.",
  ],
  [
    "rollback",
    "Rollout and rollback",
    "A candidate release can be reversed using an expected generation. Regional data here is synthetic.",
  ],
  [
    "payment",
    "Payment failure",
    "A mock failed payment enters grace. No real money or provider account is involved.",
  ],
] as const;
export type Scenario = (typeof scenarios)[number][0];
const clock = 1791072000;
export class Walkthrough implements Adapter {
  readonly mode = "walkthrough" as const;
  readonly simulation = new Simulation();
  private members = [
    { Subject: "demo-owner", Role: "owner" },
    { Subject: "demo-engineer", Role: "developer" },
  ];
  private secretAudit: object[] = [];
  private tokens = new Map<
    string,
    { Purpose: string; Resource: string; Revoked: boolean }
  >();
  private residency = new Map<string, object>();
  inventory() {
    return {
      Endpoints: this.endpoints,
      Artifacts: Object.values(this.artifacts),
      Releases: Object.values(this.releases),
      Configs: [...this.configs.values()],
      Members: this.members,
      SecretAudit: this.secretAudit,
      Tokens: [...this.tokens.values()],
      Residency: [...this.residency.entries()],
    };
  }
  private closed = false;
  get isClosed() {
    return this.closed;
  }
  private counter = 0;
  private endpoints: Endpoint[] = [
    { ID: "sensor-edge", Active: "sensor-v1", Previous: "", Generation: 1 },
  ];
  private artifacts: Record<string, Artifact> = {
    "sensor-code": {
      ID: "sensor-code",
      Kind: "code",
      State: "ready",
      Digest: "synthetic-code-digest",
      Size: 8,
    },
    "sensor-model": {
      ID: "sensor-model",
      Kind: "model",
      State: "ready",
      Digest: "synthetic-model-digest",
      Size: 128,
    },
  };
  private releases: Record<string, Release> = {
    "sensor-v1": {
      ID: "sensor-v1",
      Endpoint: "sensor-edge",
      Artifact: "sensor-code",
      Config: "sensor-config",
      ABI: "function-abi-v1",
      Model: "sensor-model",
    },
  };
  private configs = new Map<string, object>([
    [
      "sensor-config",
      { ID: "sensor-config", Kind: "config", Value: '{"threshold":0.65}' },
    ],
  ]);
  private projects = ["default", "sandbox"];
  private logs: unknown[] = [];
  private usage: Usage = {
    Admitted: 0,
    Started: 0,
    Terminal: 0,
    Metered: 0,
    Unknown: 0,
    Reserved: 0,
    Pending: 0,
    Next: 0,
    Events: [],
    Tariff: "synthetic-count-v1",
  };
  private invoice: Invoice = {
    Simulated: true,
    Charges: 0,
    Credits: 0,
    Due: 0,
    State: "trial",
    LastSequence: 0,
    GraceUntil: 0,
  };

  private regions: unknown[] = [];
  private rollouts: Record<
    string,
    {
      Stable: string;
      Candidate: string;
      Percent: number;
      RoutingGeneration: number;
    }
  > = {};
  fleetCanary(fn: string, percent: number) {
    const e = this.endpoints.find((e) => e.ID === fn);
    if (!e) return;
    if (!e.Active || !Number.isFinite(percent)) return;
    percent = Math.max(0, Math.min(100, percent));
    const stable = this.rollouts[fn]?.Stable || e.Active;
    const candidate = fn + "-candidate";
    this.releases[candidate] = { ...this.releases[stable], ID: candidate };
    this.rollouts[fn] = {
      Stable: stable,
      Candidate: percent > 0 ? candidate : "",
      Percent: percent,
      RoutingGeneration: ++e.Generation,
    };
    if (percent === 100) {
      e.Previous = stable;
      e.Active = candidate;
      this.rollouts[fn] = {
        Stable: candidate,
        Candidate: "",
        Percent: 100,
        RoutingGeneration: e.Generation,
      };
    }
    if (percent === 0 && e.Active === candidate && e.Previous) {
      e.Active = e.Previous;
      this.rollouts[fn].Stable = e.Active;
    }
    this.simulation.control("canary", fn, percent);
  }
  private paymentEvents = new Map<string, string>();
  constructor(
    readonly scenario: Scenario = "success",
    private project = "default",
  ) {
    for (const w of workloads.slice(1)) {
      const ID = w.id;
      this.endpoints.push({
        ID,
        Active: ID + "-v1",
        Previous: "",
        Generation: 1,
      });
      this.artifacts[ID + "-code"] = {
        ID: ID + "-code",
        Kind: "code",
        State: "ready",
        Digest: "synthetic-" + ID,
        Size: 16384,
      };
      this.configs.set(ID + "-config", {
        ID: ID + "-config",
        Kind: "config",
        Value: "{}",
      });
      this.releases[ID + "-v1"] = {
        ID: ID + "-v1",
        Endpoint: ID,
        Artifact: ID + "-code",
        Config: ID + "-config",
        ABI: "function-abi-v1",
        ...(w.kind === "model" ? { Model: "sensor-model" } : {}),
      };
    }
    for (const e of this.endpoints)
      this.releases[e.ID + "-candidate"] = {
        ...this.releases[e.Active],
        ID: e.ID + "-candidate",
      };
    if (project !== "default") {
      this.endpoints = [];
      this.simulation.clearWorkloads();
    }
    if (!this.projects.includes(project)) this.projects.push(project);
    if (scenario === "quota") this.simulation.control("budget", "fleet", 0);
  }
  dispose() {
    this.closed = true;
    this.simulation.dispose();
    this.endpoints = [];
    this.releases = {};
    this.logs = [];
    this.tokens.clear();
    this.secretAudit = [];
    this.paymentEvents.clear();
  }
  async request<T>(path: string, options: RequestOptions = {}): Promise<T> {
    if (this.closed || options.signal?.aborted)
      throw new Error("Session closed");
    if (
      options.method &&
      options.method !== "GET" &&
      (this.endpoints.length > 100 ||
        Object.keys(this.artifacts).length > 100 ||
        Object.keys(this.releases).length > 100 ||
        this.tokens.size > 200 ||
        this.paymentEvents.size > 200 ||
        this.projects.length > 100)
    )
      throw new APIError(429, "demo_resource_limit_reset_to_continue");
    const result = this.route(path, options);
    return structuredClone(result) as T;
  }
  private route(
    path: string,
    { method = "GET", body = {} }: RequestOptions,
  ): unknown {
    const b = body as Record<string, any>;
    const url = new URL(path, "https://walkthrough.invalid");
    const p = url.pathname.split("/").slice(2);
    const [kind, id, action, region, subaction] = p;
    const fail = (status: number, code: string): never => {
      throw new APIError(status, code);
    };
    const endpoint = () =>
      this.endpoints.find((e) => e.ID === id) ?? fail(404, "not_found");
    if (kind === "onboard") return { Tenant: "demo-orbit", Project: "default" };
    if (kind === "organizations")
      return [
        { ID: "demo-orbit", Role: "owner" },
        { ID: "demo-lab", Role: "owner" },
      ];
    if (kind === "me")
      return {
        Subject: "synthetic-owner",
        Role: "owner",
        TenantAdmin: true,
        Scope: { Tenant: "demo-orbit", Project: this.project },
        Expires: clock + 86400,
      };
    if (kind === "status")
      return {
        AdmissionStopped: this.simulation.getSnapshot().stopped,
        MockPayments: true,
        LogRetentionSeconds: 86400,
        Status: "Synthetic local walkthrough",
        SupportAndAbuse: "Contact your supplying operator. No staffed service.",
      };
    if (kind === "projects") {
      if (method === "POST") {
        if (this.projects.includes(b.ID)) fail(409, "conflict");
        this.projects.push(b.ID);
      }
      return [...this.projects];
    }
    if (kind === "endpoints") {
      if (!id) {
        if (method === "GET") return this.endpoints;
        if (this.endpoints.some((e) => e.ID === b.ID)) fail(409, "conflict");
        this.endpoints.push({
          ID: b.ID,
          Active: "",
          Previous: "",
          Generation: 0,
        });
        this.simulation.addWorkload(b.ID);
        return { id: b.ID };
      }
      const e = endpoint();
      if (!action) return e;
      if (action === "residency") {
        this.simulation.residency(e.ID, b.Home, b.Failover);
        this.residency.set(e.ID, { Home: b.Home, Failover: b.Failover });
        return { Home: b.Home, Failover: b.Failover };
      }
      if (action === "active" || action === "traffic") {
        const rollout = this.rollouts[e.ID] ?? {
          Stable: e.Active,
          Candidate: "",
          Percent: 100,
          RoutingGeneration: e.Generation,
        };
        if (e.Generation !== b.Expected) fail(409, "conflict");
        const release = this.releases[b.Release];
        if (!release || release.Endpoint !== e.ID) fail(404, "not_found");
        if (action === "traffic") {
          if (!Number.isInteger(b.Percent) || b.Percent < 1 || b.Percent > 100)
            fail(400, "invalid_request");
          if (b.Rollback) {
            if (b.Release !== rollout.Stable && b.Release !== e.Previous)
              fail(409, "conflict");
            this.rollouts[e.ID] = {
              Stable: b.Release,
              Candidate: "",
              Percent: 100,
              RoutingGeneration: e.Generation + 1,
            };
            e.Active = b.Release;
          } else if (b.Percent < 100) {
            if (!e.Active) fail(409, "conflict");
            this.rollouts[e.ID] = {
              Stable: e.Active,
              Candidate: b.Release,
              Percent: b.Percent,
              RoutingGeneration: e.Generation + 1,
            };
          } else {
            if (
              e.Active &&
              e.Active !== b.Release &&
              rollout.Candidate !== b.Release
            )
              fail(409, "conflict");
            e.Previous = e.Active;
            e.Active = b.Release;
            this.rollouts[e.ID] = {
              Stable: b.Release,
              Candidate: "",
              Percent: 100,
              RoutingGeneration: e.Generation + 1,
            };
          }
          e.Generation++;
          this.simulation.control("canary", e.ID, b.Rollback ? 0 : b.Percent);
          return {
            Endpoint: e.ID,
            Release: e.Active,
            Generation: e.Generation,
          };
        }
        if (b.Rollback && e.Previous !== b.Release) fail(409, "conflict");
        const old = e.Active;
        e.Active = b.Release;
        this.simulation.publish(e.ID);
        e.Previous = old;
        e.Generation++;
        return {
          ID: ++this.counter,
          Endpoint: e.ID,
          Release: e.Active,
          Generation: e.Generation,
        };
      }
    }
    if (kind === "versions") {
      if (this.configs.has(b.ID)) fail(409, "conflict");
      this.configs.set(b.ID, { ID: b.ID, Kind: b.Kind, Value: b.Value });
      return { id: b.ID };
    }
    if (kind === "artifacts") {
      if (!id) {
        if (this.artifacts[b.ID]) fail(409, "conflict");
        this.artifacts[b.ID] = { ...b, State: "allocated" } as Artifact;
        return this.artifacts[b.ID];
      }
      const a = this.artifacts[id] ?? fail(404, "not_found");
      if (action === "bytes") {
        a.State = "uploaded";
        return null;
      }
      if (action === "finalize") {
        if (a.State !== "uploaded") fail(409, "artifact_not_uploaded");
        a.State = this.scenario === "validation" ? "failed" : "ready";
        if (a.State === "failed") {
          a.Failure = "artifact_invalid";
          fail(422, "artifact_invalid");
        }
        return null;
      }
      return a;
    }
    if (kind === "releases") {
      if (!id) {
        if (this.releases[b.ID]) fail(409, "conflict");
        if (
          this.artifacts[b.Artifact]?.State !== "ready" ||
          !this.configs.has(b.Config) ||
          !this.endpoints.some((e) => e.ID === b.Endpoint)
        )
          fail(422, "artifact_invalid");
        this.releases[b.ID] = b as Release;
        return b;
      }
      const release = this.releases[id] ?? fail(404, "not_found");
      if (method === "DELETE") {
        if (
          this.endpoints.some((e) => e.Active === id || e.Previous === id) ||
          Object.values(this.rollouts).some((r) => r.Candidate === id)
        )
          fail(409, "conflict");
        delete this.releases[id];
        return null;
      }
      if (action === "regions") {
        if (subaction === "prepare") {
          if (!sites.some((s) => s.id === region)) fail(400, "unknown_region");
          this.simulation.control("replica", `${release.Endpoint}/${region}`);
          this.regions = [
            {
              Accepted: true,
              Region: region,
              State: "ready",
              Failure: "",
              ReadyUntil: clock + 60,
              RoutingGeneration: 1,
              Stable: id,
              Candidate: "",
              Percent: 0,
            },
          ];
          return null;
        }
        const rollout = this.rollouts[release.Endpoint] ?? {
          Stable: id,
          Candidate: "",
          Percent: 100,
          RoutingGeneration: 1,
        };
        const simulatedPercent =
          this.simulation.getSnapshot().canaries[release.Endpoint];
        const candidate =
          simulatedPercent !== undefined &&
          simulatedPercent > 0 &&
          simulatedPercent < 100
            ? rollout.Candidate || release.Endpoint + "-candidate"
            : simulatedPercent !== undefined
              ? ""
              : rollout.Candidate;
        return sites.map((site) => {
          const rows = this.simulation
            .getSnapshot()
            .history.at(-1)!
            .rows.filter((r) => r.site === site.id);
          const ready = rows.every((r) => r.ready && r.freshness === "current");
          return {
            Region: site.id,
            Accepted: ready,
            State: ready ? "ready" : "stale",
            Failure: ready
              ? ""
              : "Synthetic site unavailable or telemetry degraded",
            ReadyUntil: ready ? clock + 60 : 0,
            Stable: rollout.Stable || id,
            Candidate: candidate,
            Percent:
              simulatedPercent !== undefined
                ? simulatedPercent || 100
                : rollout.Percent,
            RoutingGeneration: rollout.RoutingGeneration || 1,
          };
        });
      }
      if (action === "preview")
        return this.execute(
          true,
          release.Model !== undefined,
          release.Endpoint,
        );
      return release;
    }
    if (kind === "invoke") {
      const e = endpoint();
      if (this.simulation.getSnapshot().stopped) fail(503, "admission_stopped");
      if (!e.Active) fail(409, "conflict");
      return this.execute(false, !!this.releases[e.Active]?.Model, e.ID);
    }
    if (kind === "tokens") {
      if (id === "revoke" || id === "rotate") {
        const old =
          this.tokens.get(b.Token) ?? fail(401, "synthetic_token_invalid");
        if (old.Revoked) fail(401, "synthetic_token_invalid");
        old.Revoked = true;
        if (id === "revoke") return { Status: "revoked" };
        b.Purpose = old.Purpose;
        b.Resource = old.Resource;
      }
      const token = `synthetic-invalid-outside-demo-${++this.counter}`;
      this.tokens.set(token, {
        Purpose: b.Purpose,
        Resource: b.Resource,
        Revoked: false,
      });
      return { token };
    }
    if (kind === "usage") {
      const after = Number(url.searchParams.get("after") ?? 0);
      const events = this.usage.Events.filter(
        (e: any) => e.Sequence > after,
      ).slice(0, 3);
      const fleet = this.simulation.getSnapshot();
      return {
        ...this.usage,
        Admitted: fleet.totals.admitted,
        Started: fleet.totals.admitted,
        Terminal: fleet.totals.metered,
        Metered: fleet.totals.metered,
        Unknown: fleet.totals.unknown,
        Reserved: fleet.totals.unknown,
        ManualSource: fleet.manual,
        BackgroundSource: {
          Metered: fleet.totals.metered - fleet.manual.metered,
        },
        Events: events,
        Next: events.length === 3 ? (events.at(-1) as any).Sequence : 0,
      };
    }
    if (kind === "budgets") {
      if (method === "POST") {
        if (b.Release) {
          const release = this.releases[b.Release] ?? fail(404, "not_found");
          this.simulation.workloadBudget(release.Endpoint, Number(b.Cap));
        } else this.simulation.control("budget", "fleet", Number(b.Cap));
      }
      const fleet = this.simulation.getSnapshot();
      return [
        {
          Project: "",
          Release: "",
          Cap: fleet.budget,
          Used: fleet.totals.metered,
          Alert:
            fleet.totals.metered + fleet.totals.unknown >= fleet.budget * 0.8,
        },
        ...Object.entries(fleet.workloadBudgets).map(([Function, Cap]) => ({
          Function,
          Cap,
          Used: fleet.workloadTotals[Function]?.metered ?? 0,
        })),
      ];
    }
    if (kind === "billing") {
      if (id === "checkout")
        return {
          ID: "demo-checkout",
          Simulated: true,
          Message: "No payment collected",
        };
      if (id === "mock-event") {
        if (
          !["paid", "failed", "canceled", "credit", "refund"].includes(b.Kind)
        )
          fail(400, "invalid_request");
        const encoded = JSON.stringify(b);
        const prior = this.paymentEvents.get(b.ID);
        if (prior && prior !== encoded) fail(400, "invalid_request");
        if (prior) return { Simulated: true };
        if (b.Kind === "credit" || b.Kind === "refund") {
          if (b.Amount < 1) fail(400, "invalid_request");
          this.simulation.control("credit", "fleet", Number(b.Amount));
        } else if (b.Sequence > this.invoice.LastSequence) {
          this.invoice.LastSequence = b.Sequence;
          this.invoice.State =
            b.Kind === "paid"
              ? "active"
              : b.Kind === "failed"
                ? "grace"
                : "canceled";
          this.simulation.setPayment(this.invoice.State);
          this.invoice.GraceUntil =
            b.Kind === "failed" ? clock + 86400 : b.Kind === "canceled" ? 1 : 0;
        }
        this.paymentEvents.set(b.ID, encoded);
        this.invoice.Due = Math.max(
          0,
          this.invoice.Charges - this.invoice.Credits,
        );
        return { Simulated: true };
      }

      const fleet = this.simulation.getSnapshot();
      return {
        ...this.invoice,
        State: fleet.payment,
        Charges: fleet.totals.metered,
        Credits: fleet.credits,
        Due: Math.max(0, fleet.totals.metered - fleet.credits),
      };
    }
    if (kind === "logs" || kind === "metrics") {
      const before = Number(url.searchParams.get("before") ?? 0);
      const fleet = this.simulation.getSnapshot();
      const background = fleet.history.slice(-4).flatMap((f) =>
        f.rows
          .filter((r) => r.requests > 0)
          .map((r, i) => ({
            ID: `fleet-${f.tick}-${i}`,
            Sequence: f.tick * 1000 + i + 1,
            Code: r.rejected
              ? "admission_rejected"
              : r.unknown
                ? "execution_outcome_unknown"
                : r.errors
                  ? "guest_http_error"
                  : "succeeded",
            Micros: r.p50 * 1000,
            At: (clock + f.tick * 300) * 1000,
            Logs: `Synthetic five-minute cohort ${r.site}/${r.fn}: ${r.requests} requests, ${r.metered} metered, ${r.unknown} unknown, ${r.rejected} rejected. Telemetry ${r.freshness}; cohort summary, not one real invocation.`,
          })),
      );
      return (
        [
          ...this.logs,
          ...(url.searchParams.get("source") === "manual" ? [] : background),
        ] as Array<{ Sequence: number; Code: string }>
      )
        .sort((a, b) => b.Sequence - a.Sequence)
        .filter(
          (r) =>
            (before === 0 || r.Sequence < before) &&
            (url.searchParams.get("failures") !== "1" ||
              r.Code !== "succeeded"),
        )
        .slice(0, 100);
    }
    if (kind === "model-metrics") {
      const fleet = this.simulation.getSnapshot();
      return fleet.workloads
        .filter((w) => w.kind === "model")
        .map((w) => {
          const rows = fleet.history
            .at(-1)!
            .rows.filter((r) => r.fn === w.id && r.freshness === "current");
          const total = fleet.workloadTotals[w.id];
          const drift = rows.some((r) => r.drift > 0.2);
          return {
            Digest: "synthetic-" + w.id,
            Accepted: rows.reduce((a, r) => a + r.metered, 0),
            Rejected: rows.reduce((a, r) => a + r.rejected, 0),
            Anomalies: rows.reduce(
              (a, r) =>
                a + Math.round(r.metered * (r.drift > 0.2 ? 0.2 : 0.03)),
              0,
            ),
            Window: "latest five-minute synthetic cohort",
            DriftInvestigation: drift,
            Telemetry: rows.length ? "current" : "unavailable",
            Capped: false,
          };
        });
    }
    if (kind === "policy-shadow") {
      const fleet = this.simulation.getSnapshot();
      return fleet.history
        .at(-1)!
        .rows.filter((r) => r.freshness === "current")
        .slice(0, 12)
        .map((r) => ({
          key: { Tenant: "demo-orbit", Project: this.project, Artifact: r.fn },
          at: new Date((clock + fleet.tick * 300) * 1000).toISOString(),
          model_digest: "synthetic-shadow-model",
          decision: { shadow_only: true, apply: false },
          success: r.ready,
          cache_hit: r.cache > 90,
          observed_compile_ns: r.cold * 1000000,
          observed_path_ns: r.p50 * 1000000,
          observed_memory_current: Math.round(
            (r.memory / 100) * 128 * 1024 * 1024,
          ),
        }));
    }
    if (kind === "secrets") {
      if (id === "audit") return this.secretAudit;
      if (!String(b.Name).startsWith("SECRET_") || !b.Value)
        fail(400, "invalid_secret");
      if (this.secretAudit.some((s: any) => s.ID === b.ID))
        fail(409, "conflict");
      this.secretAudit = [
        {
          ID: b.ID,
          Name: b.Name,
          Action: "synthetic_write",
          At: this.simulation.getSnapshot().tick,
        },
        ...this.secretAudit,
      ].slice(0, 100);
      return { Status: "stored_metadata_only" };
    }
    if (kind === "members") {
      if (!["viewer", "developer", "owner"].includes(b.Role))
        fail(400, "invalid_role");
      this.members = [
        ...this.members.filter((m) => m.Subject !== b.Subject),
        { Subject: b.Subject, Role: b.Role },
      ].slice(-100);
      return this.members;
    }
    if (kind === "export") {
      const section = url.searchParams.get("section") ?? "Projects",
        after = Math.max(0, Number(url.searchParams.get("after") ?? 0));
      const sections: Record<string, unknown[]> = {
        Projects: this.projects.map((id) => ({ id })),
        Endpoints: this.endpoints,
        Artifacts: Object.values(this.artifacts),
        Releases: Object.values(this.releases),
        Versions: [...this.configs.values()],
        Deployments: this.endpoints.filter((e) => e.Active),
        PaymentEvents: [...this.paymentEvents.keys()].map((ID) => ({ ID })),
        Credits: this.invoice.Credits ? [{ Amount: this.invoice.Credits }] : [],
      };
      const all = sections[section] ?? fail(400, "invalid_section");
      const items = all.slice(after, after + 3);
      return {
        Notice: "Synthetic page; secret values and tokens excluded",
        [section]: {
          Items: items,
          HasMore: after + 3 < all.length,
          Next: after + 3 < all.length ? after + 3 : 0,
        },
        MockInvoice: {
          ...this.invoice,
          State: this.simulation.getSnapshot().payment,
          Charges: this.simulation.getSnapshot().totals.metered,
          Credits: this.simulation.getSnapshot().credits,
        },
      };
    }
    if (kind === "project") {
      this.endpoints = [];
      this.releases = {};
      this.artifacts = {};
      this.configs.clear();
      this.simulation.retireWorkloads();
      if (!this.simulation.getSnapshot().stopped)
        this.simulation.control("stop", "deleted project");
      return {
        Status: "removal_started",
        Notice: "Reset demo to restore this fictional project",
      };
    }
    if (kind === "tenant" || kind === "emergency") {
      this.closed = true;
      this.simulation.dispose();
      return { Status: "disabled" };
    }
    return fail(404, "unsupported_simulation_operation");
  }
  private execute(preview: boolean, model: boolean, fn: string) {
    const fleet = this.simulation.getSnapshot();
    if (!preview && !this.simulation.admissionAllowed(fn))
      throw new APIError(503, "no_eligible_capacity");
    if (!preview && (fleet.stopped || fleet.payment === "canceled"))
      throw new APIError(503, "admission_stopped");
    if (
      !preview &&
      (fleet.totals.metered + fleet.totals.unknown >= fleet.budget ||
        (fleet.workloadTotals[fn]?.admitted ?? 0) >=
          (fleet.workloadBudgets[fn] ?? Infinity))
    )
      throw new APIError(429, "tenant_quota_exceeded");
    this.usage.Admitted++;
    this.usage.Started++;
    if (this.scenario === "unknown" && !preview) {
      this.simulation.recordManual(true, fn);
      this.usage.Unknown++;
      this.usage.Reserved++;
      this.logs.unshift({
        ID: `demo-${++this.counter}`,
        Sequence: 1000000000 + this.counter,
        Code: "execution_outcome_unknown",
        Micros: 0,
        Logs: "Synthetic timeout: completion evidence missing. Do not replay.",
        At: clock * 1000,
      });
      this.logs = this.logs.slice(0, 100);
      throw new APIError(504, "execution_outcome_unknown");
    }
    this.usage.Terminal++;
    if (!preview) {
      this.simulation.recordManual(false, fn);
      this.usage.Metered++;
      this.usage.Events = [
        ...this.usage.Events,
        { Sequence: this.usage.Metered, Kind: "metered", Count: 1 },
      ].slice(-100);
      this.invoice.Charges++;
      this.invoice.Due = Math.max(
        0,
        this.invoice.Charges - this.invoice.Credits,
      );
    }
    this.logs.unshift({
      ID: `demo-${++this.counter}`,
      Sequence: 1000000000 + this.counter,
      Code: "succeeded",
      Micros: 1200,
      Logs: "Synthetic function completed. No Wasm was executed.",
      At: clock * 1000,
    });
    this.logs = this.logs.slice(0, 100);
    return {
      Status: 200,
      Headers: [],
      Body: btoa(
        model
          ? '{"version":"sensor-v1","digest":"synthetic-model-digest","probability":0.12,"anomaly":false}'
          : '{"message":"Hello from the edge","synthetic":true}',
      ),
    };
  }
}
