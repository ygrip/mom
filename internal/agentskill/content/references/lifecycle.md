<!-- Managed by Mom. Re-run `mom skill install` to refresh. -->

# Lifecycle: change a memory without losing the record

## Decision table

| Situation | Tool | Effect |
|---|---|---|
| A newer decision replaces it | `mom_supersede` | Atomic: new head plus a link to the old one; chain stays traceable. |
| It was wrong or no longer holds, nothing replaces it | `mom_invalidate` | Kept with evidence, excluded from retrieval. |
| Same meaning, bad wording, typo, missing detail | `mom_update` | Status, scope, and chain untouched. |
| Recorded by accident, test artifact, garbage | `mom_delete` | Permanent erase. Irreversible. |
| Need to know how it got here | `mom_history` | Chain oldest to newest. |

Knowledge that used to be true is not garbage: supersede or invalidate it, never delete it.

## Calls

- `mom_supersede {old_id, type, title, summary, body?, evidence?, project_id?, component?, status?}`: describes the replacement in full, same vocabulary as `mom_remember`. `old_id` must be the currently active memory. Omit `status` to make the replacement the authoritative head. There is no `dir` here: pass `project_id` when the server's cwd is not your repo.
- `mom_invalidate {memory_id, reason?}`: give a `reason`; it is recorded as evidence before the memory is invalidated.
- `mom_update {memory_id, title?, summary?, body?, importance?, confidence?, component?, workstream_id?}`: at least one field besides `memory_id`. `importance` is `low|medium|high|critical`.
- `mom_delete {memory_id, confirm: true}`: `confirm` must be literally true.
- `mom_history {memory_id}`: any id in the chain works. Use it before superseding when you are unsure what the memory itself replaced.

## Flow when a memory looks off

1. `mom_get {memory_id}` for the body and evidence; check against the code or the facts you just learned.
2. Still true, only unclear: `mom_update`.
3. Meaning changed: `mom_supersede` with the new reasoning and evidence.
4. Never true or gone: `mom_invalidate` with `reason`.
5. If `mom_supersede` rejects `old_id` as not active, run `mom_history` on it, supersede the current head instead, or `mom_remember` if the chain already ended.

Do not edit a memory's meaning through `mom_update`; the chain exists so the reasoning behind a change stays visible.
