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
import { operations, type Operation } from "./catalog";
const demoDefaults: Record<string, Record<string, string>> = {
  "inspect-release": { ":release": "sensor-v1" },
  "inspect-artifact": { ":artifact": "sensor-code" },
  regions: { ":release": "sensor-v1" },
  residency: { ":endpoint": "sensor-edge", Home: "bom", Failover: "blr" },
  prepare: { ":release": "sensor-v1", ":region": "blr" },
  traffic: { ":endpoint": "sensor-edge", Release: "sensor-v1", Expected: "1" },
  project: { ID: "experiments" },
  member: { Subject: "demo-analyst" },
  secret: { ID: "demo-secret-v1" },
  token: { Resource: "sensor-edge" },
};
export function OperationForm({ op }: { op: Operation }) {
  const { api, principal, expired } = useWorkspace();
  const [values, setValues] = useState<Record<string, string>>(() =>
    Object.fromEntries(
      op.fields.map((f) => [
        f.name,
        api.mode === "walkthrough"
          ? (demoDefaults[op.id]?.[f.name] ?? f.value ?? "")
          : (f.value ?? ""),
      ]),
    ),
  );
  const [confirm, setConfirm] = useState("");
  const [issued, setIssued] = useState("");
  const action = useAction();
  const allowed =
    op.method === "GET" ||
    principal?.Role === "developer" ||
    principal?.Role === "owner";
  const adminAllowed =
    !op.admin || (principal?.Role === "owner" && principal.TenantAdmin);
  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setIssued("");
    const captured = { ...values };
    if (op.secret)
      setValues((v) => ({
        ...v,
        ...Object.fromEntries(
          op.fields
            .filter((f) => f.type === "password")
            .map((f) => [f.name, ""]),
        ),
      }));
    await action.run(async (signal) => {
      let path = op.route;
      const body: Record<string, unknown> = {};
      for (const field of op.fields) {
        const v = captured[field.name];
        if (field.name.startsWith(":")) {
          path = path.replace(field.name, resource(v));
          continue;
        }
        if (field.optional && !v) continue;
        body[field.name] =
          field.type === "number"
            ? Number(v)
            : field.type === "checkbox"
              ? v === "true"
              : field.name === "Secrets"
                ? v.split(",").map((s) => resource(s.trim()))
                : v;
      }
      if (op.id === "export")
        path += `?section=${encodeURIComponent(captured.Section)}&after=${Number(captured.After)}`;
      if (op.id === "payment")
        body.At =
          api.mode === "walkthrough"
            ? 1791072000
            : Math.floor(Date.now() / 1000);
      const result = await api.request<unknown>(path, {
        method: op.method,
        body,
        signal,
      });
      if (op.id === "token" || op.id === "rotate") {
        setIssued((result as { token: string }).token);
        return { Status: "Token issued; value is excluded from diagnostics." };
      }
      if (
        api.mode === "connected" &&
        ["delete-project", "delete-tenant", "suspend"].includes(op.id)
      ) {
        expired();
        return null;
      }
      return result;
    });
  }
  return (
    <details className="operation">
      <summary>
        {op.title}
        <span>{op.method === "GET" ? "Inspect" : "Configure"} →</span>
      </summary>
      <p className="muted">{op.description}</p>
      <form onSubmit={submit}>
        {op.fields.map((f) => (
          <label key={f.name}>
            {f.label}
            {f.optional && " (optional)"}
            {f.choices ? (
              <select
                value={values[f.name]}
                onChange={(e) =>
                  setValues({ ...values, [f.name]: e.target.value })
                }
              >
                {f.choices.map((c) => (
                  <option key={c}>{c}</option>
                ))}
              </select>
            ) : f.type === "textarea" ? (
              <textarea
                rows={3}
                required={!f.optional}
                value={values[f.name]}
                onChange={(e) =>
                  setValues({ ...values, [f.name]: e.target.value })
                }
              />
            ) : f.type === "checkbox" ? (
              <input
                type="checkbox"
                checked={values[f.name] === "true"}
                onChange={(e) =>
                  setValues({ ...values, [f.name]: String(e.target.checked) })
                }
              />
            ) : (
              <input
                required={!f.optional}
                type={f.type ?? "text"}
                autoComplete="off"
                value={values[f.name]}
                onChange={(e) =>
                  setValues({ ...values, [f.name]: e.target.value })
                }
              />
            )}
          </label>
        ))}
        {op.dangerous && (
          <label>
            Type DELETE to confirm
            <input
              value={confirm}
              onChange={(e) => setConfirm(e.target.value)}
              autoComplete="off"
            />
          </label>
        )}
        <button
          className={op.dangerous ? "danger" : ""}
          disabled={
            action.busy ||
            !allowed ||
            !adminAllowed ||
            (op.dangerous && confirm !== "DELETE")
          }
        >
          {op.title}
        </button>
        {(!allowed || !adminAllowed) && (
          <p className="alert">
            Your role does not allow this operation. The backend enforces
            authorization.
          </p>
        )}
      </form>
      {issued && (
        <label>
          Issued token (memory only)
          <input type="password" value={issued} readOnly autoComplete="off" />
          <button className="quiet" onClick={() => setIssued("")}>
            Forget issued token
          </button>
        </label>
      )}
      <Feedback action={action} />
    </details>
  );
}
export function Operations({
  group,
  only,
}: {
  group: string;
  only?: string[];
}) {
  const items = operations[group]?.filter(
    (op) => !only || only.includes(op.id),
  );
  return (
    <div>
      {items?.map((op) => (
        <OperationForm key={op.id} op={op} />
      ))}
    </div>
  );
}
