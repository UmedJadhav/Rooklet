import { Fleet } from "./Fleet";
import { AppearanceControl } from "./Appearance";
import React, {
  createContext,
  useContext,
  useEffect,
  useRef,
  useState,
} from "react";
import { createRoot } from "react-dom/client";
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
import { Walkthrough, scenarios, type Scenario } from "./demo";

import "./tokens.css";
import "./style.css";
import "./theme.css";
import "./fleet.css";
import "./layout.css";
const routes = [
  ["overview", "Overview", "◈"],
  ["functions", "Functions", "⌘"],
  ["activity", "Activity", "≋"],
  ["usage", "Usage & billing", "▤"],
  ["regions", "Regions", "◎"],
  ["models", "Models & policy", "◇"],
  ["settings", "Settings", "⚙"],
  ["help", "Help & evidence", "?"],
] as const;
type Route = (typeof routes)[number][0];
import {
  Icon,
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
import { Functions } from "./Functions";
import { Guide } from "./Guide";
import {
  Overview,
  Activity,
  UsageView,
  Regions,
  Models,
  Settings,
  Help,
} from "./screens";
function App() {
  const [mode, setMode] = useState<"walkthrough" | "connected">("walkthrough");
  const [scenario, setScenario] = useState<Scenario>("success");
  const [epoch, setEpoch] = useState(0);
  const [session, setSession] = useState<Session | null>(null);
  const [scope, setScope] = useState("default");
  const [tenant, setTenant] = useState("demo-orbit");
  const reset = () => {
    setSession(null);
    setScope("default");
    setTenant("demo-orbit");
    setEpoch((n) => n + 1);
  };
  return (
    <>
      <div className={`modebar ${mode}`}>
        <span>
          <strong>
            {mode === "walkthrough" ? "SIMULATED WALKTHROUGH" : "CONNECTED API"}
          </strong>{" "}
          ·{" "}
          {mode === "walkthrough"
            ? "Synthetic data · No credentials · No live mutations"
            : "Real backend actions · Local mock providers"}
        </span>
        <div>
          <AppearanceControl />
          <button
            onClick={() => {
              reset();
              setMode(mode === "walkthrough" ? "connected" : "walkthrough");
            }}
          >
            {mode === "walkthrough" ? "Connect to backend" : "Open walkthrough"}
          </button>
          {mode === "walkthrough" && (
            <button onClick={reset}>Reset demo</button>
          )}
        </div>
      </div>
      {mode === "connected" && !session ? (
        <Connect key={epoch} onConnect={setSession} />
      ) : (
        <Product
          key={`${mode}-${scenario}-${epoch}-${scope}-${tenant}`}
          mode={mode}
          scenario={scenario}
          session={session}
          scope={scope}
          tenant={tenant}
          onScenario={(s) => {
            setScenario(s);
            reset();
          }}
          onScope={setScope}
          onTenant={setTenant}
          disconnect={reset}
        />
      )}
    </>
  );
}
function Connect({ onConnect }: { onConnect: (s: Session) => void }) {
  const [token, setToken] = useState("");
  const [tenant, setTenant] = useState("");
  const [project, setProject] = useState("default");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const active = useRef<Connected | null>(null);
  useEffect(() => () => active.current?.dispose(), []);
  async function connect(onboard: boolean) {
    setBusy(true);
    setError("");
    const api = new Connected({ token, tenant, project });
    active.current = api;
    try {
      let next = { token, tenant, project };
      if (onboard) {
        const sc = await api.request<{ Tenant: string; Project: string }>(
          "/v1/onboard",
          { method: "POST" },
        );
        next = { token, tenant: sc.Tenant, project: sc.Project };
        api.dispose();
        active.current = new Connected(next);
      }
      await active.current.request("/v1/me");
      onConnect(next);
      setToken("");
    } catch (e) {
      setError((e as Error).message);
    } finally {
      active.current?.dispose();
      active.current = null;
      setBusy(false);
    }
  }
  return (
    <main className="connect">
      <a className="wordmark" href="#overview">
        <span className="mark">r</span>rooklet
      </a>
      <Badge tone="amber">PRIVATE LOCAL POC</Badge>
      <h1>
        Your functions.
        <br />
        Your infrastructure.
      </h1>
      <p>
        Connect to the operator-provided HTTPS service to run real Wasm.
        Identity, key service and payments in the local PoC are mocked.
      </p>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void connect(false);
        }}
      >
        <label>
          Provider credential or scoped management token
          <input
            type="password"
            autoComplete="off"
            value={token}
            onChange={(e) => setToken(e.target.value)}
            required
          />
        </label>
        <div className="columns">
          <label>
            Organization ID
            <input value={tenant} onChange={(e) => setTenant(e.target.value)} />
          </label>
          <label>
            Project ID
            <input
              value={project}
              onChange={(e) => setProject(e.target.value)}
              required
            />
          </label>
        </div>
        <button disabled={busy || !token}>Connect existing workspace</button>
        <button
          type="button"
          className="secondary"
          disabled={busy || !token}
          onClick={() => void connect(true)}
        >
          Onboard with provider credential
        </button>
        {busy && <p role="status">Verifying session…</p>}
        {error && (
          <p className="alert error" role="alert">
            {error}
          </p>
        )}
      </form>
      <p className="muted">
        Credentials stay in this tab’s memory and are cleared on disconnect. Use
        the documented CA-verifying proxy or the HTTPS backend; never disable
        TLS verification.
      </p>
    </main>
  );
}
function Product({
  mode,
  scenario,
  session,
  scope,
  tenant,
  onScenario,
  onScope,
  onTenant,
  disconnect,
}: {
  mode: "walkthrough" | "connected";
  scenario: Scenario;
  session: Session | null;
  scope: string;
  tenant: string;
  onScenario: (s: Scenario) => void;
  onScope: (s: string) => void;
  onTenant: (s: string) => void;
  disconnect: () => void;
}) {
  const [api] = useState<Adapter>(() =>
    mode === "walkthrough"
      ? new Walkthrough(scenario, scope)
      : new Connected(session!),
  );
  const [principal, setPrincipal] = useState<Principal | null>(null);
  const [refresh, setRefresh] = useState(0);
  const [uncertainty, setUncertainty] = useState("");
  const [endpoints, setEndpoints] = useState<Endpoint[]>([]);
  const [endpointsLoading, setEndpointsLoading] = useState(true);
  const [endpointsError, setEndpointsError] = useState("");
  const [select, setSelect] = useState("");
  const [route, setRoute] = useState<Route>(() =>
    routes.some((r) => r[0] === location.hash.slice(1))
      ? (location.hash.slice(1) as Route)
      : "overview",
  );
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => () => api.dispose(), [api]);
  useEffect(() => {
    const c = new AbortController();
    api
      .request<Principal>("/v1/me", { signal: c.signal })
      .then(setPrincipal)
      .catch(() => {
        if (!c.signal.aborted) disconnect();
      });
    return () => c.abort();
  }, [api]);
  useEffect(() => {
    const c = new AbortController();
    setEndpointsLoading(true);
    setEndpointsError("");
    api
      .request<Endpoint[]>("/v1/endpoints?limit=100", { signal: c.signal })
      .then((list) => {
        setEndpoints(list ?? []);
        setSelect((old) => old || list?.[0]?.ID || "");
      })
      .catch((e) => {
        if (!c.signal.aborted) {
          setEndpoints([]);
          setEndpointsError(e.message);
        }
      })
      .finally(() => {
        if (!c.signal.aborted) setEndpointsLoading(false);
      });
    return () => c.abort();
  }, [api, refresh]);
  useEffect(() => {
    const change = () => {
      const next = location.hash.slice(1);
      if (routes.some((r) => r[0] === next)) setRoute(next as Route);
    };
    window.addEventListener("hashchange", change);
    return () => window.removeEventListener("hashchange", change);
  }, []);
  useEffect(() => {
    heading.current?.focus();
  }, [route]);
  const workspaceView = (
    <div className="route-view" key={route}>
      {route === "overview" ? (
        <Overview />
      ) : route === "functions" ? (
        <Functions />
      ) : route === "activity" ? (
        <Activity />
      ) : route === "usage" ? (
        <UsageView />
      ) : route === "regions" ? (
        <Regions />
      ) : route === "models" ? (
        <Models />
      ) : route === "settings" ? (
        <Settings
          mode={mode}
          scope={scope}
          tenant={tenant}
          onScope={onScope}
          onTenant={onTenant}
        />
      ) : (
        <Help />
      )}
    </div>
  );
  if (api instanceof Walkthrough && api.isClosed)
    return (
      <section className="panel" role="status">
        <h1>Simulated organization disabled</h1>
        <p>
          Access and simulation clocks are stopped. Accounting remains retained
          in the retired in-memory account. Use Reset demo above to restore the
          seeded fictional workspace.
        </p>
      </section>
    );
  return (
    <Context.Provider
      value={{
        api,
        principal,
        refresh,
        changed: () => setRefresh((n) => n + 1),
        expired: disconnect,
        endpoints,
        endpointsLoading,
        endpointsError,
        select,
        setSelect,
        uncertain: setUncertainty,
      }}
    >
      <a href="#main" className="skip">
        Skip to main content
      </a>
      <div className="layout">
        <aside className="sidebar">
          <a className="wordmark" href="#overview">
            <span className="mark">r</span>rooklet
            <span className="version">POC</span>
          </a>
          <div className="workspace-label">WORKSPACE</div>
          <div className="workspace-name">
            <span className="avatar">{mode === "walkthrough" ? "O" : "W"}</span>
            <div>
              <strong>
                {mode === "walkthrough" ? "Orbit Studio" : session!.tenant}
              </strong>
              <small>{mode === "walkthrough" ? scope : session!.project}</small>
            </div>
          </div>
          <nav aria-label="Main navigation">
            {routes.map(([id, label]) => (
              <a
                key={id}
                href={`#${id}`}
                aria-label={label}
                aria-current={route === id ? "page" : undefined}
              >
                <Icon name={id} />
                {label}
                {id === "functions" && (
                  <small>{endpointsLoading ? "…" : endpoints.length}</small>
                )}
              </a>
            ))}
          </nav>
          <div className="sidebar-bottom">
            <span className="status-dot" />{" "}
            {mode === "walkthrough" ? "Demo environment" : "Backend connected"}
            <p>
              Original actors. Bounded Wasm.
              <br />
              Honest operational evidence.
            </p>
            <button className="quiet" onClick={disconnect}>
              {mode === "walkthrough"
                ? "Restart walkthrough"
                : "Disconnect & forget"}
            </button>
          </div>
        </aside>
        <div className="workspace">
          <header className="topbar">
            <span className="topbar-location">
              <span className="topbar-root">Workspace</span>{" "}
              <span className="slash" aria-hidden="true">
                /
              </span>{" "}
              {routes.find((r) => r[0] === route)?.[1]}
            </span>
            <div>
              <Badge>{principal?.Role ?? "Verifying authority"}</Badge>
              <span className="avatar small">
                {principal?.Role?.[0].toUpperCase() ?? "?"}
              </span>
            </div>
          </header>
          <main id="main" tabIndex={-1}>
            <div className="page-title">
              <div>
                <h1 ref={heading} tabIndex={-1}>
                  {routes.find((r) => r[0] === route)?.[1]}
                </h1>
              </div>
              <button
                className="secondary"
                onClick={() => setRefresh((n) => n + 1)}
              >
                ↻ Refresh data
              </button>
              {mode === "walkthrough" && (
                <a className="guide-jump" href="#walkthrough-guide">
                  Guided walkthrough
                </a>
              )}
            </div>
            {uncertainty && (
              <div role="alert" className="alert">
                Outcome requires inspection: {uncertainty} Do not replay.
                Inspect activity, usage and endpoint generation.{" "}
                <button className="quiet" onClick={() => setUncertainty("")}>
                  I have inspected the outcome
                </button>
              </div>
            )}
            <Fleet route={route}>{workspaceView}</Fleet>
            {mode === "walkthrough" && (
              <Guide scenario={scenario} onScenario={onScenario} />
            )}
            <footer>
              Rooklet · Systems + ML portfolio{" "}
              <span>
                {mode === "walkthrough"
                  ? "All results on this page are synthetic."
                  : "API results reflect the selected scope at last refresh."}
              </span>
            </footer>
          </main>
        </div>
      </div>
    </Context.Provider>
  );
}
createRoot(document.getElementById("root")!).render(<App />);
