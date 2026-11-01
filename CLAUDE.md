# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project status

Milestones M1, M2 and M3 are done (PRD §15); M4 (polish & packaging) is next.

- **Done (M1):** proto/codegen, collector, agent config, auth (tokens, scopes, peer check, rate limit), the gRPC server, and `serverpulse agent run|install|uninstall|token|config init|config validate`. Tested on a real STB (Armbian arm64).
- **Done (CLI):** the TUI dashboard (`serverpulse`), `status`, `version`, and `config init|add|remove|list|validate|path`.
- **Done (M2):** master aggregation (`internal/aggregator`), CLI fallback to workers (`client.Fallback` + `internal/nodecache`), and `agent worker add|remove|list` / `agent cluster join|show-hash`.
- **Done (M3 part 1):** container actions.
  - `ContainerAction` runs locally through `collector.Docker.Act`, or the master proxies it to a worker through `server.Router` (implemented by the aggregator).
  - Every action is audited via `slog` (`component=audit`) on both master and worker.
  - The TUI `s`/`x`/`r` keys ask y/N for stop/restart, routed by `cli.directory`.
- **Done (M3 part 2):** container logs.
  - `StreamContainerLogs` runs locally through `collector.Docker.StreamLogs` → `internal/logs`, or the master relays a worker's stream unchanged.
  - The TUI opens the viewer with `l`/`Enter` (`internal/tui/logview.go`); lines go through `internal/termsafe` before they are stored.
- **Done (M3 part 3):** storage (`internal/storage`).
  - Audit goes to journald and `audit/audit.jsonl`; `log.output: file|both` writes the agent log to `logs/agent.jsonl`; the master saves worker snapshots to `state/workers.pb`.
  - `agent storage init --path` (marker, chown, systemd drop-in, config edit, restart) and `agent storage status` (exit 7 when unavailable).
  - The snapshot carries `NodeSnapshot.storage`; the TUI shows a `STORE` row and a red ⚠ in the sidebar.
- **Done (versioning):** `version.Compare`/`Older` parse `git describe` versions; the TUI flags agents older than the CLI (`⚠ outdated`) and API mismatches, and `serverpulse version` lists every node's agent version via `collectStatus`. Releases so far: `v0.1.0` (M1), `v0.2.0` (M2 + actions + logs), `v0.3.0` (M3).
- **Not done:** M4 (PRD §15: help polish, sort/filter extras, sparkline, `nodes`/`ps`/`logs`/`doctor`/`start|stop|restart`/`completion`, `agent check`), plus P1/P2 leftovers: `agent storage migrate|prune`, the `history` category, `serverpulse storage`.
- **Not yet verified on real hardware:** the CLI fallback when the master is down, and the Linux-only storage paths (`st_dev` mount guard, `flock`, systemd drop-in, drive unplug/replug). Aggregation and container logs through the master have been used on the STBs.

For local development use `task dev:agent` + `task dev:tui` (see Commands). The configs and token live in `.dev/` (gitignored); `task dev:reset` regenerates them.

`prd.md` (written in Indonesian; the user communicates in Indonesian) is the source of truth for requirements. When a requirement changes, update `prd.md` and keep its cross-references consistent: Req IDs (`AGT-`, `CLI-`, `STOR-`, `SEC-`, `NFR-`), config examples in §9, command reference in §4.D, milestones in §15, Appendix A. The proto is **not** duplicated in the PRD: `proto/serverpulse/v1/pulse.proto` is authoritative.

## Git workflow (user rule, mandatory)

**Never create commits yourself.** That means no `git commit`, `git merge` (it creates commits), `git tag`, `git push`, `--amend`, or `rebase`. Subagents follow the same rule: in a worktree they leave their changes uncommitted.

When work is ready, give the user the commands to run, as **PowerShell**:

- `git add` with explicit paths, never `-A` without listing what it includes.
- `git commit` with the message in a single-quoted here-string. The closing `'@` must be at column 0.
- The message ends with the attribution trailer line.

```powershell
git add internal/foo/bar.go internal/foo/bar_test.go
git commit -m @'
Short summary line

Body explaining why.
'@
```

Read-only git commands (`status`, `diff`, `log`, `show`) are fine to run.

## Commands

The dev machine is Windows with no `make`, so use [Task](https://taskfile.dev) (`go install github.com/go-task/task/v3/cmd/task@latest`). Tools from `go install` land in `$(go env GOPATH)/bin`.

```bash
task tools            # install pinned buf / protoc-gen-go / protoc-gen-go-grpc
task proto            # buf lint + buf generate → gen/serverpulse/v1 (generated code is committed)
task proto:breaking   # buf breaking against main; proto must stay additive within v1
task test             # go test ./...
go test ./internal/collector -run TestNetRates -v   # single test
task build               # current platform → bin/ (task builds embed version/commit/date from git describe; plain `go build` reports "dev")
task build:linux:arm64   # STB; always CGO_ENABLED=0
task build:linux:amd64   # VPS
task dev:agent           # local agent on 127.0.0.1:17443 (configs + token auto-created in .dev/, gitignored)
task dev:tui             # TUI against it; also dev:status, dev:cli -- <args>, dev:reset
```

`-race` needs cgo, which is unavailable on the Windows dev box; run race tests on Linux/CI. To check that the Linux targets still compile, run `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./...`.

## Conventions

- Module: `github.com/Secret-Forest-Production/serverpulse`. Go 1.26+ (recent grpc/buf require it).
- Proto follows `buf lint` STANDARD: every RPC has its own `XxxRequest`/`XxxResponse` that wraps domain types (e.g. `WatchClusterResponse{snapshot}`).
- Docker access uses `github.com/moby/moby/client` + `github.com/moby/moby/api` (the successor to `github.com/docker/docker/client`). Its methods take an options struct and return a `XxxResult` struct.
- External systems sit behind small interfaces (`collector.SystemSource`, `collector.DockerSource`) so tests use fakes instead of gopsutil or a real daemon.
- Probe failures degrade instead of aborting. `System.Sample` returns partial metrics plus a joined error. The Docker collector keeps the last good list and sets `Err`. Temperature is optional and silently absent.
- `internal/auth` `methodScopes` is an allowlist. Every new RPC must be added there, or it is denied with PermissionDenied. Health RPCs skip token auth but not the peer check.
- An agent older than the RPC returns `Unimplemented`; `client.Describe` turns that into "the agent is too old for this feature".
- The agent config is decoded with `KnownFields(true)`, so a new config key needs a struct field, or existing configs fail to load. Validation collects all errors at once.
- Nodes are installed by the binary itself (`sudo serverpulse agent install`; no install.sh).
  - The agent.yaml and systemd unit templates live in `internal/agent/templates/` (go:embed).
  - `RenderConfig` validates its output, so a template change that produces an invalid config fails tests.
  - `installer` routes every side effect through `root`, `run`, `executable` and `health`; tests use a temp root and fake commands.
- Commands return errors wrapped with `exitcode.Wrap` to set the PRD exit codes. `main` prints the error and exits with `exitcode.Of(err)`.
- The TUI uses Bubble Tea/Lipgloss **v2** (`charm.land/...`), not `bubbles`. Tables and gauges are rendered by hand in `internal/tui/view.go`.
  - Every frame must be exactly terminal-sized: use `fit()` for every cell and `box()` for panels.
  - `TestRenderFitsTerminal` guards this.
  - Colors are the ANSI 16 palette, so they adapt to light and dark themes.
- The master's `aggregator.Aggregator` implements `server.Cluster`.
  - It runs one `client.Watcher` per worker, authenticated with the cluster token, and computes worker status from the master's receive time.
  - `Nodes()` must list the master itself (same node_id as `GetAgentInfo`) plus each worker's `direct_address`. The CLI fallback depends on both.
- CLI fallback flow: master watchers → `client.Fallback` (state machine VIA_MASTER ↔ DIRECT, also emits `FallbackEvent`) → TUI.
  - The worker directory comes from `NodesEvent` (`ListNodes`) and is cached in `nodecache`. Both the dashboard and `status` refresh it.
  - Config `endpoints[].fallback` overrides the cache.
  - `StateAuthFailed` never triggers fallback.
- Agent YAML edits (`internal/config/edit.go`) go through `yaml.Node` and must validate with `ParseAgent`, just like `cliconfig/edit.go`. Saving keeps the owner and permission bits (Linux build-tagged helper).
  - Commands that edit agent.yaml and restart (`worker add`, `cluster join`, `storage init`) route side effects through `editEnv` (`storageEnv` adds the systemd dir, device check and clock) so tests need no root or systemd.
- Container references resolve by exact ID, exact name, or a unique ID prefix of 4+ chars (`Docker.Resolve`).
  - Collector errors map to gRPC codes in `server/actions.go`: not found/ambiguous → NotFound, protected → PermissionDenied, no Docker → FailedPrecondition.
  - Store a `*collector.Docker` in `server.Actor` only when it is non-nil (typed-nil interface pitfall).
- `client.Watcher` reports `Connected` only after the first snapshot arrives. On `Unauthenticated` it waits for `Reconnect()` and does not retry on its own.
- The TUI log viewer gives every stream a generation number; messages from an older generation (after Esc or a reopen) are ignored. Scrolling is an offset from the bottom, so a paused view stays put as lines arrive.
- The agent's audit logger fans out to journald and the storage `audit` category (`internal/agent/loghandler.go`). Container-log streams record metadata only, through the same logger.
- Values published to other goroutines (snapshots, container lists) are built fresh each sample and treated as immutable after publishing.

## Architecture (big picture)

`docs/ARCHITECTURE.md` (Indonesian, written for the user) walks through the file-level flows and has step-by-step recipes for adding a metric, an RPC, a config key, or a command. Keep it in sync when those flows change.

**One binary, `serverpulse`** (single `cmd/serverpulse/main.go` → cobra root), plays both roles and shares one gRPC contract (`serverpulse.v1.PulseService`):

- `serverpulse` with no subcommand opens the TUI. Other top-level subcommands are CLI client commands. `serverpulse agent ...` holds the daemon (`agent run`, run by systemd) and the agent tooling (token, storage, config).
- `serverpulse config` manages the CLI config; `serverpulse agent config` manages the agent config.
- Agent mode must not trigger TUI package init side effects (terminal queries, goroutines), so the agent RSS target still holds.
- The CLI also runs on the nodes themselves (over SSH, including from a phone at < 80 columns). It reads the shared `/etc/serverpulse/cli.yaml` and still dials Tailscale addresses, never `localhost`.

Roles:

- **Agent** runs on every node (3× arm64 STB + 1 VPS) in either `master` or `worker` mode.
  - Every agent implements the *same* service. A worker reports a "cluster" containing only itself. The master (STB 1) reports itself plus STB 2/3.
  - The master gets worker data by calling each worker's own `WatchCluster` stream, one goroutine per worker. It proxies `ContainerAction` and `StreamContainerLogs` to the owning worker by `node_id`.
- **CLI** (Bubbletea MVU TUI + cobra subcommands) opens streams to two endpoints: the master and the VPS. The VPS is never routed through the master.
  - gRPC stream goroutines feed the TUI via `p.Send(msg)`. Data is merged by `node_id`.

Cross-cutting rules that span multiple packages:

- **Transport is Tailscale only.** The agent binds only to a Tailscale IP, and an interceptor rejects non-Tailscale peers. gRPC uses insecure transport credentials plus per-RPC bearer tokens: `RequireTransportSecurity() == false`, tokens are stored as SHA-256 hashes, and scopes are `read` and `admin`. The master authenticates to workers with a separate `cluster_token`. TLS is P2 only.
- **Master fallback.** The CLI caches worker `direct_address` values from `ListNodes`.
  - If the master stays unreachable for `fallback_after` (10 s), the CLI streams directly to the workers.
  - It returns to the master after 2 consecutive snapshots from it.
  - `UNAUTHENTICATED` must never trigger fallback.
  - One-shot CLI commands use the same routing and fallback logic.
- **Health status is computed from receive time**, not worker timestamps (STBs have no RTC, so clock skew is common).
- **Container logs**:
  - Docker output is demuxed with `stdcopy` for non-TTY containers.
  - Lines are batched (≤ 100 lines or ≤ 100 ms) and truncated at 16 KiB.
  - Each stream has a bounded 1000-line buffer that drops the oldest lines and reports `dropped_lines`.
  - Each agent allows at most 4 concurrent streams (`logs.max_streams`); a master's proxied streams count too.
  - Only *live* lines are dropped. Backlog lines (tail/since, timestamped before the stream opened, or everything without follow) block the reader instead.
  - The first response of every stream is an empty batch that carries `tty`, so the client knows the stream is open.
  - Text is made valid UTF-8 before marshalling.
  - The CLI strips all non-SGR ANSI escape sequences (terminal-injection guard).
  - Log contents are never written to the agent's own logs.
- **Storage** (`internal/storage`): STB eMMC is small and wears out.
  - `Append`/`WriteState`/`Status` are safe from any goroutine; all disk I/O runs on the `Run` goroutine (and in `Open`). Never log while holding the store mutex: the agent log can write back into the store.
  - Category defaults live in `config.StorageCategories()` (`enabled` is `*bool` so a partial category keeps its defaults).
  - All persisted data (audit, optional file logs, state, history) lives under a configurable `data_dir`, with a quota and rotation per category.
  - **Mount guard:** with `require_mount: true`, the agent writes only if the `.serverpulse-storage` marker exists *and* `data_dir` is on a different device (`st_dev`) than `/`. Otherwise it buffers in RAM and never falls back to writing to eMMC.
  - The systemd unit uses `ProtectSystem=strict`, so an external `data_dir` needs a `ReadWritePaths=` drop-in. The unit deliberately does **not** use `RequiresMountsFor=`.
- **Proto evolution:** changes are additive only within `v1`. Use `optional` for fields that may be absent (e.g. temperature, per-container stats).
- **CLI exit codes** are part of the contract (0–7, PRD §4.D). `version` and `status` exit 4 when an endpoint is unreachable; `agent storage status` exits 7 when storage is unavailable or broken.
- **Versioning:** SemVer git tags (`vX.Y.Z`); MINOR for new features/RPCs/config keys, PATCH for fixes. `task build*` embeds `git describe`; `dev` builds are never compared. Upgrade order is workers → master → CLI (README "Rilis & Upgrade").
