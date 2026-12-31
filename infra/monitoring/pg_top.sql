-- make pg-stat-top: the statements of the application database with the most total time since the last reset.
-- Read in the `postgres` database, where `make monitor-up` creates the extension; :'db' is POSTGRES_DB.
-- calls and mean_ms tell a statement that is slow from one that is only called very often.
SELECT round(s.total_exec_time::numeric, 1)                     AS total_ms,
       s.calls,
       round(s.mean_exec_time::numeric, 3)                      AS mean_ms,
       s.rows,
       left(regexp_replace(s.query, '\s+', ' ', 'g'), 110)      AS statement
FROM pg_stat_statements s
JOIN pg_database d ON d.oid = s.dbid
WHERE d.datname = :'db'
ORDER BY s.total_exec_time DESC
LIMIT 15;
