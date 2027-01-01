# /readyz: own connection outside the pool, checks in parallel; a retry the reconnect needed
- agent: a-ledger
- feature: CI-A-034 (2), CI-O-016 follow-up (no feature flip)
- type: trade-off
- context: /readyz answered 503 while the database was up but the request pool was full (S1 retest), and its three checks ran one after the other (worst ≈ 6 s, healthcheck timeout 3 s).
- problem / decision: a pool of one outside the request pool (`db.Probe`) rather than a raw `pgx.Conn` with my own mutex and reconnect: pgxpool already destroys broken connections and pings idle ones; checks run in goroutines on one deadline, a check that ignores ctx is counted failed at the deadline.
- how found: `TestCI_A_034_ProbeReconnects_Integration` failed with 503 right after `pg_terminate_backend`: pgxpool only pings connections idle > 1 s before handing them out, and v5.7.1 has no `ShouldPing` hook.
- fix / choice: `Probe.Ping` tries once more on a new connection when the first try fails and the deadline still allows; alternative not taken: ping before every query (two round trips every time).
- result: pool full 503 in 501 ms → 200 in 1–9 ms; three blocked checks 902 ms → 301 ms; a hanging check: no answer → 503 at the deadline (`docs/perf/entries/20270101-a-ledger-readyz-probe.md`).
- review: pgxpool connects on a context cut off from the caller (puddle), and the dev DSN has no connect_timeout, so one silent connect could hold the probe's only slot; `OpenProbe` now bounds each attempt by YT_READY_TIMEOUT (`TestCI_A_034_ProbeConnectAttemptIsBounded`: open after 5 s → closed at 300 ms). Follow-up: none; the owner reruns S1.
