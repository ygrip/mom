# Mom

<img src="static/mom_bg.png" alt="Mom logo" width="180">

> Your agents forget. Mom doesn't.

Mom is a lightweight, local-first, centralized memory layer for coding agents such as Claude Code and Codex. It remembers useful engineering knowledge across sessions, agents, and projects — without polluting repositories, bloating model context, or requiring any manual setup per project.

```text
STORE generously.
PROMOTE carefully.
RETRIEVE sparingly.
```

## What it does

- Automatically injects a small, relevant memory context (0-3 memories, ~200 tokens target, 500 hard max) before an agent reasons about a prompt.
- Shares memory across Claude Code, Codex, and future harnesses — a decision recorded in one agent is retrievable by another.
- Keeps project repositories completely clean: nothing is ever written into a project's git repo.
- Fails open: if Mom is unavailable, broken, or slow, the calling agent's work is never interrupted.
- Grows knowledge conservatively: raw candidates only get promoted to trusted "verified" memory through explicit evidence (user instruction, test-backed proof, repeated independent confirmation, manual review, or accepted external delivery).

## Architecture

- **CLI** (`mom`) — install/uninstall/purge, version, doctor, status, search, remember, history, supersede, invalidate, update, delete, candidates, project list/config, gc, handoff.
- **Daemon** — a background process serving requests over a Unix domain socket, backed by a single centralized SQLite database (WAL mode, FTS5 full-text search).
- **Hooks** — thin, fail-open adapters for Claude Code (SessionStart, UserPromptSubmit, PostToolUse, Stop, SessionEnd, PreCompact) and Codex, translating harness-specific events into an agent-neutral internal model.
- **MCP server** — a stdio JSON-RPC server exposing `mom_search`, `mom_get`, `mom_knows`, `mom_remember`, `mom_history`, `mom_supersede`, `mom_invalidate`, `mom_update`, `mom_delete`, `mom_handoff`, `mom_workstream_set`, and `mom_projects` for agents that support the Model Context Protocol.
- **Recovery journal** — every event is durably queued to disk first, so no memory is lost even if the daemon is down.

All storage lives under XDG-standard directories (`~/.local/share/mom`, `~/.cache/mom`, etc.) — never inside a project. On Windows the same layout is used under your user profile (`%USERPROFILE%\.local\share\mom`, `%USERPROFILE%\.cache\mom`); `XDG_DATA_HOME` and `XDG_CACHE_HOME` override it on every platform.

```mermaid
graph LR
    subgraph Agent["Coding agent"]
        Claude["Claude Code"]
        Codex["Codex"]
    end

    Claude -- "hook events\n(SessionStart, UserPromptSubmit,\nPostToolUse, Stop, SessionEnd, PreCompact)" --> Hooks["mom hook claude / codex"]
    Codex -- "hook events\n(4 of the 6 above)" --> Hooks
    Claude -- "MCP: mom_search, mom_get, mom_knows,\nmom_remember, mom_history,\nmom_supersede, mom_invalidate,\nmom_update, mom_delete, mom_handoff,\nmom_workstream_set, mom_projects" --> MCP["mom mcp\n(stdio JSON-RPC)"]
    Codex -- "MCP" --> MCP

    Hooks -- "Unix socket request" --> Daemon["mom daemon"]
    MCP -- "Unix socket request" --> Daemon

    Hooks -- "unreachable? fail open,\nwrite to disk instead" --> Recovery["Recovery journal\n(RecoveryDir/*.jsonl)"]
    Recovery -- "imported once daemon is back\n(mom gc / daemon startup)" --> Daemon

    Daemon --> DB[("SQLite\nWAL + FTS5\n~/.local/share/mom")]

    CLI["mom CLI\n(status, search, remember,\ncandidates, gc, doctor, ...)"] -- "direct, no daemon required" --> DB

    style DB fill:#2d5,stroke:#333,color:#000
```

Hooks and the MCP server always talk to the daemon over its Unix socket. The Claude and Codex session-start hooks and MCP tool calls start the daemon if it is not already running (`daemon.autostart`, on by default). The Claude session-start hook says so in one line if it cannot start it. If the daemon is down anyway, a hook never blocks the agent — it writes a small record to the recovery journal on disk and moves on, and that record is imported once the daemon comes back. Most CLI commands (`status`, `search`, `remember`, `candidates`, `gc`, `project`, `handoff`, `history`, `supersede`, `invalidate`, `update`, `delete`) talk to the SQLite database directly and work with no daemon running at all.

## Requirements

- macOS, Linux, or Windows 10 version 1803 or newer (amd64 or arm64). The daemon listens on a Unix domain socket, which Windows has supported natively since that release; older Windows builds cannot run the daemon.
- Nothing else to run a release: `mom` is one static binary. A Go toolchain (the version in `go.mod`) is needed only to build from source — `modernc.org/sqlite` is cgo-free, so no C compiler either way.

## Quick install

**macOS / Linux:**

```bash
curl -fsSL https://raw.githubusercontent.com/ygrip/mom/main/install.sh | sh
```

Installs to `~/.local/bin`.

**Windows (PowerShell):**

```powershell
irm https://raw.githubusercontent.com/ygrip/mom/main/install.ps1 | iex
```

Installs to `%LOCALAPPDATA%\Programs\mom`. Windows will not let an executable be overwritten while it runs, so the script stops a mom daemon started from the same location first; `mom install` then starts a fresh one.

The installer downloads the release binary for your platform, verifies it against the release's `checksums.txt`, puts it in the install directory, and runs `mom install` to wire up Claude Code / Codex hooks, MCP, and the daemon. It never edits your `PATH`, and it warns about any other `mom` on your `PATH` without deleting it. Re-run it to upgrade. `mom version` shows what you are running.

| Variable | Effect |
| --- | --- |
| `MOM_VERSION` | Release tag to install, e.g. `v0.2.0` (default: latest) |
| `INSTALL_DIR` | Install directory |
| `MOM_SKIP_SETUP=1` | Install the binary only; do not run `mom install` |

Binaries are also attached to each [GitHub release](https://github.com/ygrip/mom/releases) for manual download.

On macOS, if you run the daemon as a launch agent labelled `dev.mom.daemon`, `mom install` restarts it through `launchd` instead of starting a second daemon beside it.

Running `mom install` from a different location than before replaces the hook entries that pointed at the old binary, so hooks never fire twice.

`mom install` also writes a small lazy agent skill (`SKILL.md` plus on-demand references) to `~/.agents/skills/mom` (Pi, Codex) and `~/.claude/skills/mom` (Claude Code) for each of `pi`/`codex`/`claude` found on `PATH`; refresh or remove it with `mom skill install` / `mom skill uninstall` (`mom uninstall` removes it too).

**Build from source instead:**

```bash
git clone https://github.com/ygrip/mom.git && cd mom
go build -o mom ./cmd/mom
./mom install
```

On Windows, `go build -o mom.exe .\cmd\mom` then `.\mom.exe install`.

### Windows caveats

- Claude Code hooks are registered as a program path plus an argument list, so they run without a shell and are unaffected by spaces in the path.
- Codex hooks are registered as a single POSIX-quoted command string, which `cmd.exe` does not parse the same way. Codex hooks are therefore expected to work under WSL or another POSIX shell, not native `cmd.exe`.
- `mom install`/`mom uninstall` stop the daemon abruptly rather than by a catchable signal, because Windows has no SIGTERM. Nothing is lost: every write goes through a SQLite transaction.

## Usage

### Setup & health

```bash
mom install                 # detect Claude Code / Codex, wire hooks + MCP, start the daemon
# Mom installed.
#
# Claude hooks   ✓
# Codex hooks    ✓
# Mom daemon     ✓
# Mom MCP        ✓
# Database       ✓

mom doctor                  # 11 independent health checks (daemon, socket, DB, FTS5, hooks, MCP, ...)
# Mom Doctor
#
# Daemon            ✓ running (pid 4213)
# Socket            ✓ reachable
# Database          ✓ healthy
# ...

mom status                   # local metrics only, works with no daemon running
# mom status
#
# Overview:
#   projects: 3
#   memories (verified): 12
#   ...
```

### Working with memory

```bash
mom remember --type=decision --title="Use WAL mode" \
  --summary="SQLite in WAL mode for concurrent daemon reads" \
  --evidence="benchmarked under load, mom-2h2"
# D-3f9a1c2b

mom search "sqlite wal mode"          # explicit deep search
# D-3f9a1c2b  0.94  active      Use WAL mode

mom search "old idea" --status=all    # widen to candidate + superseded too

mom get D-3f9a1c2b                    # full detail, including its mom:// reference
mom history D-3f9a1c2b                # full supersession chain

mom supersede D-3f9a1c2b --type=decision \
  --title="Use WAL mode with mmap" --summary="..."   # replaces D-3f9a1c2b, becomes the new active head

mom invalidate D-3f9a1c2b --reason="turned out to be wrong"   # marks invalidated; row and evidence are kept, not deleted
mom update D-3f9a1c2b --summary="corrected summary"           # fixes content in place; status/scope untouched

mom delete D-3f9a1c2b --yes   # permanently removes the row (irreversible) -- prefer invalidate unless it's a genuine mistake
```

Retrieval is **project-isolated**. `mom context`, `mom search`, the hooks, and `mom_search` return the memory of the project your working directory resolves to, plus memory scoped to its organization alone and global memory; `mom knows` and `mom handoff` stay inside the project itself. None of them returns another project's memory — not even a sibling repository in the same organization. Ask for another project by name to read that project only:

```bash
mom search "retry backoff" --project github.com/org/other   # that project only; `other` or `org/other` also resolve
mom search "retry backoff" --project '*'                    # every project (search and context only; MCP: project: "*" on mom_search)
```

A bare name that two projects share (`punakawan` under two owners) is refused with the candidates listed rather than guessed. `mom knows` and `mom handoff` always take exactly one project and refuse `*`.

Project keys are normalized so one repository is one project: `git@github.com-personal:owner/repo.git` (an SSH host alias) and `git@github.com:owner/repo.git` both become `github.com/owner/repo`, and an `owner/repo` typed without a host resolves to the one known project it can mean (`github.com/owner/repo` when no known project says otherwise; a name that fits two projects is left alone). Databases created before this are rewritten once on upgrade (migration 0018, with a pre-migration backup written next to `mom.db`): alias and host-less keys become canonical, and the duplicate project rows, workstreams and config overrides that two spellings left behind are merged. Nothing below `context.minimum_score` (default 0.25) is ever injected as context or returned by a default search; the explicit `--status=all|candidate|superseded` search is the one place scores are not applied, because it reaches states ranking cannot score.

### Stable directory identity and project repair

Mom remembers a checkout's canonical root directory on first detection. Adding,
removing, or changing its remote keeps that directory's existing project; nested
working directories and symlinks resolve to the same checkout. Existing local
and non-Git directory identities are retained on upgrade. Previously recorded
remote-backed checkouts without a directory binding adopt their current remote
on first detection after upgrading. Moving a remote-backed checkout establishes
its new directory binding from the remote; directory bindings are local to this
Mom database, not written into the repository.

To combine knowledge split across project keys, select the destination yourself:

```bash
mom project list
mom project merge --from github.com/old-owner/repo --into github.com/owner/repo
# Review the preview, then apply the same selection:
mom project merge --from github.com/old-owner/repo --into github.com/owner/repo --apply
```

`--from` is an exact stored key, including legacy spellings. `--into` is a
canonical full key, or an existing local project key. Applying creates a SQLite
snapshot beside `mom.db`, then moves scoped records in one transaction. Memory
IDs, content, links, and ranking timestamps stay unchanged. Directory bindings
and old project names redirect to the selected destination, so old callers do
not recreate the split. Conflicting config values or active workstreams stop
application unless `--prefer-destination` is explicitly supplied: it keeps the
destination config and abandons conflicting source workstreams without deleting
the workstream records. Preview and apply commands still run ordinary pending
schema migrations when opening the database.

Search ignores surrounding punctuation and repeated query words. Multi-word
queries rerank a bounded candidate pool before applying small output limits,
so `--limit 1` does not prematurely discard broader matches. Project aliases
resolve only through explicit merges; unrelated projects remain isolated.

### Reviewing candidates

Candidates never appear in automatic context until promoted, and there are two ways to get one.

Deterministic extraction captures them at turn/session boundaries when `learning.auto_candidates = true` in config — off by default.

The path that runs by default is the agent itself: when a failing test passes again after an edit — evidence that a turn produced real knowledge rather than just activity — mom asks the agent, at most once per session, to record it with `mom_remember`. A memory recorded that way is written `verified` rather than `candidate` — an agent explicitly choosing to record something is the "explicit agent decision" promotion path, and a candidate would be invisible to the automatic recall that is supposed to surface it.

```bash
mom candidates                        # list candidates awaiting review, with scope + evidence
mom candidate approve D-abcd1234      # promotes to verified, then active
mom candidate reject D-abcd1234       # marks invalidated; evidence is kept, not deleted
```

### Project config & housekeeping

```bash
mom project set github.com/org/repo context.max_memories 2
mom project unset github.com/org/repo context.max_memories   # falls back to global config

mom handoff                           # structured summary: workstream, goal, decisions by id, outstanding
mom workstreams                       # list workstreams for the current project (read-only)

# mom_workstream_set is MCP-only -- no CLI writer exists; an agent calls it directly, e.g.:
#   mom_workstream_set(goal="...", current_state="...", next_action="...")
#   mom_workstream_set(status="completed")

mom gc                                # sweep expired events, orphan rows, stale candidates
# mom gc
#   events deleted:            128
#   candidates expired:        2
#   ...

mom prune                             # DRY RUN: list low-quality memories with id, project and reason; changes nothing
mom prune --apply                     # delete exactly those (permanent). `mom gc` and the daemon's scheduled gc never delete memories.
# Criteria: invalidated >14 days ago; superseded >30 days ago; harmful_uses > successful_uses;
# global-scope memory with no body (test/verification artifact); exact duplicate title in the same
# project (the newest is kept, preferring a verified/active one). See `mom prune --help`.

mom uninstall                         # removes hooks + MCP registration only — durable memory untouched
mom purge --yes                       # removes hooks + MCP AND deletes all stored data (irreversible)
```

## Context and storage efficiency

**What reaches the model**

- A memory or workstream summary already given to a session is not injected again on later prompts. It is re-sent when its text changes, after the session starts, resumes, compacts or restarts the daemon, and after 20 prompts.
- Long titles and summaries are shortened in automatic context (150 and 300 characters); `mom get` / `mom_get` returns the full text.
- Queries ignore filler words and use at most 32 distinct words, so a pasted log does not slow the prompt hook.
- Other projects' memories are filtered out inside SQLite, so they cannot crowd out this project's matches.

**What is stored**

- Writing a memory identical to an existing one (same type, scope and text) through the daemon or MCP returns the existing id.
- Journaled payload fields are capped at 8 KiB each, keeping the start and the end.
- Events expire after the `retention` settings; the daemon applies them at startup and then on its interval.
- `mom gc` and the daemon rewrite the database file when at least 4 MiB and a quarter of it is free space.
- Migrations that change schema objects first write `mom.db.backup-*` next to the database. Mom never deletes these; remove old ones yourself once you no longer need them.

## Data and privacy

Mom stores memory in a local SQLite database, outside project repositories. It can contain information captured from prompts, tool events, and agent decisions. Treat the local database, recovery journal, and backups as sensitive: keep them out of version control and avoid storing credentials or private customer data. Both journaled events and memory text (title, summary, body, evidence) are redacted before being written; memories recorded by older versions are not rewritten unless you edit them. Redaction is best-effort and is not a substitute for reviewing captured content.

## Development

```bash
go build ./...
go vet ./...
gofmt -l .
go test ./...
```

CI builds, vets and tests on Linux and macOS, builds and parses the installer on Windows, checks formatting and `go.mod`, and cross-compiles every release target.

To publish a release, push a version tag; the release workflow tests, builds the binaries with `scripts/build-release.sh`, attaches them with `checksums.txt`, then runs both installers against the published release:

```bash
git tag v0.2.0 && git push origin v0.2.0
```

For contribution guidelines, see `AGENTS.md` (also referenced by `CLAUDE.md`).

## License

[Mozilla Public License 2.0](LICENSE). See [licensing scope and notices](LICENSING.md) and [branding](TRADEMARKS.md).
