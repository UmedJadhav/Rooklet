// Wire names mirror Go's exported JSON fields. No backend policy is authoritative here.
export type Mode = "walkthrough" | "connected";
export interface Session {
  token: string;
  tenant: string;
  project: string;
}
export interface Principal {
  Role: string;
  TenantAdmin: boolean;
  Scope: { Tenant: string; Project: string };
  Expires: number;
}
export interface Endpoint {
  ID: string;
  Active: string;
  Previous: string;
  Generation: number;
}
export interface Artifact {
  ID: string;
  Kind: string;
  State: string;
  Digest: string;
  Failure?: string;
  Size: number;
}
export interface Release {
  ID: string;
  Endpoint: string;
  Artifact: string;
  Config: string;
  ABI: string;
  Model?: string;
  Secrets?: string[];
}
export interface Usage {
  Admitted: number;
  Started: number;
  Terminal: number;
  Metered: number;
  Unknown: number;
  Reserved: number;
  Pending: number;
  Next: number;
  Events: unknown[];
  Tariff: string;
}
export interface Invoice {
  Simulated: boolean;
  Charges: number;
  Credits: number;
  Due: number;
  State: string;
  LastSequence: number;
  GraceUntil: number;
}
export interface RequestOptions {
  method?: "GET" | "POST" | "PUT" | "DELETE";
  body?: unknown;
  signal?: AbortSignal;
  token?: string;
  key?: string;
}
export interface Adapter {
  mode: Mode;
  request<T>(path: string, options?: RequestOptions): Promise<T>;
  dispose(): void;
}
export class APIError extends Error {
  constructor(
    public status: number,
    public code: string,
  ) {
    super(
      status === 404
        ? "Unavailable: resource missing, permission denied, or session expired. Refresh your session before retrying."
        : code,
    );
  }
}
export const resource = (s: string) => {
  if (!/^[a-zA-Z0-9_-]{1,80}$/.test(s))
    throw new Error(
      "Use 1–80 letters, numbers, underscores or hyphens for IDs.",
    );
  return s;
};
export class Connected implements Adapter {
  readonly mode = "connected" as const;
  private controllers = new Set<AbortController>();
  private closed = false;
  constructor(private session: Session) {}
  dispose() {
    this.closed = true;
    for (const c of this.controllers) c.abort();
    this.controllers.clear();
    this.session = { token: "", tenant: "", project: "" };
  }
  async request<T>(path: string, options: RequestOptions = {}): Promise<T> {
    if (this.closed) throw new Error("Session closed");
    if (!/^\/v1\/[a-zA-Z0-9_/?=&%-]+$/.test(path) || path.includes(".."))
      throw new Error("Invalid API path");
    if (this.controllers.size >= 6)
      throw new Error("Please wait for the current requests to finish.");
    const controller = new AbortController();
    this.controllers.add(controller);
    const abort = () => controller.abort();
    options.signal?.addEventListener("abort", abort, { once: true });
    if (options.signal?.aborted) abort();
    const timer = setTimeout(abort, 30000);
    const method = options.method ?? "GET";
    try {
      const binary = options.body instanceof Uint8Array;
      const response = await fetch(path, {
        method,
        signal: controller.signal,
        redirect: "error",
        credentials: "omit",
        cache: "no-store",
        headers: {
          Authorization: `Bearer ${options.token ?? this.session.token}`,
          "X-Tenant-ID": this.session.tenant,
          "X-Project-ID": this.session.project,
          "Idempotency-Key": options.key ?? crypto.randomUUID(),
          "Content-Type": binary
            ? "application/octet-stream"
            : "application/json",
        },
        body:
          method === "GET"
            ? undefined
            : binary
              ? (options.body as BodyInit)
              : JSON.stringify(options.body ?? {}),
      });
      const reader = response.body?.getReader();
      const chunks: Uint8Array[] = [];
      let length = 0;
      if (reader)
        while (true) {
          const part = await reader.read();
          if (part.done) break;
          length += part.value.length;
          if (length > 2 * 1024 * 1024) {
            await reader.cancel();
            throw new Error(
              "Response exceeds the 2 MiB console limit. Use paginated inspection.",
            );
          }
          chunks.push(part.value);
        }
      const bytes = new Uint8Array(length);
      let offset = 0;
      for (const chunk of chunks) {
        bytes.set(chunk, offset);
        offset += chunk.length;
      }
      const text = new TextDecoder().decode(bytes);
      if (!response.ok) {
        let code = `HTTP ${response.status}`;
        try {
          const v = JSON.parse(text);
          code = v.error ?? v.Error ?? code;
        } catch {}
        throw new APIError(response.status, String(code).slice(0, 256));
      }
      return (text ? JSON.parse(text) : null) as T;
    } catch (error) {
      if (error instanceof APIError) throw error;
      if (method !== "GET")
        throw new Error(
          "Outcome unknown: transport or response failed after dispatch. Inspect state before retrying; this action was not replayed.",
        );
      if (controller.signal.aborted)
        throw new Error(
          method === "GET"
            ? "Read cancelled. Refresh to inspect current state."
            : "Outcome unknown: request cancelled or timed out. Inspect state before retrying; this action was not replayed.",
        );
      throw error;
    } finally {
      clearTimeout(timer);
      options.signal?.removeEventListener("abort", abort);
      this.controllers.delete(controller);
    }
  }
}
export async function upload(
  adapter: Adapter,
  id: string,
  kind: string,
  bytes: Uint8Array,
  signal: AbortSignal,
  progress: (s: string) => void,
) {
  resource(id);
  if (bytes.byteLength === 0 || bytes.byteLength > 10 * 1024 * 1024)
    throw new Error("Choose a nonempty artifact up to 10 MiB.");
  const digest = Array.from(
    new Uint8Array(
      await crypto.subtle.digest("SHA-256", bytes as BufferSource),
    ),
    (b) => b.toString(16).padStart(2, "0"),
  ).join("");
  progress("Allocating immutable artifact");
  await adapter.request("/v1/artifacts", {
    method: "POST",
    body: { ID: id, Digest: digest, Kind: kind, Size: bytes.byteLength },
    signal,
  });
  progress("Uploading bytes");
  await adapter.request(`/v1/artifacts/${id}/bytes`, {
    method: "PUT",
    body: bytes,
    signal,
  });
  progress("Validating artifact");
  await adapter.request(`/v1/artifacts/${id}/finalize`, {
    method: "POST",
    signal,
  });
  return adapter.request<Artifact>(`/v1/artifacts/${id}`, { signal });
}
