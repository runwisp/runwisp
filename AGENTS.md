# RunWisp agent directives

**License**: GPL-3.0-or-later (`apps/`) · Apache-2.0 (`packages/`) · **Status**: 1.0 · semver (breaking changes require a major bump)
**Stack**: Go 1.27 daemon, Svelte 5 (runes) + Tailwind UI, Bun workspaces + moon (`moon run`), embedded SQLite (`database/sql` + `modernc.org/sqlite`), AsyncAPI-defined optional control-plane protocol.

## Product vision (read this first; it outranks everything below)

RunWisp replaces **crond + supervisord** with one small Go binary that a single developer can drop on a VPS, a Raspberry Pi, or into a Docker image and immediately see _what ran, when, why it failed, and what it printed_.

**Prime directives** (in priority order; when they conflict, the higher one wins):

1. **Failures stay visible.** Every run has an exit code, duration, timestamps, and captured output — persisted, browsable, and streamable. Prefer changes that make failures easier to see.
2. **One binary, zero runtime deps.** No Python, Node, external DB, systemd, or sidecars required to run RunWisp. SQLite and the web UI are _embedded_. Do not add runtime deps; prefer a vendored Go lib over a service.
3. **TOML is the sole source of truth.** `runwisp.toml` defines every task. The one other source is an SDK app that starts `runwisp daemon --app` and supplies the same config as a JSON document over the local socket; it goes through the same decoder and validation (`config.Source`, `config.LoadDocument`), so it has exactly the TOML surface, no more. The REST API and Web UI are **read-only + trigger** — they never mutate task definitions. Schema changes are user-visible breaking changes; treat the TOML surface as an API. Never add a feature that _requires_ the UI or API to configure.
4. **Local-first, offline-complete.** The daemon must work fully offline. Any network integration (`internal/station/`) is strictly optional — no feature may degrade when it's disabled or unreachable.
5. **Built for the individual and the small team.** Every core capability ships in the binary: scheduling, supervision, observability, web UI, TUI, REST. No artificial limits, no feature flags gating basics.
6. **Boring in prod.** Predictable resource use, graceful shutdown, recoverable state after crash or kill -9. Prefer a simple mechanism that's easy to reason about over a clever one that saves 5%.

## Non-goals

- **DAGs / workflow orchestration** — that's Dagu/Airflow/Temporal. RunWisp tasks are independent units.
- **Clustering, leader election, HA failover, cross-instance coordination** — one daemon owns its tasks. Anything involving multiple daemons acting in concert is out of scope for the daemon itself; operators who want that can build it on top of the REST API / control-plane protocol.
- **Plugin systems / arbitrary extensibility** — the surface is TOML + shell commands + REST. No JS hooks, no Lua, no WASM.
- **Replacing the user's shell or package manager** — `run:` is a shell command the user already knows how to write. Don't invent a DSL on top of it.
- **Being a log aggregator** — we capture per-run stdout/stderr for visibility. We are not Loki, not ELK.
- **Enterprise identity systems** — CHAP + a signed session token answers "does this operator control this daemon?". SSO, directory integration, org/team modeling, fine-grained RBAC policies are outside the daemon's scope.
- **Long-horizon analytics / reporting** — retention is per-task and bounded. Anything that needs cross-task, cross-instance, or indefinite history lives outside the daemon.

When in doubt, ask: _"Does this help **one** operator run **their** tasks on **one** machine better?"_ If no, it probably doesn't belong in `apps/runwisp`.

## Invariants (violating any of these is a bug, regardless of what a test says)

- **Supported platforms**: Linux, macOS, WSL. These are first-class — builds, tests, manual smoke. Native Windows is out of scope.
- **Config reload is explicit, never automatic.** The operator picks up TOML changes with `runwisp reload` (→ `POST /api/daemon/reload` over the local socket) or `SIGHUP`; both converge on one reconcile path (`internal/runtime/reconcile.go`). Reload is **validate-first / atomic**: the whole config is re-loaded and re-validated before any live state is touched, and on any error — parse failure, validation failure, or a change to a non-reloadable setting (the listener settings `[daemon]` `tls`/`tls_cert`/`tls_key`/`metrics_enabled`/`metrics_listen`; bind host/port are CLI flags) — the reload is rejected and the daemon is left exactly as it was. Everything else applies live: notifications (`[notify]`, `[notifiers.*]`, `[[route]]`) are rebuilt and swapped, `[storage]` and the remaining `[daemon]` keys are pushed into their subsystems, and a `timezone` change re-bases the scheduler. Reload adds/changes/removes tasks live but is **not** a restart: added tasks get no `run_on_start` and no catch-up, and in-flight runs finish under the definition they started with. No file-watchers, no auto-reload — the daemon only ever reloads when the operator asks.
- **Crash safety**: Killing the daemon (SIGKILL, power loss) must not corrupt state. On restart, any run that was in-flight is marked **interrupted** with a terminal status — it is **not resumed**.
- **Determinism of scheduling**: Given the same TOML + clock, the scheduler produces the same firings. Randomness, wall-clock reads, and FS I/O are injected, never called inline in scheduling logic.
- **No required network**: Daemon startup, task execution, UI serving, and TUI must all work with the NIC unplugged. Any outbound integration attempts happen in the background and never block the hot path.
- **Single writer per task**: Exactly one goroutine/run-manager owns a task's run lifecycle. Any other code observing state does so via `internal/events/` or read-only storage queries.
- **Generated code is write-once**: `internal/generated/protocol/` is regenerated from `packages/asyncapi/asyncapi.yaml`. Never hand-edit. If you need a new message, edit the AsyncAPI spec.
- **Embedded assets stay embedded**: The web UI ships inside the binary. No "download assets at runtime", no CDN fallback.

## Trust model

- The daemon runs **with the privilege of whoever started it**, executing **user-authored shell** from TOML. Therefore:
  - TOML is trusted input; the REST API / UI is not. An `--app` config document is trusted like TOML: only the local socket (owner-only perms) accepts it, and only from the app connection.
  - Never execute user-provided strings from HTTP/WS bodies as shell. `run =` comes from disk only.
  - An agent chat (`internal/agent/`, `internal/server/chat.go`) is the one place HTTP carries free text that can steer a process. It carries only the message, the answer to a question the agent asked itself, or a param the TOML puts into the prompt; which agent, model, folder, account, env and permissions it gets come only from the TOML. Over the network it needs a signed-in operator: with `RUNWISP_AUTH=off`, only `RUNWISP_ALLOW=agent-replies` opens it. RunWisp never reads, stores or asks for the agent's login.
  - Secrets (the password and the session key derived from it) stay in memory or under the data dir (`internal/datadir/`) with restrictive perms; never log them; never transmit them over any outbound integration.
- CHAP (challenge-response) auth is the login boundary. A signed session token (`internal/server/auth`) is the session. Don't bypass either for "convenience" endpoints. The only sanctioned bypass is the explicit operator opt-in `RUNWISP_AUTH=off`, which disables the boundary wholesale, warns loudly at startup, and is mutually exclusive with `RUNWISP_PASSWORD`.

## Decision heuristics (use when the spec is silent)

1. **Does it make a failure more visible?** → Yes = lean toward it.
2. **Does it add a runtime dependency or a required network call?** → Yes = reject or make it strictly optional.
3. **Does it add state that must survive restart?** → It goes through `internal/storage/` (`database/sql` + `modernc.org/sqlite`), gets a ULID, and has a reconciliation path on boot.
4. **Can a solo dev understand it by reading `runwisp.toml` + the web UI?** → If no, simplify or document.

## Technical debt and hygiene (highest priority)

1. **Boy Scout Rule**: When modifying a file, fix adjacent violations (broken naming, dead code, leaked concerns, missing types).
2. **Aggressive Extraction**: Duplicated logic across 2+ files lands in the most specific shared location — `internal/<closest>`, `packages/common`, or a new `internal/` package if scope is wider than one caller.
3. **No Reinvention**: Before writing utilities (slug, cron parse, retry, ID gen), check `packages/common` and the Go standard library. For new deps, prefer a vendored Go lib with real usage over a hand-rolled abstraction.
4. **TypeScript-only rules** (apply in `apps/ui` and `packages/*/src`):
   - NO `any`. NO `as` casts. NO `!` non-null assertions. Use type guards.
   - Use `if (!x)` for falsy checks. NEVER write `x === null || x === undefined`.
5. **Formatting**: both `.editorconfig` and Prettier are in play, and they agree — don't hand-align against either. `.editorconfig` sets editor defaults for every file type (Go/Makefile = tabs, TS/Svelte/CSS = 4-space, `charset`/`eol`/final-newline); Prettier (`prettier.base.cjs`, per-workspace configs) is the enforced formatter for the JS/TS/Svelte/CSS/MD/Astro tree, run via `bun run format` (part of `bun run ci`). Go is formatted by `gofmt`, not Prettier.

## Architecture and boundaries

- `packages/common`: Shared types, constants (Apache-2.0). _No duplicating these in apps._
- `packages/asyncapi`: `asyncapi.yaml` is the **single source of truth** for the optional control-plane WebSocket protocol. Generates Go types into `apps/runwisp/internal/generated/protocol/`. **Never hand-write message types.**
- `packages/{ui, eslint-config, typescript-config}`: Shared Svelte component library and tooling configs.
- **Design language**: `packages/ui/DESIGN.md` is the one design contract for every RunWisp surface (web UI, Station, runwisp.com, docs). Read it before touching any styling. Keep it coherent: radii (3px for controls, chips and panels alike, `rounded-full` only for dots/avatars/toggles), hairline borders, and colours only from the semantic tokens in `theme-tokens.css`/`theme.css` (no new tints, opacity mixes, or hex). Restyle a pattern everywhere it appears, not in one component, and update `DESIGN.md` in the same change when the language itself changes.
- `packages/js`: `@runwisp/js`, the JavaScript SDK (node-cron compatible). Starts `runwisp daemon --app` with the app's config as a JSON document, then holds an app connection (`src/session.ts`, protocol mirrors `internal/apphost/host.go`) that pushes config changes and runs `sdk` units in-process (`src/runner.ts`). Option types are generated from `config.schema.json` (`scripts/generate-config.ts`), so they can't drift from the TOML keys. Ships compiled `dist/` (Node won't strip types in `node_modules`); e2e in `e2e/` runs the built binary.
- `packages/php`: `runwisp/runwisp`, the PHP SDK (Composer; published from a subtree split to `runwisp/runwisp-php`). A long-running worker command (`php artisan runwisp:work`, `bin/console runwisp:work`, `php spark runwisp:work`, or a plain script's `RunWisp::main()`) is the app: it starts `runwisp daemon --app`, holds the app connection (`src/Session.php`, mirrors `internal/apphost/host.go`), and runs each `sdk` run as a child PHP process via `symfony/process` (`src/Worker.php`). Framework adapters under `src/{Laravel,Symfony,CodeIgniter}` map each framework's own scheduler to tasks; a task's name comes from the framework's own naming (Laravel `name()`, CodeIgniter `named()`) when the user set one, else from `#[RunWisp\Task]` (`src/Task.php`) on the command/job class, method or closure; extra keys come only from `#[RunWisp\Task]`, never from the config or a description the framework fills in itself. Each has `runwisp:check` (`Worker::check()`), which lists the tasks and validates the config through `runwisp validate --app --explain` without starting anything. Option types are PHPStan aliases in `src/Schema.php`, generated from `config.schema.json` (`scripts/generate-config.php`) and committed, since Composer installs from git. A Composer plugin (`src/Installer/Plugin.php`) downloads the matching release binary. Unit tests in `tests/Unit`, e2e against the built binary in `tests/E2E`.
- **License boundary**: `packages/*` stays Apache-2.0 because it's also consumed by the separate, unpublished `runwisp/station` repo, which cannot take a GPL dependency. `apps/*` (the daemon and UI you actually ship) is GPL-3.0-or-later. This is one-way: `apps/*` may depend on `packages/*`, but nothing in `packages/*` may import from `apps/*`. The one exception is generating types from `apps/runwisp/openapi.json` and `apps/runwisp/internal/config/config.schema.json`, which are themselves Apache-2.0 (`info.license` / `$comment`); the generators refuse to run without that declaration.
- `apps/runwisp`: Go standalone cron daemon binary. Single binary with embedded SQLite, REST API, SSE log streaming, and optional outbound control-plane integration (`internal/station/`).
  - `cmd/runwisp/`: CLI entry point. Root command boots the TUI; subcommands group into: **lifecycle** (`daemon`, `reload`, `restart`, `stop`), **inspection** (`status`, `list`, `run`, `validate`, `schema`, `openapi`, `tui`), **crond/supervisord migration** (`import`, `takeover`, `promote`, `cron`), **host integration** (`service install|uninstall|status`), plus `station`, `password`, `demo`. Also: first-run setup, password handling, port checks, daemon spawn/lifecycle.
  - `cmd/e2e-fake-daemon/`: Test-only binary that impersonates a daemon for station E2E tests. Not shipped.
  - `internal/model/`: Core domain types (`Task`, `Run`, enums, concurrency/restart/missed-run policies).
  - `internal/server/`: HTTP server (huma), REST routes, CHAP auth, SSE log streaming.
  - `internal/runtime/`: Task scheduler, run manager (concurrency policies, queuing), catchup, retention, retry.
  - `internal/executor/`: Low-level process execution engine (spawn, stdio capture, signal, exit reaping).
  - `internal/agent/`: Drives the Claude Code and Codex CLIs for one turn over stdin/stdout and folds their events into chat blocks. The process lives only for the turn; `internal/executor/agent.go` starts and ends it.
  - `internal/apphost/`: The SDK app connection (`GET /api/local/app` on the local socket, upgraded to NDJSON). Runs `sdk` units in the connected app as an executor backend, accepts the active app's config document and applies it through the reload path, and stops the daemon once the last app is gone.
  - `internal/notify/`: Notification subsystem. Subscribes to the event bus, evaluates routing rules against per-event predicates, dispatches to channels (in-app, Slack, Telegram) via per-action workers, retries with backoff, coalesces in-app bursts, and emits a `notify_delivery_failed` synthetic event on permanent failure (in-app only — cycle guard). See `channel/`, `coalesce/`, `kinds/`, `render/`, `configload/`.
  - `internal/station/`: Optional outbound control-plane client (see section below).
  - `internal/chap/`: Challenge-response auth computation shared by daemon and client — the one place the CHAP secret is turned into a proof.
  - `internal/config/`
  - `internal/configedit/`: The only writer of RunWisp config files, used by `import`/`takeover`/first-run. Operator-driven on disk — never the REST API or UI (TOML stays the source of truth).
  - `internal/storage/`
  - `internal/events/`: In-memory pub/sub event bus for run lifecycle and log-line events.
  - `internal/apiclient/`: HTTP client used by CLI commands and TUI to talk to a running daemon.
  - `internal/tui/`: Bubbletea TUI.
  - `internal/datadir/`: Data directory helpers — PID file, password resolution.
  - `internal/fingerprint/`: Deterministic human-readable instance fingerprint (machine-id + cwd).
  - `internal/logutil/`: Log file indexing and metadata helpers.
  - `internal/logsearch/`: On-demand substring/regex search across a task's log files.
  - `internal/runlog/`, `internal/clilog/`: One concise slog line per run lifecycle transition; the slog handler/config shared by CLI and daemon.
  - **crond/supervisord/compose take-over** — `internal/importer/` converts existing crontab, supervisord, and docker-compose config into RunWisp tasks (`import`/`takeover`/`promote`); `internal/cronspec/` is the single definition of RunWisp's cron grammar; `internal/cronprobe/` detects whether a system cron is present; `internal/composespec/` is the sole consumer of `compose-go`; `internal/cutover/` decides what it takes for RunWisp to replace the host's cron.
  - `internal/autostart/`, `internal/tlscert/`: Wires the daemon into the host init system (`service` command); generates and persists the self-signed TLS cert.
  - `internal/demo/`, `internal/textutil/`: Embedded "Acme Notes" demo config; small string helpers shared across the daemon and CLI.
  - `internal/ui/`: Serves the embedded Svelte dashboard static assets (`dist/` is populated by the build script — do not commit).
  - `internal/version/`: Single `Version` string, overridden at build time via ldflags from `CHANGELOG.md`.
  - `internal/testutil/`
  - `internal/generated/protocol/`
  - `tests/e2e/`
- `apps/ui`: Svelte 5 embedded web dashboard (`@runwisp/web-ui`; built as static assets, served by the daemon). REST in `src/lib/api.ts`, SSE in `src/lib/logs.ts`, rune stores under `src/lib/stores/`, components under `src/lib/components/`.
- `apps/docs`: Astro/Starlight docs site (`apps/docs/src/content/docs/`).
- `packages/assets`: Repo-level binary assets (README screenshots). Not a TS package.

## Data model and I/O

- **Embedded SQLite** (`database/sql` + `modernc.org/sqlite`) is the only persistent store. No external DB, no KV, no Redis. Migrations are forward-only; old daemons must tolerate reading rows written by slightly newer ones where feasible.
- **IDs**: Monotonic ULIDs exclusively. No auto-increment integers on user-visible entities, no UUIDv4.
- **Logs**: per-task log files on disk under the data dir, indexed by `internal/logutil/`. SQLite stores run metadata, not log bodies. Rotation/overflow is governed by TOML (`log_max_size`, `log_on_full`).
- **Clock & time**: use injected clock interfaces in `internal/runtime/`. Cron expressions respect the daemon's local TZ unless explicitly scoped (document any TZ change as user-facing).
- **Events**: `internal/events/` is in-memory, best-effort, per-process. It is **not** a durability mechanism — if something must survive restart, it lives in SQLite or on disk.

## Optional control-plane integration (`internal/station/`)

The daemon can optionally connect outbound to a control-plane peer that speaks the protocol in `packages/asyncapi/asyncapi.yaml`. Rules:

- **Strictly opt-in.** Daemon must boot, schedule, run, and serve UI with the integration disabled, unconfigured, or unreachable. Connection failures are logged, retried with backoff, and never user-visible as errors in the hot path.
- **Protocol only via generated types.** Messages come from `packages/asyncapi/asyncapi.yaml`; `internal/generated/protocol/` is the only consumer-facing surface. Never hand-roll a message.
- **Allowed inbound surface on the daemon:**
  1. **Observability push** — run status, logs, history, health snapshots sent outbound.
  2. **Trigger/stop commands** against tasks defined in `runwisp.toml`.
  3. **Ad-hoc task execution** — the peer may request an ephemeral task run, **only** when explicitly opted-in via `RUNWISP_ALLOW=station-dispatch` (or `station-defaults`). Default is off. Ad-hoc runs never modify the TOML task set — they are one-shot executions, logged like any other run.
  4. **Agent upgrade** — the peer may ask the daemon to install a named release from the daemon's own built-in release source (never a peer-supplied location) and restart, **only** when opted-in via `RUNWISP_ALLOW=station-upgrade` (or `station-defaults`; default off), the binary is one RunWisp replaces itself, and a service manager will restart it.
- **Backpressure.** If the peer is slow or disconnected, bound the buffer and drop — never block task execution or local event delivery.

## Function and state design

1. **No global mutable state.** Pass dependencies via constructors / function parameters. Package-level constants and immutable defaults are fine.
2. **Pure where possible.** Validators, mappers, predicates, formatters: standalone pure functions.
3. **Group state with its lifecycle.** Mutable state lives on a struct (Go) or class (TS) that owns it and has a clear start/stop or open/close — connections, caches, schedulers, dispatchers. Other code observes via interfaces, never reaches in.

## Testing philosophy

- **Unit tests**: no server, no real SQLite file, no real network, no real clock, no real FS. Use `internal/testutil/` fakes. The notify package keeps its own fakes under `internal/notify/testutil/`.
- **E2E tests**: `apps/runwisp/tests/e2e/` exercises the real binary. Hermetic — isolated data dir and ephemeral ports per test.
- **Bug-first**: a fix isn't done until there's a test that would have caught the bug before the fix.

## Agent execution rules

1. **Validation**: `bun run ci` is the **only** validation command you must run — it chains generate → format → check → latest-deps check → test → test-e2e (build is covered via `test-e2e`'s binary dependency). Run it from repo root before wrapping up any session that touched code. Don't bother with `bun run build` / `bun run test` / `bun run check` / `bun run generate` individually unless you're iterating on a single stage — `bun run ci` supersedes them. Tasks are moon targets (`moon run <project>:<task>`); moon caches each task by input hash, so re-runs are cheap.
2. **TOML schema changes require**: docs (`apps/docs/src/content/docs/configuration/`), the JSON Schema (`apps/runwisp/internal/config/config.schema.json` — `TestSchemaCoversWireTags` fails until every new `toml` tag is covered), the agent reference (`apps/docs/src/agents/reference.md`), OpenAPI (`apps/runwisp/openapi.json` via `bun run generate`), `CHANGELOG.md`, the README config reference if user-visible, and a `**since**` marker on the new key (see `apps/docs/STYLE.md`).
3. **AsyncAPI changes**: edit `packages/asyncapi/asyncapi.yaml` first, then `bun run generate`, then consume the regenerated types in `internal/generated/protocol/`. Never the other way round.
4. **User-facing changes** require a `CHANGELOG.md` entry. Keep entries short — one or two sentences naming what changed. Add a docs link only when the entry doesn't stand on its own (a rename that needs the migration path, a config key whose full behavior lives elsewhere) — not as a default reflex on every bullet; most entries need no link at all. The changelog is for **product-visible changes only** — never log docs edits, README/site copy, internal refactors, test or CI changes, or other work the user can't observe in the product. This includes fixes scoped to `internal/station/` or the control-plane protocol: the control plane isn't publicly accessible yet, so a changelog entry describing it would only confuse operators reading the daemon's own release notes.
5. **Docs voice (`apps/docs/`)**: modeled on the Symfony docs. Follow [`apps/docs/STYLE.md`](apps/docs/STYLE.md) (page types, one fact one home, banned words, code-block and version-marker rules); `docs:lint-prose` enforces the mechanical parts. The essentials:
   - Three page types: **Getting started** (a numbered path), **Guides** (one page per feature, smallest working example first, then common → rare), **Reference** (every key/command, terse; `configuration/tasks.mdx` is the exemplar).
   - **One fact, one home.** Key semantics and defaults live in `configuration/*`; guides link to the anchor and never restate type/default.
   - Second person, present tense, plain words, no em dashes. Merge into an existing page before adding a new one.
     The reference details belong in docs, not the changelog.
6. **Stop and ask** when Prime Directives / Non-Goals / Invariants don't resolve a judgment call. Do not silently pick a direction that might violate the vision.
7. **Semver from 1.0.** Breaking the TOML schema, REST API, or on-disk layout requires a major version bump plus a CHANGELOG migration note. Within a major line, keep rejecting wrong shapes with clear errors — no silent back-compat shims, no "tolerate old shape" — but don't break gratuitously.
