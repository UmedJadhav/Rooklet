export interface Field {
  name: string;
  label: string;
  value?: string;
  type?: "number" | "password" | "textarea" | "checkbox";
  choices?: string[];
  optional?: boolean;
}
export interface Operation {
  id: string;
  title: string;
  route: string;
  method: "GET" | "POST" | "PUT" | "DELETE";
  description: string;
  fields: Field[];
  admin?: boolean;
  dangerous?: boolean;
  secret?: boolean;
}
const id = (name: string, label = name, value = ""): Field => ({
  name,
  label,
  value,
});
export const operations: Record<string, Operation[]> = {
  functions: [
    {
      id: "endpoint",
      title: "Create function",
      method: "POST",
      route: "/v1/endpoints",
      description:
        "A function endpoint has one authoritative active release generation.",
      fields: [id("ID", "Function ID", "hello")],
    },
    {
      id: "config",
      title: "Create configuration",
      method: "POST",
      route: "/v1/versions",
      description:
        "Immutable configuration version. Build guest code locally with make fixture.",
      fields: [
        id("ID", "Config ID", "config-v1"),
        { name: "Kind", label: "Kind", value: "config", choices: ["config"] },
        {
          name: "Value",
          label: "Configuration JSON",
          value: "{}",
          type: "textarea",
        },
      ],
    },
    {
      id: "release",
      title: "Create release",
      method: "POST",
      route: "/v1/releases",
      description:
        "Bind validated artifacts to an immutable release. Empty optional references are omitted.",
      fields: [
        id("ID", "Release ID", "release-v1"),
        id("Endpoint", "Function ID", "hello"),
        id("Artifact", "Code artifact ID", "code-v1"),
        id("Config", "Config ID", "config-v1"),
        {
          ...id("ABI", "ABI", "function-abi-v1"),
          choices: ["function-abi-v1"],
        },
        { ...id("Model", "Model artifact ID"), optional: true },
        {
          ...id("Secrets", "Secret version IDs (comma separated)"),
          optional: true,
        },
      ],
    },
    {
      id: "inspect-release",
      title: "Inspect release",
      method: "GET",
      route: "/v1/releases/:release",
      description:
        "No release-list API exists. Select an active/session release or enter its immutable ID.",
      fields: [id(":release", "Release ID", "release-v1")],
    },
    {
      id: "inspect-artifact",
      title: "Inspect artifact",
      method: "GET",
      route: "/v1/artifacts/:artifact",
      description:
        "Read the validator state and failure reason. Uploaded does not mean ready.",
      fields: [id(":artifact", "Artifact ID", "code-v1")],
    },
    {
      id: "delete-release",
      title: "Delete release",
      method: "DELETE",
      route: "/v1/releases/:release",
      description:
        "Active or retained releases may be protected by the backend.",
      fields: [id(":release", "Release ID")],
      dangerous: true,
    },
  ],
  regions: [
    {
      id: "regions",
      title: "Inspect replicas",
      method: "GET",
      route: "/v1/releases/:release/regions",
      description:
        "Replica readiness is deployment-specific. Empty data is not healthy; local VM regions are not geographic evidence.",
      fields: [id(":release", "Release ID", "release-v1")],
    },
    {
      id: "residency",
      title: "Set residency",
      method: "PUT",
      route: "/v1/endpoints/:endpoint/residency",
      description:
        "Only configured allowed regions are accepted. Backend decides whether failover is permissible.",
      fields: [
        id(":endpoint", "Function ID", "hello"),
        id("Home", "Home region"),
        { ...id("Failover", "Failover region"), optional: true },
      ],
    },
    {
      id: "prepare",
      title: "Prepare replica",
      method: "POST",
      route: "/v1/releases/:release/regions/:region/prepare",
      description:
        "Stage and probe immutable code/model/secret bindings before traffic.",
      fields: [
        id(":release", "Release ID", "release-v1"),
        id(":region", "Region ID"),
      ],
    },
    {
      id: "traffic",
      title: "Shift traffic",
      method: "PUT",
      route: "/v1/endpoints/:endpoint/traffic",
      description:
        "Use the current generation. Stale/conflicting transitions require inspection; never silently replay.",
      fields: [
        id(":endpoint", "Function ID", "hello"),
        id("Release", "Release ID", "release-v1"),
        {
          name: "Percent",
          label: "Traffic percent",
          type: "number",
          value: "10",
        },
        {
          name: "Expected",
          label: "Expected generation",
          type: "number",
          value: "0",
        },
        { name: "Rollback", label: "Rollback", type: "checkbox" },
      ],
    },
  ],
  usage: [
    {
      id: "budget",
      title: "Set budget",
      method: "POST",
      route: "/v1/budgets",
      description:
        "Mock count ceiling, not a currency estimate. Empty release applies the organization cap.",
      admin: true,
      fields: [
        { ...id("Release", "Release ID"), optional: true },
        { name: "Cap", label: "Invocation cap", type: "number", value: "1000" },
      ],
    },
    {
      id: "checkout",
      title: "Start mock checkout",
      method: "POST",
      route: "/v1/billing/checkout",
      description:
        "Simulated payment provider. No payment method or real money is collected.",
      admin: true,
      fields: [],
    },
    {
      id: "payment",
      title: "Simulate payment event",
      method: "POST",
      route: "/v1/billing/mock-event",
      description:
        "Mock lifecycle only. Sequence must exceed the previous entitlement event. Credits use unique event IDs.",
      admin: true,
      fields: [
        id("ID", "Event ID", "event-1"),
        {
          name: "Kind",
          label: "Event kind",
          choices: ["paid", "failed", "credit", "refund", "canceled"],
          value: "paid",
        },
        { name: "Sequence", label: "Sequence", type: "number", value: "1" },
        {
          name: "Amount",
          label: "Mock microcredits",
          type: "number",
          value: "0",
        },
      ],
    },
  ],
  settings: [
    {
      id: "project",
      title: "Create project",
      method: "POST",
      route: "/v1/projects",
      description: "Create a new namespace in the selected organization.",
      admin: true,
      fields: [id("ID", "Project ID")],
    },
    {
      id: "member",
      title: "Set membership",
      method: "PUT",
      route: "/v1/members",
      description:
        "No member-list API exists; use a known identity subject. Owner authority is required.",
      admin: true,
      fields: [
        id("Subject", "Identity subject"),
        {
          name: "Role",
          label: "Role",
          choices: ["viewer", "developer", "owner"],
          value: "developer",
        },
      ],
    },
    {
      id: "secret",
      title: "Create secret version",
      method: "POST",
      route: "/v1/secrets",
      description:
        "Write-only value; use SECRET_ prefix. Value is cleared after every submission. Never put secrets in config.",
      secret: true,
      fields: [
        id("ID", "Secret version ID"),
        id("Name", "Environment name", "SECRET_DEMO"),
        { name: "Value", label: "Secret value", type: "password" },
      ],
    },
    {
      id: "audit",
      title: "Inspect secret audit",
      method: "GET",
      route: "/v1/secrets/audit",
      description: "Authorized audit metadata, never secret values.",
      fields: [],
    },
    {
      id: "token",
      title: "Issue scoped token",
      method: "POST",
      route: "/v1/tokens",
      description:
        "Token is held only in the password field; copy deliberately. It is never logged in diagnostics.",
      secret: true,
      fields: [
        {
          name: "Purpose",
          label: "Purpose",
          choices: ["management", "invocation", "artifact"],
          value: "invocation",
        },
        id("Resource", "Resource ID", "hello"),
        {
          name: "Seconds",
          label: "Lifetime seconds",
          value: "3600",
          type: "number",
        },
      ],
    },
    {
      id: "rotate",
      title: "Rotate scoped token",
      method: "POST",
      route: "/v1/tokens/rotate",
      secret: true,
      description: "Backend verifies ownership and rotation authority.",
      fields: [
        { name: "Token", label: "Current token", type: "password" },
        {
          name: "Seconds",
          label: "Lifetime seconds",
          value: "3600",
          type: "number",
        },
      ],
    },
    {
      id: "revoke",
      title: "Revoke scoped token",
      method: "POST",
      route: "/v1/tokens/revoke",
      secret: true,
      description: "Revoke the supplied scoped credential.",
      fields: [{ name: "Token", label: "Token to revoke", type: "password" }],
    },
    {
      id: "export",
      title: "Export account page",
      method: "GET",
      route: "/v1/export",
      description:
        "Authorized, paginated snapshot; inspect one section/page at a time. Accounting is retained after deletion.",
      admin: true,
      fields: [
        {
          name: "Section",
          label: "Export section",
          value: "Projects",
          choices: [
            "Projects",
            "Endpoints",
            "Artifacts",
            "Releases",
            "Versions",
            "Deployments",
            "PaymentEvents",
            "Credits",
          ],
        },
        { name: "After", label: "After cursor", type: "number", value: "0" },
      ],
    },
    {
      id: "delete-project",
      title: "Delete project",
      method: "DELETE",
      route: "/v1/project",
      description:
        "Retires this project. Cleanup follows backend grace; project ID cannot be reused.",
      admin: true,
      dangerous: true,
      fields: [],
    },
    {
      id: "suspend",
      title: "Suspend organization",
      method: "POST",
      route: "/v1/emergency",
      description:
        "Stops this tenant. Global admission control requires the separate operator runbook.",
      admin: true,
      dangerous: true,
      fields: [],
    },
    {
      id: "delete-tenant",
      title: "Delete organization",
      method: "DELETE",
      route: "/v1/tenant",
      description:
        "Disables account access. Minimal pseudonymous accounting remains for reconciliation. Export first.",
      admin: true,
      dangerous: true,
      fields: [],
    },
  ],
};
