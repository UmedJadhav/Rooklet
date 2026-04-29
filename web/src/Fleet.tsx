import {
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
  type PointerEvent,
  type MouseEvent,
} from "react";
import { Walkthrough } from "./demo";
import {
  aggregate,
  disturbances,
  sites,
  workloads,
  timeLabel,
  type Disturbance,
  type Reading,
  type Simulation,
  type Snapshot,
} from "./simulation";
import { Badge, Panel, useWorkspace } from "./ui";

const fmt = (n: number) =>
  new Intl.NumberFormat("en-IN", { maximumFractionDigits: 1 }).format(n);
const labels = {
  rps: "Requests / second",
  p50: "p50 latency · ms",
  p95: "p95 latency · ms",
  p99: "p99 latency · ms",
  cpu: "CPU · %",
  memory: "Memory · %",
  queue: "Queued work",
  errors: "Error rate · %",
  cache: "Cache hits · %",
  cold: "Cold starts · %",
  lag: "Replication lag · s",
  drift: "Feature drift · PSI",
};
type Metric = keyof typeof labels;
function SimulationClock({ sim, state }: { sim: Simulation; state: Snapshot }) {
  useEffect(() => {
    if (!state.playing) return;
    const timer = setInterval(() => {
      if (!document.hidden) sim.pulse();
    }, 1500);
    return () => clearInterval(timer);
  }, [sim, state.playing]);
  return (
    <div className="fleet-clock">
      <div>
        <strong>INDIA · PRIVATE BARE METAL</strong>
        <span>
          Replay day {Math.floor(state.tick / 288) + 1} ·{" "}
          {timeLabel(state.tick)} · seed {sim.seed}
        </span>
      </div>
      <button onClick={() => sim.setPlaying(!state.playing)}>
        {state.playing ? "Pause simulation" : "Play simulation"}
      </button>
      <button className="secondary" onClick={() => sim.step()}>
        Step +5 min
      </button>
      <label>
        Replay speed
        <select
          value={state.speed}
          onChange={(e) => sim.setSpeed(Number(e.target.value))}
        >
          <option value={1}>5 min / tick</option>
          <option value={3}>15 min / tick</option>
          <option value={12}>1 hour / tick</option>
        </select>
      </label>
    </div>
  );
}
function Chart({
  state,
  region,
  fn,
  range,
  metric,
  anchorTick,
  selectedTick,
  selectedIncident,
  onSelectSample,
  chartRef,
}: {
  state: Snapshot;
  region: string;
  fn: string;
  range: number;
  metric: Metric;
  anchorTick: number | null;
  selectedTick: number | null;
  selectedIncident: Snapshot["incidents"][number] | null;
  onSelectSample: (tick: number) => void;
  chartRef: React.RefObject<HTMLElement | null>;
}) {
  const anchorIndex =
    anchorTick === null
      ? -1
      : state.history.findIndex((frame) => frame.tick === anchorTick);
  const end =
    anchorIndex < 0
      ? state.history.length
      : Math.min(state.history.length, anchorIndex + Math.ceil(range / 2));
  const start =
    anchorIndex < 0
      ? Math.max(0, state.history.length - range)
      : Math.max(0, end - range);
  const frames = state.history.slice(start, end);
  const points = frames.map((frame) => {
    const rows = frame.rows.filter(
      (r) =>
        (region === "all" || r.site === region) &&
        (fn === "all" || r.fn === fn),
    );
    const current = rows.filter((r) => r.freshness === "current");
    const valid = current.filter(
      (r) => !["p50", "p95", "p99"].includes(metric) || r.admitted > 0,
    );
    return {
      tick: frame.tick,
      value: valid.length ? aggregate(valid)[metric] : null,
      coverage: valid.length,
      currentCoverage: current.length,
      included: valid.length,
      stale: rows.filter((r) => r.freshness === "stale").length,
      missing: rows.filter((r) => r.freshness === "missing").length,
      total: rows.length,
    };
  });
  const requestedIndex =
    selectedTick === null
      ? points.length - 1
      : points.findIndex((sample) => sample.tick === selectedTick);
  const index = requestedIndex < 0 ? points.length - 1 : requestedIndex;
  const selected = points[index];
  const [hoverIndex, setHoverIndex] = useState<number | null>(null);
  const hovered = hoverIndex === null ? null : points[hoverIndex];
  const max = Math.max(1, ...points.map((p) => p.value ?? 0)) * 1.12;
  const unit =
    metric === "rps"
      ? "/s"
      : ["p50", "p95", "p99"].includes(metric)
        ? "ms"
        : ["cpu", "memory", "errors", "cache", "cold"].includes(metric)
          ? "%"
          : metric === "queue"
            ? "queued"
            : metric === "lag"
              ? "s"
              : "PSI";
  const coords = (i: number, v: number) =>
    `${40 + (i / Math.max(1, points.length - 1)) * 670},${180 - (v / max) * 150}`;
  // Break the line for missing/stale intervals; do not draw zero or carry forward a healthy reading.
  const paths: string[] = [];
  let segment = "";
  points.forEach((p, i) => {
    if (p.value === null) {
      if (segment) paths.push(segment);
      segment = "";
    } else segment += (segment ? " L" : "M") + coords(i, p.value);
  });
  if (segment) paths.push(segment);
  const indexAt = (
    event: PointerEvent<SVGSVGElement> | MouseEvent<SVGSVGElement>,
  ) => {
    const bounds = event.currentTarget.getBoundingClientRect();
    const x = ((event.clientX - bounds.left) / bounds.width) * 750;
    return Math.max(
      0,
      Math.min(
        points.length - 1,
        Math.round(((x - 40) / 670) * (points.length - 1)),
      ),
    );
  };
  return (
    <section
      className="fleet-chart"
      aria-label={labels[metric]}
      ref={chartRef}
      tabIndex={-1}
    >
      <div className="chart-heading">
        <h3>{labels[metric]}</h3>
        <span>
          {selected ? timeLabel(selected.tick) : ""} ·{" "}
          <strong>
            {selected?.value === null
              ? ["p50", "p95", "p99"].includes(metric)
                ? "No eligible current samples"
                : "No current telemetry"
              : fmt(selected?.value ?? 0)}
          </strong>
          {selected?.value !== null && " " + unit}
        </span>
      </div>
      <p className="chart-scale">
        Scale: 0–{fmt(max)} · {labels[metric]}
      </p>
      <svg
        viewBox="0 0 750 220"
        role="img"
        onPointerMove={(event) => {
          if (event.pointerType === "mouse" || event.pointerType === "pen") {
            const next = indexAt(event);
            setHoverIndex((previous) => (previous === next ? previous : next));
          }
        }}
        onPointerLeave={() => setHoverIndex(null)}
        onClick={(event) => {
          const sample = points[indexAt(event)];
          if (sample) onSelectSample(sample.tick);
        }}
        aria-label={`${labels[metric]} history. Use the sample slider or data table for precise values.`}
      >
        {[0, 0.5, 1].map((v) => (
          <g key={v}>
            <line
              x1="40"
              x2="710"
              y1={180 - v * 150}
              y2={180 - v * 150}
              className="chart-grid"
            />
            <text className="chart-axis-label" x="2" y={184 - v * 150}>
              {fmt(max * v)}
            </text>
          </g>
        ))}
        {selected && (
          <line
            x1={40 + (index / Math.max(1, points.length - 1)) * 670}
            x2={40 + (index / Math.max(1, points.length - 1)) * 670}
            y1="30"
            y2="180"
            className="chart-cursor"
          />
        )}
        {hovered && (
          <line
            x1={40 + (hoverIndex! / Math.max(1, points.length - 1)) * 670}
            x2={40 + (hoverIndex! / Math.max(1, points.length - 1)) * 670}
            y1="30"
            y2="180"
            className="chart-hover-cursor"
          />
        )}
        {paths.map((d, i) => (
          <path key={i} d={d} className="chart-line" />
        ))}
        {selected?.value !== null && selected && (
          <circle
            cx={40 + (index / Math.max(1, points.length - 1)) * 670}
            cy={180 - (selected.value / max) * 150}
            r="5"
            className="chart-point"
          />
        )}
        <text className="chart-axis-label" x="40" y="211">
          {points[0] ? timeLabel(points[0].tick) : ""}
        </text>
        <text className="chart-axis-label" x="640" y="211">
          {points.at(-1) ? timeLabel(points.at(-1)!.tick) : ""}
        </text>
      </svg>
      <p
        className="chart-hover-reading"
        aria-hidden="true"
        data-visible={Boolean(hovered)}
      >
        {hovered ? (
          <>
            {timeLabel(hovered.tick)} ·{" "}
            {hovered.value === null
              ? "Unavailable"
              : fmt(hovered.value) + " " + unit}
            {" · "}
            {hovered.coverage}/{hovered.total} current series · click to select
          </>
        ) : (
          "Select a sample from the chart"
        )}
      </p>
      <div className="chart-time-labels">
        <span>{points[0] ? timeLabel(points[0].tick) : ""}</span>
        <span>{points.at(-1) ? timeLabel(points.at(-1)!.tick) : ""}</span>
      </div>
      <label>
        Inspect sample
        <input
          type="range"
          min="0"
          max={Math.max(0, points.length - 1)}
          value={index}
          onChange={(e) => {
            const sample = points[Number(e.target.value)];
            if (sample) onSelectSample(sample.tick);
          }}
          aria-valuetext={
            (selected ? timeLabel(selected.tick) : "") +
            ": " +
            (selected?.value === null
              ? "unavailable"
              : fmt(selected?.value ?? 0) + " " + unit)
          }
        />
      </label>
      <div className="chart-selection" aria-live="polite" aria-atomic="true">
        <strong>Selected sample</strong>
        <span>
          {selected ? timeLabel(selected.tick) : "No sample available"}
        </span>
        <span>
          {selected?.value === null
            ? ["p50", "p95", "p99"].includes(metric)
              ? "No eligible current samples"
              : "No current telemetry"
            : fmt(selected?.value ?? 0) + " " + unit}
        </span>
        <span>
          {metric === "p50" || metric === "p95" || metric === "p99"
            ? "Eligible series coverage: "
            : "Current telemetry coverage: "}
          {selected?.coverage ?? 0}/{selected?.total ?? 0} series
        </span>
        {selected && selected.currentCoverage !== selected.coverage && (
          <span>
            Current telemetry: {selected.currentCoverage}/{selected.total}{" "}
            series
          </span>
        )}
        {selected && (selected.stale > 0 || selected.missing > 0) && (
          <span>
            Excluded from the line: {selected.stale} stale, {selected.missing}{" "}
            missing
          </span>
        )}
        {selected?.value !== null &&
          selected &&
          selected.included < selected.coverage && (
            <span>
              {selected.coverage - selected.included} current series excluded:
              no admitted samples
            </span>
          )}
        {selectedIncident && selected && (
          <p className="chart-incident-context" key={selectedIncident.id}>
            Incident {selectedIncident.id} records{" "}
            {disturbances[selectedIncident.kind]} at {selectedIncident.site} /{" "}
            {selectedIncident.fn}, beginning {timeLabel(selectedIncident.start)}
            .
            {selected.tick === selectedIncident.start
              ? " This sample coincides with the recorded start; timing alone does not establish cause."
              : " The selected sample and incident are contextual evidence; timing alone does not establish cause."}
          </p>
        )}
        <p className="muted">
          Latency lines show admission-weighted per-series percentiles, not a
          fleet-wide percentile. Stale and missing telemetry remain gaps.
        </p>
      </div>
      <details>
        <summary>Chart data table</summary>
        <div
          className="table-wrap fleet-table"
          tabIndex={0}
          role="region"
          aria-label="Chart sample values"
        >
          <table>
            <thead>
              <tr>
                <th>IST time</th>
                <th>{labels[metric]}</th>
                <th>Eligible / expected</th>
              </tr>
            </thead>
            <tbody>
              {points.map((p) => (
                <tr key={p.tick}>
                  <td>{timeLabel(p.tick)}</td>
                  <td>
                    {p.value === null
                      ? "Unavailable"
                      : fmt(p.value) + " " + unit}
                  </td>
                  <td>
                    {p.coverage}/{p.total}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </section>
  );
}
function Incidents({
  state,
  sim,
  region,
  fn,
  selectedIncidentId,
  onSelectIncident,
}: {
  state: Snapshot;
  sim: Simulation;
  region: string;
  fn: string;
  selectedIncidentId: number | null;
  onSelectIncident: (incident: Snapshot["incidents"][number]) => void;
}) {
  const [kind, setKind] = useState<Disturbance>("burst");
  const [site, setSite] = useState("bom"),
    [target, setTarget] = useState("checkout-guard");
  const incidents = state.incidents.filter(
    (i) =>
      (region === "all" || i.site === region) && (fn === "all" || i.fn === fn),
  );
  return (
    <Panel
      title="Incident laboratory"
      aside={<Badge tone="amber">SIMULATED FAULTS</Badge>}
    >
      <div className="fleet-filters">
        <label>
          Inject scenario
          <select
            value={kind}
            onChange={(e) => setKind(e.target.value as Disturbance)}
          >
            {Object.entries(disturbances).map(([k, v]) => (
              <option key={k} value={k}>
                {v}
              </option>
            ))}
          </select>
        </label>
        <label>
          Target datacenter
          <select value={site} onChange={(e) => setSite(e.target.value)}>
            {sites.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          Target workload
          <select value={target} onChange={(e) => setTarget(e.target.value)}>
            {state.workloads.map((w) => (
              <option key={w.id}>{w.id}</option>
            ))}
          </select>
        </label>
        <button onClick={() => sim.inject(kind, site, target)}>
          Inject incident
        </button>
      </div>
      <p>
        Injection advances five minutes. Network, outage, saturation and
        telemetry faults affect the whole site; burst, quota, canary and drift
        target a workload. Payment affects the fleet account. Recover
        explicitly; unknown reservations stay unresolved.
      </p>
      <div className="incident-list">
        {[...incidents].reverse().map((i) => (
          <article
            key={i.id}
            className={i.id === selectedIncidentId ? "selected" : ""}
          >
            <div>
              <strong>{disturbances[i.kind]}</strong>
              <p>
                {i.site} / {i.fn} · began {timeLabel(i.start)} ·{" "}
                {i.end !== undefined
                  ? `recovered ${timeLabel(i.end)}`
                  : "active"}
              </p>
              <button
                className="secondary incident-inspect"
                aria-pressed={i.id === selectedIncidentId}
                onClick={() => onSelectIncident(i)}
              >
                {i.id === selectedIncidentId
                  ? "Inspecting in chart"
                  : "Inspect in chart"}
              </button>
            </div>
            <div className="actions">
              {i.end === undefined && (
                <>
                  <button
                    className="secondary"
                    disabled={i.acknowledged}
                    onClick={() => sim.acknowledge(i.id)}
                  >
                    {i.acknowledged ? "Acknowledged" : "Acknowledge"}
                  </button>
                  <button onClick={() => sim.resolve(i.id)}>
                    Recover incident {i.id}
                  </button>
                </>
              )}
            </div>
          </article>
        ))}
      </div>
      <details className="operator-timeline">
        <summary>
          Operator timeline ({state.events.length}/120 retained)
        </summary>
        <ol>
          {state.events.map((e, i) => (
            <li key={i}>
              <time>{timeLabel(e.tick)}</time>
              <span>{e.message}</span>
            </li>
          ))}
        </ol>
      </details>
    </Panel>
  );
}
function FleetTopology({
  state,
  sim,
  region,
  onRegion,
}: {
  state: Snapshot;
  sim: Simulation;
  region: string;
  onRegion: (s: string) => void;
}) {
  const [node, setNode] = useState("bom-r01-n01");
  const site = sites.find((s) => s.id === region) ?? sites[0];
  const rows = state.history.at(-1)!.rows.filter((r) => r.site === site.id),
    current = rows.filter((r) => r.freshness === "current"),
    reading = aggregate(current),
    health = rows.every((r) => r.ready && r.freshness === "current");
  const nodeNames = Array.from(
    { length: site.nodes },
    (_, i) =>
      `${site.id}-r${String(Math.floor(i / 6) + 1).padStart(2, "0")}-n${String((i % 6) + 1).padStart(2, "0")}`,
  );
  const selected = nodeNames.includes(node) ? node : nodeNames[0];
  const drained = state.nodeDrains.includes(selected);
  return (
    <Panel title="Six fictional datacenters · owned hardware">
      <div className="fleet-topology">
        <div
          className="site-map"
          aria-label="Schematic Indian fleet topology, not a geographic scale map"
        >
          <svg viewBox="0 0 100 100" aria-hidden="true">
            {sites.slice(1).map((s) => (
              <line
                key={s.id}
                x1={sites[0].x}
                y1={sites[0].y}
                x2={s.x}
                y2={s.y}
              />
            ))}
          </svg>
          {sites.map((s) => (
            <button
              key={s.id}
              className={s.id === site.id ? "selected" : ""}
              style={{ left: s.x + "%", top: s.y + "%" }}
              onClick={() => onRegion(s.id)}
              aria-pressed={s.id === site.id}
            >
              {s.name}
              <small>
                {s.racks} racks · {s.nodes} nodes
              </small>
            </button>
          ))}
        </div>
        <div>
          <h3>
            {site.name} · {site.id.toUpperCase()}-01
          </h3>
          <Badge tone={health ? "positive" : "amber"}>
            {health ? "Ready" : "Drained / degraded"}
          </Badge>
          <p>
            {site.racks} racks · {site.nodes} nodes · {site.cores} physical
            cores · {fmt(site.memory)} GiB RAM · 25 GbE fabric (fictional
            inventory).
          </p>
          <p>
            {current.length
              ? `CPU ${fmt(reading.cpu)}% · memory ${fmt(reading.memory)}% · per-workload queues ${fmt(reading.queue)} · replication lag ${fmt(reading.lag)}s`
              : "Telemetry unavailable; no fresh hardware metrics"}
          </p>
          <button onClick={() => sim.control("drain", site.id)}>
            {state.drained.includes(site.id)
              ? "Restore datacenter"
              : "Drain datacenter"}
          </button>
          <label>
            Inspect rack / node
            <select value={selected} onChange={(e) => setNode(e.target.value)}>
              {nodeNames.map((n) => (
                <option key={n}>{n}</option>
              ))}
            </select>
          </label>
          <p>
            {selected} · 32 cores / 128 GiB ·{" "}
            {drained
              ? "node drained"
              : !current.length
                ? "telemetry unavailable"
                : !rows.some((r) => r.admitted > 0)
                  ? "no admitted samples / site unavailable"
                  : "serving"}{" "}
            ·{" "}
            {current.length ? (drained ? 0 : fmt(reading.cpu)) : "unavailable"}{" "}
            CPU% estimate
          </p>
          <button
            className="secondary"
            onClick={() => sim.control("node", selected)}
          >
            {drained ? "Restore node" : "Drain node"}
          </button>
          <p className="muted">
            Node load is a site-level estimate. Draining reduces available node
            capacity and raises pressure on the remainder.
          </p>
        </div>
      </div>
      <details>
        <summary>Actor and worker simulation</summary>
        <div
          className="table-wrap"
          tabIndex={0}
          role="region"
          aria-label="Synthetic actors"
        >
          <table>
            <thead>
              <tr>
                <th>Actor</th>
                <th>Mailbox / bound</th>
                <th>Supervisor</th>
                <th>State</th>
              </tr>
            </thead>
            <tbody>
              {["admission", "scheduler", "executor", "reconciler"].map(
                (a, i) => (
                  <tr key={a}>
                    <td>
                      {site.id}/{a}
                    </td>
                    <td>
                      {Math.min(1024, Math.round(reading.queue / (i + 1)))} /
                      1024
                    </td>
                    <td>{site.id}/root</td>
                    <td>{health ? "running" : "degraded"}</td>
                  </tr>
                ),
              )}
            </tbody>
          </table>
        </div>
        <p>
          UI-only actor model. Connected customer API does not expose these
          details.
        </p>
      </details>
    </Panel>
  );
}
function WorkloadControl({
  api,
  sim,
  state,
  fn,
}: {
  api: Walkthrough;
  sim: Simulation;
  state: Snapshot;
  fn: string;
}) {
  const target = fn === "all" ? "sensor-edge" : fn;
  const [percent, setPercent] = useState(25);
  const [rate, setRate] = useState(100);
  const [home, setHome] = useState("bom"),
    [failover, setFailover] = useState("blr");
  const [message, setMessage] = useState("");
  return (
    <Panel title={`Traffic experiment · ${target}`}>
      <p>
        {state.workloads.find((w) => w.id === target)?.name} · active{" "}
        {api.inventory().Endpoints.find((e) => e.ID === target)?.Active ||
          "unpublished"}{" "}
        · {state.canaries[target] ?? 0}% candidate traffic. Choose a workload in
        the shared filter to change the target.
      </p>
      <div className="fleet-filters">
        <label>
          Candidate percentage
          <input
            type="number"
            min="0"
            max="100"
            value={percent}
            onChange={(e) => setPercent(Number(e.target.value))}
          />
        </label>
        <button onClick={() => api.fleetCanary(target, percent)}>
          Apply canary split
        </button>
        <button
          className="secondary"
          onClick={() => api.fleetCanary(target, 0)}
        >
          Rollback simulated canary
        </button>
        <button
          className="secondary"
          onClick={() => sim.control("warm", target)}
        >
          {state.warm.includes(target) ? "Remove prewarm" : "Prewarm workload"}
        </button>
      </div>
      <div className="fleet-filters">
        <label>
          Generated request rate
          <input
            type="number"
            min="0"
            max="1000"
            value={rate}
            onChange={(e) => setRate(Number(e.target.value))}
          />
        </label>
        <button onClick={() => sim.control("traffic", target, rate)}>
          Set workload demand
        </button>
      </div>
      <p>
        Prewarming reduces cold starts. Candidate regression affects
        latency/errors in proportion to its traffic share. A healthy candidate
        alone does not invent failures.
      </p>
      <div className="fleet-filters">
        <label>
          Simulation home
          <select value={home} onChange={(e) => setHome(e.target.value)}>
            {sites.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          Simulation failover
          <select
            value={failover}
            onChange={(e) => setFailover(e.target.value)}
          >
            {sites.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </label>
        <button
          disabled={home === failover}
          onClick={() => {
            sim.residency(target, home, failover);
            setMessage(`Routing ${target}: ${home} → ${failover}`);
          }}
        >
          Apply residency policy
        </button>
        <button
          className="secondary"
          onClick={() => sim.control("replica", `${target}/${failover}`)}
        >
          Prepare failover replica
        </button>
      </div>
      <p role="status">{message}</p>
      <p>
        Configured:{" "}
        {state.policies[target]
          ? `${state.policies[target].home} → ${state.policies[target].failover}`
          : "all six sites"}
        . Prepared replicas:{" "}
        {state.replicas.filter((r) => r.startsWith(target + "/")).join(", ") ||
          "none added this session"}
        .
      </p>
    </Panel>
  );
}
function FleetBilling({ sim, state }: { sim: Simulation; state: Snapshot }) {
  const [cap, setCap] = useState(state.budget),
    [credit, setCredit] = useState(1000);
  return (
    <Panel title="Fleet replay accounting">
      <p>
        Exact admission events across all sites since replay start, including
        retained-history rolloff and manual invocations. Sampled telemetry never
        changes these counters. One completed invocation = one illustrative
        microcredit; no INR price or real invoice.
      </p>
      <div className="fleet-kpis">
        {Object.entries(state.totals).map(([k, v]) => (
          <div key={k}>
            <span>{k}</span>
            <strong>{fmt(v)}</strong>
          </div>
        ))}
      </div>
      <p>
        <strong>
          {fmt(Math.max(0, state.totals.metered - state.credits))} microcredits
          due
        </strong>{" "}
        · {fmt(state.credits)} credits · payment {state.payment}. Unknown
        reservations remain uncharged.
      </p>
      <div className="fleet-filters">
        <label>
          Fleet invocation ceiling
          <input
            type="number"
            min="0"
            value={cap}
            onChange={(e) => setCap(Number(e.target.value))}
          />
        </label>
        <button onClick={() => sim.control("budget", "fleet", cap)}>
          Apply fleet ceiling
        </button>
        <label>
          Illustrative credit
          <input
            type="number"
            min="0"
            value={credit}
            onChange={(e) => setCredit(Number(e.target.value))}
          />
        </label>
        <button onClick={() => sim.control("credit", "fleet", credit)}>
          Apply fleet credit
        </button>
      </div>
      <p>
        Manual source: {state.manual.metered} metered / {state.manual.unknown}{" "}
        unknown. Generated source: {state.totals.metered - state.manual.metered}{" "}
        metered.
      </p>
      <p>
        Current ceiling: {fmt(state.budget)}. Exhaustion rejects new work
        without charging it. Payment failures enter grace; recover the incident
        to return to active.
      </p>
    </Panel>
  );
}
function ModelLab({
  sim,
  state,
  fn,
}: {
  sim: Simulation;
  state: Snapshot;
  fn: string;
}) {
  const target =
    state.workloads.find((w) => w.id === fn && w.kind === "model")?.id ??
    "sensor-edge";
  const [temperature, setTemperature] = useState(40),
    [threshold, setThreshold] = useState(0.65),
    [score, setScore] = useState<number | null>(null);
  const rows = state.history.at(-1)!.rows.filter((r) => r.fn === target),
    drift = aggregate(rows).drift;
  const probability = 1 / (1 + Math.exp(-(temperature - 55) / 12 - drift * 3));
  return (
    <Panel title="Synthetic model evaluation laboratory">
      <p>
        {target} · drift PSI {fmt(drift)}. This illustrative scoring equation is
        not the trained model or measured quality. The connected path still uses
        actual Wasm and versioned evaluation evidence.
      </p>
      <div className="fleet-filters">
        <label>
          Sample temperature °C
          <input
            type="range"
            min="0"
            max="100"
            value={temperature}
            onChange={(e) => setTemperature(Number(e.target.value))}
          />
          {temperature}°C
        </label>
        <label>
          Decision threshold
          <input
            type="number"
            min="0"
            max="1"
            step=".05"
            value={threshold}
            onChange={(e) => setThreshold(Number(e.target.value))}
          />
        </label>
        <button onClick={() => setScore(probability)}>
          Score synthetic sample
        </button>
        <button
          className="secondary"
          onClick={() => sim.control("evaluate", target)}
        >
          Run simulated holdout
        </button>
      </div>
      {score !== null && (
        <p role="status">
          Probability {score.toFixed(3)} ·{" "}
          {score >= threshold ? "anomaly flagged" : "within threshold"} ·
          threshold {threshold}
        </p>
      )}
      <p>{state.evaluation}</p>
      <div className="score-bins" aria-label="Illustrative score distribution">
        {[0.1, 0.3, 0.5, 0.7, 0.9].map((v, i) => (
          <div key={v}>
            <span
              style={{
                height:
                  Math.max(8, 80 - Math.abs(v - (0.25 + drift)) * 180) + "px",
              }}
            />
            <small>{v.toFixed(1)}</small>
          </div>
        ))}
      </div>
      <p>
        Distribution shape follows modeled drift, not sampled predictions.
        Shadow scheduling remains observational: no learned control of live
        execution.
      </p>
    </Panel>
  );
}
export function Fleet({
  route,
  children,
}: {
  route: string;
  children: ReactNode;
}) {
  const { api } = useWorkspace();
  return api instanceof Walkthrough ? (
    <FleetView key="fleet" api={api} route={route}>
      {children}
    </FleetView>
  ) : (
    <>{children}</>
  );
}
function FleetView({
  api,
  route,
  children,
}: {
  api: Walkthrough;
  route: string;
  children: ReactNode;
}) {
  const sim = api.simulation,
    state = useSyncExternalStore(sim.subscribe, sim.getSnapshot);
  const { changed } = useWorkspace();
  useEffect(() => sim.subscribe(changed), [sim, changed]);
  const [region, setRegion] = useState("all"),
    [fn, setFn] = useState("all"),
    [range, setRange] = useState(72),
    [metric, setMetric] = useState<Metric>("rps"),
    [focusTick, setFocusTick] = useState<number | null>(null),
    [selectedTick, setSelectedTick] = useState<number | null>(null),
    [selectedIncidentId, setSelectedIncidentId] = useState<number | null>(null);
  const chartRef = useRef<HTMLElement>(null);
  const pendingInspection = useRef(false);
  useEffect(() => {
    if (!pendingInspection.current || !chartRef.current) return;
    pendingInspection.current = false;
    const frame = requestAnimationFrame(() => {
      chartRef.current?.scrollIntoView({ block: "start", behavior: "instant" });
      chartRef.current?.focus({ preventScroll: true });
    });
    return () => cancelAnimationFrame(frame);
  }, [route, selectedIncidentId]);
  const selectedIncident =
    state.incidents.find((incident) => incident.id === selectedIncidentId) ??
    null;
  const selectIncident = (incident: Snapshot["incidents"][number]) => {
    pendingInspection.current = true;
    if (selectedIncidentId === incident.id && route !== "help") {
      pendingInspection.current = false;
      requestAnimationFrame(() => {
        chartRef.current?.scrollIntoView({
          block: "start",
          behavior: "instant",
        });
        chartRef.current?.focus({ preventScroll: true });
      });
    }
    setSelectedIncidentId(incident.id);
    setRegion(incident.site);
    setFn(incident.fn);
    setFocusTick(incident.start);
    setSelectedTick(incident.start);
    if (route === "help") location.hash = "#overview";
  };
  const changeRegion = (site: string) => {
    setRegion(site);
    setSelectedIncidentId(null);
  };
  const changeWorkload = (workload: string) => {
    setFn(workload);
    setSelectedIncidentId(null);
  };
  const compact = route === "functions" || route === "activity";
  const [telemetryOpen, setTelemetryOpen] = useState(false);
  const rows = state.history
    .at(-1)!
    .rows.filter(
      (r) =>
        (region === "all" || r.site === region) &&
        (fn === "all" || r.fn === fn),
    );
  const current = rows.filter((r) => r.freshness === "current"),
    a = aggregate(current);
  return (
    <div
      className={`fleet${compact ? " fleet-compact" : ""}`}
      data-testid="fleet"
    >
      <div className="fleet-header">
        <SimulationClock sim={sim} state={state} />
        <p className="fleet-disclaimer">
          {compact
            ? "FICTIONAL FLEET · Synthetic replay, no live API calls. Optional fleet telemetry and controls follow this workflow."
            : "FICTIONAL FLEET · Illustrative synthetic distributions, hardware and economics. No commercial datacenter identities or real measurements. Paused by default; play advances only while this tab is visible. Reset demo restores the same seed and clears all controls."}
        </p>
      </div>
      {compact && <div className="workflow-primary">{children}</div>}
      <details
        className="fleet-exploration"
        open={compact ? telemetryOpen : true}
        onToggle={(event) => {
          if (compact) setTelemetryOpen(event.currentTarget.open);
        }}
      >
        <summary hidden={!compact}>
          Fleet telemetry and simulation controls
        </summary>
        <div className="fleet-exploration-content">
          {!["settings", "help"].includes(route) && (
            <div className="fleet-observations">
              <div className="fleet-filters">
                <label>
                  Datacenter filter
                  <select
                    value={region}
                    onChange={(e) => changeRegion(e.target.value)}
                  >
                    <option value="all">All India sites</option>
                    {sites.map((s) => (
                      <option key={s.id} value={s.id}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                </label>
                <label>
                  Workload filter
                  <select
                    value={fn}
                    onChange={(e) => changeWorkload(e.target.value)}
                  >
                    <option value="all">All workloads</option>
                    {state.workloads.map((w) => (
                      <option key={w.id}>{w.id}</option>
                    ))}
                  </select>
                </label>
                <label>
                  History range
                  <select
                    value={range}
                    onChange={(e) => setRange(Number(e.target.value))}
                  >
                    <option value={12}>Last hour</option>
                    <option value={72}>Last 6 hours</option>
                    <option value={288}>Last 24 hours</option>
                  </select>
                </label>
                <label>
                  Chart metric
                  <select
                    value={metric}
                    onChange={(e) => setMetric(e.target.value as Metric)}
                  >
                    {Object.entries(labels).map(([k, v]) => (
                      <option key={k} value={k}>
                        {v}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
              <div className="fleet-kpis">
                <div>
                  <span>Request rate</span>
                  <strong>
                    {current.length ? fmt(a.rps) : "—"}
                    <small>/s</small>
                  </strong>
                </div>
                <div>
                  <span>Mean series p95</span>
                  <strong>
                    {current.some((r) => r.admitted > 0) ? fmt(a.p95) : "—"}
                    <small>ms</small>
                  </strong>
                </div>
                <div>
                  <span>Error rate</span>
                  <strong>
                    {current.length ? fmt(a.errors) : "—"}
                    <small>%</small>
                  </strong>
                </div>
                <div>
                  <span>Telemetry coverage</span>
                  <strong>
                    {current.length}/{rows.length}
                  </strong>
                </div>
              </div>
              <Chart
                chartRef={chartRef}
                state={state}
                region={region}
                fn={fn}
                range={range}
                metric={metric}
                anchorTick={focusTick}
                selectedTick={selectedTick}
                selectedIncident={selectedIncident}
                onSelectSample={(tick) => {
                  setSelectedTick(tick);
                  setSelectedIncidentId(null);
                }}
              />
            </div>
          )}
          {(route === "overview" || route === "regions") && (
            <FleetTopology
              state={state}
              sim={sim}
              region={region}
              onRegion={changeRegion}
            />
          )}
          {(route === "functions" || route === "regions") && (
            <WorkloadControl api={api} sim={sim} state={state} fn={fn} />
          )}
          {route === "usage" && <FleetBilling sim={sim} state={state} />}
          {route === "models" && <ModelLab sim={sim} state={state} fn={fn} />}
          {route === "settings" && (
            <Panel title="Simulation resource inventory">
              <p>
                Known IDs below populate the existing operation forms. Mutations
                are held only in this session; secret values are never retained
                or exported.
              </p>
              <div
                className="table-wrap"
                tabIndex={0}
                role="region"
                aria-label="Resources"
              >
                <table>
                  <thead>
                    <tr>
                      <th>Function</th>
                      <th>Active release</th>
                      <th>Generation</th>
                    </tr>
                  </thead>
                  <tbody>
                    {api.inventory().Endpoints.map((e) => (
                      <tr key={e.ID}>
                        <td>{e.ID}</td>
                        <td>{e.Active || "Unpublished"}</td>
                        <td>{e.Generation}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <details>
                <summary>All resource metadata</summary>
                <pre tabIndex={0} aria-label="Demo resource inventory">
                  {JSON.stringify(api.inventory(), null, 2)}
                </pre>
              </details>
            </Panel>
          )}
          {route === "help" && (
            <Panel title="Operator rehearsal">
              <p>
                Stop synthetic admission across all sites and inspect zero
                admitted work and unchanged billing. Existing reservations
                remain unresolved. This button has no connected equivalent.
              </p>
              <button onClick={() => sim.control("stop", "fleet")}>
                {state.stopped
                  ? "Resume simulated admission"
                  : "Stop simulated admission"}
              </button>
              <p>
                Current admission: {state.stopped ? "stopped" : "open"}. Use the
                incident laboratory to acknowledge, investigate and recover
                faults.
              </p>
            </Panel>
          )}
          {(route === "activity" ||
            route === "help" ||
            route === "overview") && (
            <Incidents
              state={state}
              sim={sim}
              region={region}
              fn={fn}
              selectedIncidentId={selectedIncidentId}
              onSelectIncident={selectIncident}
            />
          )}
          {!["settings", "help"].includes(route) && (
            <details className="fleet-samples">
              <summary>
                Inspect current workload samples ({rows.length})
              </summary>
              <div
                className="table-wrap fleet-table"
                tabIndex={0}
                role="region"
                aria-label="Workload telemetry"
              >
                <table>
                  <thead>
                    <tr>
                      <th>Site / function</th>
                      <th>Telemetry</th>
                      <th>Requests</th>
                      <th>Admitted / metered / unknown / rejected</th>
                      <th>p50 / p95 / p99 ms</th>
                      <th>CPU / memory</th>
                      <th>Cache / cold</th>
                      <th>Ready</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((r) => (
                      <tr key={r.site + r.fn}>
                        <td>
                          <button
                            className="quiet"
                            onClick={() => {
                              changeRegion(r.site);
                              changeWorkload(r.fn);
                            }}
                          >
                            {r.site} / {r.fn}
                          </button>
                        </td>
                        <td>{r.freshness}</td>
                        <td>{fmt(r.requests)}</td>
                        <td>
                          {r.admitted} / {r.metered} / {r.unknown} /{" "}
                          {r.rejected}
                        </td>
                        <td>
                          {r.freshness === "current"
                            ? `${r.p50} / ${r.p95} / ${r.p99}`
                            : "Unavailable"}
                        </td>
                        <td>
                          {r.freshness === "current"
                            ? `${r.cpu}% / ${r.memory}%`
                            : "Unavailable"}
                        </td>
                        <td>
                          {r.freshness === "current"
                            ? `${r.cache}% / ${r.cold}%`
                            : "Unavailable"}
                        </td>
                        <td>
                          {r.freshness === "current"
                            ? r.ready
                              ? "ready"
                              : "degraded"
                            : "unknown"}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <p>
                Admission counts are exact simulator events even when the
                separate telemetry channel is stale or missing. Errors are
                modeled guest HTTP error responses (valid completions), remain
                terminal and metered; unknowns remain reserved.
              </p>
            </details>
          )}
        </div>
      </details>
      {!compact && (
        <>
          <header className="section-intro">
            <h2 className="lab-divider">Interactive API rehearsal</h2>
            <p className="muted">
              These forms share the simulated account, admission ceiling,
              credits, payment state and release resources above. Exact usage
              includes generated background events and manual invocations, with
              source counters available for inspection.
            </p>
          </header>{" "}
          {children}
        </>
      )}
    </div>
  );
}
