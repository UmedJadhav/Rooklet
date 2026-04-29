import { ResultSummary } from "./ResultSummary";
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
interface Workspace {
  api: Adapter;
  principal: Principal | null;
  refresh: number;
  changed: () => void;
  expired: () => void;
  endpoints: Endpoint[];
  endpointsLoading: boolean;
  endpointsError: string;
  select: string;
  setSelect: (s: string) => void;
  uncertain: (message: string) => void;
}
export const Context = createContext<Workspace>(null!);
export const useWorkspace = () => useContext(Context);
export function Badge({
  children,
  tone = "neutral",
}: {
  children: React.ReactNode;
  tone?: string;
}) {
  return <span className={`badge ${tone}`}>{children}</span>;
}
export function Panel({
  title,
  children,
  aside,
}: {
  title: string;
  children: React.ReactNode;
  aside?: React.ReactNode;
}) {
  return (
    <section className="panel">
      <div className="panel-head">
        <h2>{title}</h2>
        {aside}
      </div>
      {children}
    </section>
  );
}
export function Details({ value }: { value: unknown }) {
  return (
    <>
      <ResultSummary value={value} />
      <details className="details">
        <summary>Inspect response data</summary>
        <pre tabIndex={0} aria-label="Response text">
          {JSON.stringify(value, null, 2)?.slice(0, 32768) ??
            "No response body"}
        </pre>
      </details>
    </>
  );
}
export function useAction() {
  const { changed, uncertain } = useWorkspace();
  const controller = useRef<AbortController | null>(null);
  const mounted = useRef(true);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const [error, setError] = useState("");
  const [result, setResult] = useState<unknown>(undefined);
  useEffect(
    () => () => {
      mounted.current = false;
      controller.current?.abort();
    },
    [],
  );
  async function run(fn: (signal: AbortSignal) => Promise<unknown>) {
    if (controller.current) return;
    const c = new AbortController();
    controller.current = c;
    setBusy(true);
    setError("");
    setMessage("Working…");
    setResult(undefined);
    try {
      const value = await fn(c.signal);
      if (mounted.current) {
        setResult(value);
        setMessage("Completed. Inspect the response below.");
        changed();
      }
      return value;
    } catch (e) {
      const warning = e instanceof Error ? e.message : "Request failed";
      if (/unknown|timeout|cancel/i.test(warning)) uncertain(warning);
      if (mounted.current) {
        const text = e instanceof Error ? e.message : "Request failed";
        setError(
          text.includes("unknown") || text.includes("timeout")
            ? `${text}. Inspect endpoint, activity and usage before retrying. No automatic replay.`
            : text,
        );
        setMessage("");
      }
      return undefined;
    } finally {
      controller.current = null;
      if (mounted.current) setBusy(false);
    }
  }
  return {
    run,
    busy,
    message,
    error,
    result,
    setMessage,
    cancel: () => controller.current?.abort(),
  };
}
export function Feedback({ action }: { action: ReturnType<typeof useAction> }) {
  return (
    <>
      <div
        role="status"
        aria-live="polite"
        className={`feedback ${action.busy ? "pending" : ""}`}
      >
        {action.busy && <span className="spinner" aria-hidden="true" />}
        {action.message}
      </div>
      {action.error && (
        <div role="alert" className="alert error">
          {action.error}
        </div>
      )}
      {action.busy && (
        <button type="button" className="quiet" onClick={action.cancel}>
          Cancel wait
        </button>
      )}
      {action.result !== undefined && <Details value={action.result} />}
    </>
  );
}
export function useRead<T>(path: string) {
  const { api, refresh } = useWorkspace();
  const [value, setValue] = useState<T>();
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  useEffect(() => {
    const c = new AbortController();
    let active = true;
    setValue(undefined);
    setError("");
    setLoading(true);
    api
      .request<T>(path, { signal: c.signal })
      .then((v) => {
        if (active) setValue(v);
      })
      .catch((e) => {
        if (active) setError(e.message);
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
      c.abort();
    };
  }, [api, path, refresh]);
  return { value, error, loading };
}
export function ReadState({
  state,
}: {
  state: { loading: boolean; error: string };
}) {
  return (
    <>
      {state.loading && <Skeleton />}
      {state.error && (
        <p role="alert" className="alert">
          {state.error}
        </p>
      )}
    </>
  );
}
export function DataPanel({
  title,
  path,
  note,
}: {
  title: string;
  path: string;
  note?: string;
}) {
  const state = useRead<unknown>(path);
  return (
    <Panel title={title}>
      {note && <p className="muted">{note}</p>}
      <div className="data-region">
        <ReadState state={state} />
        {state.value !== undefined && !state.error && (
          <>
            {state.value === null ? (
              <p className="notice" role="status">
                The API returned no snapshot body. State is unknown; this is not
                an empty or healthy result.
              </p>
            ) : Array.isArray(state.value) && state.value.length > 0 ? (
              <p>
                {state.value.length}{" "}
                {state.value.length === 1 ? "record" : "records"} in this
                bounded page.
              </p>
            ) : (
              !Array.isArray(state.value) && (
                <p>Current API snapshot. Refresh explicitly to update.</p>
              )
            )}
            <Details value={state.value} />
          </>
        )}
      </div>
    </Panel>
  );
}
export function Stat({
  label,
  value,
  loading = false,
}: {
  label: string;
  value: unknown;
  loading?: boolean;
}) {
  return (
    <div className="stat">
      <span>{label}</span>
      {loading ? (
        <span
          className="skeleton skeleton-number"
          role="status"
          aria-label={`Loading ${label}`}
        />
      ) : (
        <strong>{value === undefined ? "—" : String(value)}</strong>
      )}
    </div>
  );
}
export function EndpointList() {
  const { endpoints, setSelect, endpointsLoading, endpointsError } =
    useWorkspace();
  if (endpointsLoading) return <Skeleton kind="table" />;
  if (endpointsError)
    return (
      <p role="alert" className="alert">
        {endpointsError}
      </p>
    );
  return endpoints.length ? (
    <div
      className="table-wrap"
      tabIndex={0}
      role="region"
      aria-label="Scrollable table"
    >
      <table>
        <thead>
          <tr>
            <th>Function</th>
            <th>Release</th>
            <th>Generation</th>
            <th>State</th>
          </tr>
        </thead>
        <tbody>
          {endpoints.slice(0, 100).map((e) => (
            <tr key={e.ID}>
              <td>
                <a href="#functions" onClick={() => setSelect(e.ID)}>
                  {e.ID}
                </a>
              </td>
              <td>{e.Active || "Not published"}</td>
              <td>{e.Generation}</td>
              <td>
                <Badge tone={e.Active ? "positive" : "neutral"}>
                  {e.Active ? "Active" : "Draft"}
                </Badge>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  ) : (
    <div className="empty">
      <h3>No functions in this page</h3>
      <p>
        Create an endpoint, upload an artifact, and publish an immutable
        release.
      </p>
    </div>
  );
}

export function Skeleton({ kind = "cards" }: { kind?: "cards" | "table" }) {
  return (
    <div
      className={`skeleton-group ${kind}`}
      role="status"
      aria-label="Loading current data"
    >
      <span className="sr-only">Loading current data…</span>
      <div className="skeleton skeleton-title" aria-hidden="true" />
      {[0, 1, 2].map((i) => (
        <div className="skeleton-row" key={i} aria-hidden="true">
          <span className="skeleton" />
          <span className="skeleton" />
          <span className="skeleton" />
        </div>
      ))}
    </div>
  );
}
export function Icon({ name }: { name: string }) {
  const paths: Record<string, React.ReactNode> = {
    overview: (
      <>
        <rect x="3" y="3" width="7" height="7" rx="1.5" />
        <rect x="14" y="3" width="7" height="7" rx="1.5" />
        <rect x="3" y="14" width="7" height="7" rx="1.5" />
        <rect x="14" y="14" width="7" height="7" rx="1.5" />
      </>
    ),
    functions: (
      <>
        <path d="m8 5-6 7 6 7m8-14 6 7-6 7M14 3l-4 18" />
      </>
    ),
    activity: <path d="M2 12h5l3-8 4 16 3-8h5" />,
    usage: (
      <>
        <rect x="3" y="5" width="18" height="15" rx="3" />
        <path d="M3 10h18M7 15h4" />
      </>
    ),
    regions: (
      <>
        <circle cx="12" cy="12" r="9" />
        <ellipse cx="12" cy="12" rx="4" ry="9" />
        <path d="M3 12h18" />
      </>
    ),
    models: (
      <>
        <path d="m12 2 9 5-9 5-9-5 9-5ZM3 12l9 5 9-5M3 17l9 5 9-5" />
      </>
    ),
    settings: (
      <>
        <path d="M4 7h16M4 17h16" />
        <circle cx="9" cy="7" r="3" />
        <circle cx="16" cy="17" r="3" />
      </>
    ),
    help: (
      <>
        <circle cx="12" cy="12" r="9" />
        <path d="M9 9a3 3 0 0 1 6 0c0 2-3 2-3 4m0 3v.1" />
      </>
    ),
  };
  return (
    <svg
      viewBox="0 0 24 24"
      width="20"
      height="20"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.7"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {paths[name] ?? paths.models}
    </svg>
  );
}
