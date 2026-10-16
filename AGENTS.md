# Contributing with coding agents

Mom is a local-first Go application for sharing useful, verified engineering memory across agent sessions. Changes should preserve project isolation, fail-open hooks, and backward-compatible storage.

## Working agreements

- Use repository issues or pull requests for work tracking. No local issue-tracker dependency is required.
- Keep changes focused, testable, and consistent with existing packages.
- Never commit credentials, personal data, proprietary organization names, live customer information, or agent session transcripts.
- Use invented organizations, projects, hostnames, paths, and IDs in examples and tests.
- Do not print or persist raw secrets in logs, fixtures, screenshots, or diagnostics.
- Keep generated state and local planning notes out of git.

## Build and validation

```bash
go build ./...
go vet ./...
go test ./...
gofmt -l .
```

For formatting, run `gofmt -w` only on the Go files you intentionally edit. Review diffs before committing.

## Architecture and safety

- `cmd/mom` provides the command-line interface.
- `internal/daemon` handles requests and event processing.
- `internal/db` manages the SQLite schema and migrations.
- `internal/memory` and `internal/retrieval` manage knowledge and scoped recall.
- `internal/hooks` adapts supported agent harnesses.
- `internal/redaction` reduces accidental storage of sensitive content.

Memory retrieval must not cross project boundaries unless the caller explicitly requests and is authorized for broader scope. Event capture and hook errors must not prevent the agent from completing its normal task.

## Before finishing

Check `git diff` for unexpected changes and sensitive content. Run relevant tests and `go test ./...` when possible. Summarize what changed, what was verified, and what remains unverified.
