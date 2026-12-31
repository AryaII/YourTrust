# Which 409s of the claim and review machines count as refused transitions
- agent: b-content
- feature: CI-A-033, docs/conventions.md §8 (`state_transition_failures_total`)
- type: trade-off
- context: a1 counts bounty and top-up refusals; the claim (`verdict_state`) and review task (`review_votes.status`) machines are mine.
- problem / decision: only one place in my modules answered 409 for a wrong state with one target per site; the others were 0-row updates under a lock (lost races) or "already voted". Counted: recused task voted (review, recused → voted), third vote on a claim not `in_review` (claim, → the target the votes decided), C7/C8/C9 on a claim not `provisional`.
- how found: reading every `errIllegal` / `ErrVerdictConflict` return in `internal/review` and `internal/claim` (claim has none of its own).
- fix / choice: one `refuse(machine, from, to, err)` in `review/failures.go`, like a1's; C9's "not the newest panel" is split out and not counted. Not chosen: counting the 0-row cases, which §8 excludes as lost races.
- result: `TestFR_RV_1_TransitionFailure_*` and the counter checks in the deadline and observation tests green; review suite 39.7 s green.
- follow-up: none
