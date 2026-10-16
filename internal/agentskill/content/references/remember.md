<!-- Managed by Mom. Re-run `mom skill install` to refresh. -->

# Remember: record only what the code cannot tell

## Does it deserve a memory?

Record it when a future session could not rebuild it by reading the repository:

- the why behind a choice, with the alternatives that lost,
- a constraint that must hold (external contract, compliance, deploy limit),
- a convention that is followed but not enforced anywhere,
- an approach tried and deliberately rejected, and why,
- a hard-won lesson (a failure mode, a non-obvious cause).

Do not record: what the code, config, or git log already says; file layouts; command lists; transient task status (use `mom_workstream_set`); anything with secrets or credentials. Record it when settled, while the reasoning is at hand, not at the end of a long session.

## Types (`type`)

| type | Use for |
|---|---|
| `decision` | A choice made, with its reasoning. |
| `constraint` | Something that must hold. |
| `learning` | A discovery that cost effort. |
| `anti-pattern` | Something that keeps going wrong. |
| `convention` | How this project does things. |
| `rejected-approach` | Tried or considered and deliberately not taken. |

## Call

`mom_remember {type, title, summary, body?, evidence?, project_id?, dir?, component?, status?}`

- `type`, `title`, `summary` are required. `summary` is one line that must stand alone: it is what search shows.
- `body`: the reasoning and the rejected alternatives, when the summary cannot carry it.
- `evidence`: array of references that make the claim checkable (file path, commit, PR/issue, doc URL, error text). Prefer one real reference over none.
- Scope: pass `dir` (absolute repo path) or `project_id` (`github.com/org/repo`). The result names the resolved project: check it, and if it is wrong, `mom_delete` the mistake and redo it with the right scope.

## Status

- Default `verified`: the call itself is a deliberate decision. Use it for settled knowledge.
- `candidate` only when genuinely tentative (unconfirmed hypothesis, someone else's claim). Candidates are excluded from automatic context and default search until reviewed.

## Before saving

Run one short `mom_search` for the topic. If a memory already covers it: unchanged meaning, do nothing; newer decision, `mom_supersede`; wording only, `mom_update`. Do not store a duplicate.
