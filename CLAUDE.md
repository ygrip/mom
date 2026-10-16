# Claude Code contributor instructions

Read [AGENTS.md](AGENTS.md) for the repository's agent-agnostic development guidance.

Mom is a local-first Go memory service. Preserve project isolation, durable SQLite storage, fail-open hooks, and cautious promotion of memories.

Build and check changes with:

```bash
go build ./...
go vet ./...
go test ./...
```

Use only synthetic test data. Do not commit private organization details, credentials, machine-specific paths, or generated agent/session files.
