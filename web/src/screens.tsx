import React, {
  createContext,
  useContext,
  useEffect,
  useRef,
  useState,
} from "react";
import {
  Connected,
  APIError,
  resource,
  upload,
  type Adapter,
  type Endpoint,
  type Principal,
  type Session,
  type Usage,
  type Invoice,
  type Artifact,
} from "./api";
import {
  Context,
  useWorkspace,
  Badge,
  Panel,
  Details,
  useAction,
  Feedback,
  useRead,
  ReadState,
  DataPanel,
  Stat,
  EndpointList,
} from "./ui";
import { Operations } from "./Operations";
export function Overview() {
  const { api, endpoints, endpointsLoading } = useWorkspace();
  const usage = useRead<Usage>("/v1/usage");
  if (api.mode === "walkthrough")
    return (
      <Panel
        title="Deployed functions"
        aside={<a href="#functions">Open deployment controls →</a>}
      >
        <EndpointList />
      </Panel>
    );
  return (
    <>
      <section className="hero">
        <div>
          <Badge tone="positive">FUNCTIONS, WITHOUT THE GUESSWORK</Badge>
          <h2>
            From a few bytes
            <br />
            to a working endpoint.
          </h2>
          <p>
            Deploy a stateless Wasm function. See what ran, what failed, and
            what counted.
          </p>
          <a className="button" href="#functions">
            Build your first function <span aria-hidden="true">↗</span>
          </a>
        </div>
        <div
          className="flow-visual"
          aria-label="Immutable artifact flows through validation into an isolated executor"
        >
          <div>
            01 <strong>Immutable artifact</strong>
            <small>SHA-256 · versioned config</small>
          </div>
          <span>↓</span>
          <div>
            02 <strong>Validate & publish</strong>
            <small>Readiness · generation check</small>
          </div>
          <span>↓</span>
          <div>
            03 <strong>Isolated execution</strong>
            <small>Fresh guest · bounded resources</small>
          </div>
        </div>
      </section>
      <div className="stats">
        <Stat
          label="Functions in this page"
          value={endpoints.length}
          loading={endpointsLoading}
        />
        <Stat
          label="Metered invocations"
          value={usage.value?.Metered}
          loading={usage.loading}
        />
        <Stat
          label="Unknown outcomes"
          value={usage.value?.Unknown}
          loading={usage.loading}
        />
        <Stat
          label="Unresolved reservations"
          value={usage.value?.Reserved}
          loading={usage.loading}
        />
      </div>
      <ReadState state={usage} />
      <div className="columns">
        <Panel
          title="Your functions"
          aside={<a href="#functions">View all →</a>}
        >
          <EndpointList />
        </Panel>
        <Panel title="Know what the numbers mean">
          <p>
            Usage comes from a durable ledger. Logs and sampled metrics never
            become invoice truth.
          </p>
          <ul className="checks">
            <li>One release generation per invocation</li>
            <li>No replay of ambiguous execution</li>
            <li>Shadow-only learned scheduling</li>
          </ul>
          <p className="muted">
            Connected invocation executes real Wasm; local identity, keys and
            payments remain mocks.
          </p>
        </Panel>
      </div>
    </>
  );
}
export function Activity() {
  const { api } = useWorkspace();
  const [source, setSource] = useState("all");
  const [failures, setFailures] = useState(false);
  const [before, setBefore] = useState(0);
  const [selectedLog, setSelectedLog] = useState<{
    id: string;
    code: string;
    text: string;
    truncated: boolean;
  } | null>(null);
  const logText = useRef<HTMLPreElement>(null);
  const logTrigger = useRef<HTMLButtonElement | null>(null);
  const logTable = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (selectedLog) logText.current?.focus();
  }, [selectedLog]);
  const state = useRead<
    Array<{
      ID: string;
      Code: string;
      At: number;
      Micros: number;
      Sequence: number;
      Logs?: unknown;
    }>
  >(
    `/v1/logs?before=${before}&failures=${failures ? 1 : 0}${api.mode === "walkthrough" ? `&source=${source}` : ""}`,
  );
  return (
    <Panel title="Execution activity" aside={<Badge>100 records / page</Badge>}>
      <p className="muted">
        Finite retention: at most 24 hours, possibly shorter by operator
        configuration. Guest logs are not invoice evidence. Unknown execution
        requires investigation.
      </p>
      <p className="notice">
        Use this retained sample to investigate an outcome. It is not the usage
        ledger, and an unknown result must not be replayed automatically.
      </p>
      <>
        {api.mode === "walkthrough" && (
          <label>
            Activity source
            <select
              value={source}
              onChange={(e) => {
                setSelectedLog(null);
                setSource(e.target.value);
                setBefore(0);
              }}
            >
              <option value="all">Manual + generated cohorts</option>
              <option value="manual">Manual invocations only</option>
            </select>
          </label>
        )}
      </>
      <label className="check-label">
        <input
          type="checkbox"
          checked={failures}
          onChange={(e) => {
            setSelectedLog(null);
            setFailures(e.target.checked);
            setBefore(0);
          }}
        />
        Failures only
      </label>
      {selectedLog && (
        <section className="activity-log" aria-label="Selected invocation log">
          <div className="panel-head">
            <h3>Log: {selectedLog.id}</h3>
            <button
              className="secondary"
              onClick={() => {
                setSelectedLog(null);
                if (logTrigger.current?.isConnected) logTrigger.current.focus();
                else logTable.current?.focus();
              }}
            >
              Close log
            </button>
          </div>
          <p>
            Outcome: {selectedLog.code}. Captured when opened; the activity feed
            continues updating.
          </p>
          <pre ref={logText} tabIndex={0} aria-label="Response text">
            {selectedLog.text}
          </pre>
          {selectedLog.truncated && <p>Showing the first 8,192 characters.</p>}
        </section>
      )}
      <ReadState state={state} />
      {state.value?.length ? (
        <div
          ref={logTable}
          className="table-wrap"
          tabIndex={0}
          role="region"
          aria-label="Scrollable table"
        >
          <table>
            <thead>
              <tr>
                <th>Invocation</th>
                <th>Outcome</th>
                <th>Measured time</th>
                <th>Logs</th>
              </tr>
            </thead>
            <tbody>
              {state.value.slice(0, 100).map((r) => (
                <tr key={r.Sequence}>
                  <td>{r.ID}</td>
                  <td>
                    <Badge tone={r.Code === "succeeded" ? "positive" : "amber"}>
                      {r.Code}
                    </Badge>
                  </td>
                  <td>{(r.Micros / 1000).toFixed(2)} ms</td>
                  <td>
                    <button
                      className="quiet"
                      onClick={(event) => {
                        logTrigger.current = event.currentTarget;
                        const text = typeof r.Logs === "string" ? r.Logs : "";
                        setSelectedLog({
                          id: r.ID,
                          code: r.Code,
                          text:
                            typeof r.Logs !== "string" && r.Logs != null
                              ? "Log data unavailable for this record."
                              : text.length
                                ? text.slice(0, 8192)
                                : "No retained log text for this record.",
                          truncated: text.length > 8192,
                        });
                      }}
                    >
                      View log
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        !state.loading &&
        !state.error && (
          <div className="empty">No retained records in this page.</div>
        )
      )}
      <div className="actions">
        <button
          className="secondary"
          onClick={() => {
            setSelectedLog(null);
            setBefore(0);
          }}
        >
          Newest
        </button>
        <button
          className="secondary"
          disabled={!state.value?.length}
          onClick={() => {
            setSelectedLog(null);
            setBefore(state.value!.at(-1)!.Sequence);
          }}
        >
          Older records
        </button>
      </div>
    </Panel>
  );
}
export function UsageView() {
  const [after, setAfter] = useState(0);
  const usage = useRead<Usage>(`/v1/usage?after=${after}`);
  const invoice = useRead<Invoice>("/v1/billing");
  return (
    <>
      <p className="intro">
        Understand what counted. Mock count-based billing; no real payment
        collection.
      </p>
      <Panel
        title="Start with the durable ledger"
        aside={<Badge tone="positive">ACCOUNTING SOURCE</Badge>}
      >
        <p>
          Admitted, metered, unknown and reserved counts below come from the
          usage ledger. This is the accounting record for the local PoC.
        </p>
        <p className="muted">
          Activity logs and sampled telemetry help investigate behavior; they do
          not establish invoice charges. Unknown outcomes remain separate from
          completed, metered work.
        </p>
      </Panel>
      <div className="stats">
        <Stat
          label="Admitted"
          value={usage.value?.Admitted}
          loading={usage.loading}
        />
        <Stat
          label="Metered"
          value={usage.value?.Metered}
          loading={usage.loading}
        />
        <Stat
          label="Unknown / uncharged"
          value={usage.value?.Unknown}
          loading={usage.loading}
        />
        <Stat
          label="Reserved"
          value={usage.value?.Reserved}
          loading={usage.loading}
        />
      </div>
      <ReadState state={usage} />
      <div className="columns">
        <Panel
          title="Ledger events"
          aside={<Badge>AUTHORITATIVE COUNTS</Badge>}
        >
          {usage.value && (
            <>
              <p>
                Tariff: <code>{usage.value.Tariff}</code>
              </p>
              <Details value={usage.value} />
              <div className="actions">
                <button className="secondary" onClick={() => setAfter(0)}>
                  First page
                </button>
                <button
                  className="secondary"
                  disabled={!usage.value.Next || !usage.value.Events.length}
                  onClick={() => setAfter(usage.value!.Next)}
                >
                  Next events
                </button>
              </div>
              {usage.value.Events.length === 0 && (
                <p className="empty">
                  No ledger events are available in this page. Counts above are
                  the current ledger totals; an empty page is not an invoice
                  estimate.
                </p>
              )}
            </>
          )}
        </Panel>
        <Panel
          title="Invoice preview"
          aside={<Badge tone="amber">MOCK PAYMENT</Badge>}
        >
          <ReadState state={invoice} />
          {invoice.value === null && !invoice.loading && !invoice.error && (
            <p className="notice" role="status">
              No invoice snapshot was returned. Payment and entitlement state
              are unknown until a valid response is available.
            </p>
          )}
          {invoice.value && (
            <>
              <div className="invoice-total">
                {invoice.value.Due}
                <small> mock microcredits due</small>
              </div>
              <p>
                {invoice.value.Charges} charges − {invoice.value.Credits}{" "}
                credits
              </p>
              <Badge
                tone={invoice.value.State === "grace" ? "amber" : "positive"}
              >
                {invoice.value.State}
              </Badge>
              <p>Last entitlement sequence: {invoice.value.LastSequence}</p>
              <Details value={invoice.value} />
            </>
          )}
        </Panel>
      </div>
      <DataPanel
        title="Budget ceilings"
        path="/v1/budgets"
        note="Count limits include conservative reservations. They are not cloud spend estimates or invoice evidence."
      />
      <Panel title="Billing controls">
        <Operations group="usage" />
      </Panel>
    </>
  );
}
export function Regions() {
  return (
    <>
      <Panel title="Inspect delivery readiness">
        <p>
          Start with a release’s replica readiness, then inspect residency or
          prepare and route only when the current state supports that action.
        </p>
        <p className="notice">
          Readiness, accepted state, routing generation and expiry are separate
          facts. Unknown or stale never means healthy. Walkthrough region names
          and failures are synthetic; local VM regions do not prove geographic
          deployment, uptime or production qualification.
        </p>
      </Panel>
      <Panel title="Regional delivery">
        <Operations group="regions" />
      </Panel>
      <Panel title="Worker & actor inspection">
        <Badge>Unavailable in customer API</Badge>
        <p>
          General worker health and actor mailbox inspection are not exposed.
          Worker snapshots require mutual TLS and scoped credentials. Use the
          operator’s Phase11/13 runbooks; the browser cannot bypass this
          boundary.
        </p>
      </Panel>
    </>
  );
}
export function Models() {
  const { api } = useWorkspace();
  return (
    <>
      {api.mode === "connected" && (
        <section className="model-hero">
          <div className="model-copy">
            <Badge tone="positive">WASM INFERENCE · CPU ONLY</Badge>
            <h2>
              Small model.
              <br />
              <span>Clear boundaries.</span>
            </h2>
            <p>
              Ship a reproducible sensor model as an immutable release input.
              Follow each prediction from validated bytes to an isolated guest.
            </p>
            <a className="button" href="#functions">
              Deploy model artifacts <span aria-hidden="true">↗</span>
            </a>
            <div className="model-tags">
              <span>Versioned bundle</span>
              <span>Fresh guest state</span>
              <span>No outbound network</span>
            </div>
          </div>
          <div
            className="model-blueprint"
            aria-label="Inference architecture: named sensor features flow through a release-bound Wasm model to a probability and anomaly flag"
          >
            <div className="blueprint-label">RELEASE-BOUND INFERENCE</div>
            <div className="blueprint-node">
              <span className="node-number">01</span>
              <div>
                <strong>Sensor features</strong>
                <small>Temperature · vibration · pressure</small>
              </div>
            </div>
            <div className="blueprint-connector" aria-hidden="true">
              ↓
            </div>
            <div className="blueprint-node emphasis">
              <span className="node-number">02</span>
              <div>
                <strong>Isolated Wasm model</strong>
                <small>Code + model + config, one release</small>
              </div>
            </div>
            <div className="blueprint-connector" aria-hidden="true">
              ↓
            </div>
            <div className="blueprint-node">
              <span className="node-number">03</span>
              <div>
                <strong>Bounded prediction</strong>
                <small>Probability + anomaly flag</small>
              </div>
            </div>
            <p>Architecture illustration · not live telemetry</p>
          </div>
        </section>
      )}
      <div className="section-heading">
        <div>
          <h2>Inference and scheduling are different questions.</h2>
        </div>
        <Badge tone="amber">SCHEDULING: SHADOW ONLY</Badge>
      </div>
      <div className="columns">
        <DataPanel
          title="Model observations"
          path="/v1/model-metrics"
          note="Current bounded telemetry is not an offline quality evaluation."
        />
        <DataPanel
          title="Scheduling policy"
          path="/v1/policy-shadow"
          note="SHADOW ONLY: predictions do not control live placement or prewarming."
        />
      </div>
      <Panel title="From experiment to reproducible evidence">
        <p>
          Build with <code>make fixture</code> and follow the Phase09 model card
          and golden vectors. Application classification and scheduling policy
          are different experiments.
        </p>
        <p>
          Live evaluation reports are unavailable. Versioned evidence lives in{" "}
          <code>docs/evidence/phase-09.md</code> and{" "}
          <code>docs/evidence/phase-10.md</code>, with dataset provenance,
          holdout results and synthetic-data limitations.
        </p>
        <p className="muted">
          No GPU or arbitrary ONNX upload support. Customer payloads are not
          silently used for training. These local observations and the
          deterministic walkthrough do not establish production model quality.
        </p>
      </Panel>
    </>
  );
}
export function Settings({
  mode,
  scope,
  tenant,
  onScope,
  onTenant,
}: {
  mode: string;
  scope: string;
  tenant: string;
  onScope: (s: string) => void;
  onTenant: (s: string) => void;
}) {
  const { api, expired } = useWorkspace();
  const projects = useRead<string[]>("/v1/projects");
  const action = useAction();
  return (
    <>
      <Panel title="Session & scope">
        <p>
          Organization/project changes clear forms, results, tokens and
          in-flight work. Connected scope changes require a fresh sign-in to
          prevent accidental authority reuse.
        </p>
        {mode === "walkthrough" ? (
          <div className="columns">
            <label>
              Organization
              <select value={tenant} onChange={(e) => onTenant(e.target.value)}>
                <option>demo-orbit</option>
                <option>demo-lab</option>
              </select>
            </label>
            <label>
              Project
              <select value={scope} onChange={(e) => onScope(e.target.value)}>
                {(projects.value ?? ["default", "sandbox"]).map((p) => (
                  <option key={p}>{p}</option>
                ))}
              </select>
            </label>
          </div>
        ) : (
          <button className="secondary" onClick={expired}>
            Switch organization or project
          </button>
        )}
        <button
          className="secondary"
          disabled={action.busy}
          onClick={() =>
            void action.run(async (signal) => {
              try {
                return await api.request("/v1/me", { signal });
              } catch (e) {
                expired();
                throw e;
              }
            })
          }
        >
          Revalidate session
        </button>
        <Feedback action={action} />
      </Panel>
      <div className="columns">
        <DataPanel
          title="Available organizations"
          path="/v1/organizations"
          note="Provider credentials required; scoped keys cannot enumerate organizations."
        />
        <DataPanel title="Projects" path="/v1/projects" />
      </div>
      <Panel title="Workspace controls">
        <p>
          Review each operation’s scope and effect before submission. Secret
          values are write-only and cleared after submission; issued tokens stay
          in memory until forgotten. Local identity and key providers are mocks.
        </p>
        <Operations group="settings" />
      </Panel>
    </>
  );
}
export function Help() {
  return (
    <>
      <DataPanel title="Service status" path="/v1/status" />
      <Panel title="Operator support & local use">
        <p>
          Contact the operator who supplied this private demo for support,
          incident updates or abuse reports. No staffed public service or SLA is
          configured.
        </p>
        <p>
          Use workloads you control. Do not upload personal or third-party
          confidential data. Guest outbound networking is disabled.
          Guest-written logs may contain guest data; they have finite retention.
          Minimal pseudonymous accounting is retained after deletion for
          reconciliation.
        </p>
        <p>
          Global admission stop uses a separate operator credential and{" "}
          <code>/operator/emergency</code>. Follow{" "}
          <code>docs/runbooks/phase13-operations.md</code>; no global operator
          secret belongs in this console.
        </p>
      </Panel>
      <Panel title="Portfolio evidence">
        <div className="columns">
          <div>
            <h3>Built from first principles</h3>
            <p>
              Bounded local actors, explicit remote failure semantics, immutable
              deployments and a durable usage ledger.
            </p>
          </div>
          <div>
            <h3>Measured with limits</h3>
            <p>
              Linux execution, recovery drills, trained sensor inference and
              shadow policy experiments. Simulation is not geographic or
              production evidence.
            </p>
          </div>
        </div>
        <p>
          Read <code>docs/runbooks/phase14-console.md</code> for the
          walkthrough, startup, reset and exact evidence links. Real providers,
          external review, paid beta and production launch remain deferred.
        </p>
      </Panel>
    </>
  );
}
