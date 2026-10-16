<!-- Managed by Mom. Re-run `mom skill install` to refresh. -->

# Recall: find what the project already knows

## Flow

1. `mom_search {query, dir}` (or `project`). Each hit prints `<id>  <score>  <status>  <title>` plus the one-line summary; often that is enough to act on.
2. `mom_get {memory_id}` only for a hit you will rely on: it adds the body and the evidence behind the claim.
3. Do not re-search the same topic in one task; reuse the earlier hits.

## Choosing scope

- Results are project-isolated: you get the resolved project's own memory plus its organization-wide and global memory, never another project's, not even a sibling repository in the same organization. Another project's knowledge stays invisible until you ask for it by name.
- Project key is the normalized remote: `github.com/sample-org/project-alpha` (an SSH alias such as `github.com-personal` is the same host). A bare repo name (`project-alpha`) also resolves; a name two projects share is refused with its candidates, so pass the full key or `owner/repo`.
- To read another project, pass its key as `project`: you get that project only. `project: "*"` on `mom_search` searches every project. `mom_knows` and `mom_handoff` take one project and refuse `"*"`.
- Without `project`/`dir`, scope comes from the MCP server process's cwd, which is not necessarily your repository. Pass the absolute repo path as `dir`, or the key as `project`.
- Not sure of the key: `mom_projects` (no arguments) lists every project, most recent first. Use it only after `dir` and the guessed key both fail.

## Query shape

- Short noun queries win: `sqlite migration`, `retry backoff`, `auth cookie`. Not full sentences or task descriptions.
- Narrow with `type` (`decision`, `constraint`, `learning`, `anti-pattern`, `convention`, `rejected-approach`, `workstream-state`) and cap with `limit` (default 5, max 50).

## Reading results

| Result | Next action |
|---|---|
| Hits with status `verified`/`active` | Treat as current; `mom_get` if you will rely on the reasoning. |
| `no matches under default filters; N candidate/superseded ...` | Retry once with `status: "all"`. |
| `does not match any known project -- did you mean X?` | Retry once with `project: X`. |
| `project "x" is ambiguous: it matches A, B` | Retry once with the full key of the one you mean. |
| `no matches found in project ...` | Nothing recorded for this project. If a sibling repository may know, retry once with `project: "*"`; otherwise proceed, and remember what you settle. |
| `daemon unreachable` | Run `mom doctor` once; do not poll. |

## Browse and handoff

- No query, just a survey: `mom_knows {dir}`, newest first, 5 per page. Continue with only `page_token` (do not combine it with other filters). Candidates appear here, not in default search.
- Starting on a project or branch you were not part of: `mom_handoff {dir, branch}`. Omit `branch` for a project-only summary. It is read-only and shows the active workstream written by `mom_workstream_set`; see the workstreams reference.
- A memory that contradicts what you see in the code: trace it with `mom_history {memory_id}`, then see the lifecycle reference.
