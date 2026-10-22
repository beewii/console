# Gateway: generic App Covenant binding and an access token for Xolo

Status: plan, 2026-10-22; sections 1 and 2 updated as implemented. Replaces
decision D8 of `../demo/console-demo`. Implementation steps:
[implementation plan](implement_gateway.md).

## Context

In console-demo, D8 (`../demo/console-demo/docs/demo.md:105`) has the console
write a chat-specific `gateway` resource for each tenant. Reviewing that design
led to four conclusions:

- Placement: a tenant may later be served by another Xolo instance (a cell, a
  region, or a gateway the customer brings). The standard answer is a service
  binding written by the control plane that decides placement (Open Service
  Broker API, servicebinding.io). The binding is generic, not tied to chat.
- Credential: chat's ID token is for chat (`aud` is the client), so presenting
  it to Xolo is an anti-pattern. The standard is an access token whose
  audience is Xolo (RFC 8707, RFC 8693). Xolo can already validate an opaque
  access token by introspection with `REQUIRED_AUDIENCE`
  (`../xolo/internal/config/http.go:99-105`).
- Status: the callee enforces it. Xolo already refuses a tenant that the
  console suspended there. A binding's `status` only revokes the link itself.
- Routing: the contract forbids deriving a tenant from a hostname pattern
  (`../app-covenant/contract/protocol.md`, R-03). The binding endpoint is
  therefore the tenant host that the console wrote as a domain in the
  provider, not a convention computed by chat.

The work spans five repositories, in this order: IdP spike, `app-covenant`,
`console`, `chat`, `xolo` (configuration), `demo-live`.

## 0. Credential spike (blocking, before any code)

Using the Dex image pinned in `../demo-live/compose.yaml`, find which mechanism
gives chat a token whose `aud` contains `xolo`:

1. RFC 8693 token exchange, with the member's token as the subject token and
   `xolo` as the audience.
2. Otherwise, Dex cross-client trust: the `audience:server:client_id:xolo`
   scope and `trustedPeers` on the `xolo` client, giving a token with
   `aud=xolo` and `azp=chat`.
3. If Dex exposes RFC 7662 introspection, combining it with Xolo's
   `OAuth2Token` path.

Output: the chosen mechanism and its token lifetime. The result decides the
chat work (step 3) and the Xolo configuration (step 4). Chat keeps the
mechanism behind a port (`GatewayCredentials`) so another IdP, such as
Keycloak or Entra, can replace it.

## Credential spike

Run on 2026-10-22 against the pinned Dex image (`v2.46.0-20261007193026-4a50ee5b`),
with the demo-live configuration, `DEX_SESSIONS_ENABLED=true`, and
`trustedPeers: [chat]` added to the `xolo` client. Tokens were obtained through
the authorization code flow on chat's redirect URI, as chat signs in.

Discovery, unchanged demo-live configuration:

- `grant_types_supported`: `authorization_code`, `refresh_token`,
  `urn:ietf:params:oauth:grant-type:device_code`,
  `urn:ietf:params:oauth:grant-type:token-exchange`.
- `introspection_endpoint`: `http://localhost:15556/dex/token/introspect`.

### Chosen mechanism: cross-client trust

Chat adds the `audience:server:client_id:xolo` scope to its sign-in request.

- `trustedPeers: [chat]` on the `xolo` client is required: without it, Dex
  answers `invalid_scope`. The console, which is not a trusted peer, is
  refused the same scope.
- The ID token and the access token both carry `aud: ["xolo", "chat"]` and
  `azp: "chat"`. The access token is a JWT signed by Dex, and introspection
  reports it as `token_use: access_token`.
- Without the scope, both tokens carry `aud: "chat"` only.
- Lifetime: 24 hours (`expiry.idTokens` also governs access tokens;
  `expires_in` is 86399). The Dex browser session lasts 12 hours at most.

Xolo, with `ALLOWED_AUDIENCES=xolo`, accepts the token, because
`audienceAllowed` (`../xolo/internal/http/middleware/authn/oidctoken/authenticator.go:217`)
matches any listed audience, and refuses a token whose only audience is
`chat`. No `azp` check is needed: only the `xolo` client and its trusted peers
can obtain `aud=xolo`.

### Effect on the chat session

- Chat's sign-in rejects the new ID token, because it requires `chat` as the
  sole audience (`../chat/internal/adapter/driven/oidc/provider.go:168`). It
  must instead apply OpenID Connect Core 3.1.3.7: `aud` contains `chat`, and
  with several audiences, `azp` equals `chat`.
- Chat cannot obtain the Xolo token separately from its sign-in:
  - a refresh token grant may drop the audience scope and add it back, but
    only if the original sign-in requested it; otherwise Dex answers
    `invalid_request` ("unauthorized scope");
  - Dex keeps one refresh token per user and client: a second sign-in of the
    same person invalidates the first session's refresh token
    (`invalid_grant`). Refresh is therefore not used.
- `GatewayCredentials` returns the session's access token, stored like the ID
  token today and never logged, and refuses when its `aud` does not contain
  the binding's `audience`. The chat session ends no later than the token's
  `exp`. The `audience:server:client_id:<audience>` scope is Dex-specific and
  stays in the OIDC adapter.

### Rejected mechanisms

- Token exchange is advertised, but Dex exchanges a token issued by an
  upstream connector that supports it, not a Dex token. The demo's static
  password database is not such a connector: every attempt answers
  `invalid_request` ("Requested connector does not exist").
- Introspection works (`active`, `aud`, `client_id`, `azp`), but adds a call
  to Dex per request and brings nothing over validating the JWT locally. It
  also answers requests that carry no client credentials.

### Configuration for steps 2 and 4

- `dex/config.yaml`: `trustedPeers: [chat]` on the `xolo` client.
- Xolo: `XOLO_HTTP_AUTHN_OIDC_PROVIDER_DEX_ALLOWED_AUDIENCES=xolo`; Xolo's
  code does not change.
- Chat: `CHAT_XOLO_AUTH=delegated` requests the audience scope at sign-in and
  relaxes the audience check as above.

## 1. App Covenant (`../app-covenant/contract`)

An extension outside the draft, not a new family: the conformance runner PUTs
every draft family, and the manifest and event profile are closed, so a core
family would force every application, Xolo included, to serve it. The draft
version and the runner do not change. The extension is specified in
`../app-covenant/contract/extensions/service-binding.md`, with its schema and
examples.

| Resource | Unit path | Key | PUT fields |
| --- | --- | --- | --- |
| Service binding | `/tenants/{tenantID}/service-bindings/{serviceID}` | `tenant_id`, `service_id` | `endpoint`, `audience`, `status` |

- The type is `service_binding`: the contract already calls the
  `(issuer, subject)` link a binding.
- `service_id` is the provider's application ID (`^[a-z][a-z0-9]{0,15}$`). It
  is the key, so the body carries no `service` field, and a tenant has at most
  one binding per provider.
- `endpoint` is an absolute URL without userinfo, query or fragment, at most
  2048 bytes: the provider's tenant host plus its API path. It must be
  `https` outside a development mode, because demo-live serves Xolo over
  `http`.
- `audience` is the value the provider expects in `aud`, 1 to 255 bytes
  without control characters.
- A binding never carries a credential.
- The event type is `service_binding.updated.v1`, with identifier-only data,
  and the ownership is `control_plane`.
- An application that serves the extension lists it in the `resources` of its
  profile manifest. The console does not rely on it: the console's syncer
  cannot read ownership, so bindings are enabled by configuration, and an
  application that does not serve the extension answers 404, shown like any
  other rejection.

## 2. Console

Configuration (`internal/config/config.go`, `Application`):

- `CONSOLE_APP_<ID>_BINDINGS`: IDs of other declared applications that this
  application calls (`CONSOLE_APP_CHAT_BINDINGS=xolo`). Each target must
  exist, differ from `<ID>` and appear once.
- `CONSOLE_APP_<ID>_API_PATH` (an absolute path without query) and
  `CONSOLE_APP_<ID>_AUDIENCE` (1 to 255 bytes, no surrounding spaces or
  control characters): required on any application that is the target of a
  binding.
- While each application has a single instance, placement is the target
  application's configuration. With cells, a per-tenant placement table comes
  later, and the binding resource does not change.

Domain (`internal/core/appsync/domain`):

- `App.Bindings []Binding{ServiceID, PublicURL, APIPath, Audience}`.
- After the domains, `Plan` adds `PUT .../service-bindings/<serviceID>`
  (`BindingPath`):
  - `endpoint` (`BindingEndpoint`) is the scheme and port of the provider's
    `PublicURL`, then `TenantHostname(slug, provider)`, then `APIPath`;
  - `status` is suspended whenever the tenant or its domain is not active,
    the same rule as for the domain.
- The binding is written without waiting for the provider's sync. Until the
  provider has synced the tenant, chat's call gets a 404 from it, which chat
  already explains. This avoids a `gateway_pending` state and the risk of
  blocking the purge.
- `BindingCollection`, keyed by application ID (`Collection.NamedKey`, which
  the App Covenant client checks instead of a UUID), so that `Stale` suspends
  a binding removed from the configuration.

Service (`internal/core/appsync/service/syncer.go`): `held` lists the
bindings only of an application that declares some, since one that does not
serve the extension would answer 404. Removing an application's last binding
therefore leaves it as it was; this is harmless, since a binding grants no
right.

Wiring and docs:

- `declaredApps` (`internal/cli`) resolves each binding target from the
  declared applications.
- `README.md`, `.env.dist`, the `doc.go` files of `config`, `appsync/domain`,
  `appsync/service` and `adapter/driven/appcovenant`, and decision D6 in
  `docs/roadmap.md`.

## 3. Chat (`../chat`)

- Replace the `gateway` resource (`internal/cli/gateway_resource.go`) with the
  contract's `binding` resource. Its ownership is `control_plane` in managed
  mode, and `local` read-only in standalone mode.
- Migration `000022_tenant_bindings` (up and down) replaces `tenant_gateways`
  with `tenant_bindings(tenant_id, binding_id, service, endpoint, audience,
  disabled_at, updated_at)`, with forced RLS and an updated purge hook. As in
  `000021`, the down migration refuses while bindings exist.
- `GatewayDirectory` (`internal/core/chat/port/driven/driven.go`) reads the
  binding whose `service` is `CHAT_XOLO_SERVICE` (default `xolo`).
  `GatewayAccess` carries `Endpoint` and `Audience`. The demo's split between
  the dial URL and the `Host` header goes away: chat calls the real endpoint.
- Credential: replace `CHAT_XOLO_AUTH=id_token` with a delegated mode (name to
  be confirmed). `GatewayCredentials` obtains a token for the binding's
  audience, using the mechanism the spike chose.
  - The session token is stored as it is today (`000021` stores the raw ID
    token) and is never logged.
  - The session ends no later than the token's expiry.
- Docs: `docs/roadmap.md` (slice 9, differences), `docs/provisioning-resources.md`,
  `docs/authentication.md`, `docs/security-privacy-checklist.md`, `README.md`,
  and the affected `doc.go` files.

## 4. Xolo (`../xolo`)

If the spike confirms it, configuration only:

- `ALLOWED_AUDIENCES=xolo` for a JWT with `aud=xolo`;
- or `REQUIRED_AUDIENCE=xolo` on the introspection path.

The `chat` audience is no longer accepted. Otherwise, make a focused change in
`internal/http/middleware/authn/oidctoken`.

## 5. demo-live (`../demo-live`)

- `env/console.env`: `CONSOLE_APP_CHAT_BINDINGS=xolo`,
  `CONSOLE_APP_XOLO_API_PATH=/api/v1`, `CONSOLE_APP_XOLO_AUDIENCE=xolo`.
- `env/chat.env`: delegated mode.
- `dex/config.yaml`: `trustedPeers`, or the equivalent the spike chose.
- `docs/mvp.md`: replace the "Gateway D8" section with this model.

## Verification

- app-covenant: static validation of the contract (`contract/validation.md`)
  and the runner.
- console: `go test ./internal/config ./internal/core/appsync/...`, then
  `make verify`.
- chat: focused tests, `make verify`, and `make test-contract` against the new
  draft.
- demo-live: run `make up` and create `acme`, then check that:
  - `GET /v1/tenants/{id}/bindings/xolo` on chat (mTLS) returns
    `endpoint=http://acme.xolo.localhost:13002/api/v1`, `audience=xolo` and
    `active`;
  - the owner can chat;
  - Xolo refuses a token with `aud=chat`;
  - suspending the `acme` domain suspends the binding, and chat refuses with
    an explanation.
