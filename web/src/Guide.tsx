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
import { scenarios, type Scenario } from "./demo";
export function Guide({
  scenario,
  onScenario,
}: {
  scenario: Scenario;
  onScenario: (s: Scenario) => void;
}) {
  const { api } = useWorkspace();
  const [step, setStep] = useState(0);
  const action = useAction();
  const [observation, setObservation] = useState("");
  const info = scenarios.find((s) => s[0] === scenario)!;
  const base = [
    [
      "Create function",
      "Create the hello endpoint and its immutable configuration.",
    ],
    [
      "Validate sample",
      "Allocate, upload and validate a synthetic sample artifact.",
    ],
    ["Bind release", "Bind code and configuration as release-v1."],
    ["Preview", "Inspect a nonbillable synthetic response before publishing."],
    ["Publish", "Activate the release using expected generation 0."],
    ["Invoke", "Run one simulated request and inspect the count ledger."],
  ];
  const steps =
    scenario === "validation"
      ? base.slice(0, 2)
      : scenario === "rollback"
        ? [
            ...base,
            [
              "Canary candidate",
              "Create a second release and shift 25% while preserving the stable release.",
            ],
            [
              "Roll back canary",
              "Restore 100% to the stable release using the current generation.",
            ],
          ]
        : scenario === "payment"
          ? [
              [
                "Mock checkout",
                "Create a simulated checkout without collecting money.",
              ],
              [
                "Fail payment",
                "Deliver a failed mock payment; inspect the grace entitlement.",
              ],
            ]
          : base;
  async function advance() {
    setObservation("");
    const result = await action.run(async (signal) => {
      const post = (path: string, body?: unknown) =>
        api.request(path, { method: "POST", body, signal });
      if (scenario === "payment") {
        if (step === 0) return post("/v1/billing/checkout");
        await post("/v1/billing/mock-event", {
          ID: "guided-failure",
          Kind: "failed",
          Sequence: 1,
          Amount: 0,
          At: 1791072000,
        });
        return api.request("/v1/billing", { signal });
      }
      if (step === 0) {
        await post("/v1/endpoints", { ID: "hello" });
        return post("/v1/versions", {
          ID: "config-v1",
          Kind: "config",
          Value: "{}",
        });
      }
      if (step === 1) {
        try {
          return await upload(
            api,
            "code-v1",
            "code",
            new Uint8Array([0, 97, 115, 109, 1, 0, 0, 0]),
            signal,
            action.setMessage,
          );
        } catch (e) {
          if (scenario !== "validation") throw e;
          setObservation(
            "Expected validation failure: artifact_invalid. The artifact remains failed and cannot be released.",
          );
          return api.request("/v1/artifacts/code-v1", { signal });
        }
      }
      if (step === 2)
        return post("/v1/releases", {
          ID: "release-v1",
          Endpoint: "hello",
          Artifact: "code-v1",
          Config: "config-v1",
          ABI: "function-abi-v1",
        });
      if (step === 3) {
        try {
          return await post("/v1/releases/release-v1/preview", {
            Method: "GET",
            EscapedPath: "/empty",
          });
        } catch (e) {
          if (scenario !== "unknown") throw e;
          setObservation(
            "Outcome unknown. Do not replay: inspect usage and retained reservation. No completion or charge is invented.",
          );
          return api.request("/v1/usage", { signal });
        }
      }
      if (step === 4)
        return api.request("/v1/endpoints/hello/active", {
          method: "PUT",
          body: { Release: "release-v1", Expected: 0, Rollback: false },
          signal,
        });
      if (step === 5) {
        try {
          await post("/v1/invoke/hello", {
            Method: "GET",
            EscapedPath: "/empty",
          });
          return api.request("/v1/usage", { signal });
        } catch (e) {
          if (scenario !== "quota" && scenario !== "unknown") throw e;
          setObservation(
            scenario === "unknown"
              ? "Outcome unknown. Do not replay: inspect usage and retained reservation. No completion or charge is invented."
              : "Expected quota rejection before execution. No additional manual invocation was charged.",
          );
          return api.request("/v1/usage", { signal });
        }
      }
      if (step === 6) {
        await post("/v1/releases", {
          ID: "release-v2",
          Endpoint: "hello",
          Artifact: "code-v1",
          Config: "config-v1",
          ABI: "function-abi-v1",
        });
        await api.request("/v1/endpoints/hello/traffic", {
          method: "PUT",
          body: {
            Release: "release-v2",
            Percent: 25,
            Expected: 1,
            Rollback: false,
          },
          signal,
        });
        return api.request("/v1/releases/release-v2/regions", { signal });
      }
      await api.request("/v1/endpoints/hello/traffic", {
        method: "PUT",
        body: {
          Release: "release-v1",
          Percent: 100,
          Expected: 2,
          Rollback: true,
        },
        signal,
      });
      return api.request("/v1/releases/release-v1/regions", { signal });
    });
    if (result !== undefined) setStep((s) => s + 1);
  }
  return (
    <section
      id="walkthrough-guide"
      className="guide"
      aria-label="Guided walkthrough"
    >
      <div className="guide-top">
        <div>
          <span className="eyebrow">TRY IT, BREAK IT, RESET IT</span>
          <h2>{info[1]}</h2>
        </div>
        <label>
          Scenario
          <select
            value={scenario}
            onChange={(e) => onScenario(e.target.value as Scenario)}
          >
            {scenarios.map(([id, label]) => (
              <option key={id} value={id}>
                {label}
              </option>
            ))}
          </select>
        </label>
      </div>
      <p>{info[2]}</p>
      <div
        className="guide-progress"
        aria-label={`${Math.min(step, steps.length)} of ${steps.length} steps complete`}
      >
        {steps.map(([name], i) => (
          <span
            key={name}
            className={i < step ? "done" : i === step ? "current" : ""}
          >
            {i + 1}
          </span>
        ))}
      </div>
      {step < steps.length ? (
        <div className="guide-step">
          <div>
            <strong>{steps[step][0]}</strong>
            <p>{steps[step][1]}</p>
          </div>
          <button disabled={action.busy} onClick={() => void advance()}>
            {steps[step][0]} →
          </button>
        </div>
      ) : (
        <div className="guide-complete" role="status">
          <strong>Scenario complete</strong>
          <p>
            Explore the same screens below, or reset to reproduce the exact
            starting state.
          </p>
        </div>
      )}
      {observation && <p className="alert">{observation}</p>}
      <Feedback action={action} />
    </section>
  );
}
