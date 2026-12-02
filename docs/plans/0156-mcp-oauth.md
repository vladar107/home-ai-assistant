# 0156 — OAuth for MCP servers

Status: `done`

Approved by the operator on 2026-12-01.

Operator decisions on 2026-12-01: connect by paste only, with the browser callback left to a
follow-up; build dynamic client registration; encrypt the credential store at rest in a
follow-up plan.

## Context

Plan 0136 added MCP servers from an operator catalog with two auth kinds: `none`, a shared
server with no credential, and `key`, where each user pastes their own key. That key is a
static secret the service issued out of band, such as an API key or a personal access token.
The client sends it unchanged in the header the entry names (`Authorization: Bearer ` by
default). It lives in `data/integrations/<principal>/mcp-<server>.json` through
`integration.Credentials`. Its non-secret record is a personal row in
`integration_connections` whose workspace ID is the origin of the server's URL, and the key is
not sent once the catalog's origin changes. OAuth was left to a later plan.

Many hosted MCP servers accept no key at all, only OAuth. Hosted issue trackers,
note-taking services and error trackers are examples. Their metadata, checked while writing
this plan, publishes Protected Resource Metadata, supports Client ID Metadata Documents and
Dynamic Client Registration, requires PKCE with `S256`, and sends the `iss` authorization
response parameter. Home Assistant's own MCP server, which plan 0152 considers, also signs in
through OAuth. It uses IndieAuth-style client IDs: the client ID is a URL, there is no
registration, and the redirect must share the client ID's scheme and host.

The first server to connect is the household's self-hosted Kaneo board (plan 0181). Its
metadata, read on 2026-12-01, shows the following:

- An unauthenticated `initialize` gets a 401 whose `WWW-Authenticate` names
  `resource_metadata`, with no `scope`.
- The PRM `resource` equals the MCP URL exactly, and the PRM names one authorization server
  whose issuer has a path.
- The authorization server metadata answers at the RFC 8414 path-inserted URI and not through
  OIDC discovery.
- It requires PKCE `S256`.
- It offers dynamic registration of public clients (`token_endpoint_auth_method: none`).
- It does not advertise CIMD, `scopes_supported`, a `revocation_endpoint`,
  `authorization_response_iss_parameter_supported`, or the `refresh_token` grant.

The MCP authorization specification is current at revision
[2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization).
The client in `internal/connectors/mcp` speaks the transport of 2025-11-25 and earlier.
Authorization is a transport-level layer common to both, and this plan follows the current
revision. It requires the following:

- Protected Resource Metadata (RFC 9728). It is found from `resource_metadata` in a 401's
  `WWW-Authenticate`, or else at the path-inserted and then the root well-known URI.
- Authorization server metadata, tried as RFC 8414 and then as OIDC discovery in a fixed
  order. The client rejects a document whose `issuer` differs from the one it asked for, and
  refuses to proceed when `code_challenge_methods_supported` is absent.
- PKCE with `S256`.
- The `resource` parameter (RFC 8707) in both the authorization and the token request,
  carrying the server's canonical URI.
- Issuer validation of the authorization response (RFC 9207). This is new in this revision.
- Client registration in this order: pre-registered, then Client ID Metadata Documents
  (CIMD) when the authorization server advertises `client_id_metadata_document_supported`,
  then Dynamic Client Registration (DCR), which this revision deprecates.
- Scopes taken from the challenge's `scope`, which is authoritative, or else from
  `scopes_supported`, with step-up on `403 insufficient_scope`.
- No token sent to a server other than one its own authorization server issued.
- Refresh tokens kept confidential in transit and storage.
- Redirect URIs that are loopback or HTTPS.

The [security best practices](https://modelcontextprotocol.io/docs/2026-07-28/tutorials/security/security_best_practices)
add SSRF guards for every URL learned during discovery. They also require the client to
validate authorization URLs and to accept tokens issued only for the intended resource.

What exists to build on:

- **Google sign-in** (`internal/connectors/google`) is an authorization-code flow with PKCE
  and `state`. `/settings` sends the consent link. The redirect URI is a plain HTTP loopback
  address that no server answers, so the user copies the failed address from the browser and
  pastes it into the chat.
  - A paste completes only the pending sign-in of the principal who pasted it, and only when
    its `state` matches.
  - The Google section's interceptor takes any loopback address that carries a code or an
    error. It uses up that principal's pending Google sign-in before checking it.
  - Pending sign-ins live in memory for ten minutes, one per principal.
  - The refresh token is stored through `integration.Credentials`, and the access token stays
    in memory.
  - A refresh token the token endpoint rejects is remembered until the user reconnects.
  - Disconnect revokes the grant as best effort.
- **The credential store holds plaintext.** Files are mode 0600 inside 0700 directories on
  the NAS volume, and nothing encrypts them at rest. Data backups and filesystem snapshots
  copy them as they are. The model subscription in `internal/connection` uses Pi's
  `auth.json`, kept the same way.
- **The web search guard** (`internal/connectors/web/guard.go`) resolves every host itself
  and dials only public addresses, redirect hops included. That defeats DNS rebinding and
  encoding tricks without parsing addresses by hand. It offers only `GET`, and it follows up
  to five redirects.
- **The official Go SDK** (`modelcontextprotocol/go-sdk`, v1.8) has a client-side
  `auth.AuthorizationCodeHandler`. It supports CIMD, pre-registration and DCR, validates
  `iss`, and leaves the redirect to the caller. It drives the SDK's own transport, depends on
  `golang.org/x/oauth2`, and fetches through `http.DefaultClient` unless given another
  client. `go.mod` has neither the SDK nor `x/oauth2`, and 0136 chose a hand-written client.

## Goal

The operator can declare a catalog server as `oauth`. Each user connects it from `/settings`
by approving access in their browser and pasting the resulting address into the chat. The
assistant then calls that server's allowlisted read tools with that user's own token. The
token is bound to the user, the server, the server's resource URI, and its issuer. It is
refreshed without the user's help when the server issues a refresh token, never sent
anywhere else, never logged, and removed, and revoked where the server allows it, when the
user disconnects.

Success means the following:

- Two users connect the same OAuth server, and each sees only their own data.
- Connecting works from anywhere by pasting the address.
- A paste completes only the pasting principal's own pending authorization.
- A refresh survives a restart.
- A server that points discovery at a private address it is not allowed, at another issuer,
  or at an authorization server without PKCE is refused before any user is sent anywhere.

## Decisions

- **Three auth kinds, told apart by who mints the credential.**
  - `none` is unchanged.
  - `key` stays for a static secret the user obtained from the service themselves, such as
    an API key or a personal access token. It is sent in the header the entry names, is never
    refreshed, and works until the user replaces it.
  - The new `oauth` kind is for a token the user grants through the service's consent screen.
    It is short-lived, refreshable, bound to the server's resource URI and issuer, scoped, and
    always sent as `Authorization: Bearer`.
  - An `oauth` entry has no `key_header`, `key_prefix`, or `key_pattern`.
  - A service that accepts both kinds of credential is declared as one of them. The operator
    picks, and OAuth is preferred when the service offers it.
- **The operator declares an `oauth` entry fully.** Its `oauth` object holds the following
  fields:
  - `issuer` (required), the authorization server the operator expects.
  - `scopes` (required), the maximum scopes that may be requested. It may be empty for a
    server that defines none.
  - `resource` (optional), the resource URI the server's PRM must name. It defaults to the
    catalog URL in canonical form, and exists for a server that names its origin instead.
  - `client`, which is `metadata_document` (the default), `registered`, or `dynamic`.
  - For `registered` only, `client_id` and an optional `client_secret_file` read like
    Google's client secret file.
  - `private_network` (default `false`). Only when it is `true` may the catalog URL's origin
    and the issuer's origin resolve to a private address (see the SSRF guard).
  - `ca_file` (optional, only with `private_network`), a PEM file of extra roots trusted for
    this entry's requests alone, such as the household's own CA. The container's system
    roots stay unchanged for every other request.

  An `oauth` entry's `url`, `issuer` and `resource` must use HTTPS, and `resource` must share
  the `url`'s origin. Tests reach loopback simulators over HTTPS through the guard's injected
  resolver and dialer.
- **Connecting is by paste only.** There is one redirect URI,
  `HOME_AGENT_MCP_OAUTH_REDIRECT_URL`: a plain HTTP loopback address with a fixed port and
  path that no server answers, like Google's. The browser fails to load it, and the user
  copies the address from the address bar into the chat. No authorization response then
  reaches the application's HTTP server or the edge, and nothing is logged on the way. A
  browser callback is a follow-up (see Risks).
  - Startup refuses the redirect when it carries a query or a fragment.
  - Startup also refuses it when it equals the Google redirect, or when either one is a
    prefix of the other, compared by scheme, host, port and path.
- **Discovery follows the specification, and the operator's pin decides.** On Connect, the
  client sends an unauthenticated `initialize` and reads the 401's `WWW-Authenticate`, taking
  `resource_metadata` and `scope` from it. Without that header it tries the well-known URIs
  in the specification's order.
  - The PRM document's `resource` must equal the entry's resource.
  - Its `authorization_servers` must contain the pinned `issuer`. Otherwise Connect fails as
    "this service's sign-in changed", and the operator sees why in a log line that carries no
    URL.
  - When the server publishes no PRM at all, the pinned issuer is used, which the
    specification permits as pre-configured values.
  - Authorization server metadata is fetched in the specification's RFC 8414-then-OIDC order.
    The client requires an identical `issuer`, HTTPS `authorization_endpoint` and
    `token_endpoint`, and `S256` in `code_challenge_methods_supported`.
  - Issuers, the PRM's `authorization_servers`, and the response's `iss` are compared as
    exact strings, with no case folding, default-port elision, trailing-slash or
    percent-encoding normalization.
  - Every Connect runs discovery afresh and never uses a cached result.
  - The grant row records the token endpoint and the revocation endpoint from that discovery.
    Refresh and revocation use the recorded endpoints and need no discovery, so a refresh after
    a restart works even while discovery fails. A recorded endpoint that stops working fails
    the grant's refresh, and the row asks for a reconnect, which runs discovery again.
- **Every outbound OAuth request goes through an SSRF guard.** The web search guard moves to
  a shared package with no change to its behaviour.
  - The shared package exposes a guarded HTTP client for any method, with an option that
    follows no redirects. The OAuth client uses it with no redirects, HTTPS only, a ten-second
    deadline, and a 64 KiB response body cap.
  - It covers every discovery fetch, the token, revocation and registration requests, the
    CIMD self-check, and every MCP request of an `oauth` entry, which carries its token.
  - Private, loopback and link-local destinations are refused. The one exception: an entry
    with `private_network: true` may reach the origin of its own catalog URL and the origin of
    its pinned issuer at private addresses. Those are the RFC 1918 and unique local (ULA)
    ranges only; loopback and link-local stay refused even for them. An entry without the
    flag cannot have a public name re-pointed at the home network.
  - The grant row records the allowance and the allowed origins at Connect. Revoking a stale
    or orphan grant uses the recorded allowance, because the current entry may have changed
    or gone.
  - A URL the server or its metadata names is accepted only on those terms. This covers
    `resource_metadata`, the PRM's servers, and every endpoint.
  - The authorization URL the user is sent to must be `https`, or loopback `http` in tests.
  - Tests reach loopback simulators by injecting the guard's resolver and dialer. No runtime
    setting allows loopback.
- **Client registration: CIMD by default, with pre-registration and DCR as explicit choices.**
  - A CIMD client ID is an HTTPS URL that the authorization server fetches. A LAN-only
    application cannot serve it, so the operator publishes one static JSON document at a
    public HTTPS address they control, named by `HOME_AGENT_MCP_OAUTH_CLIENT_ID`.
  - The document describes a public native client:
    - `application_type: native`;
    - `token_endpoint_auth_method: none`;
    - `grant_types: [authorization_code, refresh_token]`;
    - the client name;
    - the loopback redirect as its only redirect URI.

    It holds no secret and names no household host, and the repository ships an example of
    it.
  - The document is not served by the application. It is fetched as a self-check on the
    first Connect after start: its `client_id` must equal its URL and its `redirect_uris`
    must contain the configured redirect. A mismatch fails Connect with the
    `cimd_mismatch` class and an operator log line.
  - A `metadata_document` entry is used only when the authorization server's metadata has
    `client_id_metadata_document_supported: true`. Otherwise Connect fails with the
    `cimd_unsupported` class, and the operator moves the entry to `registered` or `dynamic`.
  - `registered` uses an OAuth client the operator created at the service, bound to the
    pinned issuer. It authenticates with `none` when it has no secret file. With a secret
    file it uses `client_secret_basic`, or `client_secret_post` when that is the only one of
    the two that `token_endpoint_auth_methods_supported` lists. The same method is used for
    the token, refresh and revocation requests.
  - `dynamic` registers a public native client once per issuer, with
    `token_endpoint_auth_method: none` and the loopback redirect. A registration response
    that assigns another authentication method or a secret is refused as
    `dynamic_unsupported`. The household-wide registration then holds no secret. Its row in
    a new table, `mcp_oauth_clients`, holds the issuer, the redirect, the client ID and the
    registration time.
    - A changed issuer or redirect registers again.
    - An `invalid_client` from the token endpoint during a Connect deletes the registration
      and fails that Connect with "try again", because the code was issued to the old client
      ID. The next Connect registers anew.
    - Each grant row keeps the client ID it was issued to and refreshes with it, so a new
      registration leaves other users' grants alone.
    - A `registration_access_token` in the response is discarded.
    - The operator chooses it only for an authorization server without CIMD, because this
      revision deprecates DCR. The client does not refuse it for a server that also offers
      CIMD.
  - The client never chooses a registration path on its own beyond what the entry says.
- **An authorization belongs to the principal who started it.** Connect on an `oauth` row in
  `/settings` sends the consent link as a URL button. It says the link expires in ten minutes,
  and that the address the browser ends on is to be pasted into this chat. The model has no
  tool to start, finish, or see an authorization.
  - Only one authorization is pending per principal, in memory. It holds the following:
    - the server;
    - the PKCE verifier and `state`;
    - the recorded issuer and its `authorization_response_iss_parameter_supported`;
    - the requested scopes;
    - the endpoints and the client.

    A restart drops it, and it holds no token.
  - `state` is 32 random bytes and is compared in constant time.
  - A paste completes only the pasting principal's own pending authorization, and only when
    its `state` matches, as Google's does. A `state` that does not match leaves the pending
    authorization in place.
  - The client validates `iss` by the specification's RFC 9207 table before the code is sent
    anywhere. An `iss` that fails uses up the pending authorization. A mismatched error
    response is neither acted on nor shown.
  - Taking a pending authorization is atomic, and it is used up before the code exchange
    starts, so a repeated paste exchanges nothing.
  - A successful exchange stores the grant at once and replies with the server and the
    granted scopes.
  - A denied consent replies "Access to <server title> was not granted. Use /settings to try
    again."
  - A message is routed as an MCP paste when its text, trimmed, parses as a URL whose
    scheme, host, port and path equal the configured redirect's. Startup compares the
    redirects the same way. The routing runs ahead of the Google section's interceptor, so a
    paste for an MCP server never uses up a pending Google sign-in.
  - A message that contains the redirect's address anywhere but does not parse as one is
    also deleted, kept from the model, and answered with "paste only the address".
  - A pasted address is removed from the chat and never becomes a turn, also when its update
    is delivered again. It is kept from the model even with no authorization pending.
- **Grants are stored per principal, server, resource and issuer.**
  - The refresh token, the access token and its expiry go in a credential record through
    `integration.Credentials`, in the same file conventions (0600 files inside 0700
    directories), under `mcp-<server>`.
  - The record carries its kind, so it is either a key or a grant. A key record is never
    read as a grant and a grant record is never read as a key. When the operator switches an
    entry between `key` and `oauth`, the old secret is never sent, and the row asks the user
    to connect again.
  - A new table `mcp_oauth_grants` holds the non-secret part:
    - the resource URI, the issuer and the client ID;
    - the granted scopes;
    - the recorded token and revocation endpoints;
    - the state (`active`, `needs_more_access`, `refused`, `reconnect`), the step-up count
      and its window;
    - the connected and refreshed times.

    The existing `integration_connections` row stays the switch and the connection record
    as for `key`. Its single workspace field cannot hold these.
  - The credential file is written first and the grant row second. The grant row is
    authoritative:
    - A file with no row is ignored and removed on the next Connect or Disconnect.
    - A row with no file asks for a reconnect.
  - Migration numbers are assigned when the chunk is rebased before landing, because parallel
    plans hold the next ones.
  - `mcp_oauth_grants` is listed in `ExcludedFromExport`, because a grant is not portable: an
    export restores the switch, and the user connects again. `mcp_oauth_clients` holds no
    principal's rows, so no principal export includes it.
  - A grant whose resource or issuer differs from the catalog's is stale. Its token is not
    sent, and the row asks for a reconnect, as a key with a changed origin does today. A
    stale grant is revoked only at its own recorded revocation endpoint, never at the new
    issuer's.
  - A reconnect replaces the grant. The replaced grant is revoked only when it came from
    another issuer or another client ID, because some authorization servers revoke the
    client's whole authorization on any revocation, which would take the new grant with it.
  - A registered client's secret is sent only for a grant issued to that client by that
    issuer; a grant whose client ID changed is stale.
  - Switching an entry to `key` revokes and removes a grant it replaces.
  - A grant of a server the operator removed from the catalog is never used. `/settings`
    lists it as an orphan row with Disconnect only, which removes and revokes it.
  - With no refresh token issued, the access token is used until it expires, and the row then
    asks for a reconnect.
  - The application does not encrypt the store at rest. Backups and filesystem snapshots
    keep a token after the user disconnects, so revocation at the authorization server is
    the only real removal. Encryption is a follow-up plan for every integration.
- **Refresh rotates safely.** A refresh is tried whenever the grant holds a refresh token,
  whatever `grant_types_supported` says. One refresh at a time runs for each grant, under a
  lock held in the process.
  - A refresh starts within a minute of expiry, or once after a 401.
  - The refresh request carries `resource`.
  - The rotated refresh token is written before the new access token is used. A write that
    fails loses the grant, which is logged, and the row asks for a reconnect.
  - The same per-grant lock is held by Connect's grant write and Disconnect's removal. A
    refresh stores its rotation only while the row and the file still hold the grant it
    refreshed. Otherwise it revokes the rotated tokens and stores nothing.
  - Refresh outcomes:

    | Outcome | Effect |
    | --- | --- |
    | Success | Rotation written, then the new access token used |
    | `invalid_grant` | Remembered; the row asks for a reconnect |
    | `invalid_client`, any other 4xx except 408 and 429, a 200 that is not a valid token response, a token type other than Bearer | The row asks for a reconnect |
    | A grant beyond the maximum | Revoked; the row asks for a reconnect |
    | Dial failure (request never sent), timeout after sending, 408, 5xx, 429 | Grant kept; back off |

  - Backing off keeps the grant and retries with the same refresh token, from one minute,
    doubling to fifteen, or after `Retry-After` when a 429 names it. While the current access
    token is still valid, calls keep using it. Once it has expired, calls fail as
    unavailable until a refresh succeeds.
  - A token the server rotated without the response arriving surfaces later as
    `invalid_grant`.
  - The MCP session is not ended by a refresh: the client takes the current access token on
    every request.
- **The operator's maximum caps the scopes.**
  - A challenge's `scope` is authoritative. When it is not a subset of the entry's `scopes`,
    Connect is refused with "this service asks for more access than the household allows".
  - Without a challenge scope, the request is the PRM's `scopes_supported` intersected with
    the entry's `scopes`. When neither the challenge nor the PRM names scopes, the request
    is the entry's `scopes`, and no `scope` parameter is sent when that is empty.
  - `offline_access` is added when the authorization server lists it. It is exempt from the
    cap.
  - A token response must have `token_type` Bearer, compared without case. A response
    without `scope` granted the requested set.
  - A token response that grants more than the maximum plus `offline_access` is revoked and
    refused. This holds for the first exchange and for every refresh.
  - Tools remain reads that the catalog allowlists. Scopes are a second fence, not the first.
- **Step-up is reported, not run in the middle of a turn.**
  - A `403 insufficient_scope` whose scopes are within the maximum marks the grant "needs
    more access". The call fails with a result the model can explain, and the row's Reconnect
    asks for the union of the old and new scopes.
  - A challenge beyond the maximum fails the call as `scope_exceeded` and leaves the grant
    usable for its other tools, because no reconnect could grant it.
  - A challenge for scopes the grant already holds fails the call as `forbidden` without
    marking the grant, because a reconnect cannot help either.
  - A challenge counts only when it is drawn by the token the grant still holds.
  - A grant asks for more access at most twice in 24 hours. A third challenge in that window
    marks the grant refused until the user reconnects, so a server cannot loop the user. A
    reconnect inside the window keeps the count, and the union of scopes to ask for is
    stored on the grant row, so both survive a restart.
  - Ending an MCP session never refreshes a token or changes a grant.
- **Disconnect revokes as best effort.**
  - It forgets the session and the list, removes the credential record and the grant row,
    and turns the switch off.
  - It then revokes the refresh token, or else the access token, at the recorded
    `revocation_endpoint` (RFC 7009) when there is one.
  - A failed revocation is logged, and the grant is gone here either way.
  - Without a revocation endpoint, as on the first target, the token is removed here and
    lapses at its expiry. The reply says that access may need to be removed in the service
    itself.
- **No token reaches anything but its own resource.**
  - An OAuth token goes only to the catalog URL it was issued for. It goes to no sidecar,
    relay, or other server, and never into a tool result, a log, a trace, an export, or the
    model's context.
  - The client follows no redirects, so a token is not carried elsewhere.
  - A local sidecar that needs an upstream OAuth API is its own OAuth client. The application
    never passes it a user's token.
- **Failures are classified and observable without secrets.**
  - Logs carry the principal, the server, the step, and a class such as `invalid_entry`,
    `discovery`, `resource_mismatch`, `issuer_mismatch`, `pkce_unsupported`,
    `cimd_unsupported`, `cimd_mismatch`, `dynamic_unsupported`, `ssrf_refused`,
    `state_unmatched`, `iss_mismatch`, `invalid_grant`, `invalid_client`, `scope_exceeded`,
    `unavailable`, or `cancelled`. A resource mismatch reads to the user as "this service's
    sign-in changed", as an issuer mismatch does.
  - Logs never carry a token, code, verifier, `state`, or a URL with its query.
  - Counters for connects, refreshes and step-ups by server and outcome follow the
    connector's existing ones.
- **A hand-written client, no new dependency.** The SDK's handler assumes the SDK's transport
  and a default HTTP client, and adopting it would reverse 0136's decision. The flow is a few
  hundred lines on top of what the Google client already does. The SDK's handler is the
  reference implementation for conformance.

## Approach

Thirteen chunks run in nine waves, with the full test suite passing after each. Each chunk
lands as one conventional commit. Chunks in the same wave are independent and own disjoint
files. Tiers come from Jev's `plan-tier` preset: Simple goes to Sonnet and Complex to Opus.

| Wave | Chunks |
| --- | --- |
| 1 | 1, 2, 3, 4 |
| 2 | 5 |
| 3 | 6 |
| 4 | 7, 8 |
| 5 | 9 |
| 6 | 10 |
| 7 | 11 |
| 8 | 12 |
| 9 | 13 |

1. **Shared outbound guard** (Complex; Jev complex 0.91; no dependencies). Move the address
   checks and the guarded dialer from `internal/connectors/web/guard.go` into a shared
   package. Add the following:
   - a guarded HTTP client for any method;
   - an option that allows named origins to resolve to private addresses;
   - a mode that follows no redirects.

   Web search behaves as before.
   - Files: new `internal/netguard/`, `internal/connectors/web/guard.go`, tests.
   - Acceptance:
     - The web guard's existing tests pass unchanged.
     - New tests refuse private, loopback, link-local, IPv4-mapped and NAT64-embedded
       addresses.
     - An allowed origin at a private address is accepted, and a different origin at the
       same address is refused.
     - An allowed origin resolving to a loopback or link-local address is refused.
     - A redirect is refused in no-redirect mode.
     - A `POST` goes through the same checks.
     - Extra roots apply to the client built with them and to no other.
2. **Catalog and settings** (Simple; Jev simple 0.49, below the threshold, kept Simple: the
   chunk is validation copied from the `key` checks beside it; no dependencies). Add the
   following:
   - `auth: "oauth"`, the `oauth` object and its validation;
   - `HOME_AGENT_MCP_OAUTH_CLIENT_ID` and `HOME_AGENT_MCP_OAUTH_REDIRECT_URL`.

   Wiring drops `oauth` entries before it builds the connector, until chunk 13 builds the
   OAuth client, so they appear nowhere and reach no server on `main` in between.
   - The redirect is required when any entry is `oauth`. The client ID is required when any
     entry uses `metadata_document`.
   - The redirect must be plain HTTP loopback, with no query or fragment. It must not equal
     the Google redirect, and neither may be a prefix of the other.
   - `ca_file` is allowed only with `private_network`, and must hold at least one
     certificate.
   - Files: `internal/config/mcp.go`, `internal/config/mcp_test.go`, the MCP catalog
     hand-off in `internal/wiring/`, `deploy/mcp-servers.example.json`, `.env.example`,
     `deploy/nas.env.example`, a CIMD document example under `deploy/`.
   - Acceptance:
     - An invalid entry stops startup with a message that echoes no URL.
     - A `registered` entry without `client_id` is refused, and so are key fields on `oauth`.
     - A redirect that prefixes the Google redirect is refused.
     - A catalog with an `oauth` entry starts, and the entry is not offered.
3. **Grant and client storage** (Complex; Jev complex 0.97; no dependencies). This chunk
   adds the following:
   - the `mcp_oauth_grants` and `mcp_oauth_clients` migrations and their repository methods;
   - `mcp_oauth_grants` listed in `ExcludedFromExport`;
   - a typed credential record in `integration.Credentials` that carries its kind, keeps the
     existing file conventions, and leaves the plain token record readable as a key.
   - Files: `internal/store/sqlite/migrations/`, `internal/store/sqlite/` (repository and
     tests), `internal/wiring/export.go`, `internal/integration/credentials.go`, tests.
   - Acceptance:
     - A grant round-trips, and a principal's grant is invisible to another.
     - A client registration round-trips per issuer and redirect.
     - An operator-placed key file still reads as a key and never as a grant, and a grant
       record never reads as a key.
     - A written grant file has mode 0600 and its directories 0700.
     - `TestEveryPrincipalTableIsExportedOrExcluded` passes.
4. **Simulators** (Complex; Jev complex 0.98; no dependencies). Two test servers that every later
   chunk tests against:
   - `internal/testutil/oauthsim`, a loopback authorization server:
     - metadata for each discovery variant (RFC 8414 and OIDC, with and without an issuer
       path) and for each client mode (CIMD, registration, neither);
     - an authorize endpoint that redirects with `code`, `state` and optionally `iss`, or
       with an error;
     - a token endpoint that checks the PKCE verifier, `resource` and client authentication,
       rotates refresh tokens, can issue none, can answer `invalid_grant` or
       `invalid_client`, can grant extra scopes, and can hang or close the connection;
     - revocation, registration, and the CIMD fetch;
     - every code, token and `state` it issues carries a marker, so tests can search logs
       and traces for them.
   - An OAuth mode for `internal/testutil/mcpsim`:
     - a 401 with `resource_metadata` and `scope`, or without the header;
     - a PRM document;
     - audience checks on the bearer token;
     - `403 insufficient_scope`;
     - hostile variants whose metadata points at another loopback port, another issuer, a
       server without PKCE, a `javascript:` or plain-HTTP authorization endpoint, or a
       redirecting metadata endpoint.
   - Files: new `internal/testutil/oauthsim/`, `internal/testutil/mcpsim/`, tests.
   - Acceptance: the simulators' own tests show a correct PKCE verifier and `resource`
     accepted and a wrong one refused, refresh tokens rotated, and each hostile variant
     served.
5. **Discovery and validation** (Complex; Jev complex 0.94; needs 1 and 4). Built in a new
   package, `internal/connectors/mcp/oauth`, with a typed error class per failure:
   - the `WWW-Authenticate` parser;
   - PRM discovery and validation against the entry's resource and pinned issuer;
   - authorization server metadata in order, with the exact issuer, HTTPS endpoint, PKCE and
     CIMD support checks;
   - the CIMD self-check;
   - every request through the guard in no-redirect mode, with the entry's
     `private_network` allowance and `ca_file` roots.
   - Files: new `internal/connectors/mcp/oauth/` (discovery files), tests.
   - Acceptance, as table tests against the simulators only, with no network:
     - `resource_metadata` from the header, path-inserted then root well-known URIs, and no
       PRM with a pinned issuer.
     - A PRM `resource` mismatch and a missing pinned issuer are refused.
     - The metadata order holds both with and without an issuer path.
     - An `issuer` that differs only by a trailing slash or by case is refused.
     - A missing `code_challenge_methods_supported` is refused.
     - A `metadata_document` entry against a server without CIMD fails as
       `cimd_unsupported`.
     - A CIMD document whose `client_id` or `redirect_uris` do not match fails as
       `cimd_mismatch`.
     - A `javascript:` or plain-HTTP authorization endpoint is refused.
     - A `resource_metadata` URL, an authorization server, or a token endpoint at another
       loopback port or at a private address it is not allowed is refused before any
       request reaches it. A redirecting metadata endpoint is refused.
6. **Authorization and exchange** (Complex; Jev complex 0.83; needs 5). In the `oauth` package:
   - the authorization URL with PKCE `S256`, `state`, `resource` and scope, after the scope
     rules in Decisions;
   - parsing a pasted address, then validating `state` and `iss` by RFC 9207;
   - the code exchange with `resource`;
   - client authentication for `none` and `registered`, shared by every later request;
   - the token response checks: `token_type`, and the scope cap with revocation of an
     over-broad grant;
   - revocation.
   - Files: `internal/connectors/mcp/oauth/` (authorization, exchange, client
     authentication and revocation files), tests.
   - Acceptance, against the simulators:
     - The token request carries the PKCE verifier and `resource`.
     - These each complete nothing: an `iss` mismatch, an absent `iss` where it is
       advertised, and an unknown `state`.
     - A challenge scope beyond the maximum is refused. Without a challenge, the request is
       capped by the maximum, and `offline_access` is added when listed.
     - An over-broad grant is revoked and refused.
     - A `registered` client with a secret uses `client_secret_basic`, or
       `client_secret_post` when only that is listed.
7. **Dynamic registration** (Complex; Jev complex 0.98; needs 3 and 6). In the `oauth`
   package, in its own file, registration of a public native client. It registers once per
   issuer and redirect, stores the result in `mcp_oauth_clients`, and registers again when
   the issuer or redirect changes or the token endpoint answers `invalid_client`.
   - Files: `internal/connectors/mcp/oauth/` (registration file), tests.
   - Acceptance:
     - A second user reuses the registration.
     - A changed issuer registers anew.
     - `invalid_client` during a Connect deletes the registration and fails that Connect,
       and the next Connect registers anew.
     - Another user's grant keeps refreshing with its own client ID after a re-registration.
     - A response with a secret or another authentication method fails as
       `dynamic_unsupported`.
8. **Token source and refresh** (Complex; Jev complex 0.98; needs 3 and 6). In the `oauth`
   package, in its own files:
   - a token source per grant over the credential record and the grant row;
   - the refresh lock;
   - `resource` on refresh;
   - rotation written before use;
   - `invalid_grant` remembered;
   - backoff on unavailability;
   - the scope cap on refresh responses.
   - Files: `internal/connectors/mcp/oauth/` (token source files), tests.
   - Acceptance, against the simulators:
     - Concurrent callers cause one refresh.
     - A rotation survives a restart.
     - Each row of the refresh outcome table has a case.
     - A hanging or closed token endpoint keeps the grant and backs off. A still-valid
       access token keeps working meanwhile, and an expired one fails the call as
       unavailable.
     - A failed write of the rotated token asks for a reconnect.
     - An over-broad refresh is revoked.
9. **Transport integration** (Complex; Jev complex 0.94; needs 8). In the connector's client and
   transport:
   - an `Authorize` hook in the client's `Options` that is read on every request;
   - every request of an `oauth` entry through the guard, following no redirects;
   - 401 handling: refresh once, retry once, then ask for a reconnect;
   - 403 step-up as "needs more access", with its bound;
   - list and session keys by grant rather than by token;
   - the errors the model sees.
   - Files: `internal/connectors/mcp/client.go`, `transport.go`, `errors.go`, tests.
   - Acceptance, against the simulators:
     - Every MCP request carries `Authorization: Bearer`, and a 401 refreshes once.
     - `insufficient_scope` within the maximum shows "needs more access", and a third
       challenge in 24 hours marks the grant refused.
     - The MCP session survives a refresh.
10. **Connector flow** (Complex; Jev complex 0.53, below the threshold, kept Complex: it
    joins every earlier piece; needs 7 and 9). In the connector's service:
    - `BeginAuthorization` and `CompletePaste` over the atomic pending store;
    - stale grants, `key`/`oauth` switches, and orphan grants;
    - Disconnect with revocation at the recorded endpoint;
    - the status states for `/settings`;
    - reconciling a file with no row and a row with no file;
    - counters and log classes.
    - Files: `internal/connectors/mcp/service.go`, a new flow file beside it, tests.
    - Acceptance, against the simulators:
      - Two principals' tokens never cross.
      - Hostile discovery is refused before any link is built.
      - A paste with another principal's `state` completes nothing, and a repeated paste
        exchanges nothing.
      - A grant made stale by a changed URL or issuer is not sent, and is revoked only at
        its recorded endpoint, under its recorded allowance.
      - A `key`→`oauth` switch, and back, never sends the old secret.
      - Disconnect removes the record and the row, turns the switch off, and calls
        revocation.
      - No marker-tagged code, token, verifier or `state` appears in any captured log line
        or counter label. The OAuth code opens no trace spans.
      - The connect, refresh and step-up counters move by outcome.
11. **Telegram redirect routing** (Complex; Jev complex 0.37, below the threshold, kept
    Complex: it guards secrets from the model and from Google's interceptor; needs 10). In `internal/telegram`,
    the interceptor for messages that start with the MCP redirect, ordered ahead of the
    Google section's interceptor:
    - completion through `CompletePaste`;
    - deletion of the message;
    - the guard that keeps it from the model, also on redelivery and with nothing pending.
    - Files: a new `internal/telegram/services_oauth.go`, the Services section's
      `intercept` and `guard` in `internal/telegram/services.go`, the section order if
      Services does not already precede Google, tests.
    - The replies to every paste outcome, including the denied-consent text, live here
      beside the routing.
    - Acceptance:
      - A pasted address completes and is deleted, also with surrounding whitespace.
      - Text around the address is deleted, kept from the model, and answered with "paste
        only the address".
      - An MCP paste leaves a pending Google sign-in usable, and a Google paste still
        completes Google.
      - A matching address with nothing pending reaches no server and no model.
12. **Telegram rows and replies** (Simple; Jev complex 0.30, below the threshold, set
    Simple: it copies the existing `key` rows, texts and their principal checks; needs 11,
    because both edit `services.go`). Work in
    `internal/telegram/services.go` and its help and privacy text:
    - the `oauth` rows in the Services section: Connect with the link button, Reconnect for
      stale and needs-more-access grants, Disconnect, and orphan rows;
    - the Connect and Disconnect replies, including the no-revocation note;
    - the `/privacy` lines;
    - the `services` help topic.
    - Files: `internal/telegram/services.go`, the help and privacy text, tests.
    - Acceptance:
      - A full catalog with `oauth` rows renders in each status state.
      - `/privacy` names what an OAuth grant stores and where.
      - Another principal's button press does nothing.
13. **Wiring, documentation and end to end** (Complex; Jev complex 0.96; needs 12).
    - Build the guard, the OAuth client and the token sources in wiring, and drop chunk 2's
      removal of `oauth` entries.
    - End-to-end tests through the Telegram simulator:
      - connect by paste;
      - a tool call with the token;
      - refresh across a restart;
      - step-up;
      - disconnect with revocation;
      - export and import restore the switch but no grant.
    - Update `docs/architecture.md` and `docs/operations.md`. Cover:
      - how to publish the CIMD document;
      - how to pin an issuer;
      - when to set `private_network` and `ca_file`;
      - how to choose scopes;
      - what orphan rows mean.
    - Mirror the new settings into the local env files. Set this plan `done` in its own
      Status and in `docs/plans/README.md`. Wave 1's last commit sets both to `in-progress`.
    - Files: `internal/wiring/`, `internal/telegram/` integration tests, `docs/`, the env
      files, `docs/plans/README.md`.
    - Acceptance: the Validation list below.

**Before the first deploy, by the operator:**

- Publish the CIMD document if any entry uses `metadata_document`. The first target uses
  `dynamic` and needs no document.
- Give the first target's entry a `ca_file` with the household's CA, mounted from an
  ignored file, because the container trusts only public roots.
- Set the entry's `scopes` maximum to what the first target grants for reads. With an empty
  maximum, any scope in the token response is beyond it, and the grant is revoked. If the
  maximum is too narrow, the first connect fails as `scope_exceeded`, and its log line names
  the granted scopes, which are not secret.

**Live check, by the operator after deployment.** Connect the first target as a `dynamic`
entry with `private_network` and `ca_file` set, with reads only, and expect these outcomes:

- The pasted message disappears, the reply names the server and its scopes, and the row
  turns on.
- A read tool answers in a chat turn.
- After the access token's lifetime, a call either refreshes without help or, with no
  refresh token issued, the row asks for a reconnect.
- Disconnect turns the row off.

## Files affected

- `internal/netguard/` (new), `internal/connectors/web/guard.go`
- `internal/config/mcp.go`, tests, `deploy/mcp-servers.example.json`, `.env.example`,
  `deploy/nas.env.example`, a CIMD document example under `deploy/`
- Two new migrations in `internal/store/sqlite/migrations/`, `internal/store/sqlite/`
- `internal/integration/credentials.go`, `internal/wiring/export.go`
- `internal/connectors/mcp/` (service, flow, client, transport, errors) and new
  `internal/connectors/mcp/oauth/`
- `internal/testutil/oauthsim/` (new), `internal/testutil/mcpsim/`
- `internal/telegram/`, `internal/wiring/`
- `docs/architecture.md`, `docs/operations.md`, `docs/plans/README.md`

## Validation

- Formatting, module tidiness, vet, build, the full suite with and without the race detector,
  and `scripts/check-plans`, after every wave.
- Discovery and SSRF: the cases in chunk 5's acceptance.
- Flow:
  - The token request carries the PKCE verifier and `resource`.
  - These each complete nothing: an `iss` mismatch, an absent `iss` where it is advertised,
    an unknown or reused `state`, and another principal's `state` in a paste.
  - A denied consent sends the defined reply.
- Registration: CIMD self-check, `registered` client authentication, and DCR reuse,
  re-registration and refusal, as in chunks 5 to 7.
- Tokens:
  - Every MCP request carries `Authorization: Bearer`, and two users' tokens never cross.
  - A rotated refresh token is persisted before use. `invalid_grant` asks for a reconnect.
  - An unavailable token endpoint keeps the grant and backs off.
  - A 401 refreshes once. A grant made stale by a changed URL or issuer is not sent.
  - A `key`/`oauth` switch never sends the old secret.
  - The grant file is 0600 inside 0700 directories.
  - No marker-tagged token, code, verifier or `state` appears in any captured log line or
    counter label. The OAuth code opens no trace spans.
- Scopes:
  - A challenge not within the maximum is refused.
  - Without a challenge, the request is capped by the maximum, and `offline_access` is exempt.
  - An over-broad grant is revoked, on the first exchange and on refresh.
  - `insufficient_scope` within the maximum shows "needs more access", and Reconnect asks for
    the union.
  - A third step-up in 24 hours marks the grant refused.
- Disconnect removes the record and the row, turns the switch off, and calls revocation when
  an endpoint is recorded. Orphan rows offer Disconnect.
- Telegram:
  - Connect by paste, and the pasted message is deleted and never becomes a turn.
  - An MCP paste does not disturb a pending Google sign-in.
  - A full catalog with `oauth` rows renders, and the export restores the switch but no grant.
- Live, by the operator: the outcomes listed under the live check in Approach.

## Risks and open questions

- **Paste only.** Connecting always costs one copy and paste, from the home network as
  elsewhere. A browser callback on the edge is a follow-up plan. It must bind the browser to
  the starting principal, for example with a one-time code shown on the confirmation page
  and entered in the chat. A confirming tap alone lets a forwarded link deliver someone
  else's account. It also needs the edge's access log to drop the callback's query.
- **Loopback redirects.** Some authorization servers may refuse a loopback redirect for a
  CIMD or registered client. Such an entry falls back to another client mode, or waits for
  the callback follow-up.
- **The CIMD document must be public.** It names the assistant and the loopback redirect
  and holds no secret or household host. The operator accepted publishing it. Hosting it is
  the operator's act, outside this repository.
- **DCR is deprecated.** It is built as an explicit per-entry choice, because the first
  target offers only DCR.
- **The first target issues no advertised refresh grant.** If its tokens are short-lived and
  no refresh token is issued, users reconnect at each expiry. The live check shows which.
  A long reconnect interval may then need a setting on the service's side.
- **No revocation at the first target.** Disconnect removes the token here, and the token
  lapses at its expiry. A backup taken before then keeps it.
- **No encryption at rest.** Refresh tokens are long-lived and sit beside the other
  integration tokens as plaintext files, which backups and snapshots keep after a
  disconnect. The specification requires refresh tokens to be kept confidential, and this
  plan meets that only with file modes, private deployment, and revocation. The operator
  chose a follow-up plan that encrypts the whole credential store with a key from a Docker
  secret, covering every integration.
- **Removing the last catalog server.** With no catalog entry the MCP connector is not
  built, so remaining grants get no Disconnect row and are not revoked. The operator has
  users disconnect first; `docs/operations.md` says so.
- **A refresh superseded by a reconnect** revokes its rotated tokens at the same issuer and
  client. On an authorization server that revokes the client's whole authorization on any
  revocation, that race could end the new grant too; it needs a refresh and a reconnect of
  the same grant within one token request.
- **The Services page length.** OAuth row details are clipped like service descriptions,
  but a catalog of many OAuth rows can still approach Telegram's message limit.
- **Specification drift.** The 2026-07-28 revision added `iss` validation and deprecated DCR,
  and the CIMD draft is not yet an RFC. The simulators pin the behaviour this plan relies on.
- **Home Assistant (plan 0152).** Home Assistant's IndieAuth client IDs are URLs whose
  redirect must share their host, which a loopback redirect cannot satisfy. Connecting it
  over OAuth waits for the callback follow-up, or 0152 keeps a long-lived token.
- **Writes.** This plan keeps reads only. Writes over OAuth, which need confirmed tools, are
  plan 0181.
