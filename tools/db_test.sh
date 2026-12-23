#!/usr/bin/env bash
# tools/db_test.sh — `make db-test`: migrations up -> invariants -> migrations down -> must leave no tables -> up again.
# Usage: DATABASE_URL=postgres://user:pass@host:5432/dbname tools/db_test.sh   (use an empty throwaway database)
set -euo pipefail
: "${DATABASE_URL:?set DATABASE_URL to an empty throwaway database}"
cd "$(dirname "$0")/.."
P=(psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -q -At)
up()   { for f in $(ls db/migrations/*.up.sql | sort);        do echo "up   $f";   "${P[@]}" -f "$f" >/dev/null; done; }
down() { for f in $(ls db/migrations/*.down.sql | sort -r);   do echo "down $f"; "${P[@]}" -f "$f" >/dev/null; done; }
up
"${P[@]}" -f db/tests/schema_invariants.sql | tail -1
tables=$("${P[@]}" -c "select count(*) from pg_class c join pg_namespace n on n.oid=c.relnamespace where n.nspname='public' and c.relkind in ('r','p') and not c.relispartition")
cfg=$("${P[@]}" -c "select count(*) from config_params")
echo "tables=$tables config_params=$cfg"
[ "$tables" = "44" ] || { echo "expected 44 tables"; exit 1; }
[ "$cfg" = "90" ] || { echo "expected 90 config_params"; exit 1; }
down
left=$("${P[@]}" -c "select count(*) from pg_class c join pg_namespace n on n.oid=c.relnamespace where n.nspname='public' and c.relkind in ('r','p','v','S')")
[ "$left" = "0" ] || { echo "down migrations left $left tables"; exit 1; }
left_fn=$("${P[@]}" -c "select count(*) from pg_proc p join pg_namespace n on n.oid=p.pronamespace left join pg_depend d on d.objid=p.oid and d.deptype='e' where n.nspname='public' and d.objid is null")
[ "$left_fn" = "0" ] || { echo "down migrations left $left_fn functions"; exit 1; }
up
echo "db-test OK"
