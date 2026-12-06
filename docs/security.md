# Deployment security

Use the containerized HTTP API on a private network between your backend and Omni-Schema. Terminate TLS [encrypted HTTP] at a trusted reverse proxy or platform ingress. Keep the service off public host ports unless the deployment requires them. See [container setup](containers.md) and [HTTP contract](../openapi.json).

## Credentials and tenants

`OMNI_API_TOKEN` is an administrator token. It can manage all schema namespaces. Without a tenant token map, this is a single trust domain [clients have the same access]. A tenant header alone never proves ownership.

Set `OMNI_TENANT_TOKENS` to a JSON object mapping tenant names to distinct secret tokens, for example `{"acme":"<secret-a>","example":"<secret-b>"}`. Use secrets supplied by your deployment system. Do not put real tokens in committed files or shell history. Tenant names must be nonempty and contain no slash. Duplicate token values and invalid configuration fail authorization.

Tenant tokens scope schema registration, listing, activation, deprecation, comparison, conversion, and subscriptions. Unprefixed schema names use the authenticated tenant automatically. Explicit other-tenant names or headers return `401`. The administrator token retains cross-tenant access. Browser WebSocket clients cannot add arbitrary authorization headers; use a backend client or a trusted same-origin gateway. Tokens in query strings are not supported.

Health, readiness, and metrics remain unauthenticated for orchestrators. Keep them on the private network. They expose process measurements and the configured registry path. They contain no tokens, but are not a public information endpoint.

## Forwarded addresses

Forwarded headers are ignored by default. Set `OMNI_TRUSTED_PROXIES` to comma-separated IP CIDR ranges [networks allowed to forward client addresses]. Configure only actual proxy ranges, not `0.0.0.0/0`. The server walks `X-Forwarded-For` from the trusted peer toward the client and stops at the first untrusted address. Invalid or overlong chains fall back to the socket peer.

The proxy must replace or correctly append forwarding headers. An attacker-controlled proxy configuration can still defeat address-based quotas. Invalid token changes do not create new authenticated quotas. The limiter holds at most 4,096 identities; new identities are rejected while that capacity is full. It expires old entries when capacity is reached. See [tests](https://github.com/Roonil03/Omni-schema/blob/63954155e8603384207da36e72c9209a36fabc13/cmd/server/security_test.go).

## Resource limits

Conversion bodies and schema uploads are limited to 10 MiB. Development events and WebSocket messages are limited to 5 MiB. The process admits at most 32 concurrent conversion handlers and 64 WebSocket connections. Each connection holds at most 32 subscriptions; container batch sizes are limited to 1 through 64. Capacity errors return `503` with `Retry-After`; per-client quotas return `429`.

Parser depth, item counts, and allocation budgets vary by format. See [parser tests and fuzzing](conversions.md). These limits bound tested cases; they do not establish a complete denial-of-service proof. Set container memory/CPU limits and proxy timeouts for your workload. Registry files remain single-process storage. See [registry limits](registry.md).

## Errors and logging

Decode and schema parse errors use generic HTTP messages rather than returning input snippets. Reports include field paths and reasons, but do not include original field values. Treat field names and schema definitions as potentially sensitive. Do not log request bodies or authorization headers in your backend or proxy.

Development event injection is disabled in the supplied deployments. When enabled with tenant tokens configured, it requires the administrator token. Keep it disabled on public services. Read [event delivery](../API_DOCUMENTATION.md#event-output) before using subscriptions for application state.

## Compatibility changes

Lifecycle operations now enforce their documented HTTP methods. JSON operation responses have a JSON content type. Forwarded headers now require configured trusted proxies. Existing clients that relied on GET activation/deprecation or arbitrary forwarded addresses must change their requests or configuration. Default raw conversion downloads remain unchanged; detailed reports and strict rejection are opt-in.
