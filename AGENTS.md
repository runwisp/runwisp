# RunWisp agent directives

RunWisp replaces **crond + supervisord** with one small Go binary for a single developer's VPS, Raspberry Pi or container: see _what ran, when, why it failed, and what it printed_.

Go 1.27 daemon with embedded SQLite, Svelte 5 (runes) + Tailwind web UI embedded in the binary, Bun workspaces + moon. Linux, macOS and WSL are first-class; native Windows and 32-bit are out of scope.

## Prime directives (the higher one wins)

1. **Failures stay visible.** Every run keeps its exit code, duration, timestamps and output: persisted, browsable, streamable.
2. **One binary, zero runtime deps.** No external DB, sidecar or runtime asset download. Prefer a Go library over a service.
3. **TOML is the sole source of truth.** The REST API and UI read and trigger; they never change task definitions, and nothing may _require_ them to configure. The one other source is an SDK app (`runwisp daemon --app`), whose JSON document goes through the same decoder and validation.
4. **Local-first.** Everything works offline. Network integrations are optional, run in the background and never block or degrade the rest.
5. **Built for the individual and small team.** Every core capability ships in the binary, with no artificial limits.
6. **Boring in prod.** Bounded resources, graceful shutdown, recoverable after kill -9. Simple beats clever.

**Non-goals**: DAGs/workflows, clustering or multi-daemon coordination, plugins, a DSL on top of `run:`, log aggregation, SSO/RBAC, long-term analytics. Test: _does this help **one** operator run **their** tasks on **one** machine better?_

When these don't settle a judgment call, **stop and ask**.

## Invariants (breaking one is a bug, whatever a test says)

- **Reload is explicit and atomic.** Only `runwisp reload` or `SIGHUP`, both through `internal/runtime/reconcile.go`. No file watchers. The whole config is validated first; any error, or a change to a non-reloadable `[daemon]` key (`tls*`, `metrics_enabled`, `metrics_listen`), rejects it and leaves the daemon untouched. A reload is not a restart: added tasks get no `run_on_start` or catch-up, and in-flight runs finish under their old definition.
- **Crash safety.** SIGKILL never corrupts state. Runs in flight are marked **interrupted** on the next boot, never resumed.
- **Deterministic scheduling.** Same TOML + clock gives the same firings. Clock, randomness and FS are injected, never called inline.
- **Single writer per task.** One run manager owns a task's run lifecycle; everyone else observes through `internal/events/` or read-only queries.
- **State that survives a restart** lives in SQLite (`internal/storage/`, forward-only migrations) with a boot reconciliation path; tolerate rows written by a slightly newer daemon. The event bus is best-effort, in-memory only. Log bodies are files under the data dir, not rows.
- **IDs** are monotonic ULIDs.
- **Generated code is never hand-edited**: `internal/generated/protocol/` (from `packages/asyncapi/asyncapi.yaml`), `internal/storage/sqlcdb/`, `openapi.json`, SDK option types. Edit the source, then `bun run generate`.

## Trust model

- The daemon runs user-authored shell with its starter's privileges. TOML (and an `--app` document, accepted only from the owner-only local socket) is trusted; **the REST API and UI are not**. Never run a string from an HTTP/WS body as shell.
- Agent chat (`internal/agent/`, `internal/server/chat.go`) is the one place HTTP text steers a process. It carries only the message, an answer to the agent's own question, or a param the TOML puts in the prompt. Agent, model, folder, account, env and permissions come from TOML. It needs a signed-in operator; under `RUNWISP_AUTH=off` only `RUNWISP_ALLOW=agent-replies` opens it. RunWisp never reads, stores or asks for the agent's login.
- Secrets stay in memory or under the data dir with tight perms. Never log them or send them over an outbound integration.
- CHAP login plus a signed session token (`internal/server/auth`) is the boundary. No bypass endpoints; `RUNWISP_AUTH=off` is the only opt-out, warns loudly, and excludes `RUNWISP_PASSWORD`.
- **Station** (`internal/station/`) is the optional outbound control plane: off by default, retried with backoff, bounded buffers that drop rather than block. It may push run status/logs/history/health and trigger or stop TOML tasks. Ad-hoc runs need `RUNWISP_ALLOW=station-dispatch`; upgrades need `station-upgrade`, install only from RunWisp's own release source, and require a self-replaceable binary under a service manager (`station-defaults` grants both). Messages only via generated types.

## Where things live

- `apps/runwisp` (Go): `cmd/runwisp/` is the CLI, one `cmd_*.go` per command. Each `internal/<pkg>` states its job in its package comment, so start there: `grep -rh -A3 '^// Package' apps/runwisp/internal`. The core path is `config` → `runtime` (schedule, concurrency, retry) → `executor` (processes) → `storage`/`events` → `server`/`tui`/`notify`. Real-binary tests are in `tests/e2e/`.
- `apps/ui` (embedded dashboard), `apps/docs` (Astro/Starlight).
- `packages/ui` (shared Svelte components, also used by other repos: never delete an export as unused), `packages/common` (shared types), `packages/asyncapi` (protocol source), `packages/js` and `packages/php` (SDKs; both mirror `internal/apphost/host.go`).
- **License boundary**: `packages/*` is Apache-2.0 and never imports from `apps/*` (GPL-3.0-or-later). The one exception is types generated from `openapi.json` and `config.schema.json`.

## Code

- **Less code.** Check the package, `packages/common` and the standard library before writing a helper. Extract what appears three times, inline what is used once, delete what is dead, and fix what you touch.
- **Comments** say why, in 1 to 3 lines: an invariant, a platform quirk, a security reason. Never restate the code, narrate history or repeat what a test or name already says.
- Aim for files under 500 lines, one concern each. No global mutable state: pass dependencies in, and keep mutable state on the type that owns its lifecycle.
- TypeScript: no `any`, `as` casts or `!`; use type guards. Falsy checks are `if (!x)`.
- Styling: read `packages/ui/DESIGN.md` first. Only semantic tokens; restyle a pattern everywhere it appears, and update `DESIGN.md` when the language changes.
- Unit tests use fakes (`internal/testutil/`), never a real server, network, clock or FS. E2E is hermetic. A bug fix needs a test that would have caught it.

## Finishing a change

1. `bun run ci` from the root is the one required check (generate, format, check, test, e2e).
2. **New or changed TOML key**: update `internal/config/config.schema.json`, `apps/docs/src/content/docs/configuration/` with a `**since**` marker, `apps/docs/src/agents/reference.md`, `CHANGELOG.md`, and the README reference if listed there.
3. **CHANGELOG.md**: one or two calm sentences per change a user can see in the product. No docs, refactors, tests, CI or station-only changes.
4. **Docs**: follow `apps/docs/STYLE.md`. One fact has one home, plain words, second person, no em dashes. Extend a page before adding one.
5. **Semver**: breaking TOML, REST or the on-disk layout needs a major version and a migration note. Reject wrong shapes with a clear error; no back-compat shims.
