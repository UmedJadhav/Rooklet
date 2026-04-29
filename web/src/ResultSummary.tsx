import React from "react";
// Render only known public scalar fields; never inject HTML, URLs, or headers.
export function ResultSummary({ value }: { value: unknown }) {
  if (Array.isArray(value)) {
    if (!value.length)
      return (
        <p className="muted">
          No records available in this scope/window. This is not a healthy-state
          assertion.
        </p>
      );
    const rows = value.slice(0, 100) as Record<string, unknown>[];
    if (rows[0] && typeof rows[0] === "object" && "Region" in rows[0])
      return (
        <div
          className="table-wrap"
          tabIndex={0}
          role="region"
          aria-label="Scrollable table"
        >
          <table aria-label="Regional readiness">
            <thead>
              <tr>
                <th>Region</th>
                <th>Readiness</th>
                <th>Accepted</th>
                <th>Stable</th>
                <th>Candidate</th>
                <th>Traffic %</th>
                <th>Generation</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r, i) => (
                <tr key={i}>
                  <td>{String(r.Region)}</td>
                  <td>
                    {String(r.State)}
                    {r.Failure ? ` · ${r.Failure}` : ""}
                  </td>
                  <td>{r.Accepted ? "Yes" : "No"}</td>
                  <td>{String(r.Stable || "None")}</td>
                  <td>{String(r.Candidate || "None")}</td>
                  <td>{String(r.Percent)}</td>
                  <td>{String(r.RoutingGeneration)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="muted">
            Readiness expires; inspect ReadyUntil in the response. Synthetic
            timestamps belong to the fixed walkthrough clock.
          </p>
        </div>
      );
    if (
      rows[0] &&
      typeof rows[0] === "object" &&
      "Digest" in rows[0] &&
      typeof rows[0] === "object" &&
      "Accepted" in rows[0]
    )
      return (
        <div
          className="table-wrap"
          tabIndex={0}
          role="region"
          aria-label="Scrollable table"
        >
          <table aria-label="Model observations">
            <thead>
              <tr>
                <th>Model digest</th>
                <th>Accepted</th>
                <th>Rejected</th>
                <th>Anomalies</th>
                <th>Investigation</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r, i) => (
                <tr key={i}>
                  <td>{String(r.Digest).slice(0, 16)}…</td>
                  <td>{String(r.Accepted)}</td>
                  <td>{String(r.Rejected)}</td>
                  <td>{String(r.Anomalies)}</td>
                  <td>
                    {r.DriftInvestigation
                      ? "Review drift"
                      : "No flag in this window"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    if (rows[0] && typeof rows[0] === "object" && "decision" in rows[0])
      return (
        <div>
          <p>
            <strong>
              {rows.length} shadow{" "}
              {rows.length === 1 ? "observation" : "observations"}
            </strong>{" "}
            · no live scheduling changes
          </p>
          <p>
            Latest model:{" "}
            <code>{String(rows[0].model_digest).slice(0, 16)}…</code>
          </p>
          <p>
            Latest cache: {rows[0].cache_hit ? "hit" : "miss"} · execution:{" "}
            {rows[0].success ? "succeeded" : "failed"}
          </p>
        </div>
      );
    return null;
  }
  if (!value || typeof value !== "object") return null;
  const v = value as Record<string, unknown>;
  if (typeof v.Status === "number") {
    let body = "";
    try {
      if (typeof v.Body === "string")
        body = new TextDecoder().decode(
          Uint8Array.from(atob(v.Body), (c) => c.charCodeAt(0)),
        );
    } catch {
      body = "Binary response; inspect encoded bytes.";
    }
    return (
      <div className="response-summary">
        <h3>Guest response · HTTP {v.Status}</h3>
        <p>
          {body
            ? "Response body (plain text, bounded preview)"
            : "Empty response body"}
        </p>
        {body && (
          <pre tabIndex={0} aria-label="Response text">
            {body.slice(0, 8192)}
          </pre>
        )}
      </div>
    );
  }
  const fields = [
    "State",
    "Failure",
    "Generation",
    "Release",
    "Metered",
    "Unknown",
    "Reserved",
    "Charges",
    "Credits",
    "Due",
    "LastSequence",
    "AdmissionStopped",
    "MockPayments",
    "LogRetentionSeconds",
    "Status",
  ];
  const entries = fields.filter((key) => key in v);
  return entries.length ? (
    <dl className="result-facts">
      {entries.map((key) => (
        <div key={key}>
          <dt>{key.replace(/([a-z])([A-Z])/g, "$1 $2")}</dt>
          <dd>{String(v[key])}</dd>
        </div>
      ))}
    </dl>
  ) : null;
}
