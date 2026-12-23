-- 0005_ratelimit_ip.up.sql — 新增参数：所有请求按 IP 的粗粒度限流（CI-A-009 (2)）
-- Adds the coarse per-IP limit for all requests at the edge (Nginx). A forged Authorization header skips the guest zone,
-- so this zone is the floor under every request; the per-user limit (ratelimit.user_per_minute) is enforced by the server.
INSERT INTO config_params (id, key, value, description) VALUES
  ('01CFG000000000000000000086', 'ratelimit.ip_per_minute', '1200'::jsonb, '所有请求按 IP 每分钟请求数（Nginx 粗粒度，叠加在其他限流区之上）');
