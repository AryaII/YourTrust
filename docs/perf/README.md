# docs/perf/ — performance measurements

One file per measurement in `entries/`, named `YYYYMMDD-<agent>-<topic>.md` (for example
`20261226-a-ledger-bounty-list-indexes.md`); the date is the day it was measured. `docs/conventions.md` §15 says when a
PR needs one, how to measure and what each field means. The owner's k6 report of the full scenarios (NFR-PERF,
`perf/README.md`) is an entry too, agent `owner`. Agent names as in the journal: `a-ledger`, `b-content`,
`c-frontend`, `d-ai`, `owner`.

## Template

```markdown
# <what was changed, one line>
- agent, PR: d-ai, #NNN
- kind: query | batch | route | page | full run
- commits: before <sha> → after <sha>
- machine: sandbox a3 | the owner's host (CPUs, memory; what shares the machine)
- data: <rows in each table involved; how they were seeded>
- command: <the exact command; the path of the script>
- runs: <how many; which number is shown (median, or all three)>

| | Before | After | Ratio |
|---|---|---|---|
| plan (node, index) | | | |
| rows read / returned | | | |
| time, ms (median) | | | |
| buffers (hit + read) | | | |
| statements per request | | | |

- not collected: <field: reason>
- reading: <what the numbers say, 1–3 lines; from what size the change matters; "no gain" when that is the result>
- limits: <for a sandbox run: why these numbers do not state capacity>
```

For a route, a page or a full run, replace the table: one row per route with offered QPS, achieved QPS, requests,
error rate, errors by status, P50, P95, P99, max (before and after), then the resource lines of §15; for a page, the
gzip size of each changed chunk and the number of API requests on first load.

## Rules

- Every number has its unit. Before and after come from one sitting.
- Never a secret, a token, user data or a connection string.
- Do not edit another agent's entry; a correction is a new entry that names the old file.
- A module README names its entry in one line and does not repeat the numbers.
