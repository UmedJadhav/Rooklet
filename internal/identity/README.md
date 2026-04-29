# Durable tenant authority

OIDC access tokens are introspected by a maintained Keycloak service over TLS.
The provider verifies the signature; Rooklet also requires active status, exact
issuer, management audience, subject, and future expiry. Introspection has a
three-second timeout, 64 KiB response bound, and no redirects or cached authority.
A provider outage denies new management authentication. No passwords are stored.

Membership is host provisioned and evaluated on every API token use. Owner can
manage membership and disable a tenant, developer can write, viewer can read.
Opaque API credentials with at least 256 random bits are returned once and only SHA-256 digests
are stored. Purpose, project, resource and a maximum 24-hour expiry are immutable.
Rotation revokes the old digest in the same transaction as issuing the new one.
Management, invocation and artifact grants have separate purposes. SQLite failure
fails closed; fixed-window request limits survive process restart. Already admitted
work requires supervisor cancellation separately from credential revocation.

Run `go test -race ./internal/identity`. `TestKeycloakIntegration` deliberately
skips without a real provider; unit fixtures do not establish that evidence gate.


For the user-authorized incremental Phase 6 demo, the explicit loopback-only
`-local-mock` runtime selects `MockProvider`: a bounded configured credential to
subject map under a reserved issuer. Durable membership and scoped token checks
still apply. This is separate from development transport, never automatic
fallback, and does not satisfy the production maintained-provider gate. See
`docs/runbooks/phase06-security.md` for the actual-command VM demo.
