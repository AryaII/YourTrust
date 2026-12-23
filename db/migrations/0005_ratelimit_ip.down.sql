-- 0005_ratelimit_ip.down.sql — 删除 ratelimit.ip_per_minute
-- Removes the parameter added by the up file.
DELETE FROM config_params WHERE key = 'ratelimit.ip_per_minute';
