<!--
Sync Impact Report
- Version change: 8.5.0 -> 9.0.0
- Bump rationale: MAJOR. Principle III redefines the only permitted carriage for the optional
  browser client-stream. It was HTTP/2 Fetch request-body streaming proven end to end, with direct
  LAN access always on unary. It is now the standard generated ConnectRPC browser transport over
  WebSocket, and LAN is eligible. The previously compliant handwritten Fetch transport becomes
  prohibited. The accepted Connect pins also rise.
- Modified principles (titles unchanged):
  - I. Govern the Accepted Desktop Runtime
  - III. Use ConnectRPC and Keep State Server-Authoritative
- Added principles: None
- Added sections: None
- Removed sections: None
- Modified guidance:
  - Principle I: closing, reconfiguring, or rotating credentials of a public endpoint MUST also
    close the upgraded stream connections that it authenticated. No connection outlives the
    policy that admitted it.
  - Principle III: the optional client-stream uses only the standard ConnectRPC browser transport
    (WebSocket for client-streaming). Handwritten stream transports, Fetch request-body streaming,
    and ConnectRPC internal protocol modules are prohibited. The server enables WebSocket only on
    the player mount, with an empty header allowlist by default. Every handshake passes the host
    and same-host Origin checks. Readiness is proven end to end on LAN and public access alike.
    The unary fallback covers refused handshakes and intermediaries that do not carry the stream.
    Limits cover size, rate, idle time, lifetime, and concurrency, and upgraded connections are
    tracked and closed on shutdown. Bidirectional browser RPCs still need a separate contract
    change and a constitution amendment.
  - Dependency Rules: `connectrpc.com/connect/v2` and the Go Connect generator module pinned at
    `v2.2.0`. `@connectrpc/connect` and `@connectrpc/connect-web` pinned exactly at `2.4.0`.
    `frontend/client/` uses the standard ConnectRPC browser transport and MUST NOT use handwritten
    stream transports or internal protocol modules.
  - Testing and Quality Gates: client-stream gates (handshake host/Origin enforcement, limits,
    unary fallback, closing upgraded connections), and public-access gates for authenticated
    WebSocket upgrades and their closure on stop and credential rotation.
- Migration impact: resolved by feature 044 (`specs/044-connect-websocket-uplink/`).
  `frontend/client/presentation-uplink.js` no longer carries the handwritten Fetch request-stream
  transport; only `LatestPresentationMailbox` remains. The pins are `connectrpc.com/connect/v2`
  v2.2.0 in the root and generator modules and `@connectrpc/connect` /
  `@connectrpc/connect-web` 2.4.0, and `internal/platform/startup_test.go` checks v2.2.0. No
  session, player-configuration, or protobuf change.
- Updated templates: `.specify/templates/plan-template.md` Primary Dependencies now lists
  `connectrpc.com/connect/v2` v2.2.0 and connect-es 2.4.0 (feature 044).
- Follow-up TODOs: None
-->
# Fallout Terminal Constitution

## Project Identity

Fallout Terminal is a desktop application for tabletop RPG Overseers. The native Overseer
interface edits and publishes Fallout-style terminal content, while the embedded Go player server
synchronizes authoritative content and state with browser-based player clients. Saved campaign
state uses the portable version-1 JSON session document; live terminal, navigation, hacking,
connection, startup, and tunnel state is owned by the running application. When the Overseer
enables it, the running application also serves an optional loopback-only local agent endpoint.
Through it, a trusted AI agent on the same computer acts with no more than the Overseer's
authority under Local Agent Access.

The production architecture is a Go 1.27 modular monolith whose sole accepted production desktop
runtime MUST be the repository's exactly pinned Wails v3.0.0 implementation. Runtime, CLI,
frontend, and generated-binding versions MUST remain mutually compatible and reproducibly pinned
in their owning dependency graphs.

The root Go module owns application composition, the trusted desktop bridge, and the embedded
player server. `frontend/` is the single npm workspace: `frontend/overseer/` owns the Vite-built
browser-JavaScript Overseer interface and private Wails bindings, while `frontend/client/` owns the
separately built and embedded browser-JavaScript player interface and public generated contracts.
`internal/` contains application services, domain logic, adapters, and platform integrations.
Node.js is build, code-generation, and browser-test tooling, not an application runtime. Portable
distribution profiles are macOS 13+ on Apple Silicon (`darwin/arm64`), Windows 10/11 on
`windows/amd64`, Windows 11 on ARM on `windows/arm64`, and the pinned Wails GTK4/WebKitGTK 6.0
baseline (initially Ubuntu 24.04+ or Debian 13+) on `linux/amd64` and `linux/arm64`. A platform
support claim means that the governed target-aware package entrypoint produces the target's
unsigned portable archive with its executable and required resources on the matching build host;
it does not claim that every native UI or operating-system integration journey was executed for
that revision. Matching-host window-launch, dialog, resource, lifecycle, player, and secure-store
evidence MAY be collected by a separate quality workflow or documented manual checks, but it MUST
NOT be required for a platform support claim, feature completion, quality CI, or an automated
tagged release. When optional native evidence is collected, unavailable or unexecuted checks MUST
be reported honestly and MUST NOT be presented as passing evidence.

The Electron-to-Wails and Wails-v2-to-Wails-v3 migrations are complete. Their rollback and migration
records MUST be preserved only as clearly labeled historical materials. Legacy Electron and Wails
v2 source, behavior, records, and executable digests MUST NOT govern active architecture,
dependencies, compatibility, acceptance, rollback, or release decisions.

## Core Principles

### I. Govern the Accepted Desktop Runtime

- The Wails v3 architecture MUST use explicit application, service, window, event, dialog,
  browser, asset, and lifecycle APIs. Root `main.go` and `app.go` own their composition and also
  compose filesystem-backed persistence, player-server startup, and optional tunnel startup.
- Wails application objects, services, windows, events, dialogs, browser integration, asset
  servers, lifecycle hooks, generated bindings, and `@wailsio/runtime` imports MUST remain platform
  adapters or composition concerns. Domain, control, session, player-configuration, live, and
  player services MUST remain independent of Wails.
- `frontend/overseer/` MUST access privileged desktop operations only through one narrow, explicitly
  registered desktop service and named events. Wails v3 generated bindings and
  `@wailsio/runtime` MAY implement this private transport. They MUST NOT expose a generic
  dispatcher or arbitrary filesystem, process, or environment access.
- `frontend/client/` owns the browser player experience and MUST operate without Wails, native desktop, or
  filesystem APIs and MUST have no path to desktop capabilities.
- `internal/domain/`, `internal/nav/`, `internal/hack/`, `internal/live/`, and
  `internal/control/` own domain, navigation, hacking, live-state, and coordination behavior.
  Their canonical logic MUST remain transport-independent and server-authoritative.
- `internal/session/` and `internal/playerconfig/` own durable JSON storage and native selection
  workflows. `internal/player/` owns the generated player RPC boundary and static asset delivery.
  `internal/platform/` owns desktop adapters and platform paths. `internal/tunnel/` owns the
  optional public-access endpoint/provider lifecycle, credential use, reconfiguration, and
  shutdown whether a provider uses an embedded runtime SDK or an explicitly owned external
  process separately authorized by a feature plan.
- `internal/update/` owns framework-independent application-update discovery, offer decisions,
  preparation progress, staged-unit lifecycle, recovery, and restart handoff. Root composition
  owns Wails updater integration, release-provider adapters, and desktop event wiring.
  `internal/version/` owns the canonical linker-injected application identity consumed by builds,
  packaging, release verification, and update eligibility.
- `internal/tunnel/` MUST remain independent of Wails and domain rules. Root composition and
  platform adapters MUST provide UI, secure-storage, and application-lifecycle wiring through
  narrow interfaces.
- `internal/agent/` owns the transport-independent local agent service: the operation catalogue,
  confirmations, long operations, and the player-action history. Its `mcp` subpackage owns the
  Model Context Protocol adapter. Both MUST remain independent of Wails and MUST reach application
  behavior only through the same application services the desktop service uses. Root composition
  owns the loopback listener lifecycle, access-key secure-store wiring, persisted preference, and
  the desktop events and operations of the agent panel and confirmation cards.
- A public-access implementation MUST be fail-closed, idempotent, time-bounded, cancellable, and
  testable through deterministic network, provider, and clock fakes. It MUST NOT create a second
  authoritative player server. Local and LAN access MUST remain functional when provider,
  network, account, secure-storage, or public-endpoint operations fail.
- Before publishing a public URL, its complete provider-endpoint authentication policy MUST be
  active. For personal-use sharing, the provider endpoint MAY own Basic Auth and public routing;
  the player application MUST NOT be required to infer public ingress from `RemoteAddr`, forwarding
  headers, or Host. Stop, reconfiguration, and failure paths MUST withdraw the reusable URL and
  close the owned endpoint before publishing a replacement. A separate application deny mutation
  before close is not required when that endpoint is the sole public acceptance boundary.
- Closing or reconfiguring a public endpoint, and rotating its credentials, MUST also close every
  upgraded stream connection that the endpoint authenticated under the previous policy, within the
  same bound. No connection MAY outlive the authentication policy that admitted it.
- Shutdown MUST release embedded endpoints, any owned external processes separately authorized by
  a feature plan, goroutines, listeners, and temporary secret material within the application's
  current shutdown budget.
- `sessions/` contains versioned JSON examples or data, not executable logic.

Changes crossing these boundaries MUST identify every affected producer, consumer, state owner,
contract adapter, and verification surface in the feature specification and implementation plan.
Generated protobuf messages MUST remain application-boundary representations; they MUST NOT become
canonical mutable domain aggregates or acquire domain, navigation, live-state, or hacking logic.

### II. Make Protobuf the Application Contract Source of Truth

Protocol Buffer schemas are the sole source of truth for every application-owned externally
observable or serialized structured contract, including:

- player RPC requests, responses, server streams, events, and public state;
- desktop bridge requests, results, events, and runtime-status DTOs, even while Wails remains the
  private transport;
- public-access settings, commands, redacted statuses, and events;
- every known field of the version-1 session document; and
- serializable application runtime, player-server, startup, and tunnel configuration.

Generated Go and ECMAScript types and explicit boundary adapters MUST implement those contracts.
Application code MUST NOT maintain handwritten duplicates of transport DTOs.

Local agent tool arguments, structured results, confirmation descriptions, and long-operation
results are application-owned contracts. They MUST be protobuf messages in a versioned agent
package. The protocol adapter MUST expose them as ProtoJSON and derive their JSON Schemas
deterministically from the message descriptors. The Model Context Protocol's own structures are
third-party protocol schemas and fall under the exclusion below: JSON-RPC envelopes, discovery,
tool listing, task, skill, resource, and elicitation structures. They MUST NOT be duplicated in
protobuf.

Secret fields MAY exist only in narrow private mutation inputs and the one-time
generated-player-password result permitted by Secret and Credential Governance. Secret fields MUST
NOT appear in public contracts, reusable status or configuration projections, public descriptors,
player payloads, or serialized persistence models.

Third-party and tool-native manifests, schemas, and metadata are outside this rule and MUST NOT be
duplicated in protobuf. This exclusion includes repository Go build orchestration, package
manifests, npm and Go lockfiles, framework-generated binding metadata, Buf configuration, GitHub
Actions workflows, and macOS plist files. The exclusion covers tool orchestration and metadata,
not application-owned structured desktop requests, results, events, runtime statuses, or
serializable configuration values. Non-serializable dependency-injection values, including
`fs.FS`, callbacks, interfaces, application or window objects, and process handles, likewise MUST
remain native implementation values rather than protobuf fields.

Static HTML, CSS, fonts, sounds, images, and other assets MAY use normal HTTP delivery because they
are resources, not RPC contracts. Asset delivery MUST NOT be used to bypass protobuf governance for
structured application messages or state.

### III. Use ConnectRPC and Keep State Server-Authoritative

All network RPC communication MUST use ConnectRPC with code generated from the governed schemas for
Go and ECMAScript. Handwritten JSON wire envelopes, handwritten RPC routers, and duplicated network
transport DTOs are prohibited.

The governed local agent endpoint is the sole exception. It MUST speak only the pinned Model
Context Protocol revision named under Local Agent Access, through a narrow adapter. That adapter
dispatches only the methods the revision and its declared extensions define for the declared
capabilities, and it maps application payloads through the protobuf contracts of Principle II.
The exception MUST NOT carry player traffic or Overseer UI traffic, and it MUST NOT become a
generic dispatcher.

The accepted Go RPC API MUST use `connectrpc.com/connect/v2`. Service handlers and clients MUST
consume the regenerated v2 API with plain protobuf messages and generated stream types. Service
registration belongs on `connect.Server`; HTTP serving and client transports MUST use the
`connecthttp` adapter at the player transport or composition boundary. These transport APIs MUST
remain outside canonical domain and coordination logic.

The Connect Go v2 migration changes the Go API, not the governed protobuf packages or wire
protocol. Runtime and generator upgrades MUST preserve the established RPC cardinality, browser
client interoperability, validation and public-error behavior, and configured encoded-body and
decoded-message limits unless a separately specified contract change explicitly revises them.

Browser-originated canonical mutations MUST retain unary RPCs as the portable default.
Authoritative live updates MUST use server-streaming RPCs. An optional client-streaming browser
call MAY carry high-frequency, ephemeral presentation intents only when all of the following
conditions hold:

- The browser carries the call through the standard generated ConnectRPC browser transport, which
  uses WebSocket for client-streaming calls. Handwritten browser stream transports, Fetch
  request-body streaming, and imports of ConnectRPC internal protocol modules are prohibited.
- The player server enables WebSocket streaming only on the player service mount. Its request-header
  allowlist stays empty unless a plan records why a header is required.
- Every WebSocket handshake passes the same host validation and same-host `Origin` check as every
  other player RPC before any message is read. CORS does not protect WebSocket.
- The client enables the optimization only after an end-to-end readiness signal proves that the
  stream reaches the server through the deployment in use. Direct LAN access and public access
  are both eligible.
- The RPC and every message remain protobuf-defined and generated, with the same binary encoding
  as the other player RPCs.
- A functionally equivalent unary fallback remains available for refused or failed handshakes,
  failed readiness probes, intermediaries that do not carry the stream, and interrupted or failed
  streams.
- Go retains ownership of authoritative state, revisions, validation, authorization, rejection,
  and ordered publication through the server subscription stream.
- Client-stream input is bounded in message size, rate, idle time, lifetime, and concurrent
  streams. It is latest-wins and cancellable, and it is invalidated when the controller,
  broadcast, terminal, presentation context, or stream generation changes.
- The owner of every upgraded stream connection tracks it and closes it on shutdown. Ordinary
  graceful HTTP shutdown does not close upgraded connections.
- Client-streaming remains an optimization and MUST NOT be required for basic player operation.

Bidirectional-streaming browser RPCs MUST NOT be used until a separately specified contract change
and a constitution amendment adopt them.

Player navigation, character selection, controller actions, and hacking actions are requests, not
local state changes. Go services MUST validate requests, mutate canonical process state, and publish
detached public projections over server streams. Browser clients MUST converge on authoritative
state and MUST NOT create divergent optimistic-only transitions.

A controller-local transient pointer presentation MAY render before an authoritative round trip
only when it is explicitly non-canonical, visual-only, incapable of granting authority or mutating
shared gameplay, and keyed so older authoritative revisions cannot overwrite a newer local intent.
Shared presentation, observer rendering, and preview audio MUST remain tied to applicable
authoritative updates, and reconciliation MUST NOT replay superseded visual or audio effects.

Contract changes MUST specify RPC direction, message type, validation and rejection behavior,
authorization, ordering or revision semantics, stream reconnection behavior, and compatibility
impact. Transport handlers and generated messages MUST adapt to transport-independent application
services; they MUST NOT own domain rules or authoritative mutable state.

### IV. Separate Public and Private Capabilities

Public player services and private Overseer capabilities MUST remain separate at schema,
service, adapter, listener, and authorization boundaries. The player Connect service and every
public-access endpoint MUST NEVER expose native dialogs, arbitrary file access, external URL
opening, `ForceHackSuccess`, provider credentials, private hacking candidates, passwords, random
outcomes, secret words, or any equivalent trusted capability or secret state.

The private Wails bridge MAY remain the transport for trusted desktop-only operations, but every
structured request, result, event, runtime-status payload, and serializable configuration value
crossing it MUST have a protobuf-defined contract and an explicit adapter. The Overseer frontend
MUST reach privileged operations only through one narrow, explicitly registered desktop service
and named events. Wails v3 generated bindings and `@wailsio/runtime` MAY implement that transport,
but the bridge MUST NOT expose a generic dispatcher, arbitrary filesystem, process, or environment
access, or any player-facing route to desktop capabilities.

The local agent endpoint is a private capability with no more than the Overseer's authority. The
player listener, LAN addresses, and every public-access endpoint MUST NEVER serve or route it.
It MUST NOT expose any capability, secret state, hacking answer, or candidate solution the
Overseer UI does not have.

Browser-controlled values, file references, runtime commands, and external URLs MUST be validated
again at the privileged Go boundary. Agent-supplied values, identifiers, and paths are untrusted
in the same way and MUST be validated again at the same boundary. Content Security Policy MUST remain restrictive, and external
URL handling MUST allowlist HTTP and HTTPS. Public-access mode MUST fail closed without valid
credentials and supported secure storage. A provider-owned endpoint policy MAY protect every
public static and ConnectRPC request before forwarding while the player service remains unchanged.
That protected endpoint MUST exist before its URL is published, and its URL MUST be withdrawn when
the endpoint is stopped, replaced, or fails. Local and LAN player access MUST continue independently
of public-access availability and MUST NOT be forced through the provider policy.

### V. Evolve Schemas Safely and Reproducibly

- Protobuf APIs MUST use versioned packages.
- Published field numbers MUST remain stable. Removed fields MUST reserve both their numbers and
  names, and field numbers or names MUST NOT be silently reused.
- Every enum MUST define an `UNSPECIFIED` zero value.
- Fields MUST use explicit presence when absence has different meaning from the scalar default.
- Variant payloads MUST use `oneof` rather than parallel optional fields or ad hoc discriminator
  strings.
- Compatible additions MUST follow protobuf evolution rules. A breaking change MUST introduce a
  new versioned package or an explicit, documented migration.

Code generation MUST be deterministic and reproducible. Generator and protobuf runtime versions
MUST be pinned. Generated files MUST NOT be edited manually, and generation MUST produce no
unexplained working-tree drift. Once the repository establishes a protobuf compatibility baseline,
CI MUST run Buf formatting and linting, generation-drift checks, and breaking-change checks against
that baseline.

### VI. Preserve Portable Session JSON Version 1

The existing portable session JSON version 1 remains a compatibility contract. Adding protobuf
schemas MUST NOT switch persistence to protobuf binary or generic ProtoJSON, change established JSON
field names, discard compatible unknown JSON fields, or otherwise make existing version-1 documents
unreadable or lossy. Session persistence MUST use an explicit adapter that maps the protobuf-defined
known fields to the established JSON representation while preserving compatible unknown fields.

Specifications that change the session or player-configuration JSON shape MUST define versioning,
validation, defaults, references, unknown-field preservation, and migration or backward-
compatibility behavior before implementation. Saving MUST remain explicit about the target file and
MUST NOT silently overwrite, relocate, or transform unrelated user data.

On macOS, user-created sessions SHOULD default to `~/Documents/Fallout Terminal/Sessions/` after
explicit confirmation. Bundled samples inside the read-only application bundle MUST be copied only
after an explicit user action. App-managed metadata belongs in
`~/Library/Application Support/com.vaulttec.fallout-terminal/`. Autosave MUST continue targeting the
explicitly selected session path. Runtime-only state MUST NOT enter persistent JSON unless a feature
explicitly changes the persistence contract compatibly.

### VII. Complete Cutovers and Remove Superseded Protocols

A final feature cutover MUST remove its superseded transports, dependencies, generated or
handwritten fixtures, adapters, tests, and active documentation after parity is proven. Historical
records MAY remain when clearly labeled as history and MUST NOT be treated as current operating
instructions or acceptance criteria.

Temporary coexistence MUST have a bounded migration plan, an owner, parity criteria, and a removal
gate. Permanent dual protocols are prohibited unless an explicit, separately specified
compatibility requirement identifies the consumers, duration, verification, and retirement policy.

Completed historical specifications and rollback records MUST retain their original targets and
MUST NOT be rewritten as though they governed the accepted architecture. A new migration MAY use
temporary coexistence only within its bounded plan and MUST remove every superseded runtime,
dependency, configuration path, generated binding, and dual-runtime switch before cutover is
accepted.

The Make-to-Task migration is one such cutover. After parity is proven, the root `Taskfile.yml`
MUST be the sole active developer, validation, build, package, release, and Spec Kit workflow graph.
The root `Makefile` MUST expose only the bootstrap that installs all isolated Go tool modules and
non-mutating help for discovering that bootstrap and the Task graph; it MUST NOT retain aliases
that form or proxy a parallel workflow graph.

### VIII. Make Player Activity Observable to the Overseer

For this principle, player activity means every player-originated semantic request accepted at an
application boundary, whether the request is accepted, rejected, replayed, duplicated, stale,
unauthorized, canceled, or failed. Each such request MUST emit a retained runtime-log record that
the Overseer can inspect through the application's existing log-access capability. Covered
activity includes connection and disconnection, identity and role selection, controller changes,
terminal and menu navigation, entry selection and acknowledgement, command requests, hacking
interactions, recovery-program requests, and every future player action exposed by the public
application contract.

Every player action that changes or attempts to change authoritative presentation or state MUST
emit correlated lifecycle records for the request and its outcome. When approval, validation, or
persistence participates, the records MUST also identify the safe authority decision, failure or
success category, and committed transition. Command state, device state, facility state, terminal
state, navigation state, hacking state, player role, and controller authority changes MUST record
safe prior and resulting revision or state identifiers sufficient to reconstruct their ordering.
A multi-entity action MUST use one correlation identity across all affected transitions, and one
committed transition MUST be recorded at most once despite retries or concurrent requests.

Player-activity records MUST use stable event categories, timestamps, application-run identity,
logical-session identity, effective role, request correlation, applicable terminal or target IDs,
and safe outcome fields. Display names, character names, authored terminal content, command output,
hacking candidates or solutions, credentials, secrets, raw provider errors, and other protected
values MUST NOT be logged. Stable technical identifiers may be recorded only when their contract
classifies them as log-safe; diagnostics MUST use bounded categories when an identifier is not safe.

Transport heartbeats, retransmitted server frames, rendering callbacks, animation frames, pointer
coordinates, viewport measurements, and other non-semantic implementation telemetry are not player
activity. If such telemetry is logged for troubleshooting, it MUST remain clearly separated from
the required semantic audit trail and MUST obey the same redaction and retention rules.

Logging failure MUST NOT change player authority, action acceptance, world state, persistence,
presentation, or ordering. The application MUST surface a safe diagnostic warning through an
available fallback while continuing the player action. Retained logs are diagnostic evidence only:
they MUST NOT be read as a source for replay, recovery, conflict resolution, or canonical state.

### IX. Make Demo Sessions Complete, Diegetic, and Coherent

The versioned demo assets under `sessions/` are the canonical runnable product showcase. Taken
together, they MUST let an Overseer and players exercise every behaviorally distinct, shipped
capability that can be configured by, initialized from, or meaningfully demonstrated with a
portable session. This includes every content-node and command mode, persistent command and entry
content change, access role, hacking level and mechanic, terminal transition and return behavior,
facility or device interaction, and other future session-driven behavior. Repeating equivalent
value combinations is not required, but every user-visible branch or mode MUST have an explicit,
reachable demonstration path. Capabilities that cannot be represented or exercised through
session data, such as packaging, updating, credential storage, or creating a real public endpoint,
MUST NOT be faked as functioning session behavior and remain subject to their own verification
gates.

Demo content MUST form a coherent in-world narrative in the style of terminals encountered in
Fallout games. Logs, notices, menus, commands, access prompts, system responses, and consequences
MUST reveal or advance the scenario while making each supported interaction discoverable. A demo
MUST NOT read as a developer feature checklist, disconnected sample text, or out-of-world tutorial.
Player-visible authored content MUST NOT contain license, attribution, intellectual-property, or
hobby-project warnings; any project or distribution notices belong outside the session narrative.

Repository-authored sessions, examples, and documentation MUST treat each terminal group as one
independent in-world terminal installation or computer system. Separate groups MAY be located in
the same building or in different buildings, but they MUST be narrated as independent terminals
rather than access modes of one machine. Terminals within one group MUST represent views of the
same in-world terminal, such as different clearance levels or local and remote access. Their names,
introductions, records, commands, and ordered transitions MUST preserve that shared identity.
Same-group navigation MUST read as a change of access context within that terminal; movement to
another independent terminal belongs in a different group and MUST NOT be disguised as an authored
same-group transition.

Every change that adds or materially alters session-driven behavior MUST update the applicable demo
asset in the same change. The change MUST also maintain a reviewable capability-to-path inventory
in tests or documentation, prove that each path is reachable from a stated starting point without
manual JSON editing, and preserve portable version-1 load/save compatibility. Demo verification
MUST cover referential validity, exact-one terminal-group membership, narrative continuity,
controller and observer behavior where applicable, and the absence of accidental dead ends. A
multi-file demo set is permitted only when every part and its starting path are clearly identified.

## Dependency Rules

- Root composition and `internal/platform/` adapters MAY depend on the repository's exactly pinned
  `github.com/wailsapp/wails/v3` v3.0.0 runtime because they are the Wails v3 composition and
  platform boundaries. No other `internal/` package MAY import Wails.
- Protobuf schema modules are upstream contract dependencies. Generated Go and ECMAScript outputs
  MUST depend only on pinned generators and runtimes and MUST be consumed through explicit boundary
  adapters.
- The root application module MUST pin `connectrpc.com/connect/v2` at `v2.2.0` as the accepted Go
  RPC runtime. This is the first version with browser WebSocket streaming. The Go Connect generator
  MUST be declared as `connectrpc.com/connect/v2/cmd/protoc-gen-connect-go` in the independent
  `tools/protoc-gen-connect-go/` module, with its parent module pinned at `v2.2.0`.
  `frontend/client/` MUST pin `@connectrpc/connect` and `@connectrpc/connect-web` exactly at
  `2.4.0`, the first browser release with WebSocket streaming. Future upgrades MUST update the
  owning modules, version checks, generated contracts, and compatibility evidence together. Transitive dependencies of other isolated development tools remain owned by those
  tool modules and do not select the application's RPC API version.
- `internal/domain/`, `internal/nav/`, `internal/hack/`, `internal/live/`, `internal/control/`,
  `internal/session/`, `internal/playerconfig/`, and `internal/player/` MUST remain independent of
  Wails. Their existing permitted domain, protobuf-adapter, ConnectRPC, HTTP, and asset dependencies
  remain governed by the package-specific rules below.
- `internal/domain/`, `internal/nav/`, `internal/hack/`, `internal/live/`, and
  `internal/control/` MUST also remain independent of ConnectRPC, HTTP handlers, generated protobuf
  types as mutable state owners, and browser code.
- `internal/session/` and `internal/playerconfig/` MAY depend on domain models and protobuf-defined
  contract types through explicit JSON adapters; protobuf definitions MUST NOT replace the portable
  version-1 JSON persistence format.
- `internal/player/` MAY depend on ConnectRPC, generated Go service code, HTTP asset delivery, and
  narrow application-service interfaces. It MUST NOT depend on the Overseer frontend or expose
  private Overseer services.
- `internal/platform/` contains Wails, OS secure-store, and other platform adapters behind testable
  interfaces. `internal/tunnel/` contains provider-neutral optional public-access lifecycle and MAY
  own an embedded provider SDK or a separately authorized external-process adapter. It MUST NOT
  import Wails or OS credential-store implementations. Neither package owns domain rules, and core
  or domain packages MUST NOT depend on Wails, a provider SDK, Keychain, or another concrete secure
  store. Only serializable application-owned configuration crossing a boundary belongs in
  protobuf.
- `internal/agent/` and its subpackages MUST remain independent of Wails, the player server,
  ConnectRPC handlers, and concrete secure stores. They MAY depend on domain, control, session,
  and player-configuration services through narrow interfaces, and on generated agent protobuf
  types at the adapter boundary. The Model Context Protocol adapter needs no third-party SDK. A
  future SDK dependency MUST have a recorded need and an exact pin.
- `internal/update/` MUST remain independent of Wails, concrete release providers, desktop events,
  and presentation code. Root update adapters MAY depend on `internal/update/`, `internal/version/`,
  the pinned Wails updater API, and narrowly owned HTTP, filesystem, or process integrations.
  `internal/version/` MUST remain dependency-free application identity logic and MUST NOT derive a
  release version from mutable runtime state.
- `frontend/overseer/` MAY call only the narrow registered desktop service through generated Wails bindings
  and consume named events through `@wailsio/runtime`. Every structured bridge payload MUST
  originate from a protobuf schema and pass through an explicit adapter; a generic dispatch surface
  is prohibited.
- `frontend/client/` MAY use browser APIs, generated ECMAScript Connect clients over the standard
  ConnectRPC browser transport, server-streaming responses, constitution-authorized optional
  client-streaming presentation intents, and static HTTP assets. It MUST NOT depend on Wails,
  filesystem APIs, private services, handwritten RPC envelopes, handwritten stream transports, or
  ConnectRPC internal protocol modules.
- Repository Go build orchestration, package manifests, plist files, framework-generated binding
  metadata, other third-party tool configuration, and non-serializable injected dependencies MUST
  remain native to their owning tools or language and MUST NOT acquire parallel protobuf
  definitions.
- Go test assertions MUST use `github.com/stretchr/testify/assert` or
  `github.com/stretchr/testify/require`. Tests involving protobuf messages or descriptors MUST use
  `github.com/google/go-cmp/cmp` with the appropriate helpers under
  `google.golang.org/protobuf/testing`. These test-only dependencies MUST remain out of production
  package APIs.
- Every runtime, generator, or build dependency MUST have a concrete need recorded in the plan and
  be pinned reproducibly in its owning production module, isolated Go development-tool module,
  Buf configuration, or appropriate npm lockfile. The `github.com/wailsapp/wails/v3` runtime
  module, isolated `wails3` tool module, `@wailsio/runtime` package, and its Vite plugin subpath MUST
  use mutually compatible exact versions. All owning `go.mod`, `go.sum`, and npm package lockfiles
  MUST be committed. Reproducible builds and CI MUST reject `@latest`, floating prerelease
  versions, uncommitted tool-module resolution, and any unrecorded Go-module, CLI, or frontend-
  runtime version mismatch.
- An exactly pinned embedded provider SDK MAY be a production/runtime dependency in the root Go
  module only when its concrete need, license, compatibility, module graph, reproducibility, and
  removal of any superseded runtime are recorded in the feature plan. The constitution does not
  mandate any vendor or provider; each feature plan MUST justify the selected provider/runtime
  against these boundary, security, dependency, lifecycle, and removal rules.

## Secret and Credential Governance

Provider account tokens, player passwords, and every other public-access secret MUST be stored by
the production application only in a supported OS secure credential store. Secret values MUST NOT
be persisted in session JSON, player-configuration JSON, plain Application Support configuration,
URLs, process arguments, public schemas, runtime statuses, named events, logs, diagnostics,
analytics, or test fixtures. A hard-coded shared developer or provider token, password, or account
credential is prohibited in every shipped artifact.

Non-secret Application Support configuration MAY persist versioned settings, a username or domain,
an enabled preference, and opaque indicators or references that show whether a secret exists. It
MUST NOT persist the secret value. A stored secret MUST NOT be read back through the UI or any
private API; supported operations are limited to presence indication, replacement, and deletion.

A narrow, trusted, Overseer-only mutation request MAY accept a new user-entered secret and pass it to
the privileged Go boundary. A newly and cryptographically generated player password MAY be returned
through a narrow private protobuf-defined result exactly once before or during its initial storage
to support an explicit Copy action. This one-time result MUST NOT permit readback of an existing
secret, publication through a named event, persistence in frontend state or storage, or exposure to
players.

The local agent access key follows the same rule. It MUST be newly and cryptographically
generated and stored only in the OS secure store. It MAY be returned exactly once, inside the
connection command of a narrow private protobuf-defined result, to support an explicit Copy
action. After that it MUST NOT be read back, published through an event, kept in frontend state or
storage, logged, or put in any status. Replacing the key MUST revoke the previous one at once. The
agent client may keep its own copy of the key in its configuration. That copy lies outside the
application, and the Overseer UI MUST disclose it before the key is shown.

For an embedded provider endpoint, a scoped account token and player username/password MAY cross
transiently from the secure-store callback into the pinned provider SDK solely to authenticate the
Agent and construct the active endpoint policy. The application MUST NOT write provider policy
secrets to a file, environment variable, process argument, reusable DTO, event, status, diagnostic,
fixture, or application-managed persistence. Provider-side handling is an explicit external trust
boundary that the governing feature plan MUST disclose.

Every private request or result that temporarily contains a new secret MUST have the minimum
possible lifetime, redact errors, prohibit logging and serialization outside that call, and have
dedicated leak tests. Public descriptors and player payloads MUST remain entirely secret-free. The
OS secure-store implementation MUST be a platform adapter behind a testable interface; core and
domain packages MUST remain independent of Keychain or any other concrete credential store.

Packaged UX MUST NOT depend on environment variables, command-line secrets, a Terminal session, or
an external provider binary. Narrow environment or test-injection seams MAY exist only for
automation over the single production runtime. The governing feature plan and tests MUST bound
those seams explicitly, and they MUST NOT create a second provider path.

## Local Agent Access

Local agent access lets an AI agent on the Overseer's computer prepare content, run live play, and
assist the Overseer through the running application. It is a private capability, and it is
governed as follows.

- **Enablement**: Access MUST be off by default and MUST be enabled only by an explicit Overseer
  action. The persisted preference MUST be non-secret Application Support configuration with a
  protobuf-defined shape. Disabling access, replacing the key, and shutdown MUST close open
  streams, withdraw waiting confirmations, and cancel running long operations within the
  application's shutdown budget.
- **Reachability**: The endpoint MUST bind only to the IPv4 loopback address on a stable
  configured port. It MUST NOT bind to all interfaces, share the player listener, or be reachable
  through a public-access endpoint. When its address is unavailable, access MUST fail closed. It
  MUST NOT affect local, LAN, or public play.
- **Authentication and origin**: Every request MUST present the access key, and the comparison
  MUST be constant-time. The endpoint MUST reject requests that carry an `Origin` header, requests
  with a `Host` other than its loopback address, oversized bodies, and connections beyond its
  configured limit. A refusal MUST NOT reveal whether a key exists.
- **Protocol**: The endpoint MUST speak Model Context Protocol revision `2026-07-28` over
  stateless Streamable HTTP, with only the extensions a feature plan declares. A newer revision
  needs a constitution amendment. The adapter MUST pass the pinned conformance suite for the
  revision. Any requirement of that suite left unmet MUST be listed, with a reason, in the
  governing plan.
- **Parity**: Every agent operation MUST call the same application service, validation, revision
  check, transaction, publication, persistence, and logging path as the matching Overseer
  operation. Agent-only domain rules, capabilities, and shortcuts are prohibited.
- **Confirmation**: The governing specification defines which agent actions are player-visible or
  destructive. Those actions MUST wait for the Overseer's explicit confirmation. A confirmation
  MUST describe every effect of the action and MUST bind to the state revisions the action depends
  on. It MUST end in exactly one outcome, and only a confirmed, non-stale action MAY change state.
  Any opaque continuation state returned to the agent MUST be integrity-protected and bound to its
  action and expiry.
- **Observability**: Every agent request that changes or attempts to change state MUST emit
  correlated retained request and outcome records. Each record carries a stable agent source and
  safe before-and-after revisions, and the redaction, retention, and logging-failure rules of
  Principle VIII apply to it. Reads MAY be aggregated instead of recorded one by one.
- **File access**: The agent MAY reach only session JSON and player-configuration files, and the
  Overseer-only run cards. Each MUST be at an explicit absolute path that the privileged Go
  boundary validates. Overwriting an existing file MUST require confirmation.
- **Playbooks**: Agent playbooks MUST be embedded in each release and versioned with it. Their
  examples MUST pass that release's validation.

## Go Development Tool Modules

Every Go executable used for repository development, generation, validation, build, packaging, or
release automation MUST be declared and executed as a repository-owned Go tool. This includes Buf,
Wails, protobuf and Connect generators, and any future Go-based command introduced into the
development workflow. Operating-system tools and non-Go tools remain governed by their native
installation and lock mechanisms.

The root `Taskfile.yml` is the canonical maintainer, CI, and Wails-compatible command graph. The
dependency-free `cmd/build` command and `internal/buildtool` package remain the sole owners of typed
application build, package, archive, and verification policy and its protobuf -> player -> bindings
-> Overseer -> native or package order. Task tasks MUST delegate that detailed policy to Go rather
than duplicating it in YAML. Wails-dispatched `build`, `package`, `run`, and `dev` tasks MUST reach
the same Go plans as direct Task invocation and MUST NOT recurse back into their high-level Wails
wrappers.

- Each Go development tool MUST have one independent module at `tools/<tool>/`, containing its own
  `go.mod` and committed `go.sum`. A tool module MUST declare exactly one direct tool command with a
  Go `tool` directive; unrelated tool commands MUST NOT share that module.
- Tool modules MUST pin exact module versions and an explicit Go language version. They MUST NOT
  use pseudo-install scripts, floating versions, `@latest`, or depend on whichever executable is
  first on `PATH`.
- Repository tasks MUST invoke each third-party Go tool through its owning module from the
  repository root, using `go tool -modfile=tools/<tool>/go.mod <command> ...`, or delegate to the
  checked-in standard-library-only `cmd/build` command that does so. The root `Taskfile.yml` MUST
  use Task schema version 3 and is the only workflow-alias graph. The Task command itself MUST be
  pinned in `tools/task/` and installed with the other tools; automation MUST verify that the
  invoked Task version matches that pin. The root `Makefile` MUST contain only one default `tools`
  bootstrap that discovers every immediate `tools/*/go.mod` deterministically and runs
  `go install tool` within each module. It MAY contain a non-mutating `help` target that describes
  the bootstrap and directs maintainers to `task --list`. Make MUST NOT own or alias application, generation,
  validation, build, package, release, or Spec Kit workflows.
- First-party orchestration in `cmd/build` and `internal/buildtool` MAY live in the root application
  module because it is repository source rather than a separately versioned executable dependency;
  it MUST use only the Go standard library and invoke versioned third-party tools through their
  isolated modules.
- The root application `go.mod` MUST contain production/runtime dependencies only and MUST contain
  no `tool` directive or tool block. It MUST NOT contain a `require`, `replace`, or other module
  entry whose only purpose is to build, install, pin, or execute a development tool. The root
  `go.sum` MUST NOT gain entries solely from resolving development tools.
- A module used by both application code and a development tool MAY appear in the root application
  module only when application packages actually require it at runtime or compile time. Its
  application version is governed independently from the tool module. When a product runtime and
  its CLI share an upstream project, the runtime remains pinned in the application module and the
  CLI remains independently pinned in its `tools/<tool>/` module.
- Running, downloading, tidying, or upgrading a tool through `tools/<tool>/go.mod` MUST NOT modify
  the root `go.mod` or root `go.sum`. Tool checksums and transitive tool dependencies belong only to
  that tool's `go.sum` and module graph.
- Each tool module MUST be tidied, reproducible, and verified independently. A tool-version change
  MUST update that module's `go.mod` and `go.sum`, compatibility research where applicable, every
  coupled runtime/frontend pin, and the generated or acceptance evidence affected by the change.
- CI MUST discover and verify every tool module, exact direct tool declarations, committed sums,
  zero `tool` directives and zero tool-only dependency entries in the root `go.mod`, no root module
  drift after tool resolution, and absence of global-install or unqualified Go-tool invocations in
  active scripts and documentation. CI and release automation MUST enter through the pinned Task
  graph or an explicitly tested lower-level Go implementation seam; dependency and version
  ownership MUST NOT move to Task or Make.

This isolation prevents generator and build dependencies from polluting the product module, makes
the invoked executable part of the repository's reviewed dependency graph, and lets tools evolve
independently without sacrificing deterministic local and CI behavior.

## Testing and Quality Gates

Go code creation, modification, simplification, and review MUST apply
[Google's Go Style Guide](https://google.github.io/styleguide/go/). The
[core guide](https://google.github.io/styleguide/go/guide) is the canonical baseline;
[style decisions](https://google.github.io/styleguide/go/decisions) are subordinate normative
guidance, and [best practices](https://google.github.io/styleguide/go/best-practices) are advisory.
Quality decisions MUST prioritize clarity, simplicity, concision, maintainability, and consistency
in that order. Standard language constructs and the standard library MUST be preferred when
sufficient. More specific repository instructions, configured formatters and linters, and package
conventions MUST guide choices the Google documents leave open. Style guidance MUST NOT justify
unrelated churn in stable code. Go work MUST use `.claude/skills/go-code-quality-review/SKILL.md`
so implementation and review apply the same quality baseline.

Go code MUST use colocated tests and deterministic fakes at filesystem, dialog, process, provider,
secure-store, random, network, clock, stream, and event boundaries. Concurrency-sensitive code MUST
pass the race detector. Browser journeys use Playwright under `tests/browser/`. The root
`.golangci.yml` defines the repository-wide Go lint baseline, and `task lint` MUST execute it through
the pinned `tools/golangci-lint` module. No numeric coverage threshold is currently defined; plans
MUST choose verification proportionate to the affected behavior instead of inventing one.

Go tests MUST follow these conventions:

- Ordinary assertions MUST use `github.com/stretchr/testify/assert` when the test can safely
  continue after a failure, or `github.com/stretchr/testify/require` when a failure invalidates the
  remaining test steps. Handwritten equality and error assertions MUST NOT duplicate those helpers.
- Tests MUST be table-driven when multiple cases share setup, execution, and verification and
  differ primarily by inputs or expected outputs. A focused single-case test MAY be used when a
  table would obscure materially different behavior or lifecycle requirements.
- Every test needing a context MUST use `t.Context()` (`testing.T.Context`) as its root test-scoped
  context and derive cancellation, timeout, or values from it. `context.Background()` and
  `context.TODO()` MUST NOT replace `t.Context()` in tests except when the behavior of those exact
  contexts is itself the subject of the test.
- Every test-owned resource MUST register cleanup with `t.Cleanup` immediately after acquisition.
  Test-lifetime resource cleanup MUST NOT use `defer`; cleanup MUST remain owned by the correct test
  or subtest and run after `Fatal` or `FailNow`. Function-scope `defer` MAY remain for lexical control
  flow that cannot wait for test cleanup, such as unlocking a mutex or balancing `WaitGroup.Done`.
- Cleanup that needs a context MUST derive it from `context.WithoutCancel(t.Context())`, because
  `t.Context()` is canceled before cleanup functions run. Shutdown that can block MUST additionally
  use a bounded timeout so cleanup cannot hang the test.
- Tests involving protobuf messages or descriptors MUST compare them with
  `github.com/google/go-cmp/cmp` and protobuf-aware helpers under
  `google.golang.org/protobuf/testing`, normally `protocmp.Transform()` or more specific
  `protocmp` options. Applicable message conformance checks MUST use `prototest`. Direct
  `reflect.DeepEqual` or generic Testify equality assertions on protobuf messages are prohibited.

Player-activity logging changes MUST additionally verify:

- every public semantic request kind emits one inspectable request record and one authoritative
  outcome record with matching correlation, including rejection, replay, duplicate, stale,
  unauthorized, cancellation, and failure paths;
- every attempted or committed command, device, facility, terminal, navigation, hacking, role, or
  controller transition emits the required safe before/after identity and revision evidence exactly
  once;
- concurrent and repeated requests do not duplicate committed-transition records or merge unrelated
  correlations;
- seeded display names, authored content, command output, hacking solutions, credentials, secrets,
  and raw dependency errors produce zero forbidden retained values;
- retained records remain available through the Overseer log-access flow within the configured
  retention boundary; and
- an unavailable or failing log sink leaves player decisions, mutations, persistence, publication,
  and reconnect state unchanged while producing a safe fallback warning when possible.

Session-driven feature and demo changes MUST additionally verify:

- the `sessions/` capability-to-path inventory covers every behaviorally distinct shipped mode and
  every listed path is reachable from its stated starting point without hand-editing JSON;
- the demo loads, validates, saves, and reopens under portable session JSON version 1 without
  losing content, references, group membership, command state, or compatible unknown fields;
- every demo terminal belongs to exactly one group, separate groups read as independent in-world
  terminals, and members of one group read as access levels or local/remote views of one terminal;
- the Overseer, controller, and observer journeys exercise their applicable demo paths without
  accidental dead ends or divergence from authoritative state; and
- player-visible demo text remains one coherent in-world narrative and contains no license,
  attribution, intellectual-property, or hobby-project warning.

Before every commit containing Go source changes, `go fix ./...` MUST run from the repository root
following the [official modernization guidance](https://go.dev/blog/gofix). It MUST run before final
formatting and validation. Every generated edit MUST be reviewed, and only intentional
modernization changes MAY be retained.

On macOS, repository-wide Go validation MUST use `task vet`, `task test`, and `task test:race` as
applicable. These targets apply the project's macOS 13 deployment target and matching CGO flags.
An equivalent direct Go check MUST set `MACOSX_DEPLOYMENT_TARGET=13.0`,
`CGO_CFLAGS=-mmacosx-version-min=13.0`, and
`CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"` so validation and native
builds target the same supported macOS baseline.

JavaScript work MUST use the Node.js version selected by `.nvmrc`. NVM users MUST run `nvm use`
from the repository root before JavaScript work. Dependency installation, frontend builds, and
browser tests MUST use Taskfile workflows. Their `node:check` preflight MUST run before npm and
reject a runtime older than the minimum declared in `Taskfile.yml`, so dependency resolution and
validation use the governed Node.js toolchain.

Applicable commands MUST succeed before a change is considered complete:

- `task fmt:check` reports no unformatted Go source paths.
- `task vet` succeeds.
- `task lint` succeeds using the root `.golangci.yml` and pinned `tools/golangci-lint` module.
- `task test` succeeds.
- `task test:race` succeeds for changes affecting concurrent runtime, player, live, control,
  session, stream, startup, or tunnel behavior.
- `task deps:frontend` installs the single locked frontend workspace, and `task frontend:build`
  builds both production interfaces for Overseer, bridge, player-client, embedding, generated
  ECMAScript, asset, or packaging changes.
- `task browser:test` installs locked browser-test dependencies and runs the affected player
  journeys when the required local environment is available.
- `task dev` is the canonical repository-root development entrypoint and passes affected
  interactive Overseer/client journeys without a separately started frontend or player server. It
  MUST delegate to the owned Go application plan and MUST NOT create a separate frontend or player
  server.
- `task bindings:check` succeeds and proves deterministic Wails binding generation with no
  unexplained working-tree drift; both generated bindings and protobuf generation MUST NOT be
  edited manually.
- `task build` succeeds after both `frontend/overseer/` and `frontend/client/` production builds
  succeed; accepted distribution GOOS/GOARCH inputs MUST reach the same typed Go target plan.
- `task package` succeeds and produces the existing self-contained macOS Apple Silicon application
  on its supported host. `task package GOOS=<os> GOARCH=<arch>` MUST produce the governed unsigned
  portable archive for each accepted `windows/amd64`, `windows/arm64`, `linux/amd64`,
  `linux/arm64`, and `darwin/arm64` target on its matching host.
- `task package:all` MAY remain as an optional local maintainer convenience on the supported
  `darwin/arm64` host. When retained, it MUST keep its local Docker outputs distinct from native
  matching-host builds, but CI and tagged releases MUST NOT depend on it. No remote aggregate
  command is constitutionally required.
- Automated SemVer-tag releases MUST publish exactly one unsigned portable archive for each of the
  five accepted targets to one GitHub Release only after every target compiles, each non-empty
  archive contains its executable and required resources, and deterministic inspection proves the
  packaged executable plus applicable native platform metadata agree with the one canonical
  version derived from the accepted tag. Release-identity inspection MUST remain non-interactive
  and MUST NOT start application services. The release MUST NOT publish raw executables, checksum
  sidecars, aggregate indexes, DMGs, GitHub Packages copies, or signed or notarized variants.
- Repository-pinned GoReleaser in its isolated Go tool module MUST be the sole GitHub Release
  publisher. Publication MUST be create-only: an existing release for the tag makes the workflow
  fail without replacing, deleting, or appending assets. Automated multi-destination rollback is
  prohibited because GitHub Releases are the only automated destination.

Schema and RPC changes MUST additionally verify:

- Buf formatting and linting;
- deterministic regeneration and a clean generation-drift check;
- Buf breaking-change detection against the established protobuf baseline once that baseline
  exists;
- generated Go and ECMAScript compilation;
- protobuf-aware Go comparisons and applicable message conformance checks;
- unary mutation validation and rejection behavior;
- server-stream ordering, revision handling, cancellation, disconnection, and reconnection;
- for browser client-streams: host and `Origin` enforcement on the WebSocket handshake; message
  size, rate, idle, lifetime, and concurrency limits; unary fallback; and closing upgraded
  connections on shutdown;
- public/private service separation and the absence of privileged or secret fields from public
  descriptors and payloads; and
- version-1 JSON round trips, established field names, defaults, and preservation of compatible
  unknown JSON fields for session-contract changes.

Public-access and secret-handling changes MUST additionally verify:

- secure-store locked, denied, and unavailable behavior, including local/LAN fallback;
- dedicated secret-leak scans across persistence, schemas, statuses, events, errors, logs,
  diagnostics, fixtures, process arguments, URLs, and frontend state or storage;
- concurrent start, stop, and reconfiguration races; cancellation and time bounds; idempotence;
  stale-completion rejection; and cleanup of endpoints, owned processes, goroutines, listeners, and
  temporary secret material;
- ConnectRPC server-stream and client-stream compatibility through public access, including
  authenticated WebSocket upgrades. Also protected-endpoint-before-URL publication, URL withdrawal
  plus bounded endpoint close, closing upgraded connections on stop and credential rotation,
  direct local/LAN continuity, and preservation of a single authoritative player server;
- a packaged double-click smoke test that requires neither a Terminal nor an external provider
  binary; and
- real external-service tests only as explicit opt-in checks using user-supplied credentials. When
  credentials or connectivity are unavailable, the result MUST be reported as `NOT RUN`. A
  deterministic fake MUST NOT be presented as evidence of a real public endpoint.

Local agent access changes MUST additionally verify:

- loopback-only binding. Requests from LAN addresses and through the public endpoint MUST be
  refused;
- refusals for a missing or wrong key, an `Origin` header, an unexpected `Host`, an oversized
  body, and the connection limit, each without revealing key presence;
- parity of every agent operation with its Overseer counterpart, including validation,
  rejection, revision, publication, and persistence;
- every confirmation outcome, staleness against each dependent revision, and the
  integrity-protected continuation state;
- the long-operation lifecycle: creation, progress, completion, cancellation, retention, and
  unknown identifiers after restart;
- agent-activity records, correlation, redaction, and log-sink failure isolation;
- secret-leak scans that cover the access key across responses, logs, events, files, and fixtures;
- validation of every playbook example against the release; and
- conformance against the pinned protocol revision with the pinned conformance suite. When the
  suite cannot run, the result MUST be reported as `NOT RUN`.

CI MUST invoke Buf and every other Go-based development command through its owning `tools/<tool>`
module from the pinned Task graph. It MUST enforce Buf formatting/linting, generation drift, and
generated-code compilation when protobuf schemas are present, and MUST add the breaking-change gate
when a protobuf baseline exists.
A separate non-release GitHub Actions quality workflow MUST run for pull requests and main-branch
pushes and enforce the configured Go tests, Go vet, frontend clean builds, player-client clean
build, startup contracts, exact Wails pin consistency, and clean Wails v3 binding generation. It
MAY build the current-host application as a quality check but MUST NOT publish release assets.
The five-target release matrix MUST run only after a qualifying SemVer tag passes preflight and
MUST gate publication only on target compilation, non-empty archive creation, executable presence,
required-resource presence, and deterministic release-identity verification. Release-identity
verification MUST compare the packaged executable's non-interactive version report and applicable
human-readable and numeric native metadata with representations derived from the one canonical
version supplied by preflight; a missing, non-release, malformed, or mismatched value MUST block
publication. Native UI, dialog, audio, credential-store, player-journey, public-tunnel, signing,
notarization, stapling, Gatekeeper, and multi-browser checks MUST NOT gate tagged releases. Such
checks MAY remain documented manual or separately dispatched quality checks; unavailable checks
MUST be reported, not claimed.

Reviews MUST verify production module boundaries, protobuf contract coverage, schema evolution,
generated-file integrity, persistence compatibility, authoritative synchronization, privileged-
interface exposure, provider-endpoint authentication, secret non-disclosure, secure-store
isolation, macOS storage behavior, local/LAN failure isolation, stale-completion rejection, final
cutover cleanup, and owned-resource shutdown.

## Development Workflow

1. Branch from `develop` into a dedicated feature branch.
2. Specify user-visible behavior, independently testable scenarios, affected public and private
   capabilities, every application-owned structured contract, the retained audit record for each
   player-originated semantic request and authoritative outcome, and any affected demo narrative or
   capability path.
3. Update versioned protobuf schemas first, identifying RPC cardinality, presence, variants, stable
   field numbers, compatibility, and any version-1 JSON adapter impact before implementation.
4. Plan every affected producer, consumer, adapter, state owner, persistence rule, security
   boundary, generated artifact, cutover, rollback of the feature change, parity gate, package
   gate, dependency-pin consistency gate, player-activity log producer, correlation path, redaction
   boundary, retention sink, logging-failure behavior, demo coverage, terminal-group diegetic
   semantics, and capability-to-path evidence. A migration that needs temporary coexistence MUST
   identify its owner, expiry, parity criteria, immutable rollback reference, and removal gate.
   Public-access plans MUST also identify provider/runtime selection, secure-store ownership,
   secret lifetime, endpoint authentication ownership, local fallback, and shutdown obligations.
   Local agent access plans MUST also identify:
   - the Overseer counterpart of every agent operation;
   - the confirmation rule and dependent revisions of each operation;
   - declared protocol extensions;
   - long-operation retention;
   - file-path rules;
   - the access-key lifecycle; and
   - the conformance evidence.
5. Run `make tools` only to bootstrap all isolated Go tool modules, then use the pinned Task graph
   for repository workflows. Regenerate pinned Go and ECMAScript code deterministically through
   the isolated `tools/<tool>` modules; never edit generated files or install an unpinned global Go
   tool.
6. Implement the smallest coherent vertical slice. Keep generated types at boundaries, domain logic
   transport-independent, canonical browser mutations unary by default, live updates
   server-streamed, and private capabilities outside the public player service. A browser
   client-stream MAY carry only the optional high-frequency presentation intents permitted by
   Principle III and MUST preserve its unary fallback.
7. Apply the governed Go style and quality skill, run reviewed `go fix ./...` before Go-source
   commits, then run final formatting and the automated and interactive verification defined in
   the plan through Task. Go tests MUST follow the governed assertion, table-driven, `t.Context()`,
   `t.Cleanup`, cancellation-safe cleanup, and protobuf-comparison conventions. Run all
   applicable Buf, generation-drift, breaking-change, streaming, privilege-separation, and
   session-compatibility gates. Verify complete correlated player-activity and state-transition
   logging, forbidden-value redaction, retention access, and log-sink failure isolation for every
   affected player action. For session-driven changes, exercise the demo capability inventory from
   its stated starting points and verify narrative continuity, terminal-group semantics, role
   behavior, reachability, and version-1 round-trip compatibility. Public-access changes MUST also
   run secure-store failure, secret-leak, lifecycle-race, stale-completion, protected-endpoint
   publication, local-fallback, and packaged double-click gates. Record unavailable conditional
   checks honestly as `NOT RUN`.
8. Prove parity and pass package and rollback gates, then remove superseded transports,
   dependencies, fixtures, tests, and active documentation unless a separate compatibility
   requirement explicitly retains them. A cutover MUST remove every superseded runtime import,
   CLI or configuration path, generated binding, and dual-runtime switch before the replacement
   becomes accepted production architecture.
9. Update README, schema documentation, fixtures, compatibility specifications, demo sessions, the
   demo capability-to-path inventory, and historical records when setup, operation, or governed
   behavior changes. Demo updates MUST preserve the narrative and terminal-group meanings in
   Principle IX. Development, generation, CI, packaging, and release workflows MUST use the root
   Taskfile and continue to resolve every Go tool through its checked-in isolated module. Make MUST
   remain limited to the all-tool bootstrap; lower-level Go commands remain implementation seams,
   not a second documented workflow graph.

## Governance

This constitution governs Spec Kit artifacts and feature work in this repository. Amendments MUST
reflect an intentional project decision, document their rationale and migration impact, update the
Sync Impact Report, and increment the version below. Existing behavior is evidence, but an
accidental inconsistency, a legacy Electron implementation, or a superseded transport does not
automatically become a standard.

Constitution versions follow semantic versioning: MAJOR for backward-incompatible governance,
principle removal, or principle redefinition; MINOR for a new principle or materially expanded
guidance that remains backward-compatible; and PATCH for non-semantic clarification or correction.
The original ratification date MUST remain unchanged. The Last Amended date MUST record the date of
the adopted amendment.

Constitution checks are required during specification, planning, after design, and at final review.
Every plan MUST identify applicable contract, generation, compatibility, public/private boundary,
secret-handling, player-activity observability, demo coverage and narrative impact,
provider-lifecycle, build-ownership, and cutover gates. Any violation MUST be listed in the plan's
Complexity Tracking table with a concrete rationale, an owner, a bounded duration, and a rejected
simpler alternative. Reviewers MUST reject unrecorded exceptions, player actions or authoritative
transitions without correlated retained records, session-driven capabilities without a reachable
demo path, demo terminal groups that contradict Principle IX, out-of-world license warnings in
player-visible demo content, manually edited generated files, schema-breaking field reuse, public
capability or secret leakage, stored-secret readback, generic bridge dispatchers, Task-owned
duplicate build policy, Make workflow aliases, and permanent dual protocols without an explicit
compatibility requirement. Reviewers MUST also reject:

- agent operations without Overseer parity;
- unconfirmed player-visible or destructive agent actions;
- agent endpoints reachable beyond loopback; and
- agent payloads that bypass the protobuf contracts.

**Version**: 9.0.0 | **Ratified**: 2026-08-09 | **Last Amended**: 2026-12-11
