# docs/journal/ — development journal

One file per entry in `entries/`, named `YYYYMMDD-HHMM-<agent>-<topic>.md` (e.g. `20261218-1430-a-ledger-concurrent-take.md`). **At most 10 lines.** Write one when a trigger in `AGENTS.md` §7 fired. Never include secrets, tokens, user data or full logs (paste the 3 relevant lines).

The journal exists so the owner can later answer the interview questions: what was the requirement, what was the flow, which part was mine, why this approach, what went wrong, how did I find it, what was the result.

## Template

```markdown
# <one-line title: what happened>
- agent: a-ledger | b-content | c-frontend | d-ai | phase0 | test | owner
- feature: FR-BT-3 (and E49)            # ids from docs/features.json / PRD
- type: bug | trade-off | deviation | perf | rejected | incident
- context: <what I was building, 1 line>
- problem / decision: <what broke or what had to be decided, 1–2 lines>
- how found: <test name, log line, query plan, metric — the evidence>
- fix / choice: <what I did and the main alternative I did not take, 1–2 lines>
- result: <numbers if any: before → after; test now green>
- follow-up: <none | contract-issues CI-nnn | TODO with id>
```

## Rules

- Entries are facts, not prose. Numbers beat adjectives ("p99 480 ms → 120 ms", not "much faster").
- Do not edit or delete other agents' entries. A correction is a new entry that links the old file name.
- The **journal agent** (run by the owner at the end of each milestone) reads new entries and writes the curated summary into `docs/interview/` (STAR stories, trade-off table, "what I would do differently"). Agents other than the journal agent never write into `docs/interview/`.
- If you are unsure whether something deserves an entry, write it — ten lines cost nothing.
