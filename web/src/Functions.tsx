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
export function Functions() {
  const { api, principal, endpoints, select, setSelect } = useWorkspace();
  const [artifact, setArtifact] = useState("code-v1");
  const [file, setFile] = useState<File>();
  const [kind, setKind] = useState("code");
  const [release, setRelease] = useState("release-v1");
  const [path, setPath] = useState("/empty");
  const [requestBody, setRequestBody] = useState("");
  const [method, setMethod] = useState("GET");
  const [ready, setReady] = useState<Artifact>();
  const [confirmRollback, setConfirmRollback] = useState(false);
  const action = useAction();
  const current = endpoints.find((e) => e.ID === select);
  const write = principal?.Role === "owner" || principal?.Role === "developer";
  const execute = (preview: boolean) =>
    action.run(async (signal) => {
      const body = {
        Method: method,
        EscapedPath: path,
        Body: btoa(
          Array.from(new TextEncoder().encode(requestBody), (b) =>
            String.fromCharCode(b),
          ).join(""),
        ),
      };
      if (preview)
        return api.request(`/v1/releases/${resource(release)}/preview`, {
          method: "POST",
          body,
          signal,
        });
      const token = await api.request<{ token: string }>("/v1/tokens", {
        method: "POST",
        body: {
          Purpose: "invocation",
          Resource: resource(select),
          Seconds: 60,
        },
        signal,
      });
      return api.request(`/v1/invoke/${resource(select)}`, {
        method: "POST",
        body,
        signal,
        token: token.token,
      });
    });
  return (
    <>
      <Panel
        title="Functions"
        aside={<Badge>{endpoints.length} in current page</Badge>}
      >
        <p>
          Choose a deployed function to inspect its release and generation. If
          you are setting up a new one, create its configuration, upload and
          validate an artifact, then bind and publish a release.
        </p>
        <EndpointList />
      </Panel>
      <div className="columns">
        <Panel title="Create a function and configuration">
          <Operations group="functions" only={["endpoint", "config"]} />
        </Panel>
        <Panel title="Upload an immutable artifact">
          <p className="muted">
            Build locally: <code>make fixture</code>. Upload{" "}
            <code>artifacts/function.wasm</code>. No source build runs in the
            control plane.
          </p>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void action.run(async (signal) => {
                setReady(undefined);
                const bytes =
                  api.mode === "walkthrough"
                    ? new Uint8Array([0, 97, 115, 109, 1, 0, 0, 0])
                    : new Uint8Array(await file!.arrayBuffer());
                const a = await upload(
                  api,
                  artifact,
                  kind,
                  bytes,
                  signal,
                  action.setMessage,
                );
                setReady(a);
                return a;
              });
            }}
          >
            <label>
              Artifact ID
              <input
                value={artifact}
                onChange={(e) => setArtifact(e.target.value)}
                required
              />
            </label>
            <label>
              Artifact kind
              <select value={kind} onChange={(e) => setKind(e.target.value)}>
                <option value="code">Wasm code</option>
                <option value="model">Model bundle</option>
              </select>
            </label>
            {api.mode === "connected" ? (
              <label>
                Artifact file
                <input
                  type="file"
                  accept=".wasm,.json"
                  onChange={(e) => setFile(e.target.files?.[0])}
                  required
                />
              </label>
            ) : (
              <p className="notice">
                Synthetic sample bytes are supplied. This does not execute
                validation or Wasm.
              </p>
            )}
            <button
              disabled={
                action.busy || !write || (api.mode === "connected" && !file)
              }
            >
              Upload and validate
            </button>
          </form>
          {ready && (
            <Badge tone="positive">
              {ready.ID}: {ready.State}
            </Badge>
          )}
        </Panel>
      </div>
      <Panel title="Release and artifact operations">
        <Operations
          group="functions"
          only={[
            "release",
            "inspect-release",
            "inspect-artifact",
            "delete-release",
          ]}
        />
      </Panel>
      <Panel title="Preview, publish & invoke">
        <div className="columns">
          <label>
            Selected function
            <select value={select} onChange={(e) => setSelect(e.target.value)}>
              <option value="">Choose a function</option>
              {endpoints.map((e) => (
                <option key={e.ID}>{e.ID}</option>
              ))}
            </select>
          </label>
          <label>
            Release ID
            <input
              value={release}
              onChange={(e) => setRelease(e.target.value)}
              list="known-releases"
            />
            <datalist id="known-releases">
              {endpoints
                .flatMap((e) => [e.Active, e.Previous])
                .filter(Boolean)
                .map((r, i) => (
                  <option key={i} value={r} />
                ))}
            </datalist>
          </label>
        </div>
        <p>
          Active: <strong>{current?.Active || "None"}</strong> · Previous:{" "}
          <strong>{current?.Previous || "None"}</strong> · Generation:{" "}
          <strong>{current?.Generation ?? "Unknown"}</strong>
        </p>
        <div className="columns">
          <label>
            HTTP method
            <select value={method} onChange={(e) => setMethod(e.target.value)}>
              {["GET", "POST", "PUT", "DELETE"].map((m) => (
                <option key={m}>{m}</option>
              ))}
            </select>
          </label>
          <label>
            Escaped request path
            <input
              value={path}
              onChange={(e) => setPath(e.target.value)}
              maxLength={4096}
            />
          </label>
        </div>
        <label>
          Request body (up to 64 KiB in this console)
          <textarea
            value={requestBody}
            maxLength={65536}
            onChange={(e) => setRequestBody(e.target.value)}
            rows={3}
          />
        </label>
        <div className="actions">
          <button
            className="secondary"
            disabled={action.busy || !write}
            onClick={() => void execute(true)}
          >
            Preview release
          </button>
          <button
            disabled={action.busy || !write || !current}
            onClick={() =>
              void action.run((signal) =>
                api.request(`/v1/endpoints/${resource(select)}/active`, {
                  method: "PUT",
                  body: {
                    Release: resource(release),
                    Expected: current!.Generation,
                    Rollback: false,
                  },
                  signal,
                }),
              )
            }
          >
            Publish release
          </button>
          <button
            className="secondary"
            disabled={action.busy || !write || !current?.Active}
            onClick={() => void execute(false)}
          >
            Invoke function
          </button>
        </div>
        <div className="rollback">
          <label className="check-label">
            <input
              type="checkbox"
              checked={confirmRollback}
              onChange={(e) => setConfirmRollback(e.target.checked)}
            />{" "}
            Confirm rollback to {current?.Previous || "previous release"}
          </label>
          <button
            className="secondary"
            disabled={
              action.busy || !write || !current?.Previous || !confirmRollback
            }
            onClick={() =>
              void action.run((signal) =>
                api.request(`/v1/endpoints/${resource(select)}/active`, {
                  method: "PUT",
                  body: {
                    Release: current!.Previous,
                    Expected: current!.Generation,
                    Rollback: true,
                  },
                  signal,
                }),
              )
            }
          >
            Roll back release
          </button>
        </div>
        <p className="muted">
          Preview is not billable. Invoke requires a short-lived scoped token
          issued in memory. Publish uses the displayed generation; conflicts
          require refresh. Timeout/unknown results are never automatically
          retried.
        </p>
      </Panel>
      <Feedback action={action} />
    </>
  );
}
