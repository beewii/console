# Implementation plan: service bindings and a Xolo-scoped token

Status: plan, 2026-10-22. Implements [Gateway](gateway.md).

## Context

[Gateway](gateway.md) replaces decision D8 of console-demo with two changes:

- the console writes a generic binding;
- chat sends Xolo a token whose audience is Xolo, instead of chat's own ID
  token.

Exploring the five repositories corrected three points of that document:

1. **An extension, not a core family.** The draft has no optional family:
   - the conformance runner always PUTs all seven families
     (`app-covenant/internal/conformance/scenarios.go:45-60`);
   - the manifest is closed (`resources.schema.json:89-111`);
   - an eighth family would force Xolo to serve it.

   The binding is therefore a standard extension resource. App Covenant
   specifies it outside the draft, and chat serves it through its existing
   extension registry (`chat/internal/adapter/driving/provisioning/resource.go:62-128`).
   The draft version and the runner do not change.
2. **Name and key.** The contract already uses "binding" for the
   `(issuer, subject)` link (`protocol.md:151`), so the resource gets its own
   name:
   - type: `service_binding`;
   - path: `/v1/tenants/{tenantID}/service-bindings/{serviceID}`;
   - key: `service_id`, the provider's application ID
     (`^[a-z][a-z0-9]{0,15}$`). The `service` field leaves the body, since it
     is now part of the key.

   `appcovenant.ListPage` currently requires a UUID key
   (`internal/adapter/driven/appcovenant/client.go:371-374`). It becomes
   configurable per collection.
3. **Enabled by configuration, not ownership.** The syncer cannot read an
   application's ownership (its `AppWriter` port has no `Ownership`). Instead,
   the operator declares `CONSOLE_APP_CHAT_BINDINGS=xolo`. An application that
   does not serve the extension answers 404, and the rejection is shown like
   any other.

Credential: the pinned Dex image is `master@4a50ee5`. Nothing on disk confirms
whether it supports token exchange, cross-client trust or introspection.
`api.proto` does declare `trusted_peers`. Chat already receives
`token.AccessToken` (`oidc/provider.go:153`) but never reads it. The spike
blocks the credential work only, not the binding.

Delivery is one PR per repository, in this order: spike, app-covenant, chat,
console, then xolo and demo-live. Chat ships before the console, because the
console writes into chat.

## Step 0: credential spike (documentation only)

Run `make up` in demo-live. Against Dex at `http://localhost:15556/dex`:

- Read `GET /.well-known/openid-configuration` and note
  `grant_types_supported` and `introspection_endpoint`.
- Cross-client trust: set `trustedPeers: [chat]` on the `xolo` client, sign in
  to chat with the `audience:server:client_id:xolo` scope, and decode the ID
  token (`aud`, `azp`).
  - Check whether chat can get this token separately from its sign-in ID
    token, for example through a refresh token grant with the audience scope.
  - This matters because chat's sign-in requires `aud == [chat]`
    (`oidc/provider.go:168`).
- Token exchange: try `urn:ietf:params:oauth:grant-type:token-exchange` with
  the member's token as the subject token and `audience=xolo`.

Record the result in [Gateway](gateway.md), in a "Credential spike" section:
the chosen mechanism, the token lifetime, and the effect on the chat session.
If no Dex mechanism works, keep `ALLOWED_AUDIENCES=xolo,chat` for demo-live,
record the gap, and ship the rest.

## Step 1: App Covenant (`../app-covenant`)

Add `contract/extensions/service-binding.md`, covering:

- the resource, its path, and its key (`tenant_id` and `service_id`);
- `endpoint`: an absolute URL, `https` outside development, at most 2048
  bytes, with no userinfo, query or fragment;
- `audience`: 1 to 255 bytes, no control characters;
- `status`: `active` or `suspended`;
- no credential, ever;
- the event `service_binding.updated.v1` and `control_plane` ownership;
- the status rule: it revokes only the link, and the provider applies its own
  suspensions;
- discovery through the application's profile manifest (`resources[]`).

Also:

- Add `contract/extensions/service-binding.schema.json` with
  `ServiceBindingKey`, `Request`, `Representation`, `Item` and `Page`, modelled
  on `resources.schema.json` (Member, l.408-519).
- Add and index the examples `contract/examples/service-binding-*.json`.
- Update the fixture count in `scripts/validate.py:71,72,89`,
  `contract/validation.md:13` and `README.md:20`.
- Update `contract/README.md` (file table) and `evolution.md`, with the
  decision "Service bindings: extension outside the draft, no version
  negotiation".
- Verify with `make verify`, which includes `make validate`.

## Step 2: chat (`../chat`)

### Domain (`internal/core/chat/domain/gateway.go`)

- Replace `GatewayConfiguration` with
  `ServiceBinding{TenantID, ServiceID, Endpoint, Audience, Status, UpdatedAt}`.
- Replace `NormalizeGatewayConfiguration` with
  `NormalizeServiceBinding(b, httpsOnly)`, reusing the existing URL validation
  (l.56-82) for `endpoint`.
- Remove `ErrGatewayConflict`, since a tenant may now have several bindings,
  and remove `GatewayAuthIDToken`.
- `TenantGateway{Endpoint, Audience string; Active bool}`.
- `GatewayAccess{BaseURL, Token}`, without `Host`.

### Resource

`internal/cli/service_binding_resource.go` replaces `gateway_resource.go`:

- same structure: descriptor, `MapError`, ETag `W/"u-<microseconds>"`;
- type `service_binding`;
- ownership `control_plane`, or `local` in standalone mode (`serve.go:157-164`).

### Persistence

Migration `NNN_tenant_service_bindings` (up and down), at the next free number.

The up migration:

- refuses while `tenant_gateways` has rows, then drops that table;
- creates `tenant_service_bindings(tenant_id uuid FK, service_id text CHECK
  pattern, endpoint text <= 2048, audience text 1..255, disabled_at,
  updated_at, PRIMARY KEY (tenant_id, service_id))`;
- enables and forces RLS, with the same `chat_provisioner` and `chat_app`
  grants as `000021`;
- updates `purge_product_resources`.

The down migration mirrors it and refuses while bindings exist. The session
`id_token` columns stay.

`persistence/service_binding_store.go` replaces `gateway_store.go`:

- `Ensure`, without the ID conflict;
- `Read` and `List`;
- `TenantGateway(ctx, tenantID)`, which reads the binding whose `service_id`
  is `CHAT_XOLO_SERVICE`, passed to the store as a parameter.

### Configuration (`internal/config/config.go:114-143`, `validateChat` l.458-479)

- `CHAT_XOLO_AUTH`: `api_token` (default) or `delegated`, which replaces
  `id_token`. It keeps the same constraints: managed mode, the generic OIDC
  provider as the only provider, and an empty base URL and token.
- `CHAT_XOLO_SERVICE`: default `xolo`, application ID pattern.

### Xolo client (`internal/adapter/driven/xolo/client.go:106-120`)

Remove the `request.Host` override: chat calls the binding's endpoint
directly.

### Credential (depends on the spike)

- Add a `GatewayCredentials` port in `internal/core/chat/port/driven`:
  `Token(ctx, identity, audience) (string, error)`.
- `service.access` (`service.go:153-168`) calls it with `binding.Audience`.
- The implementation is the simplest one the spike validates, as an OIDC
  adapter in `internal/adapter/driven/oidc`.
- If the spike keeps the session token unchanged, the implementation returns
  `Identity.GatewayToken`, and the audience is documentation only.

### Tests

Rewrite the existing gateway tests:

- `domain/gateway_test.go`
- `service/gateway_test.go`
- `cli/gateway_resource_test.go`
- `persistence/gateway_store_integration_test.go`
- `migration_integration_test.go`
- `xolo/gateway_test.go`
- `http/chat_gateway_test.go`
- `config_test.go`

`manifest_integration_test.go` keeps 9 resources.

### Docs

- Update `docs/roadmap.md` (slice 9, differences),
  `docs/provisioning-resources.md`, `docs/authentication.md`,
  `docs/security-privacy-checklist.md` and `README.md`.
- Update the `doc.go` files of `config`, `persistence`, `xolo` and
  `chat/domain`.
- Fix the stale comment at `oidc/provider.go:223-241`.

Verify with `make verify`, `make test-integration` and `make test-contract`.

## Step 3: console

### Configuration (`internal/config/config.go`)

- Add to `Application` (l.119-134): `Bindings []string env:"BINDINGS"`,
  `APIPath string env:"API_PATH"`, `Audience string env:"AUDIENCE"`.
- Add a second pass to `validateApplications` (l.466-539), after the loop, so
  that `seen` is complete:
  - each target is declared, differs from the application, and appears once;
  - a target has a valid `isRequestPath(APIPath)` (l.615);
  - a target has an `Audience` that is not empty, is at most 255 bytes, and
    has no control characters.
- Document the variables in `.env.dist` (l.93-124) and in the `README.md`
  "Application registry" section (l.233-327), including the sentence at
  l.275-293 on what the worker syncs.

### Domain (`internal/core/appsync/domain`)

In `domain.go`: add `App.Bindings []Binding`, with
`type Binding struct{ ServiceID, PublicURL, APIPath, Audience string }`.

In `sync.go`:

- `BindingPath(tenantID, serviceID)` returns
  `tenantPath + "/service-bindings/" + serviceID`.
- `BindingEndpoint(slug, binding)` builds the URL from three parts:
  - the scheme and port of `PublicURL`;
  - the host `TenantHostname(slug, App{PublicURL: binding.PublicURL})`;
  - the path `APIPath`.
- `Plan` (l.118) adds one write per binding after the domains, with the body
  `{endpoint, audience, status}`.
  - `status` is suspended when `sent(snapshot.Status)` is not active, or when
    `domainStatus` is suspended.
  - Update the `Plan` comment.
- `Collection` (l.185) gets a `NamedKey bool` field: the key is an application
  ID instead of a UUID.
- `BindingCollection(tenantID)` has `KeyField: "service_id"` and
  `Fields: endpoint, audience, status`.

In `internal/adapter/driven/appcovenant/client.go:371-374`: validate the key
according to `NamedKey` (the application ID pattern) instead of always
requiring `canonicalUUID`.

### Service (`internal/core/appsync/service/syncer.go`)

- `held` (l.569-606) lists `BindingCollection` only when
  `len(s.app.Bindings) > 0`, because an application without the extension
  would answer 404.
- `Stale` then suspends a binding removed from the configuration, as long as
  at least one binding is still declared.
- Document in `doc.go` that removing the last binding does not suspend it. This
  is harmless: a binding grants no right.
- Nothing else changes: `reconcile` already sends `Plan` and then `Stale`.

### Wiring (`internal/cli/serve.go:164-181`, `declaredApps`)

Resolve each ID in `Bindings` into an `appsyncdomain.Binding` from the list of
applications. Update `internal/cli/declared_apps_test.go`.

### Docs

- `docs/roadmap.md`: add decision D6 and remove "its gateway configuration"
  (l.9).
- `docs/gateway.md`: correct sections 1 and 2 to match the context above
  (extension, `service_binding`, `service_id` key, enabled by configuration).
  Link both documents from `README.md` and the roadmap.
- Update the `doc.go` files of `config`, `appsync/domain`, `appsync/service`
  and `adapter/driven/appcovenant`.

### Tests

- `config_test.go`: a missing target, a self-reference, a duplicate, a missing
  or invalid `API_PATH` or `AUDIENCE`, and a valid case.
- `sync_test.go`, in the existing style (`testApp`, `paths`):
  - where bindings sit in `Plan`;
  - the endpoint (scheme, port, path);
  - suspension through the tenant and through the domain;
  - no write without a binding;
  - `Stale` on a removed binding;
  - `TestCollections` for `BindingCollection`.
- `client_test.go`: a page with a named key is accepted, and a UUID is still
  required everywhere else.
- `syncer_test.go`: `held` lists bindings only when the application declares
  some.

Verify with
`go test ./internal/config ./internal/core/appsync/... ./internal/adapter/driven/appcovenant ./internal/cli`,
then `make verify`.

## Step 4: Xolo and demo-live

Xolo needs configuration only:

- `XOLO_HTTP_AUTHN_OIDC_PROVIDER_DEX_ALLOWED_AUDIENCES=xolo`, instead of
  `xolo,chat` (`demo-live/env/xolo.env:24-26`);
- or, if the spike chooses introspection, `..._REQUIRED_AUDIENCE=xolo` with
  `XOLO_HTTP_AUTHN_OAUTH2TOKEN_ENABLED=true`.

No code changes, unless the spike requires an `azp` check, which
`oidctoken/authenticator.go:120-204` does not perform today.

demo-live:

- `env/console.env`: replace the commented D8 lines (l.57-60) with
  `CONSOLE_APP_CHAT_BINDINGS=xolo`, `CONSOLE_APP_XOLO_API_PATH=/api/v1` and
  `CONSOLE_APP_XOLO_AUDIENCE=xolo`.
- `env/chat.env` (l.36-41): `CHAT_XOLO_AUTH=delegated`.
- `dex/config.yaml`: whatever the spike requires (`trustedPeers`).
- `docs/mvp.md`: replace the "Gateway D8" section (l.264).

## End-to-end verification

Run `make up` in demo-live, create `acme` with its owner from `/platform`,
then check that:

- `GET https://localhost:18443/v1/tenants/{id}/service-bindings/xolo`, called
  with the console's mTLS certificate, returns
  `endpoint=http://acme.xolo.localhost:13002/api/v1`, `audience=xolo` and
  `status=active`;
- `/platform` shows chat as `Ready, synced`, with no drift, because the
  `service_binding.updated.v1` event carries the console's request ID;
- the owner configures a provider in Xolo, and a conversation works in chat;
- Xolo refuses a token whose only audience is `chat`, if the spike succeeded;
- suspending the `acme` domain in the console suspends the binding and chat
  shows an explained refusal; reactivating it restores the conversation.
