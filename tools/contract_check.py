#!/usr/bin/env python3
"""tools/contract_check.py — validates every contract file in this repo. Run: `make contract-check` (or `python3 tools/contract_check.py`).
Needs: pip install pyyaml jsonschema referencing.  Exit code 1 on any failure; prints one line per failure.
Does NOT replace a real OpenAPI linter (CI also runs redocly/spectral) and does not run SQL (use `make db-test`)."""
import json, re, sys, copy, pathlib, glob
import yaml
from jsonschema import Draft202012Validator
from referencing import Registry, Resource
from referencing.jsonschema import DRAFT202012

ROOT = pathlib.Path(__file__).resolve().parent.parent
fails = []
def fail(msg): fails.append(msg); print("FAIL:", msg)
def L(p): return json.load(open(ROOT / p, encoding="utf-8"))

# ───────────── features ─────────────
feat = L("docs/features.json")["features"]
ids = [f["id"] for f in feat]
if len(ids) != len(set(ids)): fail("features.json: duplicate ids")
frs = [i for i in ids if i.startswith("FR-")]; nfrs = [i for i in ids if i.startswith("NFR-")]
expected_fr = {"PL": 6, "CL": 7, "RV": 8, "BT": 11, "AR": 6, "MD": 6, "AC": 8, "AD": 10}
want = {f"FR-{k}-{n}" for k, c in expected_fr.items() for n in range(1, c + 1)}
if set(frs) != want: fail(f"features.json FR set differs: missing {sorted(want - set(frs))} extra {sorted(set(frs) - want)}")
if len(nfrs) != 10: fail(f"features.json: expected 10 NFR, got {len(nfrs)}")
for f in feat:
    if f["priority"] not in ("P0", "P1", "P2"): fail(f"{f['id']}: bad priority")
    if f["milestone"] not in [f"M{i}" for i in range(9)] + ["P2"]: fail(f"{f['id']}: bad milestone")
    if f["owner"] not in "ABCD": fail(f"{f['id']}: bad owner")
    if f["passes"] not in (True, False): fail(f"{f['id']}: passes must be boolean")
    if f["priority"] == "P2" and f["milestone"] != "P2": fail(f"{f['id']}: P2 must have milestone P2")
    if f["priority"] != "P2" and f["milestone"] == "P2": fail(f"{f['id']}: milestone P2 only for P2 items")
fmap = {f["id"]: f for f in feat}

# ───────────── events ─────────────
env, dom, tel = (L("events/schemas/" + n) for n in ("envelope.v1.json", "domain-events.v1.json", "telemetry.v1.json"))
for s in (env, dom, tel): Draft202012Validator.check_schema(s)
reg = Registry().with_resources([(s["$id"], Resource.from_contents(s, DRAFT202012)) for s in (env, dom, tel)] + [("envelope.v1.json", Resource.from_contents(env, DRAFT202012))])
vd, vt = Draft202012Validator(dom, registry=reg), Draft202012Validator(tel, registry=reg)
tex, dex = L("events/examples/telemetry.examples.json"), L("events/examples/domain.examples.json")
tnames = [b["title"] for b in tel["oneOf"]]; dnames = [b["title"] for b in dom["oneOf"]]
if len(tnames) != 27: fail(f"telemetry: expected 27 events, got {len(tnames)}")
for n in tnames:
    if n not in tex: fail(f"telemetry example missing: {n}")
    else:
        for e in vt.iter_errors(tex[n]): fail(f"telemetry example {n}: {e.message[:150]}"); break
for n in dnames:
    if n not in dex: fail(f"domain example missing: {n}")
    else:
        for e in vd.iter_errors(dex[n]): fail(f"domain example {n}: {e.message[:150]}"); break
def must_fail(v, e, label):
    if not list(v.iter_errors(e)): fail(f"negative case accepted: {label}")
t = copy.deepcopy(tex["lookup_result"]); t["props"]["extra"] = 1; must_fail(vt, t, "telemetry extra prop")
t = copy.deepcopy(tex["lookup_result"]); t["event_name"] = "made_up"; must_fail(vt, t, "unknown telemetry event")
t = copy.deepcopy(tex["bounty_published"]); t["client"] = "web"; must_fail(vt, t, "server event from web client")
d = copy.deepcopy(dex["bounty.published"]); d["payload"]["mode"] = "robot"; must_fail(vd, d, "domain bad enum")
d = copy.deepcopy(dex["bounty.published"]); d["event_version"] = 2; must_fail(vd, d, "domain unknown version")
tp = yaml.safe_load(open(ROOT / "events/topics.yaml", encoding="utf-8"))
declared = {}
for t_ in tp["topics"]:
    for ev in t_.get("events", []):
        if ev in declared: fail(f"event {ev} on two topics")
        declared[ev] = t_["name"]
    for c in t_["consumers"]:
        for ev in c["events"]:
            if ev != "*" and ev not in t_.get("events", []): fail(f"consumer {c['group']} handles {ev} not on {t_['name']}")
stypes = {b["title"]: b["x-topic"] for b in dom["oneOf"]}
for ev, top in stypes.items():
    if declared.get(ev) != top: fail(f"topic mismatch for {ev}: schema {top} vs topics.yaml {declared.get(ev)}")
for ev in declared:
    if ev not in stypes: fail(f"topics.yaml event without schema: {ev}")

# ───────────── openapi ─────────────
def check_openapi(path, strict_fr):
    doc = yaml.safe_load(open(ROOT / path, encoding="utf-8"))
    comps = doc["components"]["schemas"]
    # every component schema is a valid JSON Schema 2020-12 schema
    for n, s in comps.items():
        try: Draft202012Validator.check_schema(s)
        except Exception as e: fail(f"{path} schema {n}: {str(e)[:120]}")
    refs = []
    def walk(x, where):
        if isinstance(x, dict):
            for k, v in x.items():
                if k == "$ref" and isinstance(v, str): refs.append((v, where))
                else: walk(v, where)
        elif isinstance(x, list):
            for v in x: walk(v, where)
    walk(doc, path)
    for r, w in refs:
        m = re.fullmatch(r"#/components/(schemas|parameters|responses)/(\w+)", r)
        if not m or m.group(2) not in doc["components"].get(m.group(1), {}): fail(f"{path}: unresolved $ref {r}")
    seen = set(); ops = []
    for p, item in doc["paths"].items():
        for meth, o in item.items():
            if meth not in ("get", "post", "put", "delete", "patch"): continue
            oid = o.get("operationId")
            if not oid or oid in seen: fail(f"{path}: {meth} {p}: missing/duplicate operationId {oid}")
            seen.add(oid); ops.append((p, meth, o))
            declared_params = {pp["name"] for pp in o.get("parameters", []) if pp.get("in") == "path"}
            for name in re.findall(r"\{(\w+)\}", p):
                if name not in declared_params: fail(f"{path}: {oid}: path param {name} not declared")
            if not any(c.startswith("2") for c in o.get("responses", {})): fail(f"{path}: {oid}: no 2xx response")
            for sec in o.get("security", []):
                for k in sec:
                    if k not in doc["components"]["securitySchemes"]: fail(f"{path}: {oid}: unknown security scheme {k}")
    return doc, ops

doc, ops = check_openapi("api/openapi.yaml", True)
codes = set(doc["components"]["schemas"]["ErrorCode"]["enum"]); cat = {c["code"] for c in doc["x-error-catalog"]}
if codes != cat: fail(f"openapi: ErrorCode enum vs x-error-catalog differ: {sorted(codes ^ cat)}")
# Both clients keep an exhaustive `FALLBACK_MESSAGE: Record<ErrorCode, string>`; `tsc` fails when a code is missing there,
# so a contract change that adds a code must add its line to both files in the same PR (contract 37 forgot this).
for client in ("web/src/api/errors.ts", "extension/src/api/http.ts"):
    m = re.search(r"FALLBACK_MESSAGE: Record<ErrorCode, string> = \{(.*?)\n\};", (ROOT / client).read_text(encoding="utf-8"), re.S)
    listed = set(re.findall(r"^\s+([A-Z][A-Z0-9_]*):", m.group(1), re.M)) if m else set()
    if not m: fail(f"{client}: FALLBACK_MESSAGE not found (tools/contract_check.py reads it)")
    elif listed != codes: fail(f"{client}: FALLBACK_MESSAGE differs from ErrorCode: missing {sorted(codes - listed)} extra {sorted(listed - codes)}")
guest, idem_missing = [], []
for p, meth, o in ops:
    oid = o["operationId"]
    if p in ("/healthz", "/readyz"): continue
    for fr in o.get("x-fr", []):
        if fr not in fmap: fail(f"openapi {oid}: unknown x-fr {fr}")
    if not o.get("x-fr"): fail(f"openapi {oid}: x-fr empty")
    if o.get("x-owner") not in list("ABCD"): fail(f"openapi {oid}: bad x-owner")
    rank = {"P0": 0, "P1": 1, "P2": 2}
    frs_known = [fmap[f]["priority"] for f in o.get("x-fr", []) if f in fmap]
    if frs_known and rank[o.get("x-priority", "P0")] < min(rank[x] for x in frs_known): fail(f"openapi {oid}: x-priority {o['x-priority']} is earlier than every FR it serves ({o['x-fr']})")
    for c in o.get("x-errors", []):
        if c not in codes: fail(f"openapi {oid}: x-errors {c} not in ErrorCode")
    for e in o.get("x-spec-e", []):
        n = int(e[1:]) if re.fullmatch(r"E\d+", e) else 0
        if not 1 <= n <= 64: fail(f"openapi {oid}: bad x-spec-e {e}")
    if o.get("x-idempotent"):
        if not any(pp.get("$ref", "").endswith("/IdempotencyKey") for pp in o.get("parameters", [])): fail(f"openapi {oid}: x-idempotent without header parameter")
        if meth == "get": fail(f"openapi {oid}: GET cannot be idempotent-keyed")
    elif meth in ("post", "put", "delete") and o["x-priority"] in ("P0",) and "x-spec-e" not in o:
        pass
    if "security" in o and {} in o["security"]: guest.append(oid)
    if "security" in o and o["security"] == []: guest.append(oid)
# guests: the exact allowed list (PRD FR-AC-8 + public auth/telemetry)
allowed_guest = {"register", "login", "refreshToken", "searchClaims", "lookupClaims", "postEvents", "getHotClaims", "getClaim", "listEvidences", "listComments", "listClaimReviews",
                 "listBounties", "getUserProfile", "topupCallback", "adminLogin", "adminVerify2fa", "adminRefresh"}
if set(guest) != allowed_guest: fail(f"openapi guest-callable operations differ from the FR-AC-8 list: extra {sorted(set(guest) - allowed_guest)} missing {sorted(allowed_guest - set(guest))}")
# every PRD 8 path/method is present
spec8 = [("post","/api/v1/auth/register"),("post","/api/v1/auth/login"),("get","/api/v1/claims"),("post","/api/v1/claims/lookup"),("post","/api/v1/claims/{claim_id}/sources"),
 ("post","/api/v1/claims/lookup/judge"),("post","/api/v1/events"),("get","/api/v1/claims/hot"),("post","/api/v1/claims"),("get","/api/v1/claims/{claim_id}"),("post","/api/v1/claims/{claim_id}/votes"),
 ("post","/api/v1/claims/{claim_id}/evidences"),("post","/api/v1/claims/{claim_id}/comments"),("post","/api/v1/evidences/{evidence_id}/tips"),("get","/api/v1/claims/{claim_id}/ai-summary"),
 ("post","/api/v1/favourites"),("delete","/api/v1/favourites/{favourite_id}"),("post","/api/v1/bounties"),("get","/api/v1/bounties"),("get","/api/v1/bounties/{bounty_id}"),
 ("post","/api/v1/bounties/{bounty_id}/take"),("post","/api/v1/bounties/{bounty_id}/submit"),("post","/api/v1/bounties/{bounty_id}/accept"),("post","/api/v1/bounties/{bounty_id}/reject"),
 ("post","/api/v1/bounties/{bounty_id}/accept-result"),("post","/api/v1/bounties/{bounty_id}/arbitration"),("post","/api/v1/bounties/{bounty_id}/cancel"),("post","/api/v1/bounties/{bounty_id}/ratings"),
 ("get","/api/v1/arbitrations/{arbitration_id}"),("post","/api/v1/arbitrations/{arbitration_id}/statement"),("post","/api/v1/arbitrations/{arbitration_id}/mediation"),("post","/api/v1/arbitrations/{arbitration_id}/recuse"),
 ("post","/api/v1/arbitrations/{arbitration_id}/vote"),("get","/api/v1/reviews/assigned"),("post","/api/v1/reviews/{review_id}/vote"),("post","/api/v1/reports"),("get","/api/v1/tickets/mine"),
 ("post","/api/v1/appeals"),("post","/api/v1/tickets/contact"),("post","/api/v1/topup"),("get","/api/v1/wallet"),("get","/api/v1/wallet/ledger"),("get","/api/v1/shop"),("post","/api/v1/shop/orders"),
 ("get","/api/v1/notifications"),("post","/api/v1/notifications/read"),("put","/api/v1/settings"),("post","/api/v1/settings/reviewer"),("post","/api/v1/settings/arbitrator"),("post","/api/v1/certifications"),
 ("get","/admin/api/v1/tickets"),("post","/admin/api/v1/tickets/{ticket_id}/claim"),("post","/admin/api/v1/tickets/batch-claim"),("post","/admin/api/v1/tickets/batch-transfer"),
 ("post","/admin/api/v1/tickets/{ticket_id}/transfer"),("post","/admin/api/v1/tickets/{ticket_id}/escalate"),("post","/admin/api/v1/tickets/{ticket_id}/release"),("post","/admin/api/v1/tickets/{ticket_id}/resolve"),
 ("get","/admin/api/v1/tickets/{ticket_id}/reporter"),("get","/admin/api/v1/content/claims"),("get","/admin/api/v1/content/bounties"),("post","/admin/api/v1/content/claims/{claim_id}/fold"),
 ("post","/admin/api/v1/content/claims/{claim_id}/restore"),("post","/admin/api/v1/approvals"),("post","/admin/api/v1/approvals/{approval_id}/approve"),("post","/admin/api/v1/approvals/{approval_id}/reject"),
 ("get","/admin/api/v1/arbitrations"),("post","/admin/api/v1/arbitrations/{arbitration_id}/reassign"),("get","/admin/api/v1/users"),("post","/admin/api/v1/users/{user_id}/penalty"),
 ("get","/admin/api/v1/ledger/reconcile"),("post","/admin/api/v1/ledger/adjust"),("get","/admin/api/v1/config/params"),("put","/admin/api/v1/config/params"),("post","/admin/api/v1/config/rollback"),
 ("get","/admin/api/v1/ai/traces"),("post","/admin/api/v1/ai/disable"),("get","/admin/api/v1/audit-logs")]
for meth, p in spec8:
    if p not in doc["paths"] or meth not in doc["paths"][p]: fail(f"openapi: PRD chapter 8 operation missing: {meth.upper()} {p}")
# enums shared between files stay in sync
sql = (ROOT / "db/migrations/0001_init.up.sql").read_text(encoding="utf-8")
bounties_sql = sql[sql.index("CREATE TABLE bounties"):]
m = re.search(r"status\s+text NOT NULL DEFAULT 'open' CHECK \(status IN\s*\(([^)]*)\)", bounties_sql)
sql_bounty = set(re.findall(r"'(\w+)'", m.group(1))) if m else set()
api_bounty = set(doc["components"]["schemas"]["BountySummary"]["properties"]["status"]["enum"])
tel_bounty = set(next(b for b in tel["oneOf"] if b["title"] == "bounty_status_changed")["properties"]["props"]["properties"]["from_status"]["enum"])
def enums_with(x, member, out):
    if isinstance(x, dict):
        e = x.get("enum")
        if isinstance(e, list) and member in e: out.append(set(e))
        for v in x.values(): enums_with(v, member, out)
    elif isinstance(x, list):
        for v in x: enums_with(v, member, out)
    return out
for en in enums_with(doc, "pending_acceptance", []):
    if en != sql_bounty: fail(f"an OpenAPI bounty-status enum differs from SQL: {sorted(en ^ sql_bounty)}")
for en in enums_with(tel, "pending_acceptance", []):
    if en != sql_bounty: fail(f"a telemetry bounty-status enum differs from SQL: {sorted(en ^ sql_bounty)}")
if not (sql_bounty == api_bounty == tel_bounty): fail(f"bounty status sets differ: sql {sorted(sql_bounty)} api {sorted(api_bounty)} telemetry {sorted(tel_bounty)}")
sm = (ROOT / "docs/state-machines.md").read_text(encoding="utf-8")
# anti-drift (CI-004): reason codes in the §1 table = the list under it = the telemetry enum
sec1 = sm[sm.index("## 1. Bounty"):sm.index("## 2. Arbitration")]
rows = [l for l in sec1.split("\n") if re.match(r"\| B\d+b? \|", l)]
table_reasons = set()
for l in rows:
    last = l.rstrip().rstrip("|").split("|")[-1]
    for m_ in re.finditer(r"reason=([a-z_]+)`?(?: / `([a-z_]+)`)?", last):
        table_reasons |= {g for g in m_.groups() if g}
m_list = re.search(r"values = the `reason` codes above:\n`([^`]+)`", sec1)
list_reasons = {x.strip() for x in m_list.group(1).split(",")} if m_list else set()
tel_reasons = set(next(b for b in tel["oneOf"] if b["title"] == "bounty_status_changed")["properties"]["props"]["properties"]["reason"]["enum"])
if not (table_reasons == list_reasons == tel_reasons):
    fail(f"bounty reason codes differ: table-only {sorted(table_reasons - tel_reasons)} telemetry-only {sorted(tel_reasons - table_reasons)} list-vs-table {sorted(list_reasons ^ table_reasons)}")
# anti-drift (CI-012): every Kafka topic is described in events/README.md
ev_readme = (ROOT / "events/README.md").read_text(encoding="utf-8")
for t_ in tp["topics"]:
    if t_["name"] not in ev_readme: fail(f"events/README.md does not mention topic {t_['name']}")
# compensation hold (CI-022): the DB constraints and the OpenAPI publish contract exist
for needle in ("ck_bounties_hold_mode", "ck_bounties_hold_terminal", "compensation_hold", "hold_state"):
    if needle not in sql: fail(f"0001_init.up.sql lacks {needle}")
if "POSTER_BALANCE_INSUFFICIENT" in codes: fail("POSTER_BALANCE_INSUFFICIENT must stay retired (E62 merged into INSUFFICIENT_BALANCE, CI-022)")
if "P-HOLD" in sm: fail("docs/state-machines.md still mentions P-HOLD (the hold is part of P-PUBLISH now)")
for st in sql_bounty:
    if f"`{st}`" not in sm: fail(f"state-machines.md does not mention bounty status {st}")
sql_dom = set(re.findall(r"'(\w+)'", re.search(r"CREATE DOMAIN yt_domain AS text\s+CHECK \(VALUE IN \(([^)]*)\)", sql).group(1)))
if sql_dom != set(doc["components"]["schemas"]["Domain"]["enum"]): fail("Domain enum differs between SQL and OpenAPI")
# AI service contract
doc2, ops2 = check_openapi("api/ai-service.openapi.yaml", False)

# ───────────── repository files ─────────────
need = ["AGENTS.md", "README.md", "docs/conventions.md", "docs/state-machines.md", "docs/features.json", "docs/contract-issues.md", "docs/phase0-agent-brief.md", "docs/journal/README.md",
        "db/schema-overview.md", "db/migrations/0001_init.up.sql", "db/migrations/0001_init.down.sql", "db/migrations/0002_seed_config.up.sql", "db/migrations/0002_seed_config.down.sql",
        "db/tests/schema_invariants.sql", "docs/doc-sync-map.md", ".github/pull_request_template.md", ".github/CODEOWNERS", ".claude/settings.json", ".claude/hooks/guard.py", ".devcontainer/devcontainer.json", ".devcontainer/Dockerfile", ".devcontainer/init-firewall.sh", "api/openapi.yaml", "api/ai-service.openapi.yaml", "events/topics.yaml", "events/README.md", "tools/contract_check.py", "tools/db_test.sh"]
for n in need:
    if not (ROOT / n).exists(): fail(f"missing file {n}")
for up in glob.glob(str(ROOT / "db/migrations/*.up.sql")):
    if not pathlib.Path(up.replace(".up.sql", ".down.sql")).exists(): fail(f"no down migration for {up}")
for md in ["AGENTS.md", "docs/conventions.md"]:
    txt = (ROOT / md).read_text(encoding="utf-8") if (ROOT / md).exists() else ""
    for ref in re.findall(r"`((?:docs|db|api|events|tools)/[A-Za-z0-9_./-]+\.[a-z]+)`", txt):
        if "*" in ref or "<" in ref or "{" in ref: continue
        if not (ROOT / ref).exists(): fail(f"{md} references missing file {ref}")

# contract-issues.md: one ID per entry, one section per author, no new global counter (2026-12-20)
_ci = (ROOT / "docs/contract-issues.md").read_text(encoding="utf-8")
_cut, _sec, _seen, _found = None, None, {}, set()
for _n, _line in enumerate(_ci.splitlines(), 1):
    if _line.startswith("## New entries from 2026-12-20"):
        _cut = _n
        continue
    _m = re.match(r"## Entries - .*\(CI-([OABCD])-nnn\)", _line)
    if _m:
        _sec = _m.group(1)
        _found.add(_sec)
        continue
    _m = re.match(r"### (CI-[A-Za-z0-9-]+)", _line)
    if not _m:
        continue
    _id = _m.group(1)
    if _id in _seen:
        fail(f"contract-issues.md line {_n}: {_id} is already used on line {_seen[_id]}")
    _seen[_id] = _n
    _old, _new = re.fullmatch(r"CI-\d{3}", _id), re.fullmatch(r"CI-([OABCD])-\d{3}", _id)
    if _cut is None:
        if not _old:
            fail(f"contract-issues.md line {_n}: {_id} is above the 'New entries' line but is not an old-style CI-nnn")
    elif _old:
        fail(f"contract-issues.md line {_n}: {_id} is a new entry with an old-style number; use CI-<letter>-nnn in your own section")
    elif not _new:
        fail(f"contract-issues.md line {_n}: {_id} is not CI-<O|A|B|C|D>-nnn")
    elif _new.group(1) != _sec:
        fail(f"contract-issues.md line {_n}: {_id} is in the section of author {_sec}; move it to its own section")
if _cut is None:
    fail("contract-issues.md: the 'New entries from 2026-12-20' section is missing")
for _k, _who in (("O", "the owner"), ("A", "agent A"), ("B", "agent B"), ("C", "agent C"), ("D", "agent D")):
    if _k not in _found:
        fail(f"contract-issues.md: the section of author {_k} is missing")
    if f"<!-- new entries of {_who} go above this line -->" not in _ci:
        fail(f"contract-issues.md: the marker line of {_who} is missing")

# informational: FRs with no API operation (UI-only, consumer-only or rule-only items)
bound = {fr for _, _, o in ops for fr in o.get("x-fr", [])}
info = sorted(i for i in frs if i not in bound)
print(f"info: {len(info)} FRs have no API operation (rules, consumers or UI): {', '.join(info)}")
print(f"checked: {len(ops)} operations, {len(doc['components']['schemas'])} schemas, {len(tnames)} telemetry events, {len(dnames)} domain events, {len(feat)} features")
print("contract_check:", "FAILED (%d)" % len(fails) if fails else "OK")
sys.exit(1 if fails else 0)
